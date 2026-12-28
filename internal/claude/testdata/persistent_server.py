import json
import os
from pathlib import Path
import sys
import time
import uuid


def emit(value):
    print(json.dumps(value), flush=True)


args = sys.argv[1:]
session_id = args[args.index("--resume") + 1] if "--resume" in args else args[args.index("--session-id") + 1]
directory = Path(os.environ["CLAUDE_CONFIG_DIR"]) / "projects" / "fixture"
directory.mkdir(parents=True, exist_ok=True)
transcript = directory / (session_id + ".jsonl")
parent = None
if transcript.exists():
    records = [json.loads(line) for line in transcript.read_text().splitlines()]
    parent = records[-1]["uuid"]
with open("process-starts", "a") as file:
    file.write(str(os.getpid()) + "\n")
with open("spawn-args", "a") as file:
    file.write(" ".join(args) + "\n")
prompt = None
user_id = None
permission_mode = "default"
suggestions_enabled = False
suggestions_paused = False
settings = Path(os.environ["CLAUDE_CONFIG_DIR"]) / "settings.json"
if settings.exists():
    permission_mode = json.loads(settings.read_text()).get("permissions", {}).get("defaultMode", "default")


def record(value):
    global parent
    value["parentUuid"] = parent
    parent = value["uuid"]
    with transcript.open("a") as file:
        file.write(json.dumps(value) + "\n")


def complete(status="completed", legacy=False):
    value = {"type": "assistant", "uuid": str(uuid.uuid4()), "session_id": session_id,
             "message": {"id": str(uuid.uuid4()), "role": "assistant", "content": [{"type": "text", "text": prompt}]}}
    record(value)
    emit(value)
    result = {"type": "result", "subtype": "success" if status == "completed" else "error_during_execution",
              "is_error": status != "completed", "terminal_reason": status, "session_id": session_id}
    if legacy:
        del result["terminal_reason"]
        result.update(stop_reason="end_turn", user_message_uuid=user_id)
    emit(result)


for line in sys.stdin:
    value = json.loads(line)
    if value["type"] == "control_request":
        subtype = value["request"]["subtype"]
        if subtype == "initialize":
            suggestions_enabled = value["request"].get("promptSuggestions", False)
        if subtype == "set_prompt_suggestions_paused":
            if Path("reject-suggestion-control").exists():
                emit({"type": "control_response", "response": {"subtype": "error",
                      "request_id": value["request_id"], "error": "unsupported"}})
                continue
            suggestions_paused = value["request"]["paused"]
        if subtype == "fixture_suggestion":
            emit({"type": "prompt_suggestion", "session_id": session_id, "suggestion": "late"})
            emit({"type": "control_response", "response": {"subtype": "success", "request_id": value["request_id"],
                  "response": {"enabled": suggestions_enabled, "paused": suggestions_paused}}})
            continue
        if subtype == "mcp_set_servers":
            emit({"type": "control_response", "response": {"subtype": "success", "request_id": value["request_id"],
                  "response": {"added": ["sasa"], "errors": {}}}})
            continue
        if subtype == "set_permission_mode":
            target = value["request"]["mode"]
            if Path("reject-plan-mode").exists():
                emit({"type": "control_response", "response": {"subtype": "error", "request_id": value["request_id"], "error": "mode rejected"}})
                continue
            permission_mode = target
            with open("mode-controls", "a") as file:
                file.write(target + "\n")
        emit({"type": "control_response", "response": {"subtype": "success", "request_id": value["request_id"],
              "response": {"current_permission_mode": permission_mode, "hooks_applied": bool(value["request"].get("hooks"))}}})
        if subtype == "interrupt":
            complete("aborted_streaming")
    elif value["type"] == "user":
        user_id = value["uuid"]
        prompt = value["message"]["content"][-1]["text"]
        with open("mode-turns", "a") as file:
            file.write(json.dumps({"mode": permission_mode, "prompt": prompt, "pid": os.getpid()}) + "\n")
        with open("turn-pids", "a") as file:
            file.write(str(os.getpid()) + "\n")
        record({"type": "user", "uuid": user_id, "message": {"content": prompt}})
        if prompt == "suggest":
            suggestion = {"type": "prompt_suggestion", "session_id": session_id, "suggestion": "stale"}
            emit(suggestion)
            complete()
            if suggestions_enabled and not suggestions_paused:
                emit({**suggestion, "session_id": "other"})
                emit({**suggestion, "session_id": ""})
                emit({**suggestion, "user_message_uuid": "previous"})
                emit({**suggestion, "origin": {"kind": "task-notification"}})
                emit({**suggestion, "suggestion": {}})
                emit({**suggestion, "suggestion": "   "})
                emit({**suggestion, "suggestion": "  show the code  "})
                emit(suggestion)
        elif prompt == "auto-compact":
            emit({"type": "system", "subtype": "compact_boundary", "session_id": session_id})
            complete()
        elif prompt == "peer-hook":
            for tool in ["Write", "Bash", "mcp__other__side_effect", "Agent", "Read"]:
                emit({"type": "control_request", "request_id": tool, "request": {
                    "subtype": "hook_callback", "callback_id": "sasa-peer", "input": {
                    "hook_event_name": "PreToolUse", "tool_name": tool, "session_id": session_id}}})
                output = json.loads(next(sys.stdin))["response"]["response"].get("hookSpecificOutput", {})
                if "permissionDecision" in output:
                    raise RuntimeError(tool)
            complete()
        elif prompt in ("permission", "question", "plan-exit"):
            tool = {"permission": "Bash", "question": "AskUserQuestion", "plan-exit": "ExitPlanMode"}[prompt]
            arguments = {"command": "printf fixture"} if prompt == "permission" else {"questions": [
                {"question": "Choose", "header": "Target", "options": [{"label": "One"}]}]}
            if prompt == "plan-exit":
                arguments = {"plan": "# 方案\n\n实现功能并验证结果"}
            emit({"type": "control_request", "request_id": "same-native-request", "request": {
                "subtype": "can_use_tool", "tool_name": tool, "tool_use_id": "tool-" + user_id, "input": arguments}})
        elif prompt == "wait":
            emit({"type": "stream_event", "session_id": session_id, "event": {
                "type": "message_start", "message": {"id": user_id}}})
        elif prompt == "exit":
            break
        elif prompt in ("notification-before-result", "notification-before-legacy-result"):
            result = {"type": "result", "subtype": "success", "is_error": False, "session_id": session_id}
            emit({**result, "num_turns": 0, "stop_reason": None, "result": "",
                  "origin": {"kind": "task-notification", "producer": "session-task"}})
            emit({**result, "num_turns": 0, "stop_reason": None, "result": ""})
            emit({**result, "terminal_reason": "completed", "user_message_uuids": ["another-prompt"]})
            complete(legacy=prompt == "notification-before-legacy-result")
            emit({**result, "terminal_reason": "completed", "origin": {"kind": "task-notification"}})
        elif prompt == "background-result-before-exit":
            while not Path("finish-background-turn").exists():
                time.sleep(0.01)
            tool = {"type": "assistant", "uuid": str(uuid.uuid4()), "session_id": session_id,
                    "message": {"id": str(uuid.uuid4()), "content": [
                        {"type": "tool_use", "id": "background-tool", "name": "Bash",
                         "input": {"command": "fixture", "run_in_background": True}}]}}
            record(tool)
            emit(tool)
            complete()
            os.close(sys.stdout.fileno())
            time.sleep(30)
        elif prompt == "background-live":
            tool = {"type": "assistant", "uuid": str(uuid.uuid4()), "session_id": session_id,
                    "message": {"id": str(uuid.uuid4()), "content": [
                        {"type": "tool_use", "id": "live-tool", "name": "Bash",
                         "input": {"command": "fixture", "run_in_background": True}}]}}
            record(tool)
            emit(tool)
            emit({"type": "system", "subtype": "task_started", "session_id": session_id,
                  "task_id": "live-task", "tool_use_id": "live-tool"})
            complete()
        elif prompt == "finish-background-live":
            emit({"type": "system", "subtype": "task_notification", "session_id": session_id,
                  "task_id": "live-task", "tool_use_id": "live-tool", "status": "completed",
                  "summary": "late background output"})
            complete()
        elif prompt == "fail":
            complete("failed")
        else:
            complete()
    elif value["type"] == "control_response":
        if prompt == "plan-exit":
            with open("plan-decision", "w") as file:
                file.write(json.dumps({"mode": permission_mode, "decision": value["response"]["response"]}))
        complete()

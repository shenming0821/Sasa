package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackgroundAppendRecovery(t *testing.T) {
	const prefix = `{"type":"user","uuid":"input","message":{"content":"question"}}
{"type":"assistant","uuid":"call","parentUuid":"input","message":{"content":[{"type":"tool_use","id":"tool","name":"Bash"}]}}
{"type":"user","uuid":"result","parentUuid":"call","toolUseResult":{"backgroundTaskId":"job"},"message":{"content":[{"type":"tool_result","tool_use_id":"tool"}]}}
{"type":"assistant","uuid":"answer","parentUuid":"result","message":{"content":[{"type":"text","text":"waiting"}],"stop_reason":"end_turn"}}
{"type":"system","uuid":"stop","parentUuid":"answer","subtype":"stop_hook_summary"}
`
	const wake = `{"type":"queue-operation"}
{"type":"user","uuid":"notice","parentUuid":"stop","origin":{"kind":"task-notification"},"message":{"content":"<task-notification><task-id>job</task-id><tool-use-id>tool</tool-use-id></task-notification>"}}
{"type":"assistant","uuid":"done","parentUuid":"notice","message":{"content":[{"type":"text","text":"ready"}],"stop_reason":"end_turn"}}
`
	const suffix = wake + `{"type":"system","uuid":"end","parentUuid":"done","subtype":"stop_hook_summary","hookErrors":[],"preventedContinuation":false}
`
	last := checkpoint{ID: "turn", UserUUID: "input", LastUUID: "answer", Status: "completed"}
	for name, raw := range map[string]string{
		"extra reply": prefix + suffix + `{"type":"assistant","parentUuid":"end","uuid":"extra","message":{"content":[{"type":"text","text":"other"}],"stop_reason":"end_turn"}}
{"type":"system","uuid":"extra-stop","parentUuid":"extra","subtype":"stop_hook_summary","hookErrors":[],"preventedContinuation":false}`,
		"modified prefix":  strings.Replace(prefix, "question", "other", 1) + suffix,
		"unknown task":     prefix + strings.Replace(suffix, "job", "other", 1),
		"wrong call":       prefix + strings.Replace(suffix, ">tool<", ">other<", 1),
		"ordinary input":   prefix + strings.Replace(suffix, `"kind":"task-notification"`, `"kind":"user"`, 1),
		"fork":             prefix + strings.Replace(suffix, `"parentUuid":"stop"`, `"parentUuid":"input"`, 1),
		"unfinished":       prefix + wake,
		"external message": prefix + suffix + `{"type":"user","parentUuid":"end","uuid":"other","message":{"content":"hello"}}`,
	} {
		if verifiedBackgroundAppend([]byte(raw), digest([]byte(prefix)), "session", last) {
			t.Errorf("accepted %s", name)
		}
	}
	for _, resume := range []bool{false, true} {
		client, cwd := persistentFixture(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		thread, err := client.StartThread(ctx, cwd)
		if err != nil {
			t.Fatal(err)
		}
		id := thread.Thread.ID
		s := client.sessions[id]
		s.Turns = []checkpoint{last}
		s.Generation = 1
		s.Digest = digest([]byte(prefix))
		dir := filepath.Join(client.home, "projects", "fixture")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		raw := []byte(prefix + suffix)
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		if resume {
			r, err := client.ResumeThread(ctx, id)
			if err != nil || r.ThreadMeta.Status.Type != "idle" || r.BackgroundParentTurnID != last.ID || s.Digest != digest(raw) || s.Turns[0] != last {
				t.Fatalf("resume failed: %v, %s", err, r.ThreadMeta.Status.Type)
			}
			if !verifiedBackgroundAppend([]byte(prefix+suffix+`{"type":"cost-state"}`), s.Digest, id, last) {
				t.Fatal("late bookkeeping blocked recovered thread")
			}
		}
		if _, err := client.Send(ctx, id, "next"); err != nil {
			t.Fatal(err)
		}
		waitTerminal(t, client, id)
	}
}

func TestBookkeepingAppendRecovery(t *testing.T) {
	const prefix = `{"type":"user","uuid":"input","message":{"content":"question"}}
{"type":"assistant","uuid":"answer","parentUuid":"input","message":{"id":"response","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}}
{"type":"system","uuid":"stop","parentUuid":"answer","subtype":"stop_hook_summary","hookErrors":[],"preventedContinuation":false}
`
	const bookkeeping = `{"type":"last-prompt"}
{"type":"cost-state"}
`
	last := checkpoint{ID: "turn", UserUUID: "input", LastUUID: "answer", Status: "completed"}
	if !verifiedBookkeepingAppend([]byte(prefix+bookkeeping), digest([]byte(prefix)), "session", last) {
		t.Fatal("bookkeeping append was not recognized")
	}
	for name, raw := range map[string]string{
		"new reply":      prefix + `{"type":"assistant","uuid":"extra","parentUuid":"stop","message":{"id":"second","content":[{"type":"text","text":"more"}],"stop_reason":"end_turn"}}`,
		"user input":     prefix + `{"type":"user","uuid":"extra","parentUuid":"stop","message":{"content":"hello"}}`,
		"changed answer": strings.Replace(prefix, "done", "other", 1),
	} {
		if verifiedBookkeepingAppend([]byte(raw), digest([]byte(prefix)), "session", last) {
			t.Errorf("accepted %s", name)
		}
	}
	client, cwd := persistentFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	thread, err := client.StartThread(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	id := thread.Thread.ID
	s := client.sessions[id]
	s.Turns = []checkpoint{last}
	s.Generation = 1
	s.Digest = digest([]byte(prefix))
	dir := filepath.Join(client.home, "projects", "fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	raw := []byte(prefix + bookkeeping)
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	resumed, err := client.ResumeThread(ctx, id)
	if err != nil || resumed.ThreadMeta.Status.Type != "idle" || resumed.BackgroundParentTurnID != "" || s.Digest != digest(raw) || s.Turns[0] != last {
		t.Fatalf("resume failed: %v, %+v, digest=%t", err, resumed, s.Digest == digest(raw))
	}
}

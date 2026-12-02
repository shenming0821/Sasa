---
name: sasa
description: Delegate work to another agent in Sasa or send a follow-up to an existing child agent.
---

# Sasa delegation

Use the Sasa MCP tools when the user names a target runtime or requests background work or a separate checkout. Ordinary parallel work within your current runtime can use its native subagents when available.

1. Call `orchestrator_capabilities` to confirm the target runtime and any requested model. If the requested target is unavailable, report it.
2. Call `delegate_task` with a self-contained `task` and the requested `target`. Use `isolation: "worktree"` when a separate checkout is needed. Pass the task scope and any relevant paths, without credentials. A call starts one child.
3. The default `async` mode returns a `taskId`. Continue independent work or end the turn. When Sasa delivers the completion notice, call `task_status` with that ID. Use `task_cancel` to stop work that is no longer needed.

Use `task_agents` to find recipients in the current delegation tree. Send a progress update, finding, or follow-up with `task_send` and `message`. Set `to` to an Agent ID, `parent` for your immediate parent, `coordinator` for the root, or a group (`@all`, `@idle`, `@codex`, `@claude`, `@worktree:<cwd>` using the exact directory from `task_agents`). `taskId` also accepts a child Agent ID. Specify `interrupt: true` only when the user asks to interrupt a specific agent's current turn. The receipt confirms queue acceptance. Reuse a stable `clientRequestId` when retrying. Messages arrive as conversation input with sender and message ID. Use `task_messages` to read your inbox or acknowledge a message with `ack: "<messageId>"`.

On a child question notice, use `task_question` with its `taskId` and `questionId`. Answer only when the task or the user's instructions provide the answer. Otherwise ask the user and relay their answer.

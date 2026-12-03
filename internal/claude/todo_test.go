package claude

import (
	"encoding/json"
	"testing"

	"github.com/shenming0821/Sasa/internal/agent"
)

func TestClaudeTodoProjectionUsesSuccessfulParentToolResults(t *testing.T) {
	var tasks claudeTasks
	update := func(tool, args, output string) map[string]any {
		return tasks.project(map[string]any{"tool": tool, "arguments": json.RawMessage(args)}, contentBlock{}, json.RawMessage(output), "turn", nil)
	}
	card := update("TodoWrite", `{"todos":[{"content":"检查","status":"in_progress"}]}`, ``)
	if list := card["taskList"].(agent.TaskList); len(list.Steps) != 1 || list.Steps[0].Status != "inProgress" {
		t.Fatalf("incorrect TodoWrite projection: %+v", list)
	}
	update("TaskCreate", `{"subject":"验证"}`, `{"task":{"id":"1","subject":"验证"}}`)
	if failed := update("TaskUpdate", `{"taskId":"1","status":"deleted"}`, `{"taskId":"1","success":false}`); failed != nil {
		t.Fatalf("failed update changed the task list: %+v", failed)
	}
	card = update("TaskUpdate", `{"taskId":"1","status":"completed"}`, `{"taskId":"1","success":true}`)
	if list := card["taskList"].(agent.TaskList); len(list.Steps) != 1 || list.Steps[0].Status != "completed" {
		t.Fatalf("incorrect TaskUpdate projection: %+v", list)
	}
	card = update("TaskUpdate", `{"taskId":"1","status":"deleted"}`, `{"taskId":"1","success":true}`)
	if list := card["taskList"].(agent.TaskList); list.Steps == nil || len(list.Steps) != 0 {
		t.Fatalf("deletion did not clear the list: %+v", list)
	}
	if subagent := tasks.project(map[string]any{"tool": "TodoWrite", "parentToolUseId": "child"}, contentBlock{}, nil, "turn", nil); subagent != nil {
		t.Fatal("subagent tool leaked into the parent task list")
	}
}

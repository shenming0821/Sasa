package delegation

type tool struct {
	Name        string       `json:"name"`
	Description string       `json:"description"`
	InputSchema objectSchema `json:"inputSchema"`
}

type objectSchema struct {
	Type                 string         `json:"type"`
	Properties           map[string]any `json:"properties"`
	Required             []string       `json:"required,omitempty"`
	AdditionalProperties bool           `json:"additionalProperties"`
}

func object(properties map[string]any, required ...string) objectSchema {
	return objectSchema{Type: "object", Properties: properties, Required: required}
}

func enum(values ...string) map[string]any {
	return map[string]any{"type": "string", "enum": values}
}

var stringInput = map[string]string{"type": "string"}
var taskIDInput = object(map[string]any{"taskId": stringInput}, "taskId")

var tools = []tool{
	{"orchestrator_capabilities", "List available local runtimes and models for delegation.", object(map[string]any{})},
	{"delegate_task", "Start one child in a fresh conversation with only task. Use a worktree for a separate checkout. The default is async. Keep the taskId.", object(map[string]any{
		"task": stringInput, "title": stringInput, "clientRequestId": stringInput,
		"isolation": enum("shared", "worktree"), "mode": enum("async", "wait"),
		"timeoutMs": map[string]string{"type": "integer"},
		"target":    object(map[string]any{"runtime": enum("codex", "claude"), "model": stringInput, "effort": stringInput}),
	}, "task")},
	{"task_status", "Read your delegated task and its result. When a task has started asynchronously, wait for its completion message before reading again.", taskIDInput},
	{"task_cancel", "Request cancellation of your delegated task. Its workspace and completed results are retained.", taskIDInput},
}

func toolExists(name string) bool {
	for _, tool := range tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}

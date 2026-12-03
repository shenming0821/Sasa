package claude

import (
	"cmp"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
)

type claudeTask struct {
	ID      string `json:"id"`
	Subject string `json:"subject"`
	Status  string `json:"status"`
}

type claudeTasks map[string]claudeTask

var createdTask = regexp.MustCompile(`^Task #([0-9]+) created successfully(?:: (.+))?$`)
var taskFile = regexp.MustCompile(`^[0-9]+\.json$`)
var invalidTaskListID = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

func (r *execution) readNativeTasks() (claudeTasks, bool) {
	listID := strings.TrimSpace(os.Getenv("CLAUDE_CODE_TASK_LIST_ID"))
	if listID == "" {
		listID = r.session.ID
	}
	if listID == "" || r.client.home == "" {
		return nil, false
	}
	dir := filepath.Join(r.client.home, "tasks", invalidTaskListID.ReplaceAllString(listID, "-"))
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > 1000 {
		return nil, false
	}
	tasks := make(claudeTasks)
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !taskFile.MatchString(entry.Name()) {
			continue
		}
		file, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, false
		}
		raw, err := io.ReadAll(io.LimitReader(file, 128<<10))
		file.Close()
		var task struct {
			claudeTask
			Metadata struct {
				Internal bool `json:"_internal"`
			} `json:"metadata"`
		}
		if err != nil || json.Unmarshal(raw, &task) != nil {
			return nil, false
		}
		if task.ID != "" && task.Subject != "" && !task.Metadata.Internal {
			tasks[task.ID] = task.claudeTask
		}
	}
	return tasks, true
}

// Both stream-json and transcript contain the call and its tool result.
func (tasks *claudeTasks) project(call map[string]any, result contentBlock, structured json.RawMessage, turnID string, native func() (claudeTasks, bool)) map[string]any {
	if result.IsError || call["parentToolUseId"] != nil {
		return nil
	}
	args, _ := call["arguments"].(json.RawMessage)
	list := agent.TaskList{Steps: []agent.TaskStep{}}
	if call["tool"] == "TodoWrite" {
		var input struct {
			Todos []struct {
				Content string `json:"content"`
				Status  string `json:"status"`
			} `json:"todos"`
		}
		if json.Unmarshal(args, &input) != nil || input.Todos == nil {
			return nil
		}
		for _, todo := range input.Todos {
			list.Steps = append(list.Steps, claudeStep(todo.Content, todo.Status))
		}
	} else {
		tool, _ := call["tool"].(string)
		if tool != "TaskCreate" && tool != "TaskUpdate" && tool != "TaskList" {
			return nil
		}
		var stored claudeTasks
		var available bool
		if native != nil {
			stored, available = native()
		}
		if available {
			*tasks = stored
		} else if !tasks.apply(tool, args, structured, result.Content) {
			return nil
		}
		ids := make([]string, 0, len(*tasks))
		for id := range *tasks {
			ids = append(ids, id)
		}
		slices.SortFunc(ids, func(a, b string) int {
			x, xErr := strconv.Atoi(a)
			y, yErr := strconv.Atoi(b)
			if xErr == nil && yErr == nil {
				if order := cmp.Compare(x, y); order != 0 {
					return order
				}
			} else if xErr == nil || yErr == nil {
				if xErr == nil {
					return -1
				}
				return 1
			}
			return cmp.Compare(a, b)
		})
		for _, id := range ids {
			task := (*tasks)[id]
			list.Steps = append(list.Steps, claudeStep(task.Subject, task.Status))
		}
	}
	list.Steps = list.Steps[:min(len(list.Steps), agent.MaxTaskSteps)]
	return map[string]any{"id": "task-list:" + turnID, "type": "taskList", "taskList": list}
}

func claudeStep(text, status string) agent.TaskStep {
	switch status {
	case "in_progress":
		status = "inProgress"
	case "completed":
	default:
		status = "pending"
	}
	return agent.TaskStep{Text: text, Status: status}
}

func (tasks *claudeTasks) apply(tool string, args, structured, content json.RawMessage) bool {
	var output struct {
		Task    claudeTask   `json:"task"`
		Tasks   []claudeTask `json:"tasks"`
		TaskID  string       `json:"taskId"`
		Success *bool        `json:"success"`
	}
	if json.Unmarshal(structured, &output) != nil {
		_ = json.Unmarshal(content, &output)
	}
	if output.Success != nil && !*output.Success {
		return false
	}
	if tool == "TaskList" {
		if output.Tasks == nil {
			return false
		}
		*tasks = make(claudeTasks)
		for _, task := range output.Tasks {
			if len(*tasks) == 1000 {
				break
			}
			if task.ID != "" && task.Subject != "" {
				(*tasks)[task.ID] = task
			}
		}
		return true
	}
	var input struct {
		Subject string `json:"subject"`
		TaskID  string `json:"taskId"`
		Status  string `json:"status"`
	}
	if json.Unmarshal(args, &input) != nil {
		return false
	}
	var text string
	if json.Unmarshal(content, &text) != nil {
		var blocks []contentBlock
		if json.Unmarshal(content, &blocks) == nil && len(blocks) == 1 && blocks[0].Type == "text" {
			text = blocks[0].Text
		}
	}
	if len(*tasks) >= 1000 && tool == "TaskCreate" {
		return false
	}
	if *tasks == nil {
		*tasks = make(claudeTasks)
	}
	switch tool {
	case "TaskCreate":
		task := output.Task
		if task.ID == "" {
			if match := createdTask.FindStringSubmatch(text); match != nil {
				task.ID, task.Subject = match[1], match[2]
			}
		}
		if task.Subject == "" {
			task.Subject = input.Subject
		}
		if task.ID == "" || task.Subject == "" {
			return false
		}
		(*tasks)[task.ID] = task
	case "TaskUpdate":
		id := input.TaskID
		if id == "" || (output.TaskID != id && output.Task.ID != id && !strings.HasPrefix(text, "Updated task #"+id+" ") && text != "Updated task #"+id) {
			return false
		}
		if input.Status == "deleted" {
			delete(*tasks, id)
			return true
		}
		task, ok := (*tasks)[id]
		if !ok {
			return false
		}
		if input.Subject != "" {
			task.Subject = input.Subject
		}
		if input.Status != "" {
			task.Status = input.Status
		}
		(*tasks)[id] = task
	}
	return true
}

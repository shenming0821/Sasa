package app

import (
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
)

func (s *State) updateTaskList(turnID string, input agent.TaskList) {
	if input.Steps == nil {
		return
	}
	list := &agent.TaskList{Explanation: clip(strings.TrimSpace(input.Explanation), 2048)}
	for _, step := range input.Steps {
		if step.Text = strings.TrimSpace(step.Text); step.Text == "" {
			continue
		}
		if step.Status == "in_progress" {
			step.Status = "inProgress"
		}
		switch step.Status {
		case "pending", "inProgress", "completed":
			step.Text = clip(step.Text, 512)
			list.Steps = append(list.Steps, step)
		}
		if len(list.Steps) == agent.MaxTaskSteps {
			break
		}
	}
	message := s.item("task-list:"+turnID, "taskList")
	message.TurnID, message.TaskList, message.Done = turnID, list, true
}

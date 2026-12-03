package ui

import (
	"fmt"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
)

func hiddenConversationMessage(m *app.Message) bool {
	return m.Role == "assistant" && m.Text == "" || m.TaskList != nil && len(m.TaskList.Steps) == 0
}

func (a *App) taskList(c *native.Context, m *app.Message) {
	t := c.Theme()
	list := m.TaskList
	done := 0
	var active, next string
	for _, step := range list.Steps {
		switch step.Status {
		case "completed":
			done++
		case "inProgress":
			if active == "" {
				active = step.Text
			}
		case "pending":
			if next == "" {
				next = step.Text
			}
		}
	}
	title := fmt.Sprintf("任务 %d/%d", done, len(list.Steps))
	current := active
	if current == "" {
		current = next
	}
	if current != "" {
		title += " · " + current
	}
	a.processDisclosure(c, "任务列表", title, a.session.processDisclosureOpen(m.ID), nil, false, nil, func() {
		if list.Explanation != "" {
			native.Text(c, list.Explanation).Selectable().FontSize(12).TextColor(t.TextMuted)
		}
		native.Column(c).FillWidth().Gap(6).Children(func() {
			for _, step := range list.Steps {
				symbol, status, color := "○", "待办", t.TextMuted
				switch step.Status {
				case "inProgress":
					symbol, status, color = "◐", "进行中", t.Accent
				case "completed":
					symbol, status = "✓", "已完成"
				}
				native.Row(c).Label(status + " " + step.Text).FillWidth().Gap(8).Children(func() {
					native.Text(c, symbol).FontSize(13).Width(16).Shrink(0).TextColor(color)
					native.Text(c, step.Text).Selectable().FontSize(13).MinWidth(0).Shrink(1).TextColor(color)
				})
			}
		})
	})
}

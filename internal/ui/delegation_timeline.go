package ui

import (
	"encoding/json"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
)

type delegationTimelineItem struct {
	task delegation.Task
	call *app.Tool
}

func (a *App) delegationTimeline(rows []conversationRow) map[int][]delegationTimelineItem {
	state := a.application().delegation
	if state == nil || a.State.ThreadID == "" {
		return nil
	}
	var tasks []delegation.Task
	for _, task := range state.tasks {
		if task.Parent == a.id && task.ParentThread == a.State.ThreadID && task.ParentTurn != "" {
			tasks = append(tasks, task)
		}
	}
	if len(tasks) == 0 {
		return nil
	}
	anchors := make(map[string]int)
	for index, row := range rows {
		turn := row.message.TurnID
		if turn == "" || row.processID != "" {
			continue
		}
		previous, exists := anchors[turn]
		if !exists || row.message.Role == "user" && rows[previous].message.Role != "user" {
			anchors[turn] = index
		}
	}
	type callKey struct{ turn, task string }
	calls := make(map[callKey]*app.Tool)
	for _, message := range a.State.Messages {
		if _, visible := anchors[message.TurnID]; !visible || message.Tool == nil {
			continue
		}
		switch message.Tool.Name {
		case "sasa/delegate_task", "mcp__sasa__delegate_task":
			key := callKey{turn: message.TurnID, task: delegationReceiptID(json.RawMessage(message.Tool.Output), 0)}
			if key.task != "" && calls[key] == nil {
				calls[key] = message.Tool
			}
		}
	}
	items := make(map[int][]delegationTimelineItem)
	for _, task := range tasks {
		index, exists := anchors[task.ParentTurn]
		if !exists {
			continue
		}
		item := delegationTimelineItem{task: task, call: calls[callKey{turn: task.ParentTurn, task: task.ID}]}
		items[index] = append(items[index], item)
	}
	return items
}

func delegationReceiptID(raw json.RawMessage, depth int) string {
	if len(raw) == 0 || depth >= 6 {
		return ""
	}
	var receipt struct {
		TaskID  string            `json:"taskId"`
		Type    string            `json:"type"`
		Text    string            `json:"text"`
		Content []json.RawMessage `json:"content"`
		IsError bool              `json:"isError"`
	}
	if json.Unmarshal(raw, &receipt) == nil {
		switch {
		case receipt.IsError:
			return ""
		case receipt.TaskID != "":
			return receipt.TaskID
		case receipt.Type == "text":
			return delegationReceiptID(json.RawMessage(receipt.Text), depth+1)
		}
		for _, block := range receipt.Content {
			if id := delegationReceiptID(block, depth+1); id != "" {
				return id
			}
		}
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return delegationReceiptID(json.RawMessage(text), depth+1)
	}
	var blocks []json.RawMessage
	if json.Unmarshal(raw, &blocks) == nil {
		for _, block := range blocks {
			if id := delegationReceiptID(block, depth+1); id != "" {
				return id
			}
		}
	}
	return ""
}

func (a *App) delegationTimelineCards(c *native.Context, items []delegationTimelineItem) {
	if len(items) == 0 {
		return
	}
	readingColumn(c, func() {
		native.Column(c).FillWidth().Gap(6).Padding(10, 0, 0, 0).Children(func() {
			for _, item := range items {
				a.delegationTimelineCard(c.Key("delegation:"+item.task.ID), item)
			}
		})
	})
}

func (a *App) delegationTimelineCard(c *native.Context, item delegationTimelineItem) {
	task := item.task
	root, theme := a.application(), c.Theme()
	child := root.findDelegationSession(task.Child)
	model := task.Runtime.String()
	if task.Model != "" {
		model += " · " + task.Model
	}
	statusColor := theme.TextMuted
	switch task.Status {
	case delegation.Completed:
		statusColor = theme.Success
	case delegation.Failed:
		statusColor = theme.Danger
	case delegation.Running, delegation.Preparing:
		statusColor = theme.Accent
	}
	native.Column(c).Label("委派任务 "+task.Title).FillWidth().MinWidth(0).Gap(5).Padding(9, 12).Radius(10).
		Border(1, theme.Border.Alpha(.6)).Background(theme.Surface).Children(func() {
		native.Row(c).FillWidth().MinWidth(0).Gap(8).AlignItems(native.Center).Children(func() {
			agentIcon(c, task.Runtime, 15).Shrink(0)
			native.Text(c, task.Title).FontWeight(600).FontSize(13).SingleLine().Grow(1).MinWidth(0)
			native.Text(c, delegationStatusLabel(task)).FontSize(11).SingleLine().Shrink(0).TextColor(statusColor)
		})
		native.Row(c).FillWidth().MinWidth(0).Gap(8).Children(func() {
			native.Text(c, model).FontSize(11).SingleLine().Grow(1).MinWidth(0).TextColor(theme.TextMuted)
			if !task.StartedAt.IsZero() && task.Status != delegation.Unknown && (!task.Terminal() || !task.FinishedAt.IsZero()) {
				timing := &app.TurnTiming{Started: task.StartedAt, Finished: task.FinishedAt}
				native.Text(c, timingText(timing, time.Now())).FontSize(11).SingleLine().Shrink(0).TextColor(theme.TextMuted)
			}
		})
		summary := task.Summary
		if summary == "" && child != nil && task.ChildTurn != "" && !task.Terminal() {
			for index := len(child.State.Messages) - 1; index >= 0; index-- {
				message := child.State.Messages[index]
				if message.TurnID == task.ChildTurn && message.Role == "assistant" && !message.Plan && !message.ContextCompaction && message.Text != "" {
					summary = message.Text
					break
				}
			}
		}
		if excerpt := conversationExcerpt(summary, 180); excerpt != "" {
			native.Text(c, excerpt).FillWidth().MaxLines(2).FontSize(12).TextColor(theme.TextMuted)
		}
		if child != nil || !task.Terminal() && task.Status != delegation.Cancelling || task.Delivery == "blocked" {
			native.Row(c).FillWidth().Gap(8).Children(func() {
				if child != nil && actionButton(c.Key("open"), "打开子会话").Clicked() {
					root.selectSession(child)
				}
				stopLabel := "停止子任务"
				if task.CleanupTurnStatus != "" {
					stopLabel = "重试清理"
				}
				if !task.Terminal() && task.Status != delegation.Cancelling && actionButton(c.Key("stop"), stopLabel).Clicked() {
					if _, err := root.cancelDelegation(task); err != nil {
						a.State.Error = err.Error()
					}
				}
				if task.Delivery == "blocked" && actionButton(c.Key("retry"), "重试通知").Clicked() {
					task.Delivery = "pending"
					if root.saveDelegation(task) == nil {
						root.progressDelegations()
					}
				}
			})
		}
		if item.call != nil {
			a.processDisclosure(c.Key("call"), "委派调用详情 "+task.Title, "调用详情", a.commandGroupOpen("delegation:"+task.ID),
				nil, false, nil, a.toolDetailsContent(c, item.call))
		}
	})
}

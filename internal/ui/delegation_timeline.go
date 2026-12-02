package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
)

type delegationTimelineItem struct {
	task   delegation.Task
	call   *app.Tool
	native *nativeSubagent
}

func (a *App) delegationNoticeText(message *app.Message) string {
	if task, ok := a.delegationNotice(message.Text); ok {
		return "子任务「" + task.Title + "」" + delegationStatusLabel(task)
	}
	return a.delegationQuestionLabel(message.Text)
}

func (a *App) delegationNoticeTexts(messages []*app.Message) map[*app.Message]string {
	if a.application().delegation == nil {
		return nil
	}
	var texts map[*app.Message]string
	for _, message := range messages {
		if message.Role == "user" {
			if text := a.delegationNoticeText(message); text != "" {
				if texts == nil {
					texts = make(map[*app.Message]string)
				}
				texts[message] = text
			}
		}
	}
	return texts
}

type delegationInteraction struct {
	task    delegation.Task
	child   *session
	request *app.Interaction
}

func (item delegationInteraction) question() bool {
	return item.request.Request.Method == "item/tool/requestUserInput"
}

func (item delegationInteraction) label() string {
	switch item.request.Status {
	case "发送待核验":
		return "响应待核验"
	case "发送失败":
		return "响应发送失败"
	}
	if item.question() {
		return "等待回答"
	}
	return "等待审批"
}

func (a *App) delegationInteractions() []delegationInteraction {
	root := a.application()
	if root.delegation == nil || a.State.ThreadID == "" {
		return nil
	}
	var pending []delegationInteraction
	for _, task := range root.delegation.tasks {
		if task.Parent != a.id || task.ParentThread != a.State.ThreadID || task.Terminal() || task.Status == delegation.Cancelling {
			continue
		}
		child := root.findDelegationSession(task.Child)
		if child == nil || task.ChildTurn == "" || child.State.TurnID != task.ChildTurn ||
			(task.ChildThread != "" && child.State.ThreadID != task.ChildThread) ||
			!child.State.Busy || child.State.Stopping() || child.State.Disconnected {
			continue
		}
		for _, message := range child.State.Messages {
			request := message.Interaction
			if request != nil && (request.Active() || request.Status == "发送待核验" || request.Status == "发送失败") &&
				request.Request.TurnID == task.ChildTurn && request.Request.ThreadID == child.State.ThreadID {
				pending = append(pending, delegationInteraction{task: task, child: child, request: request})
			}
		}
	}
	return pending
}

func (s *session) scrollToInteraction(request *app.Interaction) {
	if s.history.messages != nil {
		s.scrollToLatest()
	}
	for row, message := range s.displayMessages() {
		if message.Interaction == request {
			s.restoreOffset = false
			s.list.ScrollTo(row, native.Start)
			return
		}
	}
}

func (a *App) openDelegationInteraction(c *native.Context, item delegationInteraction) {
	a.openDelegationChild(item.child)
	item.child.scrollToInteraction(item.request)
	c.Invalidate()
}

func (a *App) delegationAttention(c *native.Context, pending []delegationInteraction) {
	if len(pending) == 0 {
		return
	}
	native.Scroll(c).FillWidth().MaxHeight(214).Children(func() {
		native.Column(c).FillWidth().Gap(6).Padding(0, 0, 8, 0).Children(func() {
			for _, item := range pending {
				ctx := c.Key(item.task.ID + ":" + string(item.request.Request.ID))
				panel := native.Column(ctx).FillWidth().Gap(6)
				open := native.Local(panel, "expanded", func() bool { return false })
				panel.Children(func() {
					native.Row(ctx).FillWidth().MinWidth(0).Gap(8).AlignItems(native.Center).Children(func() {
						native.Text(ctx, item.task.Title+" · "+item.label()).SingleLine().Grow(1).MinWidth(0).
							FontSize(12).TextColor(c.Theme().TextMuted)
						if !item.request.Active() {
							if actionButton(ctx, "打开子会话核验").Clicked() {
								a.openDelegationInteraction(ctx, item)
							}
							return
						}
						if item.question() {
							if actionButton(ctx, "回答子任务提问").Clicked() {
								a.openDelegationInteraction(ctx, item)
							}
							return
						}
						button := actionButton(ctx, "查看子任务审批")
						if button.Clicked() {
							*open = !*open
						}
						button.Role(native.RoleDisclosure).Expanded(*open)
					})
					if !item.request.Active() {
						if item.request.Error != "" {
							native.Text(ctx, item.request.Error).FontSize(11).TextColor(c.Theme().Danger).Selectable()
						}
					} else if !item.question() && *open {
						owner := a.forSession(item.child)
						owner.respond = owner.answer
						owner.interactionCard(ctx.Key("approval"), item.request)
					}
				})
			}
		})
	})
}

func (a *App) delegationTimeline(rows []conversationRow) map[int][]delegationTimelineItem {
	state := a.application().delegation
	if a.State.ThreadID == "" {
		return nil
	}
	var tasks []delegation.Task
	if state != nil {
		for _, task := range state.tasks {
			if task.Parent == a.id && task.ParentThread == a.State.ThreadID && task.ParentTurn != "" {
				tasks = append(tasks, task)
			}
		}
	}
	messages := a.conversationMessages()
	nativeAgents := a.nativeSubagentsIn(messages)
	if len(tasks) == 0 && len(nativeAgents) == 0 {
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
	for _, message := range messages {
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
	for _, child := range nativeAgents {
		if index, exists := anchors[child.turn]; exists {
			item := delegationTimelineItem{task: child.task, native: &child, call: child.call}
			items[index] = append(items[index], item)
		}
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

func (a *App) delegationTimelineCards(c *native.Context, rowID string, items []delegationTimelineItem, pending []delegationInteraction) {
	if len(items) == 0 {
		return
	}
	statuses := make(map[string]string)
	var firstPending *delegationInteraction
	for _, item := range items {
		for index := range pending {
			if pending[index].task.ID == item.task.ID {
				statuses[item.task.ID] = pending[index].label()
				if firstPending == nil {
					firstPending = &pending[index]
				}
				break
			}
		}
	}
	readingColumn(c, func() {
		native.Column(c).FillWidth().Gap(6).Padding(10, 0, 0, 0).Children(func() {
			cards := func() {
				for _, item := range items {
					a.delegationTimelineCard(c.Key("delegation:"+item.task.ID), item, statuses[item.task.ID])
				}
			}
			if len(items) == 1 {
				cards()
				return
			}
			group := c.Key("delegation-group:" + rowID)
			open := a.commandGroupOpen("delegation-group:" + rowID)
			var parts collapsibleControl
			native.Row(group).FillWidth().MinWidth(0).Gap(8).AlignItems(native.Center).Children(func() {
				parts = newCollapsible(group, open)
				parts.Trigger.Label("子任务分组 " + rowID).Grow(1).MinWidth(0).Gap(6).
					AlignItems(native.Center).Children(func() {
					native.Icon(group, chevron).Size(14, 14).Shrink(0).TextColor(c.Theme().TextMuted).
						Rotate(-90 * (1 - parts.Progress()))
					native.Text(group, delegationGroupSummary(items, statuses)).FontSize(12).
						SingleLine().MinWidth(0).TextColor(c.Theme().TextMuted)
				})
				if firstPending != nil && actionButton(group, "定位子任务待办").Clicked() {
					a.openDelegationInteraction(group, *firstPending)
				}
			})
			parts.Panel(func() {
				native.Column(group.Key("cards")).FillWidth().Gap(6).Children(cards)
			})
			if parts.Moving() {
				a.disclosureMoving = true
				a.processScrollHold = true
				a.list.FollowEnd = false
			}
		})
	})
}

func delegationGroupSummary(items []delegationTimelineItem, statuses map[string]string) string {
	counts := make(map[string]int)
	for _, item := range items {
		label := statuses[item.task.ID]
		if label == "" {
			label = delegationStatusLabel(item.task)
		}
		counts[label]++
	}
	parts := []string{fmt.Sprintf("%d 个子任务", len(items))}
	for _, label := range []string{"等待审批", "等待回答", "响应待核验", "响应发送失败", "等待确认", "结果待核验", "进程退出待核验",
		"失败", "正在停止", "执行中", "准备中", "已完成", "已中断"} {
		if count := counts[label]; count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", count, label))
		}
	}
	return strings.Join(parts, " · ")
}

func (a *App) delegationTimelineCard(c *native.Context, item delegationTimelineItem, pending string) {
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
	status := delegationStatusLabel(task)
	if pending != "" {
		status, statusColor = pending, theme.Warning
	}
	card := native.Column(c).Label("委派任务 "+task.Title).FillWidth().MinWidth(0).Gap(5).Padding(9, 12).Radius(10).
		Border(1, theme.Border.Alpha(.6)).Background(theme.Surface)
	if item.native == nil {
		card.ContextMenu(copyAgentIDMenu(c, task.ID))
	}
	card.Children(func() {
		native.Row(c).FillWidth().MinWidth(0).Gap(8).AlignItems(native.Center).Children(func() {
			agentIcon(c, task.Runtime, 15).Shrink(0)
			native.Text(c, task.Title).FontWeight(600).FontSize(13).SingleLine().Grow(1).MinWidth(0)
			native.Text(c, status).FontSize(11).SingleLine().Shrink(0).TextColor(statusColor)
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
		if item.native != nil {
			if actionButton(c.Key("open-native"), "打开子代理").Clicked() {
				a.openNativeSubagent(*item.native)
				c.Invalidate()
			}
		} else if child != nil || !task.Terminal() && task.Status != delegation.Cancelling || task.Delivery == "blocked" {
			native.Row(c).FillWidth().Gap(8).Children(func() {
				if child != nil && actionButton(c.Key("open"), "打开子会话").Clicked() {
					a.openDelegationChild(child)
					c.Invalidate()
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

func copyAgentIDMenu(c *native.Context, id string) func(*native.Menu) {
	return func(menu *native.Menu) {
		if menu.Item("复制Agent ID").Chosen() {
			c.WriteClipboard(id)
		}
	}
}

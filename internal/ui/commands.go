package ui

import (
	"fmt"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

var terminalIcon = native.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1" stroke-linecap="round" stroke-linejoin="round"><rect x="2.5" y="2.5" width="11" height="11" rx="2"/><path d="m5 6 2 2-2 2m4 0h2"/></svg>`))

var compactIcon = native.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1" stroke-linecap="round" stroke-linejoin="round"><path d="M8 2.5V7M6 4.8 8 7l2-2.2"/><path d="M8 13.5V9M6 11.2 8 9l2 2.2"/></svg>`))

type conversationRow struct {
	message   *app.Message
	commands  []*app.Message
	changes   []*app.Message
	processID string
}

func (r conversationRow) processRecord() bool {
	if len(r.commands) > 0 || r.message != nil && r.message.ContextCompaction {
		return true
	}
	if len(r.changes) > 0 || r.message == nil || r.message.Interaction != nil || r.message.Tool == nil {
		return false
	}
	kind := r.message.Tool.Kind
	return kind == "mcpToolCall" || kind == "dynamicToolCall" || kind == "webSearch"
}

func conversationSpacing(rows []conversationRow, i int) float32 {
	if i == 0 {
		return 0
	}
	if i < len(rows) && rows[i-1].processRecord() && rows[i].processRecord() {
		return 4
	}
	if i < len(rows) && rows[i].message != nil && rows[i].message.Role == "user" {
		return 24
	}
	if previous := rows[i-1].message; previous != nil && previous.Role == "user" {
		if previous.Timing != nil {
			return 12
		}
		return 24
	}
	return 12
}

// Project groups once for both virtual-list indices and saved reading anchors.
func (s *session) conversationRows() []conversationRow {
	if s.conversationUnchanged() {
		return s.projectedRows
	}
	var rows []conversationRow
	var pendingChanges []*app.Message
	var turnQuestion *app.Message
	commandRow := -1
	turn, parent := "", ""
	flushChanges := func(final bool) {
		if len(pendingChanges) == 0 {
			return
		}
		// The summary stays hidden until its turn finishes streaming; reaching
		// the next question also proves the turn is over.
		if !final || turnQuestion == nil || turnQuestion.Timing == nil || !turnQuestion.Timing.Finished.IsZero() {
			rows = append(rows, conversationRow{message: pendingChanges[0], changes: pendingChanges})
		}
		pendingChanges = nil
	}
	for _, m := range s.visibleConversationMessages() {
		if m.Tool != nil && (m.Tool.Kind == "subagentMessage" || m.Tool.NativeAgents != nil ||
			s.kind.Normalized() == agent.Claude && isClaudeNativeSubagentTool(m.Tool)) {
			continue
		}
		if hiddenConversationMessage(m) {
			continue
		}
		if m.Role == "user" && (turnQuestion == nil || m.TurnID == "" || m.TurnID != turnQuestion.TurnID) {
			flushChanges(false)
			turnQuestion = m
		}
		command := groupableTool(m)
		change := changeRecord(m)
		owner := ""
		if m.Tool != nil {
			owner = m.Tool.ParentToolID
		}
		if !command && !change || m.TurnID != turn || owner != parent {
			commandRow = -1
		}
		turn, parent = m.TurnID, owner
		// Between body messages, interleaved commands update their own row,
		// while successful edits collect into one card at the end of the turn.
		// Keep each row's first ID for saved anchors.
		switch {
		case command:
			if commandRow < 0 {
				commandRow = len(rows)
				rows = append(rows, conversationRow{message: m})
			}
			rows[commandRow].commands = append(rows[commandRow].commands, m)
		case change:
			pendingChanges = append(pendingChanges, m)
		default:
			rows = append(rows, conversationRow{message: m})
		}
	}
	flushChanges(true)
	question, questionTurn, result := "", "", -1
	for index := range rows {
		message := rows[index].message
		if message.Role == "user" {
			if message.Timing == nil && message.TurnID != "" && message.TurnID == questionTurn && question != "" {
				continue
			}
			if result >= 0 {
				rows[result].processID = ""
			}
			question, questionTurn, result = "", "", -1
			if message.Timing != nil && !message.Timing.Finished.IsZero() {
				question, questionTurn = message.ID, message.TurnID
			}
			continue
		}
		// Change cards stay outside the folded process so edited files remain
		// visible after the turn collapses to its final reply.
		if len(rows[index].changes) == 0 && !message.ContextCompaction && message.TaskList == nil &&
			(questionTurn == "" || message.TurnID == "" || message.TurnID == questionTurn) {
			rows[index].processID = question
		}
		if question != "" && message.Role == "assistant" && !message.ContextCompaction && (questionTurn == "" || message.TurnID == "" || message.TurnID == questionTurn) {
			result = index
		}
	}
	if result >= 0 {
		rows[result].processID = ""
	}
	s.projectedRows = rows
	s.navigationEntries = conversationEntries(rows, nil)
	s.projectedMessages = make([]*app.Message, len(rows))
	for index, row := range rows {
		s.projectedMessages[index] = row.message
	}
	return rows
}

func changeRecord(message *app.Message) bool {
	return message.Role == "tool" && message.Interaction == nil && message.Tool != nil &&
		message.Tool.Kind == "fileChange" && message.Tool.Status == "completed" && len(message.Tool.Changes) > 0
}

func groupableTool(message *app.Message) bool {
	if message.Role != "tool" || message.Interaction != nil || message.Tool == nil {
		return false
	}
	switch message.Tool.Kind {
	case "commandExecution", "mcpToolCall", "dynamicToolCall", "webSearch":
		return true
	}
	return false
}

func (s *session) commandGroupOpen(id string) *bool {
	return s.processDisclosureOpen("command-group:" + id)
}

func (s *session) processDisclosureOpen(key string) *bool {
	if s.commandGroups == nil {
		s.commandGroups = make(map[string]*bool)
	}
	if s.commandGroups[key] == nil {
		open := s.saved.Expanded[key]
		s.commandGroups[key] = &open
	}
	return s.commandGroups[key]
}

func commandFailed(t *app.Tool) bool {
	return t.Status == "failed" || (t.ExitCode != nil && *t.ExitCode != 0) || toolResultFailed(t)
}

func commandSummary(commands []*app.Message) (text string, failed, running bool) {
	var summary toolSummary
	var active, awaiting *app.Tool
	for _, m := range commands {
		switch {
		case m.Tool.AwaitingFinal:
			awaiting = m.Tool
		case m.Tool.Status == "inProgress":
			active = m.Tool
		default:
			summary.add(m.Tool)
		}
	}
	failed = summary.failed > 0
	if active != nil {
		return "正在执行 · " + conversationExcerpt(toolCaption(active), 68), failed, true
	}
	if awaiting != nil {
		return "等待确认 " + toolCaption(awaiting), failed, false
	}
	if text = summary.text(); text != "" {
		return text, failed, false
	}
	return "工具调用", false, false
}

// Process records share the same hierarchy, hover affordance and keyboard disclosure.
func (a *App) processDisclosure(c *native.Context, label, text string, open *bool, glyph *native.SVG, live bool, suffix, content func()) {
	theme := c.Theme()
	caption := func() native.Element {
		if live {
			return a.shimmerText(c, text, 13).FontWeight(400).Translate(0, -.5)
		}
		return native.Text(c, text).FontSize(13).FontWeight(400).TextColor(theme.TextMuted)
	}
	if content == nil {
		native.Row(c).Label(label).FillWidth().MinWidth(0).Height(30).Gap(8).AlignItems(native.Center).Children(func() {
			if glyph != nil {
				native.Icon(c, glyph).Size(16, 16).Shrink(0).TextColor(theme.TextMuted)
			}
			caption().SingleLine().MinWidth(0).Shrink(1)
			if suffix != nil {
				native.Spacer(c)
				suffix()
			}
		})
		return
	}
	native.Column(c).FillWidth().MinWidth(0).TextColor(theme.TextMuted).Children(func() {
		parts := newCollapsible(c, open)
		trigger := parts.Trigger.Label(label).FillWidth().MinWidth(0).Height(30).Gap(8).AlignItems(native.Center).TextColor(theme.TextMuted)
		hover := trigger.Hovered() || trigger.FocusVisible()
		trigger.Children(func() {
			if glyph != nil {
				native.Icon(c, glyph).Size(16, 16).Shrink(0).TextColor(theme.TextMuted)
			}
			caption().SingleLine().MinWidth(0).Shrink(1)
			opacity := float32(0)
			if hover {
				opacity = 1
			}
			native.Icon(c, chevron).Label(label+"箭头").Size(16, 16).Shrink(0).TextColor(theme.TextMuted).Translate(0, .5).
				Rotate(-90 * (1 - parts.Progress())).Opacity(opacity)
			if suffix != nil {
				native.Spacer(c)
				suffix()
			}
		})
		parts.Panel(func() {
			native.Column(c).FillWidth().MinWidth(0).TextColor(theme.TextMuted).Opacity(parts.Progress()).Padding(4, 0, 4, 24).Children(content)
		})
		if parts.Moving() {
			a.disclosureMoving = true
			a.processScrollHold = true
			a.list.FollowEnd = false
		}
	})
}

func (a *App) commandDisclosure(c *native.Context, label, text string, open *bool, group, live bool, content func()) {
	var glyph *native.SVG
	if group {
		glyph = terminalIcon
	}
	a.processDisclosure(c, label, text, open, glyph, live, nil, content)
}

func (a *App) commandGroup(c *native.Context, commands []*app.Message) {
	text, _, running := commandSummary(commands)
	if commands[0].Tool.ParentToolID != "" {
		text = "子任务 · " + text
	}
	a.commandDisclosure(c, "命令组 "+commands[0].ID, text, a.commandGroupOpen(commands[0].ID), true, running, func() {
		for _, m := range commands {
			tool := m.Tool
			ctx := c.Key(m.ID)
			if tool.Kind != "commandExecution" {
				a.toolDisclosureWithIcon(ctx, tool, nil)
				continue
			}
			label := ""
			switch {
			case tool.AwaitingFinal:
				label = "等待确认 "
			case tool.Status == "inProgress":
				label = "正在执行 "
			case commandFailed(tool):
				label = "执行失败 "
			case tool.Status == "declined":
				label = "已拒绝 "
			}
			a.commandDisclosure(ctx, "命令详情 "+m.ID, label+toolOperationCaption(tool), &tool.Expanded, false, false, func() {
				native.Scroll(ctx).Label("命令输出 " + m.ID).FillWidth().MaxHeight(180).Children(func() {
					native.Column(ctx).FillWidth().Gap(6).Padding(8).Background(ctx.Theme().Surface).Radius(8).Clip().Children(func() {
						detailText(ctx, "工作目录", tool.Cwd)
						detailText(ctx, "进程", tool.ProcessID)
						native.Text(ctx, "完整命令").FontSize(11).TextColor(ctx.Theme().TextMuted)
						native.Text(ctx, tool.Command).Label("完整命令内容").Selectable().Font(a.codeFontFamily()).FontSize(12).FillWidth()
						copy := quietButton(ctx, "复制命令").AlignSelf(native.Start)
						copy.Children(func() { native.Icon(ctx, copyIcon).Size(14, 14) })
						if copy.Clicked() {
							ctx.WriteClipboard(tool.Command)
						}
						if tool.Input != "" {
							detailText(ctx, "输入", tool.Input)
						}
						if tool.Output != "" {
							native.Text(ctx, tool.Output).Selectable().Font(a.codeFontFamily()).FontSize(12).FillWidth()
						}
						if tool.ExitCode != nil {
							native.Text(ctx, fmt.Sprintf("退出码 %d", *tool.ExitCode)).FontSize(11)
						}
						if tool.DurationMs != nil {
							native.Text(ctx, fmt.Sprintf("耗时 %.2f 秒", float64(*tool.DurationMs)/1000)).FontSize(11)
						}
						if tool.Truncated {
							native.Text(ctx, "输出显示已截断（上限 256 KiB），请核验完整运行记录。").FontSize(11)
						}
					})
				})
			})
		}
	})
}

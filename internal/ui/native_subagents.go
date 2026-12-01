package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
)

type nativeSubagent struct {
	task   delegation.Task
	turn   string
	thread string
	tool   string
	prompt string
	call   *app.Tool
}

type nativeSubagentPanel struct {
	child    nativeSubagent
	parent   string
	messages []*app.Message
	loading  bool
	reload   bool
	err      string
	cancel   context.CancelFunc
}

func (a *App) nativeSubagents() []nativeSubagent {
	return a.nativeSubagentsIn(a.State.Messages)
}

func (a *App) nativeSubagentsIn(messages []*app.Message) []nativeSubagent {
	var children []nativeSubagent
	var states map[string]app.NativeAgentState
	var seen map[string]bool
	for _, message := range messages {
		tool := message.Tool
		if tool == nil {
			continue
		}
		if call := tool.NativeAgents; call != nil {
			if states == nil {
				states = make(map[string]app.NativeAgentState)
				seen = make(map[string]bool)
			}
			for id, state := range call.States {
				states[id] = state
			}
			if call.Thread != "" {
				switch call.Kind {
				case "started":
					if !seen[call.Thread] && call.Thread != a.State.ThreadID {
						title := call.Path
						if title == "" {
							title = "Codex 子代理"
						}
						seen[call.Thread] = true
						children = append(children, nativeSubagent{turn: message.TurnID, thread: call.Thread,
							task: delegation.Task{ID: "native:" + call.Thread, Runtime: agent.Codex, Title: title, Status: delegation.Running}})
					}
				case "completed", "interrupted":
					state := states[call.Thread]
					state.Status = call.Kind
					states[call.Thread] = state
				}
			}
			if tool.Name != "spawnAgent" {
				continue
			}
			for index, thread := range call.IDs {
				if thread == "" || thread == a.State.ThreadID || seen[thread] {
					continue
				}
				seen[thread] = true
				title := conversationExcerpt(call.Prompt, 70)
				if title == "" {
					title = "Codex 子代理"
				}
				if len(call.IDs) > 1 {
					title = fmt.Sprintf("%s · %d", title, index+1)
				}
				children = append(children, nativeSubagent{turn: message.TurnID, thread: thread, prompt: call.Prompt,
					task: delegation.Task{ID: "native:" + thread, Runtime: agent.Codex, Model: call.Model, Title: title, Status: delegation.Running}})
			}
			continue
		}
		if a.kind.Normalized() != agent.Claude || !isClaudeNativeSubagentTool(tool) {
			continue
		}
		var input struct {
			Description string `json:"description"`
			Prompt      string `json:"prompt"`
			Model       string `json:"model"`
		}
		_ = json.Unmarshal([]byte(tool.Input), &input)
		if input.Description == "" {
			input.Description = "Claude 子代理"
		}
		ensureToolFormattedOutputCache(tool)
		children = append(children, nativeSubagent{turn: message.TurnID, tool: message.ID, prompt: input.Prompt, thread: tool.NativeSubagentID, call: tool,
			task: delegation.Task{ID: "native:" + message.ID, Runtime: agent.Claude, Model: input.Model,
				Title: input.Description, Status: nativeSubagentStatus(tool.Status), Summary: tool.DisplayCache.FormattedOutput}})
	}
	for index := range children {
		if state, ok := states[children[index].thread]; ok && children[index].task.Runtime == agent.Codex {
			children[index].task.Status = nativeSubagentStatus(state.Status)
			children[index].task.Summary = state.Message
		}
	}
	return children
}

func isClaudeNativeSubagentTool(tool *app.Tool) bool {
	return tool.Kind == "dynamicToolCall" && (tool.Name == "Agent" || tool.Name == "Task")
}

func nativeSubagentLaunch(event agent.Event) bool {
	if event.Method != "item/started" && event.Method != "item/completed" {
		return false
	}
	var params struct {
		Item struct{ Type, Tool, Kind string }
	}
	if json.Unmarshal(event.Params, &params) != nil {
		return false
	}
	item := params.Item
	return item.Type == "collabAgentToolCall" && item.Tool == "spawnAgent" ||
		item.Type == "subAgentActivity" && item.Kind == "started" ||
		item.Type == "dynamicToolCall" && (item.Tool == "Agent" || item.Tool == "Task")
}

func nativeSubagentStatus(status string) string {
	switch status {
	case "pendingInit":
		return delegation.Preparing
	case "completed":
		return delegation.Completed
	case "failed", "errored", "notFound":
		return delegation.Failed
	case "interrupted", "shutdown", "stopped":
		return delegation.Interrupted
	case "", "running", "inProgress":
		return delegation.Running
	default:
		return delegation.Unknown
	}
}

func (a *App) openNativeSubagent(child nativeSubagent) {
	a.showNativeSubagent(child, true)
}

func (a *App) showNativeSubagent(child nativeSubagent, focus bool) {
	root := a.application()
	for _, pane := range root.delegationPanes {
		if pane.parent == a.session && pane.native != nil && pane.native.parent == a.State.ThreadID && pane.native.child.task.ID == child.task.ID {
			if focus {
				root.focusDelegationPane(pane)
			}
			return
		}
	}
	pane := &delegationPane{parent: a.session, native: &nativeSubagentPanel{child: child, parent: a.State.ThreadID}}
	root.addDelegationPane(pane, focus)
	if child.thread != "" {
		root.loadNativeSubagent(pane)
	}
}

func (a *App) loadNativeSubagent(pane *delegationPane) {
	panel, owner := pane.native, pane.parent
	if panel.loading {
		panel.reload = true
		return
	}
	if panel.child.thread == "" {
		return
	}
	backend := a.forSession(owner).sessionBackend()
	var read func(context.Context) ([]*app.Message, error)
	child, cwd := panel.child, owner.State.Cwd
	if child.task.Runtime == agent.Claude {
		if reader, ok := backend.(interface {
			ReadNativeSubagent(context.Context, string, string) ([]agent.HistoryTurn, error)
		}); ok {
			read = func(ctx context.Context) ([]*app.Message, error) {
				turns, err := reader.ReadNativeSubagent(ctx, panel.parent, child.thread)
				if err != nil {
					return nil, err
				}
				state, _, err := app.History(cwd, child.thread, turns)
				return state.Messages, err
			}
		}
	} else if reader, ok := backend.(interface {
		ReadThread(context.Context, string) (json.RawMessage, error)
	}); ok {
		read = func(ctx context.Context) ([]*app.Message, error) {
			raw, err := reader.ReadThread(ctx, child.thread)
			if err != nil {
				return nil, err
			}
			return nativeSubagentHistory(raw, panel.parent, child.thread)
		}
	}
	if read == nil || !a.canAsync() {
		panel.err = "当前连接无法读取原生子代理记录"
		return
	}
	ctx, cancel := agent.RequestContext()
	panel.loading, panel.cancel = true, cancel
	go func() {
		defer cancel()
		messages, err := read(ctx)
		select {
		case <-a.shutdown:
			return
		default:
		}
		a.update(func() {
			if !slices.Contains(a.delegationPanes, pane) {
				return
			}
			panel.loading, panel.cancel = false, nil
			if panel.reload {
				panel.reload = false
				a.loadNativeSubagent(pane)
				return
			}
			if err != nil {
				panel.err = err.Error()
			} else {
				panel.messages, panel.err = messages, ""
			}
		})
	}()
}

func (a *App) updateNativeSubagentPanel(batch []agent.Event) {
	if !slices.ContainsFunc(a.delegationPanes, func(pane *delegationPane) bool { return pane.native != nil }) {
		return
	}
	var updates []agent.Event
	for _, event := range batch {
		if event.Method != "item/started" && event.Method != "item/completed" && event.Method != "turn/completed" {
			continue
		}
		if event.Session.SessionID == "" && event.Session.Agent.Normalized() == agent.Codex {
			// Codex app-server notifications carry their thread ID in the JSON-RPC params.
			var params struct {
				ThreadID string `json:"threadId"`
			}
			if json.Unmarshal(event.Params, &params) != nil || params.ThreadID == "" {
				continue
			}
			event.Session.SessionID = params.ThreadID
		}
		updates = append(updates, event)
	}
	for _, pane := range a.delegationPanes {
		if pane.native != nil {
			a.refreshNativeSubagent(pane, updates)
		}
	}
}

func (a *App) refreshNativeSubagent(pane *delegationPane, batch []agent.Event) {
	panel := pane.native
	refresh, parentChanged := false, false
	for _, event := range batch {
		if panel.child.task.Runtime == agent.Codex && event.Session.SessionID == panel.child.thread && event.Method == "turn/completed" && event.Session.Agent.Normalized() == agent.Codex && event.Session.Runtime == pane.parent.runtimeKey {
			refresh = true
		}
		if event.Session.SessionID == panel.parent && pane.parent.accepts(event) {
			parentChanged = true
		}
	}
	if parentChanged {
		for _, child := range a.forSession(pane.parent).nativeSubagents() {
			if child.task.ID == panel.child.task.ID {
				refresh = refresh || child.thread != panel.child.thread || child.task.Terminal() && child.task.Status != panel.child.task.Status
				panel.child = child
				break
			}
		}
	}
	if refresh {
		a.loadNativeSubagent(pane)
	}
}

func nativeSubagentHistory(raw json.RawMessage, parent, child string) ([]*app.Message, error) {
	var result struct {
		Thread struct {
			agent.ThreadMeta
			Parent string `json:"parentThreadId"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	thread := result.Thread
	if thread.ID != child || thread.Parent != "" && thread.Parent != parent {
		return nil, fmt.Errorf("无法确认 Codex 子代理记录的归属")
	}
	state, _, err := app.History(thread.Cwd, thread.ID, thread.Turns)
	return state.Messages, err
}

func (a *App) nativeSubagentView(c *native.Context, pane *delegationPane) {
	panel, owner := pane.native, pane.parent
	child := panel.child
	box := native.Column(c.Key(pane)).Label("子代理时间线 " + child.task.ID).Fill().MinWidth(0).MinHeight(0).Clip().Bind(&pane.handle)
	if pane.focusPending {
		box.Focus()
		pane.focusPending = false
	}
	box.Children(func() {
		native.Row(c).FillWidth().Height(46).Shrink(0).Padding(0, 10).Gap(6).AlignItems(native.Center).
			Background(c.Theme().Surface).BorderWidth(0, 0, 1, 0).BorderColor(c.Theme().Border).Children(func() {
			agentIcon(c, child.task.Runtime, 16).Shrink(0)
			native.Text(c, child.task.Title).FontSize(13).FontWeight(600).SingleLine().Grow(1).MinWidth(0)
			native.Text(c, delegationStatusLabel(child.task)).FontSize(11).Shrink(0).TextColor(c.Theme().TextMuted)
			if child.thread != "" && actionButton(c.Key("refresh"), "刷新").Disabled(panel.loading).Clicked() {
				a.loadNativeSubagent(pane)
			}
			if actionButton(c.Key("close"), "关闭").Clicked() {
				a.closeDelegationPane(pane)
				c.Invalidate()
			}
		})
		native.Scroll(c).Label("子代理活动").FillWidth().Grow(1).MinHeight(0).Children(func() {
			native.Column(c).FillWidth().Gap(8).Padding(12).Children(func() {
				nativeSubagentText(c, "prompt", child.prompt)
				if panel.loading && len(panel.messages) == 0 {
					native.Text(c, "正在读取原生记录").TextColor(c.Theme().TextMuted)
				}
				nativeSubagentText(c, "error", panel.err)
				messages := panel.messages
				if child.tool != "" {
					var live []*app.Message
					for _, message := range owner.State.Messages {
						if message.Tool != nil && message.Tool.ParentToolID == child.tool {
							live = append(live, message)
						}
					}
					if len(live) != 0 {
						messages = live
					}
				}
				for _, message := range messages[max(0, len(messages)-100):] {
					if tool := message.Tool; tool != nil {
						if tool.Kind == "subagentMessage" {
							nativeSubagentText(c, message.ID, tool.Output)
						} else if details := a.toolDetailsContent(c, tool); details != nil {
							a.processDisclosure(c.Key(message.ID), "子代理调用 "+message.ID, toolCaption(tool),
								a.commandGroupOpen(child.task.ID+":"+message.ID), nil, !message.Done, nil, details)
						}
					} else if message.Role == "assistant" {
						nativeSubagentText(c, message.ID, message.Text)
					}
				}
				nativeSubagentText(c, "summary", child.task.Summary)
			})
		})
	})
}

func nativeSubagentText(c *native.Context, key, text string) {
	if text = strings.TrimSpace(text); text != "" {
		native.Text(c.Key(key), text).FillWidth().FontSize(13).Selectable()
	}
}

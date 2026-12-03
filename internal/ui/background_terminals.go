package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

const backgroundTerminalRefresh = 3 * time.Second

type terminalPanelState struct {
	thread, selected, stopping string
	confirming                 string
	open, reading              bool
	stopRevision               uint64
	next                       time.Time
	listError, stopError       string
	entries                    []terminalPanelEntry
}

type terminalPanelEntry struct {
	agent.BackgroundTerminal
	running bool
}

func (p *terminalPanelState) applyList(terminals []agent.BackgroundTerminal) {
	active := make(map[string]bool, len(terminals))
	entries := make([]terminalPanelEntry, 0, len(terminals))
	for _, terminal := range terminals {
		if !active[terminal.ProcessID] {
			active[terminal.ProcessID] = true
			entries = append(entries, terminalPanelEntry{terminal, true})
		}
	}
	for _, previous := range p.entries {
		if !active[previous.ProcessID] && len(entries) < len(active)+20 {
			previous.running = false
			entries = append(entries, previous)
		}
	}
	p.entries = entries
}

func (s *session) canReadBackgroundTerminals() bool {
	return (s.open || s.sideVisible) && s.State.ThreadID != "" && s.loaded &&
		s.releasedThread != s.State.ThreadID && !s.releasing && !s.recovering &&
		!s.State.Disconnected && !s.historyReadOnly && !s.writerOccupied
}

func (a *App) maintainBackgroundTerminals(now time.Time) time.Duration {
	delay := 30 * time.Second
	if !a.canAsync() || a.quitting || a.quitStopping {
		return delay
	}
	for _, s := range a.sessions {
		if !s.canReadBackgroundTerminals() {
			continue
		}
		backend, ok := a.forSession(s).sessionBackend().(agent.BackgroundTerminalBackend)
		if !ok {
			continue
		}
		p := &s.backgroundTerminalPanel
		if p.thread != s.State.ThreadID {
			*p = terminalPanelState{thread: s.State.ThreadID}
		}
		if p.reading || p.stopping != "" {
			delay = min(delay, backgroundTerminalRefresh)
			continue
		}
		if now.Before(p.next) {
			delay = min(delay, p.next.Sub(now))
			continue
		}
		p.reading = true
		delay = min(delay, backgroundTerminalRefresh)
		go a.readBackgroundTerminals(s, p.thread, s.recoveryEpoch, p.stopRevision, backend)
	}
	return delay
}

func (a *App) readBackgroundTerminals(s *session, thread string, epoch int, stopRevision uint64, backend agent.BackgroundTerminalBackend) {
	ctx, cancel := agent.RequestContext()
	defer cancel()
	terminals, err := backend.ListBackgroundTerminals(ctx, thread)
	apply := func() {
		p := &s.backgroundTerminalPanel
		if p.thread != thread {
			return
		}
		p.reading = false
		if p.stopRevision != stopRevision {
			return
		}
		p.next = time.Now().Add(backgroundTerminalRefresh)
		if s.State.ThreadID != thread || s.recoveryEpoch != epoch || s.State.Disconnected {
			return
		}
		previous, previousError, confirming := p.entries, p.listError, p.confirming
		if err != nil {
			p.listError = "无法核验后台终端：" + err.Error()
		} else {
			p.listError = ""
			p.applyList(terminals)
			p.confirming = ""
		}
		if a.win != nil && (previousError != p.listError || confirming != p.confirming || !slices.Equal(previous, p.entries)) {
			a.win.Invalidate()
		}
	}
	if a.dispatch != nil {
		a.dispatch(apply)
	} else {
		mygo.RunOnMain(apply)
	}
}

func (a *App) stopBackgroundTerminal(entry terminalPanelEntry) {
	root, s := a.application(), a.session
	p := &s.backgroundTerminalPanel
	backend, ok := a.sessionBackend().(agent.BackgroundTerminalBackend)
	if !ok || !root.canAsync() || root.quitting || root.quitStopping || !s.canReadBackgroundTerminals() ||
		p.thread != s.State.ThreadID || p.stopping != "" || p.confirming != "" || p.listError != "" || !entry.running {
		return
	}
	thread, process := p.thread, entry.ProcessID
	p.stopping, p.stopError = process, ""
	p.stopRevision++
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		err := backend.TerminateBackgroundTerminal(ctx, thread, process)
		root.updateView(func() {
			if p.thread != thread || s.State.ThreadID != thread || p.stopping != process {
				return
			}
			p.stopping = ""
			if err != nil {
				p.stopError = err.Error()
			} else {
				p.confirming = process
			}
			p.next = time.Time{}
			select {
			case root.wake <- struct{}{}:
			default:
			}
		})
	}()
}

func (a *App) backgroundTerminalsView(c *native.Context) {
	p := &a.session.backgroundTerminalPanel
	var entries []terminalPanelEntry
	if p.thread == a.State.ThreadID {
		entries = p.entries
	}
	tools := make(map[string]*app.Tool)
	if len(entries) != 0 || a.kind.Normalized() == agent.Claude {
		for _, message := range a.State.Messages {
			tool := message.Tool
			if tool == nil || tool.Kind != "commandExecution" {
				continue
			}
			tools[message.ID] = tool
			if a.kind.Normalized() == agent.Claude && tool.ProcessID != "" {
				entries = append(entries, terminalPanelEntry{agent.BackgroundTerminal{
					ItemID: message.ID, ProcessID: tool.ProcessID, Command: tool.Command, Cwd: tool.Cwd,
				}, !message.Done && tool.Status == "inProgress"})
			}
		}
	}
	if len(entries) == 0 {
		return
	}
	selected := entries[0]
	running := 0
	for _, entry := range entries {
		if entry.ProcessID == p.selected {
			selected = entry
		}
		if entry.running {
			running++
		}
	}
	label := "后台终端"
	if running > 0 && !a.State.Disconnected && p.listError == "" {
		label = fmt.Sprintf("后台终端（%d 个运行中）", running)
	}
	t := c.Theme()
	native.Column(c).FillWidth().Gap(4).Padding(4, 0).Children(func() {
		button := quietButton(c, label).AlignSelf(native.Start)
		button.Children(func() {
			arrow := native.Icon(c, chevron).Size(12, 12)
			if p.open {
				arrow.Rotate(90)
			}
			native.Text(c, label).FontSize(12)
		})
		if button.Clicked() {
			p.open = !p.open
		}
		if !p.open {
			return
		}
		native.Column(c).FillWidth().Padding(8).Gap(6).Background(t.Surface).Radius(8).Children(func() {
			if len(entries) > 1 {
				native.Scroll(c).FillWidth().MaxHeight(66).Children(func() {
					native.Column(c).FillWidth().Children(func() {
						for _, entry := range entries {
							title, _, _ := strings.Cut(entry.Command, "\n")
							if title == "" {
								title = entry.ProcessID
							}
							rc := c.Key(entry.ProcessID)
							row := selectableActionButton(rc, title, entry.ProcessID == selected.ProcessID).FillWidth().Padding(4, 6)
							row.Children(func() { native.Text(rc, title).FontSize(12).SingleLine() })
							if row.Clicked() {
								p.selected = entry.ProcessID
							}
						}
					})
				})
			}
			tool := tools[selected.ItemID]
			status := "已退出"
			if selected.running {
				status = "运行中"
			}
			if a.State.Disconnected || p.listError != "" || tool != nil && tool.Status == "unknown" && a.kind.Normalized() == agent.Claude {
				status = "状态待核验"
			}
			native.Row(c).FillWidth().AlignItems(native.Center).Gap(8).Children(func() {
				native.Text(c, status).FontSize(12).Grow(1)
				if _, ok := a.sessionBackend().(agent.BackgroundTerminalBackend); ok && selected.running {
					stop := "停止后台命令"
					if p.stopping == selected.ProcessID || p.confirming == selected.ProcessID {
						stop = "正在停止…"
					}
					if actionButton(c, stop).Disabled(p.stopping != "" || p.confirming != "" || p.listError != "" || !a.session.canReadBackgroundTerminals()).Clicked() {
						a.stopBackgroundTerminal(selected)
					}
				}
			})
			if p.listError != "" {
				native.Text(c, p.listError).FontSize(11).TextColor(t.Danger)
			}
			if p.stopError != "" {
				native.Text(c, p.stopError).FontSize(11).TextColor(t.Danger)
			}
			native.Scroll(c.Key(selected.ProcessID)).Label("后台终端输出").FillWidth().MaxHeight(145).Children(func() {
				native.Column(c).FillWidth().Gap(4).Children(func() {
					native.Text(c, selected.Command).Selectable().Font(a.codeFontFamily()).FontSize(12).FillWidth()
					detailText(c, "工作目录", selected.Cwd)
					if tool == nil || tool.Output == "" {
						native.Text(c, "暂无可用输出").FontSize(11).TextColor(t.TextMuted)
					} else {
						native.Text(c, tool.Output).Selectable().Font(a.codeFontFamily()).FontSize(12).FillWidth()
						if tool.Truncated {
							native.Text(c, "输出已截断").FontSize(11).TextColor(t.TextMuted)
						}
					}
				})
			})
		})
	})
}

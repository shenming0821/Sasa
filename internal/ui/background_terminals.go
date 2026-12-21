package ui

import (
	"slices"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

const (
	backgroundTerminalRefresh     = 2 * time.Second
	backgroundTerminalIdleRefresh = 10 * time.Second
	backgroundTerminalStopTimeout = 10 * time.Second
)

type backgroundTerminalDrawer struct {
	thread, turn, selected string
	stopping               string
	waitingForExit         string
	stopError              string
	open, busy, unverified bool
	reading                bool
	epoch                  int
	revision               uint64
	next                   time.Time
	stopCheckUntil         time.Time
	active                 []agent.BackgroundTerminal
	log                    backgroundTerminalLog
	claudeOutput           *claudeTerminalOutput
}

func (p *backgroundTerminalDrawer) updateSelection(active []agent.BackgroundTerminal) {
	if len(active) == 0 {
		p.open = false
	}
	if !hasBackgroundTerminal(active, p.selected) {
		p.log = backgroundTerminalLog{}
		p.claudeOutput = nil
		p.selected = ""
		if len(active) > 0 {
			p.selected = active[0].ProcessID
		}
		p.stopError = ""
	}
}

func hasBackgroundTerminal(active []agent.BackgroundTerminal, process string) bool {
	return slices.ContainsFunc(active, func(terminal agent.BackgroundTerminal) bool {
		return terminal.ProcessID == process
	})
}

func (s *session) backgroundTerminalDrawer() *backgroundTerminalDrawer {
	p := &s.backgroundTerminals
	if p.thread != s.State.ThreadID {
		*p = backgroundTerminalDrawer{thread: s.State.ThreadID, epoch: s.recoveryEpoch}
	} else if p.epoch != s.recoveryEpoch {
		p.epoch = s.recoveryEpoch
		p.reading, p.unverified = false, s.kind.Normalized() == agent.Codex
		p.stopping, p.waitingForExit, p.stopError = "", "", ""
		p.next, p.stopCheckUntil = time.Time{}, time.Time{}
		p.claudeOutput = nil
	}
	return p
}

func (s *session) canObserveBackgroundTerminals() bool {
	return s.open && s.loaded && s.State.ThreadID != "" && s.releasedThread != s.State.ThreadID &&
		!s.releasing && !s.recovering && !s.State.Disconnected && !s.historyReadOnly && !s.writerOccupied
}

func (a *App) maintainBackgroundTerminals(now time.Time) time.Duration {
	delay := 30 * time.Second
	if !a.canAsync() || a.quitting || a.quitStopping {
		return delay
	}
	for _, s := range a.sessions {
		if !s.canObserveBackgroundTerminals() {
			continue
		}
		owner := a.forSession(s)
		if backend, ok := owner.sessionBackend().(agent.BackgroundTerminalBackend); ok {
			delay = min(delay, owner.pollBackgroundTerminals(now, backend))
		} else if reader, ok := owner.sessionBackend().(claudeTerminalOutputReader); ok {
			delay = min(delay, owner.pollClaudeTerminalOutput(now, reader))
		}
	}
	return delay
}

func (a *App) pollBackgroundTerminals(now time.Time, backend agent.BackgroundTerminalBackend) time.Duration {
	s, p := a.session, a.session.backgroundTerminalDrawer()
	if p.turn != s.State.TurnID || p.busy != s.State.Busy {
		p.turn, p.busy = s.State.TurnID, s.State.Busy
		p.next = time.Time{}
	}
	if p.reading {
		return backgroundTerminalRefresh
	}
	if now.Before(p.next) {
		return p.next.Sub(now)
	}
	p.reading = true
	thread, epoch, revision := p.thread, p.epoch, p.revision
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		active, err := backend.ListBackgroundTerminals(ctx, thread)
		a.application().updateIfChanged(func() bool {
			if s.State.ThreadID != thread || s.recoveryEpoch != epoch || p.thread != thread || p.epoch != epoch {
				return false
			}
			p.reading = false
			if p.revision != revision || !s.canObserveBackgroundTerminals() {
				return false
			}
			receivedAt := time.Now()
			p.next = receivedAt.Add(backgroundTerminalRefresh)
			wasUnverified := p.unverified
			p.unverified = err != nil
			if !s.State.Busy && len(active) == 0 && (err == nil || len(p.active) == 0) {
				p.next = receivedAt.Add(backgroundTerminalIdleRefresh)
			}
			if err != nil {
				return !wasUnverified
			}
			changed := !slices.Equal(p.active, active)
			p.active = active
			p.updateSelection(active)
			if p.stopping != "" && !hasBackgroundTerminal(active, p.stopping) {
				p.stopping = ""
			}
			if waiting := p.waitingForExit; waiting != "" {
				if !hasBackgroundTerminal(active, waiting) {
					p.waitingForExit = ""
				} else if !receivedAt.Before(p.stopCheckUntil) {
					p.waitingForExit = ""
					p.stopError = "Runtime 尚未确认命令退出"
					changed = true
				}
			}
			return changed || wasUnverified
		})
	}()
	return backgroundTerminalRefresh
}

func (a *App) stopBackgroundTerminal(entry agent.BackgroundTerminal) {
	s, p := a.session, a.session.backgroundTerminalDrawer()
	root := a.application()
	backend, ok := a.sessionBackend().(agent.BackgroundTerminalBackend)
	if !ok || !root.canAsync() || root.quitting || root.quitStopping || !s.canObserveBackgroundTerminals() ||
		p.unverified || p.stopping != "" || p.waitingForExit != "" ||
		!hasBackgroundTerminal(p.active, entry.ProcessID) {
		return
	}
	thread, process, epoch := p.thread, entry.ProcessID, p.epoch
	p.stopping, p.stopError = process, ""
	p.next = time.Time{}
	p.revision++
	root.scheduleSave()
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		err := backend.TerminateBackgroundTerminal(ctx, thread, process)
		root.updateIfChanged(func() bool {
			if s.State.ThreadID != thread || s.recoveryEpoch != epoch || p.thread != thread || p.stopping != process {
				return false
			}
			p.stopping, p.next = "", time.Time{}
			if err == nil {
				p.waitingForExit = process
				p.stopCheckUntil = time.Now().Add(backgroundTerminalStopTimeout)
			} else {
				p.stopError = err.Error()
			}
			return true
		})
	}()
}

type claudeTerminalOutputReader interface {
	ReadLiveBackgroundOutput(receipt, sessionID, taskID string) (output string, truncated, recognized, ok bool)
}

type claudeTerminalOutput struct {
	process, receipt, text string
	recognized, truncated  bool
	reading                bool
	next                   time.Time
}

func (s *session) claudeBackgroundTerminals() []agent.BackgroundTerminal {
	var active []agent.BackgroundTerminal
	for _, message := range s.State.Messages {
		tool := message.Tool
		if tool != nil && tool.Kind == "commandExecution" && tool.ProcessID != "" && !message.Done && tool.Status == "inProgress" {
			active = append(active, agent.BackgroundTerminal{
				ItemID: message.ID, ProcessID: tool.ProcessID, Command: tool.Command, Cwd: tool.Cwd,
			})
		}
	}
	return active
}

func (s *session) backgroundTerminalTool(itemID string) *app.Tool {
	for index := len(s.State.Messages) - 1; index >= 0; index-- {
		if message := s.State.Messages[index]; message.ID == itemID {
			return message.Tool
		}
	}
	return nil
}

func (a *App) pollClaudeTerminalOutput(now time.Time, reader claudeTerminalOutputReader) time.Duration {
	s, p := a.session, a.session.backgroundTerminalDrawer()
	if !p.open || p.selected == "" {
		return 30 * time.Second
	}
	for _, entry := range s.claudeBackgroundTerminals() {
		if entry.ProcessID != p.selected {
			continue
		}
		receipt := s.backgroundTerminalTool(entry.ItemID).Output
		log := p.claudeOutput
		if log == nil || log.process != entry.ProcessID || log.receipt != receipt {
			log = &claudeTerminalOutput{process: entry.ProcessID, receipt: receipt}
			p.claudeOutput = log
		}
		if log.reading || now.Before(log.next) {
			return backgroundTerminalRefresh
		}
		log.reading = true
		thread, epoch := p.thread, p.epoch
		go func() {
			output, truncated, recognized, ok := reader.ReadLiveBackgroundOutput(receipt, thread, entry.ProcessID)
			a.application().updateIfChanged(func() bool {
				if s.State.ThreadID != thread || s.recoveryEpoch != epoch || p.claudeOutput != log {
					return false
				}
				log.reading, log.next = false, time.Now().Add(backgroundTerminalRefresh)
				if !ok {
					return false
				}
				changed := log.text != output || log.truncated != truncated || log.recognized != recognized
				log.text, log.truncated, log.recognized = output, truncated, recognized
				return changed && p.open && p.selected == entry.ProcessID
			})
		}()
		return backgroundTerminalRefresh
	}
	return 30 * time.Second
}

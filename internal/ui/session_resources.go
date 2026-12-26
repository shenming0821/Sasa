package ui

import (
	"context"
	"fmt"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
)

const codexThreadIdleTimeout = 2 * time.Minute

func (s *session) canReleaseRuntime() bool {
	return !s.open && s.runtimeReleaseSafe()
}

func (s *session) runtimeReleaseSafe() bool {
	if !s.loaded || s.releasing || s.editPreparing || s.editSending ||
		s.State.ThreadID == "" || s.State.TurnID == "" && s.saved.PeerID == "" || s.State.Busy || s.State.Disconnected ||
		s.recovering || s.recoveryBlocked || s.historyLoading || s.forking ||
		s.forkUncertain || s.reviewRequired || s.writerOccupied || s.imagesImporting ||
		s.submitCancel != nil || s.followupSending || s.snapshotPending || s.State.Incomplete || s.State.NeedsSnapshot ||
		len(s.State.PendingInteractions()) != 0 {
		return false
	}
	for _, message := range s.State.Messages {
		if tool := message.Tool; tool != nil && (tool.Status == "inProgress" || tool.AwaitingFinal) &&
			!(s.stopOnClose && s.State.Phase == "已中断") {
			return false
		}
	}
	return true
}

func (s *session) canReleaseOpenRuntime() bool {
	return s.open && !s.peer.starting && s.peer.outstanding == 0 && len(s.peer.queue) == 0 && s.kind.Normalized() == agent.Codex &&
		s.releasedThread != s.State.ThreadID && s.State.PendingSubmission() == nil &&
		s.runtimeReleaseSafe()
}

func (a *App) maintainSessionResources(now time.Time) {
	a.releaseClosedSessions(now)
	if a.quitting || a.quitStopping || !a.canAsync() {
		return
	}
	for _, s := range a.sessions {
		if !s.canReleaseOpenRuntime() {
			s.idleReleaseAt = time.Time{}
			continue
		}
		if _, ok := a.forSession(s).sessionBackend().(agent.IdleThreadReleaser); !ok {
			continue
		}
		if s.idleReleaseAt.IsZero() {
			s.idleReleaseAt = now.Add(codexThreadIdleTimeout)
		}
		if !now.Before(s.idleReleaseAt) {
			s.idleReleaseAt = now.Add(time.Minute)
			a.releaseSessionRuntime(s, now)
		}
	}
}

func (a *App) releaseClosedSessions(now time.Time) {
	if a.quitting || a.quitStopping || !a.canAsync() {
		return
	}
	for _, s := range a.sessions {
		if s.stopOnClose && !s.open && s.loaded && !s.recovering && !s.writerOccupied &&
			s.State.Busy && !s.State.Disconnected && !s.State.Stopping() {
			a.forSession(s).stop()
		}
		if !now.Before(s.releaseAfter) {
			a.releaseClosedSession(s, now)
		}
	}
}

func (a *App) releaseClosedSession(s *session, now time.Time) {
	if s.canReleaseRuntime() {
		a.releaseSessionRuntime(s, now)
	}
}

func (a *App) releaseSessionRuntime(s *session, now time.Time) {
	bound := a.forSession(s)
	backend, ok := bound.sessionBackend().(agent.IdleThreadReleaser)
	if !ok {
		return
	}
	// Capture reading position and folded tools before changing loaded state.
	// A storage failure must keep the live owner available.
	if err := a.persist(); err != nil {
		s.releaseAfter = now.Add(time.Minute)
		return
	}
	if s.releasedThread == s.State.ThreadID {
		s.discardReleasedHistory()
		return
	}
	wasOpen := s.open
	s.releasing = true
	s.releaseAfter = now.Add(time.Minute)
	threadID, epoch := s.State.ThreadID, s.recoveryEpoch
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		released, err := backend.ReleaseIdleThread(ctx, threadID)
		bound.update(func() {
			s.releasing = false
			if s.State.ThreadID != threadID || s.recoveryEpoch != epoch || s.State.Disconnected {
				return
			}
			if !released {
				return
			}
			// An uncertain response can mean unsubscribe succeeded. Require a
			// fresh resume before sending; retain the existing display and draft.
			s.releasedThread = threadID
			// Idle release preserves the address, unread notes and pending replies.
			s.peer.link.Revoke()
			s.peer.link = nil
			s.peer.callerTurn = ""
			if wasOpen && s.open {
				bound.drainInputs()
				return
			}
			s.loaded, s.recoveryBlocked = false, true
			if s.open {
				a.recoverSession(s)
			} else if err == nil {
				s.discardReleasedHistory()
			}
		})
	}()
}

func (s *session) discardReleasedHistory() {
	s.loaded, s.recoveryBlocked = false, true
	s.State.Messages = nil
	s.clearConversationHistory()
	s.resetConversationIndex()
	s.conversationCache = conversationCache{}
	s.conversationNavigation = conversationNavigation{}
	s.rows, s.commandGroups, s.changeSummaries = nil, nil, nil
	s.streamedMessages = nil
	s.expandedProcesses = nil
	s.processProgress = nil
	s.processHeights = nil
	s.readingContext = nil
	s.list, s.scroll = native.ListState{}, native.ScrollState{}
}

func (a *App) resumeReleasedThread(ctx context.Context, backend Backend, sequence int, id, cwd, nextPhase string) error {
	history, ok := backend.(historyBackend)
	if !ok {
		return &agent.NotSubmittedError{Err: fmt.Errorf("当前连接不支持恢复 Codex 会话")}
	}
	thread, err := history.ResumeThread(ctx, id)
	if err == nil && (thread.ThreadMeta.ID != id || thread.Cwd != cwd || thread.ThreadMeta.Status.Type != "idle") {
		err = fmt.Errorf("Codex 未确认原会话标识、工作目录和空闲状态")
	}
	if err != nil {
		return &agent.NotSubmittedError{Err: err}
	}
	a.update(func() {
		if a.State.ThreadID == id && a.State.Sequence == sequence {
			a.releasedThread = ""
			if a.State.Busy && a.State.TurnID == "" && !a.State.Stopping() {
				a.State.Phase = nextPhase
			}
		}
	})
	return nil
}

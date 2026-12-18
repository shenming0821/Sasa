package ui

import (
	"errors"
	"fmt"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
)

type readingPosition struct {
	id         string
	inset, gap float32
	measured   bool
}

func (s *session) readingPosition() readingPosition {
	first, last := s.list.Visible()
	if last < first || first < 0 {
		return readingPosition{}
	}
	rows := s.conversationRows()
	if first >= len(rows) {
		return readingPosition{}
	}
	m := rows[first].message
	position := readingPosition{id: historyIdentity(m), gap: conversationSpacing(rows, first)}
	if handle := s.rows[m.ID]; handle != nil && s.readingContext != nil {
		list, row := s.list.Handle.Bounds(s.readingContext), handle.Bounds(s.readingContext)
		if list.H > 0 && row.H > 0 {
			position.inset, position.measured = list.Y-row.Y, true
		}
	}
	return position
}

func conversationRowIndex(rows []conversationRow, id string) int {
	for i, row := range rows {
		if historyIdentity(row.message) == id || row.message.ID == id || historyIndex(row.commands, id) >= 0 || historyIndex(row.changes, id) >= 0 {
			return i
		}
	}
	return -1
}

func (s *session) revealMessage(id string, align native.Align) bool {
	rows := s.conversationRows()
	row := conversationRowIndex(rows, id)
	if row < 0 {
		// A text search can address a reply inside a folded process.
		messages := s.conversationMessages()
		index := historyIndex(messages, id)
		if index < 0 {
			return false
		}
		for i := index - 1; i >= 0; i-- {
			m := messages[i]
			if m.Role == "user" && m.Timing != nil && m.TurnID == messages[index].TurnID {
				if s.expandedProcesses == nil {
					s.expandedProcesses = map[string]bool{}
				}
				s.expandedProcesses[m.ID] = true
				break
			}
		}
		row = conversationRowIndex(s.conversationRows(), id)
	}
	if row < 0 {
		return false
	}
	s.restoreOffset = false
	s.history.positioned = true
	s.list.ScrollTo(row, align)
	return true
}

// Explicit navigation supersedes edge prefetch and any earlier jump. The
// request number also guards against backends that finish after cancellation.
func (a *App) jumpToMessage(id string, hint *historyPageRef, align native.Align) {
	s := a.session
	s.cancelHistoryLoad()
	s.restoreOffset = false
	if s.revealMessage(id, align) {
		return
	}
	if historyIndex(s.State.Messages, id) >= 0 {
		s.clearConversationHistory()
		if s.revealMessage(id, align) {
			return
		}
	}
	backend, ok := a.sessionBackend().(historyBackend)
	if !ok || s.recovering || s.releasing || s.State.ThreadID == "" {
		return
	}
	a.requestHistory(backend, true, func(reader historyReader) (func(), error) {
		ref, messages, next, index, err := reader.locate(id, hint)
		if errors.Is(err, errHistoryBoundary) {
			return func() { s.State.Notice = "该消息已不在当前原生历史中，保留当前阅读位置" }, nil
		}
		return func() { s.installJumpWindow(messages, ref, next, index, align) }, err
	})
}

func (s *session) installJumpWindow(messages []*app.Message, ref, next *historyPageRef, target int, align native.Align) {
	id := historyIdentity(messages[target])
	state := app.State{Messages: messages}
	state.RestoreTimings(s.saved.TurnTimings)
	records := make([]historyRecord, len(messages))
	for i, m := range messages {
		if m.Tool != nil {
			m.Tool.Expanded = s.saved.Expanded[m.ID]
		}
		records[i] = historyRecord{message: m, page: ref}
	}
	// Keep the target, preferentially retaining the reply below it. The two
	// cursors let normal scrolling continue in either direction after the jump.
	kept, older, newer := limitHistoryWindow(records, s.historyWindowRows(records), id, target, false)
	window := conversationHistory{request: s.history.request, positioned: true, olderEnd: next == nil && !older, newerEnd: ref.newer == nil && !newer}
	window.setRecords(kept)
	previous := s.history
	s.history = window
	if !s.revealMessage(id, align) {
		s.history = previous
		s.State.Error = historyLoadError + fmt.Sprintf("无法定位消息 %s", id)
		return
	}
	s.historyAtTop = false
	if s.readingContext != nil {
		s.readingContext.Invalidate()
	}
}

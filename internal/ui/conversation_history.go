package ui

import (
	"context"
	"fmt"
	"slices"
	"strings"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

const historyBatchMessages = app.MaxMessages / 4
const historyBatchBytes = app.MaxDisplayBytes / 4
const historyLoadError = "加载会话历史失败："

// The native API pages backwards. Keep the request cursors and their links
// toward the head so either edge can be reloaded after dropping its messages.
type historyPageRef struct {
	cursor *string
	newer  *historyPageRef
}

type historyRecord struct {
	message *app.Message
	page    *historyPageRef
}

type conversationHistory struct {
	records  []historyRecord
	messages []*app.Message
	olderEnd bool
	newerEnd bool
	atBottom bool
	request  uint64
	cancel   context.CancelFunc
}

func (s *session) conversationMessages() []*app.Message {
	if s.history.messages != nil {
		return s.history.messages
	}
	if len(s.startupMessages) > 0 {
		if len(s.State.Messages) == 0 {
			return s.startupMessages
		}
		return slices.Concat(s.startupMessages, s.State.Messages)
	}
	return s.State.Messages
}

func (s *session) clearConversationHistory() {
	s.cancelHistoryLoad()
	s.history = conversationHistory{request: s.history.request}
	s.historyAtTop = false
}

func (s *session) cancelHistoryLoad() {
	if s.history.cancel != nil {
		s.history.cancel()
		s.history.cancel = nil
	}
	s.historyLoading = false
	s.history.request++
}

func (s *session) scrollToLatest() {
	s.clearConversationHistory()
	s.restoreOffset = false
	s.list.ScrollToEnd()
	s.readingContext.Invalidate()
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

func historyIdentity(m *app.Message) string {
	if m.NativeID != "" {
		return m.NativeID
	}
	return m.ID
}

func historyIndex(messages []*app.Message, id string) int {
	return slices.IndexFunc(messages, func(message *app.Message) bool {
		return historyIdentity(message) == id || message.ID == id
	})
}

func (s *session) hasOlderHistory() bool {
	if s.history.messages != nil {
		return !s.history.olderEnd
	}
	return !s.history.olderEnd && (s.historyCursor != nil || s.State.DisplayTrimmed)
}

func (a *App) scrollHistory(event native.InputEvent) bool {
	if event.Kind != native.InputScroll || event.DY == 0 || event.Mods&native.Shift != 0 {
		return false
	}
	s := a.session
	first, last := s.list.Visible()
	if event.DY < 0 {
		atTop := s.scroll.Y <= 1
		if s.hasOlderHistory() && (atTop || last >= first && first <= 2) {
			a.loadOlder()
		}
		// A freshly prepended final page can arrive while the native
		// scroll position is still clamped. Let overscroll request a frame.
		return atTop
	}
	if s.history.messages != nil {
		atBottom := s.scroll.MaxY-s.scroll.Y <= 1
		if atBottom || last >= first && last >= len(s.projectedMessages)-3 {
			a.loadNewer()
		}
		return atBottom
	}
	return false
}

func (a *App) loadHistoryAtEdges(rowCount int) {
	s := a.session
	first, last := s.list.Visible()
	if last < first || s.restoreOffset || s.historyLoading {
		return
	}
	atEnd := s.list.AtEnd()
	nearTop := first <= 2 && !atEnd
	nearBottom := last >= rowCount-3
	loadOlder := nearTop && !s.historyAtTop
	loadNewer := nearBottom && (!s.history.atBottom || atEnd && s.history.newerEnd)
	s.historyAtTop, s.history.atBottom = nearTop, nearBottom
	if loadOlder && s.hasOlderHistory() {
		a.loadOlder()
	} else if s.history.messages != nil && loadNewer {
		a.loadNewer()
	}
}

type historyReader struct {
	ctx     context.Context
	backend historyBackend
	thread  string
	cwd     string
	prepare func(*agent.TurnsPage)
}

func (a *App) prepareHistoryPage(page *agent.TurnsPage) {
	// Own the slice order before reversing or materializing image references.
	page.Data = slices.Clone(page.Data)
	for index := range page.Data {
		page.Data[index].Items = slices.Clone(page.Data[index].Items)
	}
	a.materializeHistoryImages(page)
	slices.Reverse(page.Data)
}

func (r historyReader) page(ref *historyPageRef) ([]*app.Message, *historyPageRef, error) {
	if err := r.ctx.Err(); err != nil {
		return nil, nil, err
	}
	page, err := r.backend.ListTurns(r.ctx, r.thread, ref.cursor)
	if err != nil {
		return nil, nil, err
	}
	var next *historyPageRef
	if page.NextCursor != nil {
		if ref.cursor != nil && *page.NextCursor == *ref.cursor {
			return nil, nil, fmt.Errorf("原生历史分页游标未前进")
		}
		next = &historyPageRef{cursor: page.NextCursor, newer: ref}
	}
	r.prepare(&page)
	messages, err := app.HistoryPage(r.cwd, r.thread, page.Data)
	return messages, next, err
}

// A stored cursor may expire when the native log changes. Reacquire the
// boundary by message identity, including the links back toward the head.
func (r historyReader) locate(id string, hint *historyPageRef) (*historyPageRef, []*app.Message, *historyPageRef, int, error) {
	if hint != nil {
		messages, next, err := r.page(hint)
		if index := historyIndex(messages, id); err == nil && index >= 0 {
			return hint, messages, next, index, nil
		}
	}
	for ref := (&historyPageRef{}); ref != nil; {
		messages, next, err := r.page(ref)
		if err != nil {
			return nil, nil, nil, 0, err
		}
		if index := historyIndex(messages, id); index >= 0 {
			return ref, messages, next, index, nil
		}
		ref = next
	}
	return nil, nil, nil, 0, fmt.Errorf("原生历史中未找到当前阅读边界")
}

func historyBatch(messages []*app.Message, ref *historyPageRef, older bool) []historyRecord {
	start, end, size := 0, 0, 0
	for end < len(messages) && end < historyBatchMessages {
		index := end
		if older {
			index = len(messages) - 1 - end
		}
		cost := messages[index].DisplayBytes()
		if end > 0 && size+cost > historyBatchBytes {
			break
		}
		size += cost
		end++
	}
	if older {
		start, end = len(messages)-end, len(messages)
	}
	records := make([]historyRecord, 0, end-start)
	for _, message := range messages[start:end] {
		records = append(records, historyRecord{message: message, page: ref})
	}
	return records
}

func (r historyReader) adjacent(id string, hint, direct *historyPageRef, older bool) ([]historyRecord, bool, error) {
	var messages []*app.Message
	var next *historyPageRef
	ref := direct
	if ref != nil {
		var err error
		messages, next, err = r.page(ref)
		if err != nil {
			if id == "" {
				return nil, false, err
			}
			ref = nil
		}
	}
	if ref == nil {
		var index int
		var err error
		ref, messages, next, index, err = r.locate(id, hint)
		if err != nil {
			return nil, false, err
		}
		if older {
			messages = messages[:index]
		} else {
			messages = messages[index+1:]
		}
	}
	for len(messages) == 0 {
		ref = ref.newer
		if older {
			ref = next
		}
		if ref == nil {
			return nil, true, nil
		}
		var err error
		messages, next, err = r.page(ref)
		if err != nil {
			return nil, false, err
		}
	}
	records := historyBatch(messages, ref, older)
	return records, len(records) == len(messages) && (older && next == nil || !older && ref.newer == nil), nil
}

func (a *App) loadOlder() { a.loadConversationHistory(true) }
func (a *App) loadNewer() { a.loadConversationHistory(false) }

func (a *App) loadConversationHistory(older bool) {
	s := a.session
	backend, ok := a.sessionBackend().(historyBackend)
	if !ok || s.historyLoading || s.recovering || s.releasing || s.edit != nil && !s.historyReadOnly || s.State.ThreadID == "" || older && !s.hasOlderHistory() {
		return
	}
	messages := s.conversationMessages()
	if !older && len(s.history.records) == 0 {
		return
	}
	var edge string
	var hint, direct *historyPageRef
	if len(messages) > 0 {
		index := len(messages) - 1
		if older {
			index = 0
		}
		edge = historyIdentity(messages[index])
		if len(s.history.records) > 0 {
			hint = s.history.records[index].page
		}
	}
	if older && s.history.messages == nil && !s.State.DisplayTrimmed && s.historyCursor != nil {
		direct = &historyPageRef{cursor: s.historyCursor, newer: &historyPageRef{}}
	}
	if older && edge == "" && direct == nil {
		direct = &historyPageRef{}
	}
	if !older {
		if index := historyIndex(s.State.Messages, edge); index >= 0 {
			live := s.State.Messages[index+1:]
			records := historyBatch(live, nil, false)
			a.installHistoryBatch(records, len(records) == len(live), false)
			return
		}
		if s.history.newerEnd {
			if s.list.AtEnd() {
				s.scrollToLatest()
			}
			return
		}
	}
	s.historyLoading = true
	s.history.request++
	ctx, cancel := agent.RequestContext()
	s.history.cancel = cancel
	request, epoch, threadID, cwd := s.history.request, s.recoveryEpoch, s.State.ThreadID, s.State.Cwd
	bound := a.forSession(s)
	backend = continuedHistory{backend, slices.Clone(s.saved.HistorySources)}
	go func() {
		defer cancel()
		reader := historyReader{ctx: ctx, backend: backend, thread: threadID, cwd: cwd, prepare: bound.prepareHistoryPage}
		records, end, err := reader.adjacent(edge, hint, direct, older)
		bound.update(func() {
			if s.history.request != request {
				return
			}
			s.historyLoading = false
			s.history.cancel = nil
			if s.recoveryEpoch != epoch || s.State.ThreadID != threadID {
				return
			}
			if err != nil {
				s.State.Error = historyLoadError + err.Error()
				s.restoreOffset = false
				return
			}
			bound.installHistoryBatch(records, end, older)
		})
	}()
}

func (a *App) installHistoryBatch(records []historyRecord, end, older bool) {
	s := a.session
	if strings.HasPrefix(s.State.Error, historyLoadError) {
		s.State.Error = ""
	}
	current := s.history.records
	if current == nil {
		for _, message := range s.State.Messages {
			current = append(current, historyRecord{message: message})
		}
	}
	seen := make(map[string]bool, len(current))
	for _, entry := range current {
		seen[historyIdentity(entry.message)] = true
	}
	records = slices.DeleteFunc(records, func(entry historyRecord) bool {
		id := historyIdentity(entry.message)
		duplicate := seen[id]
		seen[id] = true
		return duplicate
	})
	projected := app.State{Messages: make([]*app.Message, 0, len(records))}
	for _, entry := range records {
		projected.Messages = append(projected.Messages, entry.message)
		if entry.message.Tool != nil && !entry.message.Tool.Expanded {
			entry.message.Tool.Expanded = s.saved.Expanded[entry.message.ID]
		}
	}
	projected.RestoreTimings(s.saved.TurnTimings)
	if older {
		s.history.olderEnd = end
	} else {
		s.history.newerEnd = end
		if len(records) == 0 && end && s.list.AtEnd() {
			s.scrollToLatest()
			return
		}
	}
	seeking := s.restoreOffset && !s.hasSavedAnchor()
	if len(records) > 0 {
		anchor := ""
		var anchorOffset, anchorGap float32
		anchorPlaced := false
		if seeking {
			anchor = s.saved.Anchor
		} else if first, last := s.list.Visible(); last >= first {
			if rows := s.displayMessages(); first < len(rows) {
				anchor = historyIdentity(rows[first])
				if handle := s.rows[rows[first].ID]; handle != nil && s.readingContext != nil {
					list, row := s.list.Handle.Bounds(s.readingContext), handle.Bounds(s.readingContext)
					if list.H > 0 && row.H > 0 {
						anchorOffset = list.Y - row.Y
						anchorGap = conversationSpacing(s.projectedRows, first)
						anchorPlaced = true
					}
				}
			}
		}
		merged := append(slices.Clone(current), records...)
		if older {
			merged = append(slices.Clone(records), current...)
		}
		incoming := len(current)
		if older {
			incoming = len(records) - 1
		}
		kept, dropOlder, dropNewer := limitHistoryWindow(merged, s.historyWindowRows(merged), anchor, incoming, older)
		for _, entry := range merged {
			if tool := entry.message.Tool; tool != nil {
				if tool.Expanded {
					if s.saved.Expanded == nil {
						s.saved.Expanded = make(map[string]bool)
					}
					s.saved.Expanded[entry.message.ID] = true
				} else {
					delete(s.saved.Expanded, entry.message.ID)
				}
			}
		}
		s.history.records = slices.Clone(kept)
		s.history.messages = make([]*app.Message, len(kept))
		for index, entry := range kept {
			s.history.messages[index] = entry.message
		}
		if dropOlder {
			s.history.olderEnd = false
		}
		if dropNewer {
			s.history.newerEnd = false
		}
		// An insertion changes both edges. Wait for the opposite edge to
		// leave and re-enter the viewport before loading in that direction.
		s.historyAtTop, s.history.atBottom = !older, older
		if anchor != "" && !seeking {
			anchorMissing := historyIndex(s.history.messages, anchor) < 0
			if anchorMissing {
				// Two individually large messages may not fit together. Keep
				// moving at the edge, then anchor the nearest incoming row.
				rows := s.displayMessages()
				if older {
					s.list.ScrollTo(max(0, len(rows)-1), native.End)
				} else {
					s.list.ScrollTo(0, native.Start)
				}
			} else if anchorPlaced {
				// A prepended tool can change a group's first ID. Resolve the
				// old anchor through the group's members and place it in this
				// layout, including any change to its leading spacing.
				rows := s.conversationRows()
				for index, row := range rows {
					if historyIdentity(row.message) == anchor || row.message.ID == anchor ||
						historyIndex(row.commands, anchor) >= 0 || historyIndex(row.changes, anchor) >= 0 {
						s.list.AnchorRow(index, anchorOffset+conversationSpacing(rows, index)-anchorGap)
						break
					}
				}
			}
		}
	}
	if seeking {
		if s.hasSavedAnchor() {
			s.restoreReading()
		} else if !end {
			a.loadOlder()
		} else {
			s.restoreOffset = false
		}
	}
	if len(records) > 0 {
		// The viewport can be clamped at an edge while a page arrives.
		// Schedule layout even if the next wheel event cannot move it.
		s.readingContext.Invalidate()
	}
}

func (s *session) historyWindowRows(records []historyRecord) []conversationRow {
	// Use an independent projection: calculating the merged window must not
	// replace the current list's rows or its saved reading anchor.
	window := session{expandedProcesses: s.expandedProcesses, processProgress: s.processProgress}
	for _, entry := range records {
		window.State.Messages = append(window.State.Messages, entry.message)
	}
	return window.conversationRows()
}

func limitHistoryWindow(records []historyRecord, rows []conversationRow, anchorID string, incoming int, older bool) (kept []historyRecord, dropOlder, dropNewer bool) {
	start, end, size, anchor := 0, len(records), 0, -1
	// Tool groups can contain hundreds of raw records while occupying one
	// row. Budget the rows the reader sees, keeping the byte limit on every
	// retained record so collapsed tools cannot grow memory without bound.
	rowIDs := make(map[string]int, len(records))
	rowSizes := make([]int, len(rows))
	for index, row := range rows {
		members := row.commands
		if len(members) == 0 {
			members = row.changes
		}
		if len(members) == 0 {
			members = []*app.Message{row.message}
		}
		for _, message := range members {
			rowIDs[historyIdentity(message)] = index
			rowSizes[index]++
		}
	}
	rowCount := len(rows)
	drop := func(message *app.Message) {
		size -= message.DisplayBytes()
		if row, ok := rowIDs[historyIdentity(message)]; ok {
			rowSizes[row]--
			if rowSizes[row] == 0 {
				rowCount--
			}
		}
	}
	for index, entry := range records {
		size += entry.message.DisplayBytes()
		if entry.message.ID == anchorID || historyIdentity(entry.message) == anchorID {
			anchor = index
		}
	}
	for end-start > 1 && (rowCount > app.MaxMessages || size > app.MaxDisplayBytes) {
		dropEnd := older && end-1 != anchor || start == anchor
		if end-1 == incoming {
			dropEnd = false
		}
		if start == incoming {
			dropEnd = true
		}
		if dropEnd {
			end--
			drop(records[end].message)
			dropNewer = true
		} else {
			drop(records[start].message)
			start++
			dropOlder = true
		}
	}
	return records[start:end], dropOlder, dropNewer
}

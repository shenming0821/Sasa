package ui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

const historyBatchRows = app.MaxMessages / 4
const historyBatchBytes = app.MaxDisplayBytes * 3 / 4
const historyLoadError = "加载会话历史失败："

var errHistoryBoundary = errors.New("原生历史中未找到当前阅读边界")

// The native API pages backwards. Keep the request cursors and their links
// toward the head so either edge can be reloaded after dropping its messages.
type historyPageRef struct {
	cursor *string
	newer  *historyPageRef
}

type historyRecord struct {
	message   *app.Message
	page      *historyPageRef
	olderPage *historyPageRef
}

// Retain one page immediately preceding the live window for repeated trips
// to the bottom. A different leading message invalidates the boundary.
type recentHistoryPage struct {
	edge     *app.Message
	records  []historyRecord
	expanded map[string]bool
	end      bool
}

type conversationHistory struct {
	records    []historyRecord
	messages   []*app.Message
	olderEnd   bool
	newerEnd   bool
	atBottom   bool
	jumping    bool
	positioned bool
	request    uint64
	cancel     context.CancelFunc
}

func (h *conversationHistory) setRecords(records []historyRecord) {
	h.records = slices.Clone(records)
	h.messages = make([]*app.Message, len(records))
	for i, entry := range records {
		h.messages[i] = entry.message
	}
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

// The last rendered projection still owns the old leading messages when
// streaming trims the live tail. Pin that window only for a reader above
// the bottom. Returning to the tail resumes the ordinary live projection.
func (s *session) preserveReadingWindow(leading *app.Message) {
	if !s.State.DisplayTrimmed || s.history.messages != nil || s.readingContext == nil || s.restoreOffset || s.list.AtEnd() || len(s.projectionKeys) == 0 {
		return
	}
	if s.projectionKeys[0].message != leading {
		return
	}
	records := make([]historyRecord, len(s.projectionKeys))
	for i, key := range s.projectionKeys {
		records[i].message = key.message
	}
	first, _ := s.list.Visible()
	if first < 0 || first >= len(s.projectedRows) {
		return
	}
	anchor := historyIdentity(s.projectedRows[first].message)
	target := slices.IndexFunc(records, func(entry historyRecord) bool { return historyIdentity(entry.message) == anchor })
	if target < 0 {
		return
	}
	kept, _, _ := limitHistoryWindow(records, s.historyWindowRows(records), anchor, target, true)
	s.history.setRecords(kept)
}

func (s *session) clearConversationHistory() {
	s.cancelHistoryLoad()
	if s.history.messages != nil {
		s.projectionKeys = nil
	}
	s.history = conversationHistory{request: s.history.request}
	s.historyAtTop = false
}

func (s *session) cancelHistoryLoad() {
	if s.history.cancel != nil {
		s.history.cancel()
		s.history.cancel = nil
	}
	s.historyLoading = false
	s.history.jumping = false
	s.history.request++
}

func (s *session) scrollToLatest() {
	s.clearConversationHistory()
	// Visible still describes the previous window until the next layout.
	// Its top edge must not restart an older-page request on the live tail.
	s.history.positioned = true
	s.returnLatest = false
	s.destination = ""
	s.restoreOffset = false
	s.list.ScrollToEnd()
	if s.readingContext != nil {
		s.readingContext.Invalidate()
	}
}

func (s *session) scrollToInteraction(request *app.Interaction) {
	s.cancelHistoryLoad()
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
	a.application().scrollSaveAfter = time.Now().Add(250 * time.Millisecond)
	s := a.session
	if s.history.jumping {
		s.cancelHistoryLoad()
	}
	s.history.positioned = false
	first, last := s.list.Visible()
	if event.DY < 0 {
		atTop := s.scroll.Y <= 1
		// Start reading before the gesture can hit the clamp, even when
		// many short rows fit on screen. The scroll offset is in DIPs.
		nearTop := last >= first && first <= 2
		if !nearTop && s.hasOlderHistory() && s.readingContext != nil {
			height := s.list.Handle.Bounds(s.readingContext).H
			nearTop = s.scroll.Y <= 2*height
		}
		if s.hasOlderHistory() && (atTop || nearTop) {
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
	// A short destination page may already fit the viewport. Only user
	// scrolling should advance past a just-requested destination.
	if s.history.positioned {
		if !atEnd || s.history.messages == nil {
			s.history.positioned = false
		}
		return
	}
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
	ctx      context.Context
	backend  historyBackend
	thread   string
	cwd      string
	prepare  func(*agent.TurnsPage)
	timings  map[string]app.TurnTiming
	expanded map[string]bool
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
	return nil, nil, nil, 0, errHistoryBoundary
}

// Count the same folded processes, command groups and change cards as the
// conversation. Keep complete turns together unless one alone exceeds a page.
func historyBatch(messages []*app.Message, ref *historyPageRef, older bool, expanded map[string]bool) []historyRecord {
	// Apply the byte cap first. A partial turn without its question can
	// expose rows that are normally hidden by the folded process.
	count, size := 0, 0
	for count < len(messages) {
		index := count
		if older {
			index = len(messages) - 1 - count
		}
		cost := messages[index].DisplayBytes()
		if count > 0 && size+cost > historyBatchBytes {
			break
		}
		size += cost
		count++
	}
	start, end := 0, count
	if older {
		start, end = len(messages)-count, len(messages)
	}
	window := session{State: app.State{Messages: messages[start:end]}, expandedProcesses: expanded}
	rows := app.GroupMessages(window.visibleConversationMessages())
	if len(rows) > historyBatchRows {
		budget := app.NewRowBudget(rows)
		for budget.Count > historyBatchRows {
			if older {
				budget.Drop(messages[start])
				start++
			} else {
				end--
				budget.Drop(messages[end])
			}
		}
	}
	// A cut through a folded turn would show its tools until the next
	// prepend brings in the question. Defer that turn if another fits.
	if start > 0 && messages[start].TurnID != "" && messages[start].TurnID == messages[start-1].TurnID {
		turn := messages[start].TurnID
		if offset := slices.IndexFunc(messages[start:end], func(m *app.Message) bool { return m.TurnID != turn }); offset > 0 {
			start += offset
		}
	}
	if end < len(messages) && messages[end].TurnID != "" && messages[end].TurnID == messages[end-1].TurnID {
		if offset := slices.IndexFunc(messages[start:end], func(m *app.Message) bool { return m.TurnID == messages[end].TurnID }); offset > 0 {
			end = start + offset
		}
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
	state := app.State{Messages: messages}
	state.RestoreTimings(r.timings)
	records := historyBatch(messages, ref, older, r.expanded)
	// Once the whole prefix is consumed, continue with its native cursor.
	// A failed direct read still falls back to locating the boundary by ID.
	if older && len(records) == len(messages) {
		records[0].olderPage = next
	}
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
			if older {
				direct = s.history.records[index].olderPage
			}
		}
	}
	if older && s.history.messages == nil && !s.State.DisplayTrimmed && s.historyCursor != nil {
		direct = &historyPageRef{cursor: s.historyCursor, newer: &historyPageRef{}}
	}
	if older && edge == "" && direct == nil {
		direct = &historyPageRef{}
	}
	var liveEdge *app.Message
	var cached recentHistoryPage
	if older && s.history.messages == nil && len(messages) > 0 {
		liveEdge = messages[0]
		if s.recentPage.edge == liveEdge && maps.Equal(s.recentPage.expanded, s.expandedProcesses) {
			cached = s.recentPage
		} else {
			s.recentPage = recentHistoryPage{}
		}
	}
	if !older {
		if index := historyIndex(s.State.Messages, edge); index >= 0 {
			live := s.State.Messages[index+1:]
			if len(live) > 0 {
				records := historyBatch(live, nil, false, s.expandedProcesses)
				a.installHistoryBatch(records, len(records) == len(live), false)
				return
			}
			s.history.newerEnd = true
		}
		if s.history.newerEnd {
			if s.list.AtEnd() {
				s.scrollToLatest()
			}
			return
		}
	}
	bound := a.forSession(s)
	bound.requestHistory(backend, false, func(reader historyReader) (func(), error) {
		// Anchor after the input handler has applied this scroll delta.
		if cached.edge != nil {
			return func() { bound.installHistoryBatch(slices.Clone(cached.records), cached.end, true) }, nil
		}
		records, end, err := reader.adjacent(edge, hint, direct, older)
		if errors.Is(err, errHistoryBoundary) {
			return func() {
				s.restoreOffset = false
				if older {
					s.history.olderEnd = true
				} else {
					s.history.newerEnd = true
				}
				s.historyAtTop, s.history.atBottom = older, !older
			}, nil
		}
		return func() {
			if liveEdge != nil && len(records) > 0 && records[0].message.DisplayBytes() <= historyBatchBytes {
				s.recentPage = recentHistoryPage{edge: liveEdge, records: slices.Clone(records), expanded: reader.expanded, end: end}
			}
			bound.installHistoryBatch(records, end, older)
		}, err
	})
}

// Paging and direct jumps share a single cancellable request per session.
// The worker returns an installation closure that runs only on the UI thread.
func (a *App) requestHistory(backend historyBackend, jump bool, read func(historyReader) (func(), error)) {
	s := a.session
	s.history.request++
	ctx, cancel := agent.RequestContext()
	s.historyLoading, s.history.cancel, s.history.jumping = true, cancel, jump
	request, epoch := s.history.request, s.recoveryEpoch
	bound := a.forSession(s)
	reader := historyReader{ctx: ctx, backend: continuedHistory{backend, slices.Clone(s.saved.HistorySources)}, thread: s.State.ThreadID, cwd: s.State.Cwd, prepare: bound.prepareHistoryPage}
	reader.timings = maps.Clone(s.saved.TurnTimings)
	reader.expanded = maps.Clone(s.expandedProcesses)
	go func() {
		defer cancel()
		install, err := read(reader)
		bound.update(func() {
			if s.history.request != request {
				return
			}
			s.historyLoading, s.history.cancel, s.history.jumping = false, nil, false
			if s.recoveryEpoch != epoch || s.State.ThreadID != reader.thread {
				return
			}
			if err != nil {
				s.State.Error = historyLoadError + err.Error()
				s.restoreOffset = false
				return
			}
			if strings.HasPrefix(s.State.Error, historyLoadError) {
				s.State.Error = ""
			}
			install()
		})
	}()
}

func (a *App) installHistoryBatch(records []historyRecord, end, older bool) {
	s := a.session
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
		position := s.readingPosition()
		anchor := position.id
		if seeking {
			anchor = s.saved.Anchor
		}
		var merged []historyRecord
		if older {
			merged = slices.Concat(records, current)
		} else {
			merged = slices.Concat(current, records)
		}
		incoming := len(current)
		if older {
			incoming = len(records) - 1
		}
		rows := s.historyWindowRows(merged)
		kept, dropOlder, dropNewer := merged, false, false
		// The live tail remains resident in State. Sharing it with the
		// adjacent page costs only pointers, so avoid evicting it and
		// immediately paging back when the reader reverses direction.
		if !older || s.history.messages != nil || len(rows) > app.MaxMessages {
			kept, dropOlder, dropNewer = limitHistoryWindow(merged, rows, anchor, incoming, older)
		}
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
		s.history.setRecords(kept)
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
			} else if position.measured {
				// A prepended tool can change a group's first ID. Resolve the
				// old anchor through the group's members and place it in this
				// layout, including any change to its leading spacing.
				rows := s.conversationRows()
				if index := conversationRowIndex(rows, anchor); index >= 0 {
					s.list.AnchorRow(index, position.inset+conversationSpacing(rows, index)-position.gap)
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
	if len(records) > 0 && s.readingContext != nil {
		// The viewport can be clamped at an edge while a page arrives.
		// Schedule layout even if the next wheel event cannot move it.
		s.readingContext.Invalidate()
	}
}

func (s *session) historyWindowRows(records []historyRecord) []app.DisplayRow {
	// Use an independent projection: calculating the merged window must not
	// replace the current list's rows or its saved reading anchor.
	window := session{expandedProcesses: s.expandedProcesses, processProgress: s.processProgress}
	for _, entry := range records {
		window.State.Messages = append(window.State.Messages, entry.message)
	}
	return app.GroupMessages(window.visibleConversationMessages())
}

func limitHistoryWindow(records []historyRecord, rows []app.DisplayRow, anchorID string, incoming int, older bool) (kept []historyRecord, dropOlder, dropNewer bool) {
	start, end, size, anchor := 0, len(records), 0, -1
	// Tool groups can contain hundreds of raw records while occupying one
	// row. Budget the rows the reader sees, keeping the byte limit on every
	// retained record so collapsed tools cannot grow memory without bound.
	budget := app.NewRowBudget(rows)
	drop := func(message *app.Message) {
		size -= message.DisplayBytes()
		budget.Drop(message)
	}
	for index, entry := range records {
		size += entry.message.DisplayBytes()
		if entry.message.ID == anchorID || historyIdentity(entry.message) == anchorID {
			anchor = index
		}
	}
	for end-start > 1 && (budget.Count > app.MaxMessages || size > app.MaxDisplayBytes) {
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

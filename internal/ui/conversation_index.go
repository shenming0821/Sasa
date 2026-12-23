package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

// Only excerpts and native locations survive a scan. In particular the index
// must never retain a page's tool output, attachment data or full replies.
type conversationIndex struct {
	entries []conversationEntry
	matches []sessionMatch
	query   string
	ready   bool
	cancel  context.CancelFunc
	pending <-chan indexResult
	retry   time.Time
}

type indexResult struct {
	entries []conversationEntry
	matches []sessionMatch
	err     error
}

func (idx *conversationIndex) invalidate() {
	if idx.cancel != nil {
		idx.cancel()
	}
	idx.cancel, idx.pending = nil, nil
	idx.retry = time.Time{}
	idx.ready = false
}

func (s *session) resetConversationIndex() {
	s.recentPage = recentHistoryPage{}
	s.index.invalidate()
	s.index = conversationIndex{}
	s.find.cachedIndex, s.find.cachedRows, s.find.matches = nil, nil, nil
	s.projectionKeys = nil
}

func prepareIndexPage(page *agent.TurnsPage) {
	turns := slices.Clone(page.Data)
	slices.Reverse(turns)
	for i, turn := range turns {
		turns[i].Items = nil
		turns[i].TaskList = nil
		for _, raw := range turn.Items {
			var header struct{ Type string }
			if json.Unmarshal(raw, &header) == nil && (header.Type == "userMessage" || header.Type == "agentMessage" || header.Type == "plan") {
				turns[i].Items = append(turns[i].Items, raw)
			}
		}
	}
	page.Data = turns
}

func indexPage(messages []*app.Message, ref *historyPageRef, query string) indexResult {
	var result indexResult
	for _, m := range messages {
		if m.Role == "user" {
			title := conversationEntry{user: m}.title()
			result.entries = append(result.entries, conversationEntry{row: -1, page: ref, user: &app.Message{ID: historyIdentity(m), TurnID: m.TurnID, Role: "user", Text: title}})
		} else if m.Role == "assistant" && !m.ContextCompaction && m.Text != "" && len(result.entries) > 0 {
			entry := &result.entries[len(result.entries)-1]
			if entry.user.TurnID == m.TurnID {
				entry.reply = &app.Message{ID: m.ID, Role: "assistant", Text: conversationExcerpt(m.Text, 260)}
			}
		}
	}
	if query != "" {
		result.matches = indexedMatches(messages, ref, query)
	}
	return result
}

func indexedMatches(messages []*app.Message, ref *historyPageRef, query string) []sessionMatch {
	hits := sessionFindMatches(messages, query)
	for i := range hits {
		hits[i].row = -1
		hits[i].page = ref
	}
	if hits == nil {
		return []sessionMatch{}
	}
	return hits
}

// Completed turns append to native history. Stop refreshing at the first
// overlap with a previous complete scan. Edits and recovery reset the index.
func (r historyReader) scan(query string, previous []conversationEntry) indexResult {
	var pages []indexResult
	seen := map[string]bool{}
	var result indexResult
	for ref := (&historyPageRef{}); ref != nil; {
		if ref.cursor != nil {
			if seen[*ref.cursor] {
				result.err = fmt.Errorf("原生历史分页游标重复")
				break
			}
			seen[*ref.cursor] = true
		}
		ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
		reader := r
		reader.ctx = ctx
		messages, next, err := reader.page(ref)
		cancel()
		if err != nil {
			result.err = err
			break
		}
		page := indexPage(messages, ref, query)
		pages = append(pages, page)
		if query == "" && len(previous) > 0 && len(page.entries) > 0 {
			if overlap := navigationIndex(previous, page.entries[0].user.ID); overlap >= 0 {
				result.entries = slices.Clone(previous[:overlap])
				break
			}
		}
		ref = next
	}
	for i := len(pages) - 1; i >= 0; i-- {
		result.entries = append(result.entries, pages[i].entries...)
		result.matches = append(result.matches, pages[i].matches...)
	}
	return result
}

// The UI consumes only its current channel. Closing a session, replacing a
// thread or typing another query detaches every outstanding result.
func (a *App) refreshConversationIndex(c *native.Context) {
	s := a.session
	if s.recovering || !s.loaded || s.releasing || s.State.ThreadID == "" {
		return
	}
	idx := &s.index
	query := ""
	if s.find.open {
		query = s.find.query
	}
	if idx.query != query {
		if s.history.jumping {
			s.cancelHistoryLoad()
		}
		if idx.cancel != nil {
			idx.cancel()
		}
		idx.cancel, idx.pending, idx.matches = nil, nil, nil
		idx.query = query
		idx.retry = time.Time{}
	}
	if !s.State.DisplayTrimmed && s.historyCursor == nil && s.history.messages == nil {
		// A short conversation already has all text locally, including
		// intermediate replies hidden inside completed processes.
		if query != "" && idx.matches == nil {
			idx.matches = indexedMatches(s.State.Messages, nil, query)
		}
		return
	}
	if idx.pending != nil {
		select {
		case result := <-idx.pending:
			idx.cancel()
			idx.pending, idx.cancel = nil, nil
			if result.err != nil {
				if len(result.entries) > len(idx.entries) {
					idx.entries = result.entries
					idx.ready = false
					s.projectionKeys = nil
				}
				idx.retry = time.Now().Add(5 * time.Second)
				c.After(5 * time.Second)
			} else {
				idx.entries, idx.matches = result.entries, result.matches
				idx.ready = true
				if query != "" && idx.matches == nil {
					idx.matches = []sessionMatch{}
				}
				s.projectionKeys = nil
			}
		default:
			if a.win == nil {
				c.After(50 * time.Millisecond)
			}
			return
		}
	}
	if idx.ready && (query == "" || idx.matches != nil) || time.Now().Before(idx.retry) {
		return
	}
	backend, ok := a.sessionBackend().(historyBackend)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	reader := historyReader{ctx: ctx, thread: s.State.ThreadID, cwd: s.State.Cwd, backend: continuedHistory{backend, slices.Clone(s.saved.HistorySources)}, prepare: prepareIndexPage}
	results := make(chan indexResult, 1)
	idx.pending, idx.cancel = results, cancel
	win := a.win
	previous := idx.entries
	if !idx.retry.IsZero() {
		previous = nil
	}
	idx.retry = time.Time{}
	go func() {
		defer cancel()
		if query != "" {
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
		result := reader.scan(query, previous)
		if ctx.Err() != nil {
			return
		}
		results <- result
		if win != nil {
			win.Update(func() {})
		}
	}()
	c.After(50 * time.Millisecond)
}

func (s *session) indexedEntries(rows []conversationRow) []conversationEntry {
	local := conversationEntries(rows)
	if len(s.index.entries) == 0 {
		return local
	}
	entries := slices.Clone(s.index.entries)
	positions := make(map[string]int, len(entries))
	for i, entry := range entries {
		positions[entry.user.ID] = i
	}
	for _, entry := range local {
		id := historyIdentity(entry.user)
		if i, ok := positions[id]; ok {
			entry.page = entries[i].page
			if entry.reply == nil {
				entry.reply = entries[i].reply
			}
			entries[i] = entry
		} else {
			positions[id] = len(entries)
			entries = append(entries, entry)
		}
	}
	if s.history.messages != nil {
		for _, m := range s.State.Messages {
			if m.Role != "user" {
				continue
			}
			if _, ok := positions[historyIdentity(m)]; !ok {
				entries = append(entries, conversationEntry{row: -1, user: m})
			}
		}
	}
	return entries
}

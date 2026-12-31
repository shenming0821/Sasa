package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/peer"
)

type historyBackend = agent.HistoryBackend

type historyMetaReader interface {
	ReadThreadMeta(context.Context, string) (agent.ThreadMeta, error)
}

const recentHistoryTurns = 10

func (a *App) recoverSession(s *session) {
	a.loadSessionHistory(s, nil)
}

// A fork already belongs to this transport. Read its returned state directly,
// preserving the fork's deferred goal instead of resuming it a second time.
func (a *App) loadSessionHistory(s *session, fork *agent.ResumedThread) {
	backend, ok := a.forSession(s).sessionBackend().(historyBackend)
	if !ok || s.State.Disconnected || s.recovering || s.releasing || s.forking || s.editPreparing || s.editSending || s.State.ThreadID == "" {
		return
	}
	if s.loaded && (!s.recoveryBlocked || s.writerOccupied) {
		s.saved = cloneSessionRecord(s.snapshotFields())
	}
	bound := a.forSession(s)
	rechecking := s.loaded && s.recoveryBlocked
	if rechecking {
		s.State.Notice = "正在核验原生会话…"
	}
	s.recovering, s.recoveryBlocked = true, true
	s.confirmableTurnID = ""
	s.cancelHistoryLoad()
	s.resetConversationIndex()
	s.historyOverflow = false
	s.State.Phase, s.State.Error = "正在核验原生历史", ""
	s.recoveryEpoch++
	epoch, threadID := s.recoveryEpoch, s.State.ThreadID
	kind := s.kind.Normalized()
	sources := slices.Clone(s.saved.HistorySources)
	link := a.ensurePeer(s)
	go func() {
		ctx, cancel := agent.RequestContext()
		ctx = peer.WithConnection(ctx, link)
		defer cancel()
		var resumed agent.ResumedThread
		var err error
		if fork != nil {
			resumed = *fork
		} else {
			resumed, err = backend.ResumeThread(ctx, threadID)
		}
		occupied := agent.IsActiveWriter(err, threadID)
		missingRollout := kind == agent.Codex && agent.IsMissingRollout(err, threadID)
		activeID := threadID
		if missingRollout {
			if writer, ok := backend.(interface {
				ContinueHistory(context.Context, string, []string) (agent.ResumedThread, error)
			}); ok {
				chain := append(slices.Clone(sources), threadID)
				resumed, err = writer.ContinueHistory(ctx, threadID, chain)
				if err == nil {
					activeID = resumed.ThreadMeta.ID
					if activeID != threadID {
						sources = chain
					}
					missingRollout = false
				}
			}
		}
		if occupied || missingRollout {
			if reader, ok := backend.(historyMetaReader); ok {
				resumed.ThreadMeta, err = reader.ReadThreadMeta(ctx, threadID)
				resumed.Cwd = resumed.ThreadMeta.Cwd
			}
		}
		var page agent.TurnsPage
		var state app.State
		var unfinished bool
		var projectErr error
		if err == nil {
			page, err = (continuedHistory{backend, sources}).ListTurns(ctx, activeID, nil)
			if err == nil {
				if missingRollout {
					page.ReadOnly = true
				}
				bound.prepareHistoryPage(&page)
				state, unfinished, projectErr = app.History(resumed.Cwd, activeID, page.Data)
				limitRecentHistory(&state, page.Data)
			}
		}
		bound.update(func() {
			if s.recoveryEpoch != epoch {
				return
			}
			s.recovering = false
			if rechecking {
				s.State.Notice = ""
			}
			defer func() {
				root := a.application()
				if !s.reachable() || !s.loaded {
					for _, job := range slices.Clone(s.peer.queue) {
						root.finishPeer(job, "failed", "restore_failed", "")
					}
					return
				}
				root.drainPeer(s)
			}()
			s.writerOccupied = occupied
			if err != nil {
				if occupied {
					s.State.Error, s.State.Phase = "历史暂时无法读取："+err.Error(), "已在另一个应用中打开"
				} else {
					s.State.Error, s.State.Phase = "恢复失败，可重试核验："+err.Error(), "恢复失败"
				}
				s.recoveryEvents, s.recoveryBytes = nil, 0
				return
			}
			if resumed.ThreadMeta.ID != activeID || activeID == "" || resumed.Cwd == "" || activeID != threadID && resumed.Cwd != s.State.Cwd {
				s.State.Error = "原生恢复的会话标识或目录不完整，请核验记录。"
				return
			}
			if projectErr != nil {
				s.State.Error = "历史投影失败：" + projectErr.Error()
				return
			}
			if activeID != threadID {
				previous := s.saved
				s.saved.ReplacedThreads = append(slices.Clone(s.saved.ReplacedThreads), threadID)
				s.saved.HistorySources = sources
				s.saved.Active, s.saved.TurnID = false, ""
				s.State.ThreadID = activeID
				if err := bound.persist(); err != nil {
					s.saved, s.State.ThreadID = previous, threadID
					s.State.Error = "保存恢复的会话失败：" + err.Error()
					return
				}
			}
			state.Agent = s.kind.Normalized()
			state.RestoreTimings(s.saved.TurnTimings)
			state.Draft = s.State.Draft
			state.DraftImages = slices.Clone(s.State.DraftImages)
			if s.saved.Title == "" || s.saved.Title == "新会话" {
				s.saved.Title = resumed.ThreadMeta.Preview
			}
			state.Model, state.Policy, state.Sandbox = resumed.Model, string(resumed.Policy), string(resumed.Sandbox)
			state.RuntimeVersion = resumed.RuntimeVersion
			if s.selectedMode == "" && resumed.CollaborationMode != nil && resumed.CollaborationMode.Mode.Valid() {
				s.selectedMode = resumed.CollaborationMode.Mode
			}
			s.clearConversationHistory()
			if len(s.startupMessages) > 0 {
				s.startupMessages = nil
				s.rows, s.readingContext = nil, nil
				s.list, s.scroll = native.ListState{}, native.ScrollState{}
			}
			s.State, s.loaded, s.historyCursor = state, true, page.NextCursor
			if activeID != threadID {
				bound.recordThreadHistory()
			}
			s.historyReadOnly = page.ReadOnly
			s.releasedThread = ""
			s.idleReleaseAt = time.Time{}
			for _, m := range s.State.Messages {
				if m.Tool != nil {
					m.Tool.Expanded = s.saved.Expanded[m.ID]
				}
			}
			if s.historyReadOnly {
				s.writerOccupied, s.reviewRequired = false, false
				s.State.Phase = "历史只读"
				s.State.Notice = "Codex 原始会话文件缺失，已显示数据库中保留的对话。"
				s.recoveryEvents, s.recoveryBytes = nil, 0
				s.restoreReading()
				return
			}
			bound.settleInputs()
			bound.restorePendingMessages()
			if err := bound.settleInputsFromHistory(page.Data); err != nil {
				s.State.Incomplete = true
				s.State.Notice = "追加消息尚未完成核验：" + err.Error()
			}
			bound.restoreMessageEdit()
			// On a new transport an active/unfinished snapshot is evidence to
			// investigate, not authority to replay a turn or revive an approval.
			// Older versions also persisted a blocked history read as an active
			// submission. Clear that flag only for a verified late reply tied to
			// a user turn the UI already recorded as finished.
			if parent := resumed.BackgroundParentTurnID; parent != "" && kind == agent.Claude &&
				s.saved.Active && s.saved.TurnID == "" && !s.saved.TurnTimings[parent].Finished.IsZero() &&
				s.saved.Draft == "" && len(s.saved.DraftImages) == 0 && len(s.saved.PendingInputs) == 0 &&
				!unfinished && !occupied && !s.historyOverflow && resumed.ThreadMeta.Status.Type == "idle" {
				s.saved.Active = false
			}
			s.reviewRequired = s.saved.Active && s.saved.TurnID == ""
			unconfirmed := false
			if s.saved.Active && s.saved.TurnID != "" {
				unconfirmed = true
				for _, turn := range page.Data {
					if turn.ID == s.saved.TurnID {
						unconfirmed = false
					}
				}
			}
			s.recoveryBlocked = unfinished || resumed.ThreadMeta.Status.Type != "idle" ||
				s.historyOverflow || unconfirmed || s.reviewRequired || occupied
			if s.recoveryBlocked {
				s.State.Phase = "旧任务待核验"
				s.State.Notice = "已恢复历史，旧任务尚未确认结束，暂时无法发送。"
				s.confirmableTurnID = resumed.ConfirmableTurnID
				if s.confirmableTurnID != "" && (s.reviewRequired || s.historyOverflow || unconfirmed || occupied || s.writerOccupied) {
					s.confirmableTurnID = ""
				}
				if s.confirmableTurnID != "" {
					s.State.Notice = "最后一条工具调用未返回结果，执行结果未知。请先检查该操作是否已生效，确认中断后可继续发送（不会重发上次请求）。"
					if rechecking {
						s.State.Notice = "核验完成：最后一条工具调用仍未返回结果。请确认其是否已生效后点击“确认中断并继续”，或稍后重新核验。"
					}
				} else if rechecking {
					s.State.Notice = "核验完成，旧任务仍未确认结束。请稍后重新核验。"
				}
			}
			if s.reviewRequired && !unfinished && resumed.ThreadMeta.Status.Type == "idle" {
				s.State.Notice = "上次发送未取得任务 ID，结果不能自动确认。请检查已恢复历史，确认后再继续；不会自动重发。"
			} else {
				s.reviewRequired = false
			}
			events := s.recoveryEvents
			s.recoveryEvents, s.recoveryBytes = nil, 0
			if occupied {
				s.State.Phase, s.State.Notice = "已在另一个应用中打开", ""
				s.restoreReading()
				if s.restoreOffset && !s.hasSavedAnchor() && s.hasOlderHistory() {
					bound.loadOlder()
				}
				return
			}
			var controls []agent.Event
			for _, e := range events {
				switch e.Method {
				case "item/agentMessage/delta", "item/plan/delta", "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
					// A page may already contain a buffered delta. Keep control
					// events and reconcile authoritative items instead of doubling text.
					s.State.NeedsSnapshot, s.State.Incomplete = true, true
				default:
					controls = append(controls, e)
				}
			}
			bound.applySessionBatch(controls)
			if s.open && !s.recoveryBlocked && s.kind == agent.Claude && a.application().endpoint != nil {
				a.application().startSide(s)
			}
			s.restoreReading()
			if s.restoreOffset && !s.hasSavedAnchor() && s.hasOlderHistory() {
				bound.loadOlder()
			}
		})
	}()
}

func (a *App) confirmInterruptedTurn(s *session) {
	bound := a.forSession(s)
	confirmer, ok := bound.sessionBackend().(agent.InterruptedTurnConfirmer)
	if !ok || !s.recoveryBlocked || s.recovering || s.releasing || s.writerOccupied || s.confirmableTurnID == "" {
		return
	}
	threadID, turnID := s.State.ThreadID, s.confirmableTurnID
	if threadID == "" {
		return
	}
	s.confirmableTurnID = ""
	s.recovering, s.recoveryBlocked = true, true
	s.cancelHistoryLoad()
	s.State.Notice = "正在确认旧任务中断…"
	s.State.Error = ""
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		_, err := confirmer.ConfirmInterruptedTurn(ctx, threadID, turnID)
		bound.update(func() {
			if s.State.ThreadID != threadID {
				return
			}
			s.recovering = false
			if err != nil {
				s.recoveryBlocked = true
				s.State.Phase = "旧任务待核验"
				s.State.Notice = "确认中断失败：" + err.Error()
				return
			}
			finishedAt := time.Now()
			s.recoveryBlocked, s.reviewRequired = false, false
			s.saved.Active = false
			timings := maps.Clone(s.saved.TurnTimings)
			if timing, exists := timings[turnID]; exists && timing.Finished.IsZero() {
				timing.Finished = finishedAt
				timings[turnID] = timing
				s.saved.TurnTimings = timings
			}
			for _, m := range s.State.Messages {
				if m.TurnID == turnID && m.Timing != nil && m.Timing.Finished.IsZero() {
					m.Timing.Finished = finishedAt
				}
			}
			if err := a.persist(); err != nil {
				s.State.Error = "中断状态已确认，但保存会话状态失败：" + err.Error()
			}
			a.loadSessionHistory(s, nil)
		})
	}()
}

func limitRecentHistory(state *app.State, turns []agent.HistoryTurn) {
	olderTurns := len(turns) - recentHistoryTurns
	if olderTurns <= 0 {
		return
	}
	older := make(map[string]bool, olderTurns)
	for _, turn := range turns[:olderTurns] {
		older[turn.ID] = true
	}
	start := slices.IndexFunc(state.Messages, func(message *app.Message) bool {
		return !older[message.TurnID]
	})
	if start > 0 {
		state.Messages = slices.Clone(state.Messages[start:])
		state.DisplayTrimmed = true
	}
}

func (s *session) restoreReading() {
	s.restoreOffset = false
	if s.saved.AtEnd || s.saved.Anchor == "" {
		s.list.ScrollToEnd()
		return
	}
	var question *app.Message
	for _, message := range s.conversationMessages() {
		if message.Role == "user" {
			question = message
		}
		if message.ID == s.saved.Anchor || historyIdentity(message) == s.saved.Anchor {
			if question != nil && question.Timing != nil && !question.Timing.Finished.IsZero() && !s.expandedProcesses[question.ID] {
				visible := false
				for _, row := range s.conversationRows() {
					visible = visible || row.message.ID == message.ID
				}
				if !visible {
					s.saved.Anchor, s.saved.AnchorOffset = question.ID, 0
				}
			}
			break
		}
	}
	rows := s.conversationRows()
	if i := conversationRowIndex(rows, s.saved.Anchor); i >= 0 {
		message := rows[i].message
		if message.ID != s.saved.Anchor && historyIdentity(message) != s.saved.Anchor {
			s.saved.Anchor, s.saved.AnchorOffset = historyIdentity(message), 0
		}
		s.list.ScrollTo(i, native.Start)
		s.restoreOffset = true
		return
	}
	// A saved anchor can be on an older native page. Keep its identity while
	// paging backwards, so recovery never silently substitutes the latest row.
	s.restoreOffset = s.hasOlderHistory()
	s.list.ScrollTo(0, native.Start)
}

func (s *session) hasSavedAnchor() bool {
	return s.saved.Anchor != "" && historyIndex(s.conversationMessages(), s.saved.Anchor) >= 0
}

func (s *session) restoreRowOffset(c *native.Context) {
	s.readingContext = c
	if !s.restoreOffset {
		return
	}
	handle := s.rows[s.saved.Anchor]
	if handle == nil {
		messages := s.displayMessages()
		if index := historyIndex(messages, s.saved.Anchor); index >= 0 {
			handle = s.rows[messages[index].ID]
		}
	}
	if handle != nil {
		list, row := s.list.Handle.Bounds(c), handle.Bounds(c)
		if list.H > 0 && row.H > 0 {
			offset := s.saved.AnchorOffset
			if len(s.startupMessages) > 0 {
				offset = min(offset, max(0, row.H-1))
			}
			s.scroll.Y += offset - (list.Y - row.Y)
			s.restoreOffset = false
		}
	}
	c.Invalidate()
}

type threadSource struct {
	cursor *string
	loaded bool
}

// threadList is the merged native session catalog, shared by every session.
// Switching the selected session or workspace only refilters it; it is never
// cleared or reloaded on selection changes.
type threadList struct {
	threads       []agent.ThreadMeta
	sources       map[backendKey]threadSource
	cursor        *string
	loading       bool
	reload        bool
	headPending   bool
	layoutPending bool
	err           string
}

func (a *App) threadSourceKey(thread agent.ThreadMeta) backendKey {
	if thread.Agent == "" {
		return backendKey{kind: agent.Codex}
	}
	return backendKey{kind: thread.Agent.Normalized(), runtime: thread.Runtime}
}

func (a *App) threadBackends() map[backendKey]historyBackend {
	root := a.application()
	backends := make(map[backendKey]historyBackend)
	if backend, ok := root.backend.(historyBackend); ok {
		backends[backendKey{kind: agent.Codex}] = backend
	}
	for source, backend := range root.backends {
		if history, ok := backend.(historyBackend); ok {
			backends[source] = history
		}
	}
	return backends
}

func (a *App) indexedCodexThreads() []string {
	var ids []string
	for _, s := range a.sessions {
		if s.kind.Normalized() == agent.Codex && s.runtimeKey == "" && s.State.ThreadID != "" {
			ids = append(ids, s.State.ThreadID)
		}
	}
	return ids
}

func listHistoryPage(ctx context.Context, backend historyBackend, cursor *string, indexed []string) (agent.ThreadsPage, error) {
	page, err := backend.ListThreads(ctx, cursor)
	if err != nil || cursor != nil || len(indexed) == 0 {
		return page, err
	}
	if reader, ok := backend.(interface {
		MissingHistoryThreads(context.Context, []string) ([]agent.ThreadMeta, error)
	}); ok {
		if recovered, err := reader.MissingHistoryThreads(ctx, indexed); err == nil {
			for _, thread := range recovered {
				// A file can be restored between the two reads.
				if !slices.ContainsFunc(page.Data, func(native agent.ThreadMeta) bool { return native.ID == thread.ID }) {
					page.Data = append(page.Data, thread)
				}
			}
		}
	}
	return page, nil
}

func sortThreadSources(sources []backendKey) {
	sort.Slice(sources, func(first, second int) bool {
		if sources[first].kind != sources[second].kind {
			return sources[first].kind < sources[second].kind
		}
		return sources[first].runtime < sources[second].runtime
	})
}

// openThreadList runs when the history panel becomes visible. An unread list
// loads its first page; afterwards only the head page is refreshed so new
// threads appear without discarding the loaded tail.
func (a *App) openThreadList() {
	if len(a.application().threadList.sources) == 0 {
		a.loadThreadList()
		return
	}
	a.refreshThreadHead()
}

func (a *App) loadThreadList() {
	a = a.application()
	tl := &a.threadList
	if tl.loading {
		return
	}
	backends := a.threadBackends()
	missingSource := false
	for source := range backends {
		if _, exists := tl.sources[source]; !exists {
			missingSource = true
		}
	}
	if !missingSource && (len(tl.sources) > 0 || len(backends) <= 1 && len(tl.threads) > 0) && tl.cursor == nil && tl.err == "" {
		return
	}
	sources := make([]backendKey, 0, len(backends))
	for source := range backends {
		if state := tl.sources[source]; !state.loaded || state.cursor != nil {
			sources = append(sources, source)
		}
	}
	if len(sources) == 0 {
		return
	}
	sortThreadSources(sources)
	tl.loading, tl.err = true, ""
	legacyCursor := len(tl.sources) == 0
	if tl.sources == nil {
		tl.sources = make(map[backendKey]threadSource)
	}
	remaining := len(sources)
	failures := make(map[backendKey]error)
	indexed := a.indexedCodexThreads()
	for _, source := range sources {
		state := tl.sources[source]
		var candidates []string
		if source == (backendKey{kind: agent.Codex}) {
			candidates = indexed
			if legacyCursor {
				state.cursor = tl.cursor
			}
		}
		go func() {
			ctx, cancel := agent.RequestContext()
			page, err := listHistoryPage(ctx, backends[source], state.cursor, candidates)
			cancel()
			a.update(func() {
				if err != nil {
					failures[source] = err
				} else {
					state = threadSource{cursor: page.NextCursor, loaded: true}
					a.mergeThreadPage(source, page.Data)
					tl.layoutPending = true
				}
				tl.sources[source] = state
				remaining--
				if remaining != 0 {
					return
				}
				tl.loading = false
				tl.cursor = nil
				var messages []string
				for _, source := range sources {
					if err := failures[source]; err != nil {
						messages = append(messages, source.kind.String()+"："+err.Error())
					}
					state := tl.sources[source]
					if state.cursor != nil {
						tl.cursor = state.cursor
					} else if !state.loaded && tl.cursor == nil {
						pending := "pending"
						tl.cursor = &pending
					}
				}
				if len(messages) > 0 {
					tl.err = "读取历史失败：" + strings.Join(messages, "；")
				}
				if tl.reload {
					tl.reload = false
					a.loadThreadList()
				} else if tl.headPending {
					a.refreshThreadHead()
				}
			})
		}()
	}
}

func (a *App) mergeThreadPage(source backendKey, incoming []agent.ThreadMeta) {
	tl := &a.threadList
	type threadKey struct {
		backendKey
		id string
	}
	positions := make(map[threadKey]int, len(tl.threads)+len(incoming))
	for i, thread := range tl.threads {
		positions[threadKey{a.threadSourceKey(thread), thread.ID}] = i
	}
	for _, thread := range incoming {
		thread.Agent, thread.Runtime = source.kind, source.runtime
		key := threadKey{source, thread.ID}
		if i, exists := positions[key]; exists {
			tl.threads[i] = thread
		} else {
			positions[key] = len(tl.threads)
			tl.threads = append(tl.threads, thread)
		}
	}
	sortThreadsByActivity(tl.threads)
}

// refreshThreadHead re-reads the first page of each loaded source. New threads
// are prepended in page order, known threads update in place, and pagination
// cursors stay untouched so the visible list never moves.
func (a *App) refreshThreadHead() {
	a = a.application()
	tl := &a.threadList
	if tl.loading {
		tl.headPending = true
		return
	}
	backends := a.threadBackends()
	sources := make([]backendKey, 0, len(tl.sources))
	for source, state := range tl.sources {
		if _, ok := backends[source]; ok && state.loaded {
			sources = append(sources, source)
		}
	}
	if len(sources) == 0 {
		return
	}
	sortThreadSources(sources)
	tl.headPending, tl.loading = false, true
	indexed := a.indexedCodexThreads()
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		var incoming []agent.ThreadMeta
		var failures []string
		for _, source := range sources {
			var candidates []string
			if source == (backendKey{kind: agent.Codex}) {
				candidates = indexed
			}
			page, err := listHistoryPage(ctx, backends[source], nil, candidates)
			if err != nil {
				failures = append(failures, source.kind.String()+"："+err.Error())
				continue
			}
			for _, thread := range page.Data {
				thread.Agent, thread.Runtime = source.kind, source.runtime
				incoming = append(incoming, thread)
			}
		}
		a.update(func() {
			tl.loading = false
			if len(failures) > 0 {
				tl.err = "读取历史失败：" + strings.Join(failures, "；")
				return
			}
			tl.err = ""
			positions := make(map[string]int)
			for i, thread := range tl.threads {
				source := a.threadSourceKey(thread)
				positions[string(source.kind)+"\x00"+source.runtime+"\x00"+thread.ID] = i
			}
			seen := make(map[string]bool)
			var fresh []agent.ThreadMeta
			for _, thread := range incoming {
				source := a.threadSourceKey(thread)
				identity := string(source.kind) + "\x00" + source.runtime + "\x00" + thread.ID
				if i, exists := positions[identity]; exists {
					tl.threads[i] = thread
				} else if !seen[identity] {
					seen[identity] = true
					fresh = append(fresh, thread)
				}
			}
			if len(fresh) > 0 {
				tl.threads = append(fresh, tl.threads...)
				sortThreadsByActivity(tl.threads)
				tl.layoutPending = true
			}
		})
	}()
}

// recordThreadHistory inserts the finished session into the shared catalog
// once the owning source has been read, keeping the newest entry first.
func (a *App) recordThreadHistory() {
	if a.State.ThreadID == "" {
		return
	}
	root := a.application()
	source := backendKey{kind: a.kind.Normalized(), runtime: a.runtimeKey}
	if !root.threadList.sources[source].loaded {
		return
	}
	now := time.Now().UnixMilli()
	thread := agent.ThreadMeta{Agent: source.kind, Runtime: source.runtime, ID: a.State.ThreadID, Cwd: a.State.Cwd, Preview: a.session.title(), Status: agent.ThreadStatus{Type: "notLoaded"}, UpdatedAt: &now}
	threads := []agent.ThreadMeta{thread}
	for _, existing := range root.threadList.threads {
		if existing.ID != thread.ID || a.threadSourceKey(existing) != source {
			threads = append(threads, existing)
		}
	}
	root.threadList.threads = threads
	root.threadList.layoutPending = true
}

func (a *App) historyBrowser(c *native.Context) {
	tl := &a.application().threadList
	w := a.workspace(a.workspaceRoot(a.workspaceCwd()))
	native.Scroll(c).TrackScroll(&w.historyScroll).FillWidth().Grow(1).MinHeight(0).Children(func() {
		native.Column(c).FillWidth().Padding(8).Gap(6).Children(func() {
			count := 0
			for _, thread := range tl.threads {
				sourceKey := a.threadSourceKey(thread)
				if a.threadDeleted(sourceKey.kind, sourceKey.runtime, thread.ID) {
					continue
				}
				if a.historyScope == 0 && filepath.Clean(thread.Cwd) != filepath.Clean(a.workspaceCwd()) {
					continue
				}
				target := a.historySession(thread)
				title := thread.Preview
				if thread.Name != nil && *thread.Name != "" {
					title = *thread.Name
				}
				if target.saved.CustomTitle != "" {
					title = target.saved.CustomTitle
				} else if target.saved.AutoTitle != "" {
					title = target.saved.AutoTitle
				}
				if title == "" {
					title = thread.Cwd
				}
				if !matchesQuery(a.historyQuery, title, thread.Cwd) {
					continue
				}
				count++
				rowKey := string(sourceKey.kind) + "\x00" + sourceKey.runtime + "\x00" + thread.ID
				var stamp time.Time
				if ms := agent.NormalizeUpdatedAtMillis(thread.UpdatedAt); ms != nil {
					stamp = time.UnixMilli(*ms).Local()
				}
				tooltip := sourceKey.kind.String() + " · " + thread.Cwd
				if !stamp.IsZero() {
					tooltip += " · 最后交互 " + stamp.Format("2006-01-02 15:04:05")
				}
				b := treeButton(c.Key(rowKey), "打开历史 "+thread.ID).FillWidth().Padding(12).Tooltip(tooltip)
				b.ContextMenu(a.sessionMenu(target))
				b.Children(func() {
					native.Column(c).FillWidth().Gap(6).Children(func() {
						native.Row(c).FillWidth().Gap(6).AlignItems(native.Center).Children(func() {
							agentIcon(c, sourceKey.kind, 12).Label("历史 Agent " + sourceKey.kind.String())
							native.Text(c, title).FontSize(12).TextColor(c.Theme().Text).SingleLine().Shrink(1).MinWidth(0)
							if !stamp.IsZero() {
								native.Text(c, relativeHistoryTime(stamp)).FontSize(10).TextColor(c.Theme().TextMuted).SingleLine().Shrink(0)
							}
						})
						if a.historyScope != 0 {
							native.Text(c, thread.Cwd).FontSize(10).TextColor(c.Theme().TextMuted).SingleLine().Shrink(1).MinWidth(0)
						}
					})
				})
				if b.Clicked() {
					for _, s := range a.sessions {
						if s.kind.Normalized() == sourceKey.kind && s.runtimeKey == sourceKey.runtime && s.State.ThreadID == thread.ID {
							a.selectSession(s)
							return
						}
					}
					kind, runtime := sourceKey.kind, sourceKey.runtime
					a.newSessionForAgent(thread.Cwd, kind, runtime)
					s := a.session
					s.kind, s.runtimeKey = kind, runtime
					s.State.Agent = kind
					s.State.ThreadID, s.loaded, s.recoveryBlocked = thread.ID, false, true
					s.saved.Title = title
					a.recoverSession(s)
				}
			}
			if count == 0 && !tl.loading && tl.err == "" && tl.cursor == nil {
				native.Text(c, "已加载的历史中没有匹配会话").FontSize(12).TextColor(c.Theme().TextMuted).Padding(12)
			}
			if tl.err != "" {
				native.Text(c, tl.err).FontSize(11).TextColor(c.Theme().Danger)
				if actionButton(c, "重试").Disabled(tl.loading).Clicked() {
					a.loadThreadList()
				}
			}
		})
	})
	// Measure the appended rows before deciding whether another page is needed.
	if tl.layoutPending {
		tl.layoutPending = false
		c.Invalidate()
		return
	}
	if tl.cursor != nil && !tl.loading && tl.err == "" {
		if w.historyScroll.Bounds(c).H == 0 {
			c.Invalidate()
		} else if w.historyScroll.MaxY-w.historyScroll.Y <= 80 {
			a.loadThreadList()
		}
	}
}

// relativeHistoryTime compresses a stamp for the row's trailing corner: times
// inside today stay readable ("14:05"), older rows fall back to dates.
func relativeHistoryTime(stamp time.Time) string {
	now := time.Now()
	if stamp.After(now) {
		return "刚刚"
	}
	if stamp.Year() == now.Year() && stamp.YearDay() == now.YearDay() {
		if elapsed := now.Sub(stamp); elapsed < time.Minute {
			return "刚刚"
		} else if elapsed < time.Hour {
			return fmt.Sprintf("%d 分钟前", int(elapsed.Minutes()))
		}
		return stamp.Format("15:04")
	}
	yesterday := now.AddDate(0, 0, -1)
	if stamp.Year() == yesterday.Year() && stamp.YearDay() == yesterday.YearDay() {
		return "昨天"
	}
	if stamp.Year() == now.Year() {
		return stamp.Format("01-02")
	}
	return stamp.Format("2006-01-02")
}

// sortThreadsByActivity orders the merged catalog newest first; entries
// without a usable timestamp keep their relative order at the end.
func sortThreadsByActivity(threads []agent.ThreadMeta) {
	sort.SliceStable(threads, func(first, second int) bool {
		a, b := agent.NormalizeUpdatedAtMillis(threads[first].UpdatedAt), agent.NormalizeUpdatedAtMillis(threads[second].UpdatedAt)
		if a == nil {
			return false
		}
		if b == nil {
			return true
		}
		return *a > *b
	})
}

func (s *session) bufferRecovery(e agent.Event) bool {
	if !s.recovering || e.Method == "sasa/disconnected" || e.Method == "sasa/eventGap" {
		return false
	}
	var p struct {
		ThreadID string `json:"threadId"`
	}
	if json.Unmarshal(e.Params, &p) != nil || p.ThreadID != s.State.ThreadID {
		return false
	}
	if s.recoveryBytes+len(e.Params) > 2*1024*1024 || len(s.recoveryEvents) >= 1024 {
		s.historyOverflow = true
		s.State.Notice = fmt.Sprintf("恢复期间事件超过缓存上限，请重新核验 %s。", s.State.ThreadID)
		return true
	}
	s.recoveryEvents = append(s.recoveryEvents, e)
	s.recoveryBytes += len(e.Params)
	return true
}

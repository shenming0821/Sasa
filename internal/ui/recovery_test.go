package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/codex"
	"github.com/shenming0821/Sasa/internal/storage"
)

type recoveryBackend struct {
	stubBackend
	resumed      codex.ResumedThread
	pages        []codex.TurnsPage
	err          error
	confirmed    []string
	confirmErr   error
	afterConfirm string
}

func (b *recoveryBackend) ResumeThread(context.Context, string) (codex.ResumedThread, error) {
	return b.resumed, b.err
}
func (b *recoveryBackend) ListTurns(_ context.Context, _ string, cursor *string) (codex.TurnsPage, error) {
	if cursor != nil {
		return b.pages[1], nil
	}
	return b.pages[0], nil
}
func (b *recoveryBackend) ListThreads(context.Context, *string) (codex.ThreadsPage, error) {
	return codex.ThreadsPage{}, nil
}

func (b *recoveryBackend) ConfirmInterruptedTurn(_ context.Context, threadID, turnID string) (codex.ResumedThread, error) {
	if b.confirmErr != nil {
		return codex.ResumedThread{}, b.confirmErr
	}
	b.confirmed = append(b.confirmed, threadID+":"+turnID)
	if b.afterConfirm != "" {
		b.pages[0].Data[0].Status = b.afterConfirm
	}
	b.resumed.ThreadMeta.Status.Type = "idle"
	b.resumed.ConfirmableTurnID = ""
	return b.resumed, nil
}

func pumpUpdate(t *testing.T, queue <-chan func()) {
	t.Helper()
	select {
	case fn := <-queue:
		fn()
	case <-time.After(3 * time.Second):
		t.Fatal("missing UI callback")
	}
}

func recoveredBackend(status string) *recoveryBackend {
	return &recoveryBackend{
		resumed: codex.ResumedThread{
			ThreadMeta: codex.ThreadMeta{ID: "native", Status: codex.ThreadStatus{Type: "idle"}},
			Cwd:        "/first", Model: "native-model", Policy: json.RawMessage(`"on-request"`), Sandbox: json.RawMessage(`{"type":"readOnly"}`),
		},
		pages: []codex.TurnsPage{{Data: []codex.HistoryTurn{{
			ID: "old-turn", Status: status, Items: []json.RawMessage{
				json.RawMessage(`{"type":"userMessage","id":"u","content":[{"type":"text","text":"old task"}]}`),
				json.RawMessage(`{"type":"commandExecution","id":"tool","status":"completed","command":"pwd","cwd":"/first"}`),
				json.RawMessage(`{"type":"agentMessage","id":"reply","text":"native result"}`),
			},
		}}}},
	}
}

func TestStartupKeepsSelectedSessionWhenDirectoryMatches(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Save(storage.Snapshot{Selected: 1, Sessions: []storage.Session{
		{ID: 1, Cwd: "/same", Draft: "selected draft"},
		{ID: 2, Cwd: "/same", Draft: "other draft"},
	}}); err != nil {
		t.Fatal(err)
	}
	a := New(nil, "test", "/same", nil)
	if err := a.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	if a.session.id != 1 || a.State.Draft != "selected draft" {
		t.Fatal("startup replaced selected session with another session in the same directory")
	}
}

func TestSaveFailureBeforeRPCPreservesDraftAndConnection(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := New(stubBackend{}, "test", "/first", nil)
	if err := a.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	store.Close()
	a.State.Draft = "unsent task"
	a.send()
	if a.State.Busy || a.State.Disconnected || a.State.Draft != "unsent task" ||
		a.State.Phase != "未发送" || a.storageError == "" {
		t.Fatal("local checkpoint failure became uncertain native execution")
	}
}

func TestCheckpointPreservesUnloadedToolExpansionAndStableTitle(t *testing.T) {
	a := New(nil, "test", "/first", nil)
	a.saved.Title = "original task"
	a.saved.Expanded = map[string]bool{"older-tool": true, "visible-tool": true}
	a.State.Messages = []*app.Message{
		{ID: "later-user", Role: "user", Text: "later task"},
		{ID: "visible-tool", Tool: &app.Tool{}},
	}
	saved := a.snapshot().Sessions[0]
	if saved.Title != "original task" || !saved.Expanded["older-tool"] || saved.Expanded["visible-tool"] {
		t.Fatalf("checkpoint lost page-independent state: %+v", saved)
	}
	if !a.saved.Expanded["visible-tool"] {
		t.Fatal("snapshot mutated previous checkpoint before save succeeded")
	}
}

func TestReopenRestoresNativeHistoryAndApplicationState(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	initial := storage.Snapshot{Selected: 2, SidebarOpen: true, Sessions: []storage.Session{
		{ID: 1, ThreadID: "native", Cwd: "/first", Draft: "first draft", Active: true, TurnID: "old-turn",
			AtEnd: false, Anchor: "u", Expanded: map[string]bool{"tool": true}},
		{ID: 2, Cwd: "/second", Draft: "second draft"},
	}}
	if err := store.Save(initial); err != nil {
		t.Fatal(err)
	}
	a := New(recoveredBackend("completed"), "test", "", nil)
	if err := a.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	if a.session.id != 2 || a.State.Draft != "second draft" || !a.sessions[0].recoveryBlocked {
		t.Fatal("application selection/drafts not restored, or history accepted before verification")
	}
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	s := a.sessions[0]
	a.recoverSession(s)
	pumpUpdate(t, queue)
	if !s.loaded || s.recoveryBlocked || s.State.Busy || s.State.ThreadID != "native" ||
		s.State.Model != "native-model" || s.State.Draft != "first draft" || len(s.State.PendingInteractions()) != 0 {
		t.Fatalf("recovery not verified: %+v", s)
	}
	if len(s.State.Messages) != 3 || !s.State.Messages[1].Tool.Expanded || a.State.Cwd != "/second" {
		t.Fatal("history/collapse state crossed selected session")
	}
	a.selectSession(s)
	tt := native.NewTester(a.view, 1000, 760)
	if !tt.HasText("native result") || !a.canSend() {
		t.Fatal("verified history cannot continue")
	}
	// New-process state uses native item IDs, never cached user messages.
	a.State.Draft = "next draft"
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	b := New(recoveredBackend("completed"), "test", "", nil)
	if err := b.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	if b.State.Draft != "next draft" || len(b.State.Messages) != 0 || b.canSend() {
		t.Fatal("restart bypassed native history verification")
	}
}

func TestUnfinishedLostAndUncertainSubmissionRemainExplicit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		id     string
		err    error
		review bool
	}{
		{"unfinished", "inProgress", "old-turn", nil, false},
		{"request failed", "completed", "old-turn", errors.New("offline"), false},
		{"unknown submission", "completed", "", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := recoveredBackend(tc.status)
			b.err = tc.err
			a := New(b, "test", "/first", nil)
			s := a.session
			s.State.ThreadID = "native"
			s.saved = storage.Session{Active: true, TurnID: tc.id}
			s.loaded = false
			s.State.Draft = "never auto resend"
			queue := make(chan func(), 4)
			a.dispatch = func(fn func()) { queue <- fn }
			a.recoverSession(s)
			pumpUpdate(t, queue)
			if !s.recoveryBlocked || a.canSend() || s.State.Busy || s.reviewRequired != tc.review {
				t.Fatalf("unconfirmed history enabled execution: %+v", s)
			}
		})
	}
}

func TestRecheckNativeSessionButtonRecoversAndShowsProgress(t *testing.T) {
	b := recoveredBackend("inProgress")
	a := New(b, "test", "/first", nil)
	a.State.ThreadID, a.State.Draft, a.loaded = "native", "keep draft", false
	a.saved = storage.Session{Active: true, TurnID: "old-turn"}
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	tester := native.NewTester(a.view, 1000, 760)
	if !a.recoveryBlocked || a.canSend() {
		t.Fatal("unfinished turn must remain blocked")
	}
	if err := tester.Click("重新核验原生会话"); err != nil {
		t.Fatal(err)
	}
	if !a.recovering || !tester.HasText("正在核验原生会话…") {
		t.Fatalf("recheck did not show progress: recovering=%v phase=%q", a.recovering, a.State.Phase)
	}
	pumpUpdate(t, queue)
	tester.Frame()
	if !a.recoveryBlocked || !tester.HasText("核验完成，旧任务仍未确认结束。请稍后重新核验。") {
		t.Fatalf("recheck did not explain why sending is blocked: %q", a.State.Notice)
	}
	b.pages[0].Data[0].Status = "completed"
	if err := tester.Click("重新核验原生会话"); err != nil {
		t.Fatal(err)
	}
	pumpUpdate(t, queue)
	tester.Frame()
	if a.recovering || a.recoveryBlocked || !a.canSend() || a.State.Draft != "keep draft" {
		t.Fatal("recheck did not restore sending and preserve the draft")
	}
	if _, visible := tester.Find("重新核验原生会话"); visible {
		t.Fatal("recheck button remained after verified recovery")
	}
}

func TestClaudeBackgroundRecheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		active bool
		parent string
		review bool
	}{
		{"blocked read", false, "", false},
		{"legacy blocked read", true, "old-turn", false},
		{"unconfirmed submission", true, "", true},
		{"unrelated reply", true, "another-turn", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := recoveredBackend("completed")
			b.resumed.ThreadMeta.Status.Type = "notLoaded"
			a := New(stubBackend{}, "test", "/first", nil)
			if err := a.RegisterBackend(agent.Claude, "fixture", b); err != nil {
				t.Fatal(err)
			}
			a.kind, a.runtimeKey, a.State.Agent = agent.Claude, "fixture", agent.Claude
			a.State.ThreadID, a.State.Draft, a.loaded = "native", "next", false
			a.saved.Active = tc.active
			a.saved.TurnTimings = map[string]app.TurnTiming{"old-turn": {Finished: time.Now()}}
			queue := make(chan func(), 8)
			a.dispatch = func(fn func()) { queue <- fn }
			a.recoverSession(a.session)
			pumpUpdate(t, queue)
			if !a.recoveryBlocked || a.snapshot().Sessions[0].Active != tc.active {
				t.Fatal("history mismatch changed submission state")
			}
			b.resumed.ThreadMeta.Status.Type = "idle"
			b.resumed.BackgroundParentTurnID = tc.parent
			a.recoverSession(a.session)
			pumpUpdate(t, queue)
			if a.canSend() == tc.review || a.reviewRequired != tc.review || a.snapshot().Sessions[0].Active != tc.review {
				t.Fatalf("unexpected review state after retry: %s", a.State.Notice)
			}
		})
	}
}

func TestOlderPageDoesNotOverwriteLiveTurnAndDraft(t *testing.T) {
	b := recoveredBackend("completed")
	cursor := "older"
	b.pages[0].NextCursor = &cursor
	b.pages = append(b.pages, codex.TurnsPage{Data: []codex.HistoryTurn{{
		ID: "earlier", Status: "completed",
		Items: []json.RawMessage{json.RawMessage(`{"id":"older-reply","type":"agentMessage","text":"earlier result"}`)},
	}}})
	a := New(b, "test", "/first", nil)
	a.State.ThreadID = "native"
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	a.State.Begin("new task")
	a.State.TurnID, a.State.Draft = "live", "draft"
	a.loadOlder()
	pumpUpdate(t, queue)
	if a.conversationMessages()[0].ID != "older-reply" || !a.State.Busy || a.State.TurnID != "live" ||
		a.State.Draft != "draft" || a.hasOlderHistory() {
		t.Fatal("older history replaced active state")
	}
}

func TestRecoveryAutomaticallyLoadsSavedReadingAnchor(t *testing.T) {
	b := recoveredBackend("completed")
	cursor := "older"
	b.pages[0].NextCursor = &cursor
	b.pages = append(b.pages, codex.TurnsPage{Data: []codex.HistoryTurn{{
		ID: "earlier", Status: "completed", Items: []json.RawMessage{
			json.RawMessage(`{"id":"old-anchor","type":"agentMessage","text":"earlier result"}`),
		},
	}}})
	a := New(b, "test", "/first", nil)
	a.State.ThreadID = "native"
	a.saved = storage.Session{Anchor: "old-anchor", AtEnd: false, AnchorOffset: 25}
	a.loaded = false
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	pumpUpdate(t, queue)
	if !a.hasSavedAnchor() || !a.restoreOffset || a.hasOlderHistory() {
		t.Fatal("recovery did not automatically find old native reading anchor")
	}
}

func TestHistoryRestoresAnchorBeyondDisplayCapacity(t *testing.T) {
	b := recoveredBackend("completed")
	b.pages = append(b.pages, codex.TurnsPage{Data: []codex.HistoryTurn{{
		ID: "older", Status: "completed", Items: []json.RawMessage{
			json.RawMessage(`{"id":"extra","type":"agentMessage","text":"one more"}`),
		},
	}}})
	a := New(b, "test", "/first", nil)
	a.State.ThreadID = "native"
	for i := range app.MaxMessages {
		a.State.Messages = append(a.State.Messages, &app.Message{ID: fmt.Sprintf("row-%d", i), Role: "assistant", Text: "result"})
	}
	cursor := "older"
	a.historyCursor, a.restoreOffset = &cursor, true
	a.saved.Anchor = "extra"
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.loadOlder()
	pumpUpdate(t, queue)
	if !a.restoreOffset || !a.hasSavedAnchor() || a.hasOlderHistory() ||
		len(a.conversationMessages()) != app.MaxMessages || a.State.Notice != "" {
		t.Fatal("capacity blocked history restoration or exposed a display notice")
	}
}

func TestSecretFormAnswersNeverEnterApplicationIndex(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	a := New(stubBackend{}, "", "/first", nil)
	a.AttachStore(store)
	a.State.Messages = []*app.Message{{
		ID: "question", Role: "interaction", Interaction: &app.Interaction{
			Answers: []string{"secret-never-save"}, Status: "待处理",
		},
	}}
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(snapshot)
	if strings.Contains(string(raw), "secret-never-save") || len(snapshot.Sessions) != 1 || snapshot.Sessions[0].Draft != "" {
		t.Fatal("index has unexpected content")
	}
}

func TestRestartRestoresOffsetInsideLongNativeMessage(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	backend := recoveredBackend("completed")
	raw, _ := json.Marshal(map[string]any{"id": "reply", "type": "agentMessage", "text": strings.Repeat("Long paragraph for a stable reading anchor.\n\n", 180)})
	backend.pages[0].Data[0].Items[2] = raw
	a := New(backend, "test", "/first", nil)
	a.AttachStore(store)
	a.State.ThreadID = "native"
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	tt := native.NewTester(a.view, 1000, 760)
	tt.Scroll(500, 200, 0, -900)
	if a.list.AtEnd() {
		t.Fatal("failed to scroll into the long reply")
	}
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	before := a.snapshot().Sessions[0]
	b := New(backend, "test", "", nil)
	if err := b.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	b.dispatch = func(fn func()) { queue <- fn }
	b.recoverSession(b.session)
	pumpUpdate(t, queue)
	bt := native.NewTester(b.view, 1000, 760)
	bt.Frame()
	bt.Frame()
	after := b.snapshot().Sessions[0]
	if before.Anchor != after.Anchor || math.Abs(float64(before.AnchorOffset-after.AnchorOffset)) > 2 || b.list.AtEnd() {
		t.Fatalf("lost intra-message anchor: before=%+v after=%+v", before, after)
	}
}

func TestUnknownThreadCreationSurvivesRepeatedRestartUntilReviewed(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Save(storage.Snapshot{Sessions: []storage.Session{
		{ID: 1, Cwd: "/first", Active: true, Draft: "original request"},
	}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		a := New(stubBackend{}, "", "", nil)
		if err := a.AttachStore(store); err != nil {
			t.Fatal(err)
		}
		if a.canSend() || !a.reviewRequired || !a.recoveryBlocked {
			t.Fatal("unconfirmed creation became safe after restart")
		}
		a.persist()
	}
}

func TestBufferedHistoryControlsReconcileWithoutDuplicatingDeltas(t *testing.T) {
	b := recoveredBackend("completed")
	a := New(b, "", "/first", nil)
	a.State.ThreadID = "native"
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	a.applyBatch([]codex.Event{
		{Method: "item/agentMessage/delta", Params: json.RawMessage(`{"threadId":"native","turnId":"old-turn","itemId":"reply","delta":"native result"}`)},
		{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"native","turn":{"id":"old-turn","status":"completed"}}`)},
	})
	pumpUpdate(t, queue)
	for _, m := range a.State.Messages {
		if m.ID == "reply" && m.Text != "native result" {
			t.Fatalf("buffered delta duplicated persisted text: %q", m.Text)
		}
	}
	if !a.State.Incomplete {
		t.Fatal("overlap with no native snapshot support lost its incomplete boundary")
	}
}

func TestScrollToTopLoadsOlderHistoryWithoutButton(t *testing.T) {
	b := recoveredBackend("completed")
	b.pages = append(b.pages, codex.TurnsPage{Data: []codex.HistoryTurn{{
		ID: "earlier", Status: "completed",
		Items: []json.RawMessage{json.RawMessage(`{"id":"older-reply","type":"agentMessage","text":"earlier result"}`)},
	}}})
	a := New(b, "test", "/first", nil)
	a.State.ThreadID, a.State.Draft = "native", "keep draft"
	cursor := "older"
	a.historyCursor = &cursor
	for i := 0; i < 60; i++ {
		a.State.Messages = append(a.State.Messages, &app.Message{
			ID: fmt.Sprint(i), Role: "user", Text: fmt.Sprintf("Message %d", i), Done: true,
		})
	}
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	tt := native.NewTester(a.view, 1000, 760)
	if tt.HasText("加载更早消息") || a.historyLoading {
		t.Fatal("history button remains or paging started at the latest message")
	}
	a.list.ScrollTo(0, native.Start)
	tt.Frame()
	if !a.historyLoading {
		t.Fatal("scrolling to top did not load older history")
	}
	before, found := tt.Find("Message 0")
	if !found {
		t.Fatal("missing reading anchor text")
	}
	pumpUpdate(t, queue)
	tt.Frame()
	after, found := tt.Find("Message 0")
	if !found {
		t.Fatal("pagination removed the reading anchor text")
	}
	if a.conversationMessages()[0].ID != "older-reply" || a.State.Draft != "keep draft" || a.hasOlderHistory() {
		t.Fatal("pagination lost history or draft")
	}
	if math.Abs(float64(before.Y-after.Y)) > 2 {
		t.Fatalf("pagination moved reading position: before=%+v after=%+v", before, after)
	}
}

func TestContinuedScrollLoadsHistoryAtVisibleEdge(t *testing.T) {
	b := recoveredBackend("completed")
	b.pages = append(b.pages, codex.TurnsPage{Data: []codex.HistoryTurn{{
		ID: "earlier", Status: "completed",
		Items: []json.RawMessage{json.RawMessage(`{"id":"older-reply","type":"agentMessage","text":"earlier result"}`)},
	}}})
	a := New(b, "test", "/first", nil)
	a.State.ThreadID = "native"
	for index := range 60 {
		a.State.Messages = append(a.State.Messages, &app.Message{
			ID: fmt.Sprint(index), Role: "user", Text: fmt.Sprintf("Message %d", index), Done: true,
		})
	}
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	tt := native.NewTester(a.view, 1000, 760)
	a.list.ScrollTo(0, native.Start)
	tt.Frame()
	cursor := "older"
	a.historyCursor, a.historyAtTop = &cursor, true
	a.scroll.Y = 12
	a.scrollHistory(native.InputEvent{Kind: native.InputScroll, DY: -20})
	pumpUpdate(t, queue)
	if a.conversationMessages()[0].ID != "older-reply" {
		t.Fatal("continuing to scroll at a visible edge did not load the adjacent page")
	}
}

type longConversationBackend struct {
	recoveryBackend
	turns []codex.HistoryTurn
}

func (b *longConversationBackend) ListTurns(_ context.Context, _ string, cursor *string) (codex.TurnsPage, error) {
	end := len(b.turns)
	if cursor != nil {
		var err error
		end, err = strconv.Atoi(*cursor)
		if err != nil {
			return codex.TurnsPage{}, err
		}
	}
	start := max(0, end-20)
	var page codex.TurnsPage
	for index := end - 1; index >= start; index-- {
		page.Data = append(page.Data, b.turns[index])
	}
	if start > 0 {
		next := strconv.Itoa(start)
		page.NextCursor = &next
	}
	return page, nil
}

func TestLongConversationScrollsBothWaysWithBoundedHistory(t *testing.T) {
	b := &longConversationBackend{recoveryBackend: *recoveredBackend("completed")}
	const turns = 260
	for index := range turns {
		id := fmt.Sprintf("row-%03d", index)
		raw := fmt.Appendf(nil, `{"id":%q,"type":"agentMessage","text":"History %d"}`, id, index)
		b.turns = append(b.turns, codex.HistoryTurn{ID: id, Status: "completed", Items: []json.RawMessage{raw}})
	}
	a := New(b, "test", "/first", nil)
	a.State.ThreadID = "native"
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	tt := native.NewTester(a.view, 1000, 760)
	if a.historyLoading || len(a.State.Messages) != recentHistoryTurns {
		t.Fatalf("opening at the latest should only show recent turns; loading=%v, count=%d", a.historyLoading, len(a.State.Messages))
	}
	scroll := func(delta float32) {
		t.Helper()
		list := a.list.Handle.Bounds(a.readingContext)
		tt.Scroll(list.X+40, list.Y+list.H/2, 0, delta)
		if a.historyLoading {
			pumpUpdate(t, queue)
		}
		tt.Frame()
		if count := len(a.conversationMessages()); count > app.MaxMessages {
			t.Fatalf("retained %d displayed messages", count)
		}
		if a.State.Notice != "" || a.State.Error != "" || tt.HasText("加载更早消息") {
			t.Fatalf("unexpected pagination UI: notice=%q error=%q", a.State.Notice, a.State.Error)
		}
	}
	for attempt := 0; attempt < 40 && a.hasOlderHistory(); attempt++ {
		scroll(-100000)
	}
	if first := a.conversationMessages()[0].ID; first != "row-000" || a.hasOlderHistory() {
		t.Fatalf("history never reached its start: first=%s, has older=%v", first, a.hasOlderHistory())
	}
	if last := a.conversationMessages()[len(a.conversationMessages())-1].ID; last >= "row-250" {
		t.Fatalf("old history retained the entire recent window: %s", last)
	}
	tt.Frame()
	first, _ := a.list.Visible()
	visible := a.displayMessages()[first].ID
	before := a.rows[visible].Bounds(a.readingContext)
	a.State.Begin("new task")
	a.State.Apply(codex.Event{Method: "turn/started", Params: json.RawMessage(`{"threadId":"native","turn":{"id":"live"}}`)})
	a.State.Apply(codex.Event{Method: "item/completed", Params: json.RawMessage(`{"threadId":"native","turnId":"live","item":{"id":"live-reply","type":"agentMessage","text":"Live response"}}`)})
	tt.Frame()
	after := a.rows[visible].Bounds(a.readingContext)
	if math.Abs(float64(before.Y-after.Y)) > 2 || historyIndex(a.conversationMessages(), "live-reply") >= 0 {
		t.Fatalf("an incoming reply interrupted reading old history: %s moved from %v to %v", visible, before, after)
	}
	for attempt := 0; attempt < 40 && a.history.messages != nil; attempt++ {
		scroll(100000)
	}
	if a.history.messages != nil || !a.list.AtEnd() || !tt.HasText("Live response") {
		t.Fatal("downward scrolling failed to return to the live tail")
	}
}

func TestHistoryBatchKeepsOversizedTurnBrowsable(t *testing.T) {
	const count = 80
	items := make([]json.RawMessage, 0, count)
	for index := range count {
		items = append(items, fmt.Appendf(nil, `{"id":"work-%02d","type":"agentMessage","text":%q}`, index, strings.Repeat("x", 128*1024)))
	}
	b := &longConversationBackend{turns: []codex.HistoryTurn{{ID: "long-turn", Status: "completed", Items: items}}}
	reader := historyReader{ctx: t.Context(), backend: b, thread: "native", cwd: "/first", prepare: func(*codex.TurnsPage) {}}
	records, end, err := reader.adjacent("work-79", nil, nil, true)
	if err != nil || end || len(records) < 2 || records[len(records)-1].message.ID != "work-78" {
		t.Fatalf("failed to page within a long turn: %d rows, end=%v, err=%v", len(records), end, err)
	}
	size := 0
	for _, entry := range records {
		size += entry.message.DisplayBytes()
	}
	if size > historyBatchBytes {
		t.Fatalf("page payload = %d bytes", size)
	}
}

func TestHistoryWindowMakesProgressAcrossLargeAdjacentMessages(t *testing.T) {
	text := strings.Repeat("x", app.MaxDisplayBytes*3/4)
	records := []historyRecord{
		{message: &app.Message{ID: "older", Text: text}},
		{message: &app.Message{ID: "newer", Text: text}},
	}
	rows := (&session{}).historyWindowRows(records)
	older, _, droppedNewer := limitHistoryWindow(records, rows, "newer", 0, true)
	newer, droppedOlder, _ := limitHistoryWindow(records, rows, "older", 1, false)
	if len(older) != 1 || older[0].message.ID != "older" || !droppedNewer ||
		len(newer) != 1 || newer[0].message.ID != "newer" || !droppedOlder {
		t.Fatal("keeping the reading anchor prevented reaching the adjacent message")
	}
}

type threadPagesBackend struct {
	recoveryBackend
	threadPages []codex.ThreadsPage
	cursors     []string
}

func (b *threadPagesBackend) ListThreads(_ context.Context, cursor *string) (codex.ThreadsPage, error) {
	value := ""
	if cursor != nil {
		value = *cursor
	}
	b.cursors = append(b.cursors, value)
	return b.threadPages[len(b.cursors)-1], nil
}

func TestThreadHistoryMergesPagesByIDAndStopsAtEnd(t *testing.T) {
	cursor := "next-page"
	b := &threadPagesBackend{threadPages: []codex.ThreadsPage{
		{Data: []codex.ThreadMeta{
			{ID: "one", Cwd: "/first", Preview: "old title"},
			{ID: "two", Cwd: "/first", Preview: "same title"},
			{ID: "one", Cwd: "/first", Preview: "updated title"},
		}, NextCursor: &cursor},
		{Data: []codex.ThreadMeta{
			{ID: "one", Cwd: "/first", Preview: "latest title"},
			{ID: "three", Cwd: "/first", Preview: "same title"},
		}},
	}}
	a := New(b, "test", "/first", nil)
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.loadThreadList()
	a.loadThreadList()
	pumpUpdate(t, queue)
	if len(a.threadList.threads) != 2 || a.threadList.threads[0].Preview != "updated title" || len(b.cursors) != 1 {
		t.Fatal("same-page duplicates or concurrent loads were retained", a.threadList.threads)
	}
	a.loadThreadList()
	pumpUpdate(t, queue)
	if len(a.threadList.threads) != 3 || a.threadList.threads[0].ID != "one" || a.threadList.threads[0].Preview != "latest title" ||
		a.threadList.threads[1].ID != "two" || a.threadList.threads[2].ID != "three" || b.cursors[1] != cursor {
		t.Fatal("overlapping page duplicated IDs, changed order or merged distinct same-title threads", a.threadList.threads)
	}
	a.loadThreadList()
	if a.threadList.loading || a.threadList.cursor != nil {
		t.Fatal("exhausted history started over at the first page")
	}
	tt := native.NewTester(func(c *native.Context) {
		native.Column(c).Fill().Children(func() { a.historyBrowser(c) })
	}, 360, 600)
	for _, id := range []string{"one", "two", "three"} {
		count := 0
		for _, text := range tt.Texts() {
			if text == "打开历史 "+id {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("history ID %s rendered %d times", id, count)
		}
	}
}

func TestThreadHistoryLoadsOnScrollAndFillsFilteredViewport(t *testing.T) {
	for _, filtered := range []bool{false, true} {
		t.Run(fmt.Sprint(filtered), func(t *testing.T) {
			cursor := "next-page"
			b := &threadPagesBackend{threadPages: []codex.ThreadsPage{{Data: []codex.ThreadMeta{{ID: "next", Cwd: "/first", Preview: "next title"}}}}}
			a := New(b, "test", "/first", nil)
			a.threadList.cursor = &cursor
			for i := 0; i < 20; i++ {
				cwd := "/first"
				if filtered {
					cwd = "/other"
				}
				a.threadList.threads = append(a.threadList.threads, codex.ThreadMeta{ID: fmt.Sprint(i), Cwd: cwd, Preview: fmt.Sprintf("title %d", i)})
			}
			queue := make(chan func(), 4)
			a.dispatch = func(fn func()) { queue <- fn }
			tt := native.NewTester(func(c *native.Context) {
				native.Column(c).Fill().Children(func() { a.historyBrowser(c) })
			}, 360, 300)
			if tt.HasText("加载更多会话") {
				t.Fatal("manual pagination button remains")
			}
			w := a.workspace(a.workspaceRoot(a.workspaceCwd()))
			if !filtered {
				if a.threadList.loading {
					t.Fatal("loaded a page before scrolling near the bottom")
				}
				tt.Scroll(180, 150, 0, 100000)
			}
			if !a.threadList.loading {
				t.Fatal("bottom or empty filtered viewport did not request next page")
			}
			before := w.historyScroll.Y
			pumpUpdate(t, queue)
			tt.Frame()
			if a.threadList.loading || a.threadList.cursor != nil || len(b.cursors) != 1 || b.cursors[0] != cursor {
				t.Fatal("pagination did not finish exactly once")
			}
			if !filtered && math.Abs(float64(w.historyScroll.Y-before)) > 2 {
				t.Fatal("appending history moved scroll position")
			}
		})
	}
}

func TestThreadHistoryLoadsFilteredPagesWithoutLoadingText(t *testing.T) {
	first, second := "first", "second"
	b := &threadPagesBackend{threadPages: []codex.ThreadsPage{
		{Data: []codex.ThreadMeta{{ID: "other", Cwd: "/other", Preview: "filtered out"}}, NextCursor: &second},
		{Data: []codex.ThreadMeta{{ID: "match", Cwd: "/first", Preview: "matching thread"}}},
	}}
	a := New(b, "test", "/first", nil)
	a.threadList.cursor = &first
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.loadThreadList()
	tt := native.NewTester(func(c *native.Context) {
		native.Column(c).Fill().Children(func() { a.historyBrowser(c) })
	}, 360, 300)
	if tt.HasText("正在加载…") {
		t.Fatal("initial loading text should stay hidden")
	}
	pumpUpdate(t, queue)
	tt.Frame()
	if !a.threadList.loading || tt.HasText("正在加载…") {
		t.Fatal("filtered pagination stopped or displayed loading text")
	}
	pumpUpdate(t, queue)
	tt.Frame()
	if a.threadList.loading || tt.HasText("正在加载…") || !tt.HasText("matching thread") {
		t.Fatal("final page did not replace loading status with results")
	}
	if len(b.cursors) != 2 || b.cursors[0] != first || b.cursors[1] != second {
		t.Fatal("unexpected repeated page requests", b.cursors)
	}
}

func TestThreadHistorySortsByLastActivityAndSkipsEpoch(t *testing.T) {
	now := time.Now()
	recent := now.Add(-2 * time.Hour).Unix()
	older := now.AddDate(0, 0, -2).UnixMilli()
	zero := int64(0)
	b := &threadPagesBackend{threadPages: []codex.ThreadsPage{{Data: []codex.ThreadMeta{
		{ID: "older", Cwd: "/first", Preview: "older title", UpdatedAt: &older},
		{ID: "epoch", Cwd: "/first", Preview: "epoch title", UpdatedAt: &zero},
		{ID: "recent", Cwd: "/first", Preview: "recent title", UpdatedAt: &recent},
		{ID: "missing", Cwd: "/first", Preview: "missing title"},
	}}}}
	a := New(b, "test", "/first", nil)
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.loadThreadList()
	pumpUpdate(t, queue)
	if len(a.threadList.threads) != 4 || a.threadList.threads[0].ID != "recent" || a.threadList.threads[1].ID != "older" {
		t.Fatal("history did not sort newest first", a.threadList.threads)
	}
	if a.threadList.threads[2].ID != "epoch" || a.threadList.threads[3].ID != "missing" {
		t.Fatal("entries without a usable timestamp should keep order at the end", a.threadList.threads)
	}
	tt := native.NewTester(func(c *native.Context) {
		native.Column(c).Fill().Children(func() { a.historyBrowser(c) })
	}, 360, 600)
	for _, text := range tt.Texts() {
		if strings.Contains(text, "1970") {
			t.Fatal("epoch timestamp rendered as 1970", text)
		}
	}
	if !tt.HasText(time.Unix(recent, 0).Local().Format("15:04")) {
		t.Fatal("recent row did not show today time", tt.Texts())
	}
	if !tt.HasText(time.UnixMilli(older).Local().Format("01-02")) {
		t.Fatal("older row did not show date", tt.Texts())
	}
}

func TestConfirmInterruptedTurnButtonSettlesBlockedClaudeSession(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Save(storage.Snapshot{Selected: 1, Sessions: []storage.Session{{
		ID: 1, Agent: agent.Claude, Runtime: "fixture", ThreadID: "native", Cwd: "/first", Draft: "next draft", Active: true, TurnID: "old-turn",
		TurnTimings: map[string]app.TurnTiming{"old-turn": {Started: time.Now().Add(-time.Minute)}},
	}}}); err != nil {
		t.Fatal(err)
	}
	b := recoveredBackend("inProgress")
	b.resumed.ConfirmableTurnID = "old-turn"
	b.afterConfirm = "interrupted"
	a := New(stubBackend{}, "test", "", nil)
	if err := a.RegisterBackend(agent.Claude, "fixture", b); err != nil {
		t.Fatal(err)
	}
	if err := a.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	queue := make(chan func(), 16)
	a.dispatch = func(fn func()) { queue <- fn }
	s := a.session
	s.loaded = false
	a.recoverSession(s)
	pumpUpdate(t, queue)
	if !s.recoveryBlocked || s.State.Draft != "next draft" || a.canSend() {
		t.Fatalf("initial recovery should block unfinished turn and keep draft: %+v", s)
	}
	if s.confirmableTurnID != "old-turn" || !strings.Contains(s.State.Notice, "最后一条工具调用未返回结果") {
		t.Fatalf("confirmable interruption was not explained: id=%q notice=%q", s.confirmableTurnID, s.State.Notice)
	}
	tester := native.NewTester(a.view, 1000, 760)
	if err := tester.Click("重新核验原生会话"); err != nil {
		t.Fatal(err)
	}
	pumpUpdate(t, queue)
	tester.Frame()
	if !tester.HasText("确认中断并继续") || !strings.Contains(s.State.Notice, "请确认其是否已生效后点击") {
		t.Fatalf("recheck did not offer interruption confirmation: notice=%q texts=%v", s.State.Notice, tester.Texts())
	}

	// Confirm button must not auto-replay the old prompt or lose the draft.
	beforeConfirmed := len(b.confirmed)
	if err := tester.Click("确认中断并继续"); err != nil {
		t.Fatal(err)
	}
	if s.confirmableTurnID != "" || !s.recovering {
		t.Fatal("confirmation click did not clear confirmable action and start recovery")
	}
	pumpUpdate(t, queue)
	pumpUpdate(t, queue)
	tester.Frame()
	if len(b.confirmed) != beforeConfirmed+1 || b.confirmed[len(b.confirmed)-1] != "native:old-turn" {
		t.Fatalf("unexpected backend confirmations: %v", b.confirmed)
	}
	if s.recoveryBlocked || !s.loaded || !a.canSend() || s.State.Draft != "next draft" || s.saved.Active || s.State.Phase != "已中断" {
		t.Fatalf("draft/phase/active mismatch after confirmation: draft=%q active=%v phase=%q canSend=%v", s.State.Draft, s.saved.Active, s.State.Phase, a.canSend())
	}
	if timing := s.saved.TurnTimings["old-turn"]; timing.Finished.IsZero() {
		t.Fatal("interrupted turn timing was left unfinished")
	}
	tester.Frame()
	if tester.HasText("确认中断并继续") || tester.HasText("重新核验原生会话") {
		t.Fatal("recovery buttons remained after confirmed interruption")
	}
	snapshot, err := store.Load()
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Sessions[0].Active {
		t.Fatal("SQLite snapshot still marked session active")
	}
}

func TestConfirmInterruptedTurnFailureKeepsSessionBlocked(t *testing.T) {
	b := recoveredBackend("inProgress")
	b.resumed.ConfirmableTurnID = "old-turn"
	b.confirmErr = errors.New("Claude 原生记录已变化")
	a := New(stubBackend{}, "test", "/first", nil)
	if err := a.RegisterBackend(agent.Claude, "fixture", b); err != nil {
		t.Fatal(err)
	}
	a.kind, a.runtimeKey, a.State.Agent = agent.Claude, "fixture", agent.Claude
	a.State.ThreadID, a.loaded, a.recoveryBlocked = "native", true, true
	a.confirmableTurnID = "old-turn"
	a.saved.Active, a.saved.TurnID = true, "old-turn"
	queue := make(chan func(), 8)
	a.dispatch = func(fn func()) { queue <- fn }
	tester := native.NewTester(a.view, 1000, 760)
	if err := tester.Click("确认中断并继续"); err != nil {
		t.Fatal(err)
	}
	pumpUpdate(t, queue)
	tester.Frame()
	if !a.recoveryBlocked || a.canSend() || a.saved.Active != true || !strings.Contains(a.State.Notice, "确认中断失败") {
		t.Fatalf("failed confirmation unlocked session: blocked=%v notice=%q", a.recoveryBlocked, a.State.Notice)
	}
	if _, visible := tester.Find("确认中断并继续"); visible {
		t.Fatal("confirm button remained after backend rejected confirmation; recheck is required first")
	}
}

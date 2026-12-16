package ui

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

func indexedConversation(t *testing.T, kind agent.AgentKind, backend *longConversationBackend) (*App, *native.Tester, chan func()) {
	t.Helper()
	a := New(backend, "test", "/first", nil)
	a.kind, a.State.Agent = kind, kind
	if kind == agent.Claude {
		a.backend = stubBackend{}
		if err := a.RegisterBackend(kind, "", backend); err != nil {
			t.Fatal(err)
		}
	}
	a.State.ThreadID = "native"
	a.State.Draft = "draft"
	queue := make(chan func(), 8)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	tt := native.NewTester(a.view, 1000, 760)
	t.Cleanup(a.resetConversationIndex)
	waitForIndex(t, a, tt)
	return a, tt, queue
}

func waitForIndex(t *testing.T, a *App, tt *native.Tester) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for a.index.pending != nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
		tt.Frame()
	}
	if !a.index.ready || a.index.pending != nil {
		t.Fatalf("index not ready: %v", a.State.Error)
	}
}

func navigationHistory() *longConversationBackend {
	b := &longConversationBackend{recoveryBackend: *recoveredBackend("completed")}
	for i := range 55 {
		turn := agent.HistoryTurn{ID: fmt.Sprintf("turn-%d", i), Status: "completed"}
		turn.Items = append(turn.Items, fmt.Appendf(nil, `{"type":"userMessage","id":"u%d","content":[{"type":"text","text":"question %d"}]}`, i, i))
		if i == 2 {
			turn.Items = append(turn.Items, json.RawMessage(`{"type":"userMessage","id":"followup","content":[{"type":"text","text":"extra"}]}`))
		}
		// A command containing the query must not add a page-local hit.
		turn.Items = append(turn.Items, fmt.Appendf(nil, `{"type":"commandExecution","id":"tool%d","command":"echo answer %d","status":"completed"}`, i, i))
		turn.Items = append(turn.Items, fmt.Appendf(nil, `{"type":"agentMessage","id":"a%d","text":"answer %d"}`, i, i))
		b.turns = append(b.turns, turn)
	}
	return b
}

func TestConversationIndexRoundTrip(t *testing.T) {
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(kind.String(), func(t *testing.T) {
			a, tt, queue := indexedConversation(t, kind, navigationHistory())
			if len(a.navigationEntries) != 56 || a.navigationEntries[3].user.ID != "followup" || a.navigationEntries[0].row != -1 {
				t.Fatalf("unexpected initial navigation: %d", len(a.navigationEntries))
			}
			if err := tt.Click("对话定位导航"); err != nil {
				t.Fatal(err)
			}
			if a.historyLoading {
				pumpUpdate(t, queue)
				tt.Frame()
			}
			tt.Move(995, 20)
			tt.Key(0, native.KeyHome)
			tt.Key(0, native.KeyEnter)
			pumpUpdate(t, queue)
			tt.Frame()
			if !tt.HasText("question 0") || len(a.navigationEntries) != 56 || a.State.Draft != "draft" || a.history.messages == nil {
				t.Fatalf("jump failed: %s, entries=%d, history=%d, id=%s, loading=%v, draft=%s", a.State.Error, len(a.navigationEntries), len(a.history.messages), a.navigationID, a.historyLoading, a.State.Draft)
			}
			tt.Key(0, native.KeyEnd)
			tt.Key(0, native.KeyEnter)
			tt.Frame()
			_, last := a.list.Visible()
			if last < a.navigationEntries[55].row || !tt.HasText("question 54") || a.history.messages != nil {
				t.Fatal("one navigation action did not reach the tail from the oldest page")
			}
			a.scrollToLatest()
			tt.Frame()
			if !tt.HasText("answer 54") || len(a.navigationEntries) != 56 || !a.list.AtEnd() {
				t.Fatal("return lost index or tail")
			}
			a.jumpToMessage("u0", a.navigationEntries[0].page, native.Start)
			a.jumpToMessage("u54", nil, native.Start)
			pumpUpdate(t, queue)
			tt.Frame()
			if a.history.messages != nil || !tt.HasText("question 54") {
				t.Fatal("late navigation replaced the newest destination")
			}
		})
	}
}

func TestConversationIndexSearch(t *testing.T) {
	a, tt, queue := indexedConversation(t, agent.Codex, navigationHistory())
	a.find.open = true
	a.find.query = "answer 0"
	tt.Frame()
	waitForIndex(t, a, tt)
	pumpUpdate(t, queue)
	tt.Frame()
	if len(a.find.matches) != 1 || a.find.matches[0].row < 0 || !tt.HasText("answer 0") {
		t.Fatalf("offscreen result not visible: %+v", a.find.matches)
	}
	a.find.query = "answer "
	tt.Frame()
	waitForIndex(t, a, tt)
	if len(a.find.matches) != 55 {
		t.Fatalf("found %d hits", len(a.find.matches))
	}
	if err := tt.Click("返回最新消息"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.historyLoading || !a.list.AtEnd() || tt.HasText("返回最新消息") || a.history.messages != nil {
		t.Fatal("return button did not reach the live tail")
	}
	if len(a.find.matches) != 55 || a.find.matches[a.find.index].id != "a0" {
		t.Fatal("window transition changed selected result")
	}
}

func TestConversationIndexByteLimitedJump(t *testing.T) {
	a := New(stubBackend{}, "test", "/first", nil)
	messages := []*app.Message{{Role: "user", ID: "target", Text: "question"}}
	for i := range 12 {
		messages = append(messages, &app.Message{ID: fmt.Sprint(i), Role: "tool", Tool: &app.Tool{Kind: "commandExecution", Output: string(make([]byte, app.MaxToolBytes))}})
	}
	a.installJumpWindow(messages, &historyPageRef{}, nil, 0, native.Start)
	size := 0
	for _, m := range a.history.messages {
		size += m.DisplayBytes()
	}
	if size > app.MaxDisplayBytes || a.history.newerEnd || historyIndex(a.history.messages, "target") < 0 {
		t.Fatal("jump lost target or exceeded byte limit")
	}
}

func TestStreamEvictionKeepsReadingWindow(t *testing.T) {
	a := New(stubBackend{}, "test", "/first", nil)
	a.State.ThreadID, a.State.TurnID, a.State.Busy = "native", "live", true
	for i := range app.MaxMessages {
		a.State.Messages = append(a.State.Messages, &app.Message{ID: fmt.Sprint(i), Role: "assistant", Text: fmt.Sprintf("earlier response %d", i), Done: true})
	}
	tt := native.NewTester(a.view, 1000, 760)
	a.list.ScrollTo(24, native.Start)
	tt.Frame()
	first, _ := a.list.Visible()
	anchor := a.projectedMessages[first]
	before := a.rows[anchor.ID].Bounds(a.readingContext)
	a.applySessionBatch([]agent.Event{{Method: "item/agentMessage/delta", Params: json.RawMessage(`{"threadId":"native","turnId":"live","itemId":"live-reply","delta":"new response"}`)}})
	tt.Frame()
	after := a.rows[anchor.ID].Bounds(a.readingContext)
	if a.history.messages == nil || before.Y != after.Y || historyIndex(a.State.Messages, "live-reply") < 0 {
		t.Fatalf("stream eviction moved anchor from %v to %v", before, after)
	}
	a.scrollToLatest()
	tt.Frame()
	tt.Advance(time.Second)
	_, last := a.list.Visible()
	if !a.list.AtEnd() || last < historyIndex(a.projectedMessages, "live-reply") || !tt.HasText("new response") {
		t.Fatalf("lost live reply end=%v last=%d row=%d", a.list.AtEnd(), last, historyIndex(a.projectedMessages, "live-reply"))
	}
}

func TestConversationIndexRefreshAndStaleCursor(t *testing.T) {
	backend := navigationHistory()
	a, tt, queue := indexedConversation(t, agent.Codex, backend)
	// A resumed backend can reject an old page cursor. The jump must
	// reacquire its target by ID from the current head.
	stale := "expired"
	a.jumpToMessage("u2", &historyPageRef{cursor: &stale}, native.Start)
	pumpUpdate(t, queue)
	tt.Frame()
	if a.navigationEntries[2].row < 0 || a.State.Error != "" {
		t.Fatalf("stale cursor lost the target: %s", a.State.Error)
	}
	a.scrollToLatest()
	tt.Frame()
	backend.turns = append(backend.turns, agent.HistoryTurn{ID: "next", Status: "completed", Items: []json.RawMessage{json.RawMessage(`{"type":"userMessage","id":"new","content":[{"type":"text","text":"added"}]}`)}})
	a.index.invalidate()
	tt.Frame()
	waitForIndex(t, a, tt)
	if len(a.navigationEntries) != 57 || a.navigationEntries[56].user.ID != "new" || a.navigationEntries[0].user.ID != "u0" {
		t.Fatal("incremental refresh duplicated or removed history")
	}
}

func TestConversationFindRevealsFoldedResult(t *testing.T) {
	a := New(stubBackend{}, "test", "/first", nil)
	a.State.ThreadID = "native"
	a.State.Messages = []*app.Message{
		{ID: "q", Role: "user", TurnID: "turn", Text: "question", Timing: &app.TurnTiming{Finished: time.Now()}},
		{ID: "inside", Role: "assistant", TurnID: "turn", Text: "intermediate", Done: true},
		{ID: "result", Role: "assistant", TurnID: "turn", Text: "final", Done: true},
	}
	tt := native.NewTester(a.view, 1000, 760)
	if tt.HasText("intermediate") {
		t.Fatal("expected a folded reply")
	}
	a.find.open = true
	a.find.query = "intermediate"
	tt.Frame()
	tt.Advance(time.Second)
	if !a.expandedProcesses["q"] || len(a.find.matches) != 1 || a.find.matches[0].row < 0 || !tt.HasText("intermediate") {
		t.Fatal("search did not open the matching process")
	}
}

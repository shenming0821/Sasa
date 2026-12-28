package ui

import (
	"context"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

func TestPromptSuggestionComposer(t *testing.T) {
	for _, action := range []string{"Tab", "Right", "Click", "Escape", "IME"} {
		t.Run(action, func(t *testing.T) {
			a := New(stubBackend{}, "test", "/workspace", nil)
			a.State.ThreadID, a.State.TurnID = "thread", "turn"
			a.suggestion = &promptSuggestion{thread: "thread", turn: "turn", text: "继续验证"}
			a.submit = func() { t.Fatal("suggestion sent automatically") }
			tester := native.NewTester(func(c *native.Context) { a.composer(c) }, 640, 320)
			if err := tester.Click("任务输入"); err != nil {
				t.Fatal(err)
			}
			tester.Key(0, native.KeyEnter)
			if a.State.Draft != "" || a.visiblePromptSuggestion() == "" {
				t.Fatal("suggestion was treated as a draft")
			}
			tester.Type("a")
			if a.visiblePromptSuggestion() != "" || a.State.Draft != "a" {
				t.Fatal("suggestion interfered with typing")
			}
			tester.Key(0, native.KeyBackspace)
			switch action {
			case "Tab":
				tester.Key(0, native.KeyTab)
			case "Right":
				tester.Key(0, native.KeyRight)
			case "Click":
				if err := tester.Click("采纳输入建议"); err != nil {
					t.Fatal(err)
				}
			case "Escape":
				tester.Key(0, native.KeyEscape)
				if a.State.Draft != "" || a.visiblePromptSuggestion() != "" {
					t.Fatal("Escape did not dismiss")
				}
				return
			case "IME":
				tester.Compose("输入法", 3)
				tester.Key(0, native.KeyRight)
				if a.State.Draft == "继续验证" || a.suggestion == nil {
					t.Fatal("suggestion intercepted IME navigation")
				}
				return
			}
			tester.Type("。")
			if a.State.Draft != "继续验证。" || a.visiblePromptSuggestion() != "" {
				t.Fatal("accepted draft or caret incorrect", a.State.Draft)
			}
		})
	}
}

func TestPromptSuggestionReturnsAfterAcceptedDraftIsCleared(t *testing.T) {
	a := New(stubBackend{}, "test", "/workspace", nil)
	a.State.ThreadID, a.State.TurnID = "thread", "turn"
	a.suggestion = &promptSuggestion{thread: "thread", turn: "turn", text: "继续验证"}
	tester := native.NewTester(func(c *native.Context) { a.composer(c) }, 640, 320)
	if err := tester.Click("任务输入"); err != nil {
		t.Fatal(err)
	}
	tester.Key(0, native.KeyTab)
	if a.State.Draft != "继续验证" {
		t.Fatalf("accepted draft = %q", a.State.Draft)
	}
	for range []rune(a.State.Draft) {
		tester.Key(0, native.KeyBackspace)
	}
	if a.State.Draft != "" || a.visiblePromptSuggestion() != "继续验证" {
		t.Fatalf("suggestion did not return after clearing draft: draft=%q visible=%q", a.State.Draft, a.visiblePromptSuggestion())
	}
}

type suggestionBackend struct {
	stubBackend
	enabled bool
}

func (b *suggestionBackend) SetPromptSuggestionsEnabled(enabled bool) { b.enabled = enabled }

func (b *suggestionBackend) SamplePromptSuggestion(_ context.Context, thread, turn string) (string, error) {
	return thread + " " + turn, nil
}

func TestPromptSuggestionCompletionAndSettings(t *testing.T) {
	b := &suggestionBackend{}
	a := New(b, "test", "/workspace", nil)
	store := imageStore(t, a)
	claude := &suggestionBackend{}
	if err := a.RegisterBackend(agent.Claude, "fixture", claude); err != nil {
		t.Fatal(err)
	}
	a.configurePromptSuggestions(claude)
	if !claude.enabled {
		t.Fatal("suggestions should default on")
	}
	queue := make(chan func(), 3)
	a.dispatch = func(f func()) { queue <- f }
	a.State.ThreadID, a.State.TurnID, a.State.Busy = "thread", "turn", true
	a.State.Messages = []*app.Message{
		{Role: "user", Text: "测试", Done: true, TurnID: "turn", ID: "user"},
		{Role: "assistant", Text: "回复", Done: true, TurnID: "turn", ID: "reply"},
	}
	event := agent.Event{Method: "turn/completed", Params: []byte(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`)}
	a.applyBatch([]agent.Event{event, event})
	var finish func()
	select {
	case finish = <-queue:
	case <-time.After(3 * time.Second):
		t.Fatal("missing suggestion result")
	}
	owner := a.session
	a.newSession("/other")
	finish()
	if a.visiblePromptSuggestion() != "" || a.forSession(owner).visiblePromptSuggestion() != "thread turn" {
		t.Fatal("result applied to wrong composer")
	}
	a.State.Draft = "保留草稿"
	a.openSettings()
	tester := native.NewTester(a.view, 1000, 760)
	for _, label := range []string{"设置分类 通用", "切换预测下一条输入"} {
		if err := tester.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	finish()
	if claude.enabled || owner.suggestion != nil || a.State.Draft != "保留草稿" {
		t.Fatal("disabled predictions affected drafts or accepted a late result")
	}
	snapshot, err := store.Load()
	if err != nil || !snapshot.Preferences.HidePromptSuggestions {
		t.Fatal("preference not saved", err)
	}
	reopened := New(b, "test", "/workspace", nil)
	if err := reopened.AttachStore(store); err != nil || !reopened.preferences.HidePromptSuggestions {
		t.Fatal("preference not restored", err)
	}
	if err := tester.Click("切换预测下一条输入"); err != nil {
		t.Fatal(err)
	}
	if !claude.enabled || owner.suggestion != nil {
		t.Fatal("re-enabling must wait for a fresh turn")
	}
}

func TestPromptSuggestionClaudeTurnOwnership(t *testing.T) {
	a := New(nil, "test", "/workspace", nil)
	if err := a.RegisterBackend(agent.Claude, "fixture", stubBackend{}); err != nil {
		t.Fatal(err)
	}
	a.kind, a.runtimeKey = agent.Claude, "fixture"
	a.State.ThreadID, a.State.TurnID = "thread", "now"
	a.startPromptSuggestion()
	e := agent.Event{Method: "sasa/promptSuggestion", Params: []byte(`{"threadId":"thread","turnId":"old","text":"过期"}`)}
	e.Session.Agent, e.Session.Runtime, e.Session.SessionID = agent.Claude, "fixture", "thread"
	a.applyBatch([]agent.Event{e})
	if a.visiblePromptSuggestion() != "" {
		t.Fatal("accepted stale suggestion")
	}
	e.Params = []byte(`{"threadId":"thread","turnId":"now","text":"继续"}`)
	a.applyBatch([]agent.Event{e})
	if a.visiblePromptSuggestion() != "继续" {
		t.Fatal("missing current suggestion")
	}
	a.closeSessionTab(a.session)
	a.applyBatch([]agent.Event{e})
	if a.suggestion != nil {
		t.Fatal("closed session retained suggestion")
	}
}

package ui

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestColdStartupShowsHistoryBeforeNativeRecovery(t *testing.T) {
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(string(kind), func(t *testing.T) {
			runtime := ""
			if kind == agent.Claude {
				runtime = "/claude"
			}
			dir := t.TempDir()
			store, err := storage.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			before := New(nil, "test", "/first", nil)
			if err := before.AttachStore(store); err != nil {
				t.Fatal(err)
			}
			before.kind, before.runtimeKey = kind, runtime
			before.State.ThreadID, before.State.Draft = "native", "keep my draft"
			before.State.Messages = []*app.Message{
				{ID: "local-u", NativeID: "u", TurnID: "old-turn", Role: "user", Done: true, Delivery: "sent", Text: "old task"},
				{ID: "reply", TurnID: "old-turn", Role: "assistant", Done: true, Text: "cached answer"},
			}
			before.saved.Anchor = "u"
			if err := before.persist(); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			store, err = storage.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			a := New(nil, "test", "", nil)
			a.SetStartup(func(context.Context, func(RuntimeConnection)) {})
			if err := a.AttachStore(store); err != nil {
				t.Fatal(err)
			}
			tester := native.NewTester(a.view, 1300, 820)
			if !tester.HasText("cached answer") || tester.HasText("从一个清晰的任务开始") ||
				!tester.HasText("正在恢复会话") || a.canSend() || a.loaded || len(a.State.Messages) != 0 {
				t.Fatal("first frame did not show an isolated display copy while waiting for the runtime")
			}
			if a.saved.Anchor != "u" || !a.hasSavedAnchor() || a.State.Draft != "keep my draft" {
				t.Fatal("startup changed the saved reading anchor or draft")
			}
			if err := a.persist(); err != nil {
				t.Fatal(err)
			}
			backend := recoveredBackend("completed")
			backend.err = errors.New("temporarily unavailable")
			queue := make(chan func(), 8)
			a.dispatch = func(fn func()) { queue <- fn }
			t.Cleanup(func() { close(a.shutdown) })
			a.installRuntime(RuntimeConnection{Kind: kind, Runtime: runtime, Backend: backend})
			if !a.recovering || a.canSend() || !tester.HasText("cached answer") {
				t.Fatal("runtime connection prematurely cleared the preview or allowed sending")
			}
			pumpUpdate(t, queue)
			tester.Frame()
			if a.canSend() || a.State.Error == "" || !tester.HasText("cached answer") {
				t.Fatal("native recovery failure should retain the readable preview and block sending")
			}
			backend.err = nil
			a.recoverSession(a.session)
			pumpUpdate(t, queue)
			tester.Frame()
			if !a.loaded || !a.canSend() || len(a.startupMessages) != 0 || a.State.Draft != "keep my draft" ||
				a.saved.Anchor != "u" || !a.hasSavedAnchor() || len(a.State.Messages) != 3 ||
				!tester.HasText("native result") || tester.HasText("cached answer") {
				t.Fatal("native reconciliation did not replace the preview and restore the original reading and send state")
			}
		})
	}
}

func TestColdStartupWithoutMatchingHistoryPreviewShowsRecovery(t *testing.T) {
	for _, preview := range []*storage.HistoryPreview{
		nil,
		{Session: 1, Thread: agent.SessionKey{Agent: agent.Claude, Runtime: "/other", SessionID: "native"},
			Cwd: "/first", Messages: []storage.PreviewMessage{{ID: "reply", TurnID: "turn", Role: "assistant", Text: "foreign reply"}}},
	} {
		store, err := storage.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { store.Close() })
		if err := store.Save(storage.Snapshot{
			Selected: 1, OpenTabs: []int{1}, HistoryPreview: preview,
			Sessions: []storage.Session{{ID: 1, Cwd: "/first", ThreadID: "native"}},
		}); err != nil {
			t.Fatal(err)
		}
		a := New(nil, "test", "", nil)
		a.SetStartup(func(context.Context, func(RuntimeConnection)) {})
		if err := a.AttachStore(store); err != nil {
			t.Fatal(err)
		}
		tester := native.NewTester(a.view, 1100, 800)
		if !tester.HasText("正在恢复会话") || tester.HasText("从一个清晰的任务开始") || tester.HasText("foreign reply") || a.canSend() {
			t.Fatal("unverified history without a matching preview should show recovery state")
		}
	}
}

func TestStoredHistoryPreviewKeepsOnlyBoundedDisplayMessages(t *testing.T) {
	a := New(nil, "test", "/first", nil)
	a.State.ThreadID, a.State.TurnID, a.State.Busy = "native", "running", true
	for range historyPreviewRows {
		a.State.Messages = append(a.State.Messages, &app.Message{
			ID: "answer", Role: "assistant", TurnID: "completed", Done: true, Text: strings.Repeat("界", historyPreviewTextBytes/2),
		})
	}
	a.State.Messages = append(a.State.Messages,
		&app.Message{ID: "tool", Role: "tool", TurnID: "completed", Done: true, Text: "tool output"},
		&app.Message{ID: "unconfirmed", Role: "user", TurnID: "completed", Done: true, Delivery: "pending", Text: "unconfirmed input"},
		&app.Message{ID: "streaming", Role: "assistant", TurnID: "running", Done: true, Text: "current output"},
	)
	preview := a.snapshotHistoryPreview(sessionTabID(a.id))
	if preview == nil || len(preview.Messages) == 0 || len(preview.Messages) >= historyPreviewRows {
		t.Fatal("history was not bounded by its encoded size")
	}
	raw, err := json.Marshal(preview)
	if err != nil || len(raw) > historyPreviewBytes || !utf8.ValidString(preview.Messages[0].Text) ||
		strings.Contains(string(raw), "current output") || strings.Contains(string(raw), "unconfirmed input") || strings.Contains(string(raw), "tool output") {
		t.Fatalf("invalid or unverified data retained in %d-byte preview", len(raw))
	}
	if !strings.HasSuffix(preview.Messages[0].Text, "[显示已截断]") || a.State.Messages[0].Text == preview.Messages[0].Text {
		t.Fatal("truncation changed authoritative text or lacked a marker")
	}
}

func TestColdStartupRetainsOriginalAnchorOutsidePreview(t *testing.T) {
	a := New(nil, "test", "/first", nil)
	a.State.ThreadID, a.loaded = "native", false
	a.saved.Anchor, a.saved.AnchorOffset = "older", 80
	a.historyPreview = &storage.HistoryPreview{
		Session: a.id, Thread: agent.SessionKey{Agent: agent.Codex, SessionID: "native"}, Cwd: "/first",
		Messages: []storage.PreviewMessage{{ID: "reply", Role: "assistant", TurnID: "turn", Text: "latest", SentAt: time.Now()}},
	}
	a.restoreHistoryPreview()
	if len(a.startupMessages) != 1 || a.saved.Anchor != "older" || a.saved.AnchorOffset != 80 || a.restoreOffset {
		t.Fatal("displaying a preview without the older row discarded or tried to lay out the saved anchor")
	}
}

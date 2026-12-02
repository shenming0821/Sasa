package ui

import (
	"context"
	"errors"
	"testing"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/codex"
	"github.com/shenming0821/Sasa/internal/storage"
)

type failingHistoryBackend struct {
	threadPagesBackend
	failure error
}

type delayedHistoryBackend struct {
	threadPagesBackend
	release chan struct{}
}

func (b *delayedHistoryBackend) ListThreads(ctx context.Context, cursor *string) (agent.ThreadsPage, error) {
	select {
	case <-b.release:
		return b.threadPagesBackend.ListThreads(ctx, cursor)
	case <-ctx.Done():
		return agent.ThreadsPage{}, ctx.Err()
	}
}

type missingHistoryBackend struct {
	occupiedBackend
}

func (b *missingHistoryBackend) MissingHistoryThreads(_ context.Context, ids []string) ([]agent.ThreadMeta, error) {
	for _, id := range ids {
		if id == "native" {
			return []agent.ThreadMeta{{ID: id, Cwd: b.resumed.Cwd, Preview: "Missing rollout history"}}, nil
		}
	}
	return nil, nil
}

func TestMissingHistoryAppearsAndOpensReadOnly(t *testing.T) {
	backend := &missingHistoryBackend{occupiedBackend: occupiedBackend{recoveryBackend: recoveredBackend("completed")}}
	backend.err = &codex.RPCError{Code: -32600, Message: "no rollout found for thread id native"}
	a := New(backend, "test", backend.resumed.Cwd, nil)
	a.State.ThreadID, a.State.Draft, a.loaded = "native", "keep draft", false
	a.saved.AutoTitle = "清理磁盘空间"
	queue := make(chan func(), 8)
	a.dispatch = func(fn func()) { queue <- fn }
	a.loadThreadList()
	pumpUpdate(t, queue)
	a.historyOpen = true
	tester := native.NewTester(a.view, 1400, 800)
	if !tester.HasText("清理磁盘空间") {
		t.Fatal("saved Sasa title is missing from history")
	}
	if err := tester.Click("打开历史 native"); err != nil {
		t.Fatal(err)
	}
	pumpUpdate(t, queue)
	if !a.loaded || !a.historyReadOnly || a.canSend() || a.State.Draft != "keep draft" ||
		a.snapshot().Sessions[0].Active || len(a.State.Messages) != 3 {
		t.Fatalf("expected readable history with original draft and no writer: %+v", a.session)
	}
	tester.Frame()
	if !tester.HasText(a.State.Notice) {
		t.Fatal("missing read-only history notice")
	}
	if _, visible := tester.Find("重新核验原生会话"); visible {
		t.Fatal("read-only history shows a native session retry button")
	}
	backend.err = nil
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	if a.historyReadOnly || !a.canSend() {
		t.Fatal("restored native source did not re-enable sending")
	}
}

type writableHistoryBackend struct {
	missingHistoryBackend
	continuations int
}

func (b *writableHistoryBackend) ContinueHistory(_ context.Context, _ string, sources []string) (agent.ResumedThread, error) {
	b.continuations++
	r := b.resumed
	r.ThreadMeta.ID = "continued"
	return r, nil
}

func (b *writableHistoryBackend) ResumeThread(_ context.Context, id string) (agent.ResumedThread, error) {
	if id == "native" {
		return agent.ResumedThread{}, &agent.RPCError{Code: -32600, Message: "no rollout found for thread id native"}
	}
	r := b.resumed
	r.ThreadMeta.ID = id
	return r, nil
}

func (b *writableHistoryBackend) ListTurns(_ context.Context, id string, _ *string) (agent.TurnsPage, error) {
	if id == "native" {
		return b.pages[0], nil
	}
	return agent.TurnsPage{}, nil
}

func TestContinuedHistorySurvivesRestart(t *testing.T) {
	backend := &writableHistoryBackend{missingHistoryBackend: missingHistoryBackend{occupiedBackend: occupiedBackend{recoveryBackend: recoveredBackend("inProgress")}}}
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Save(storage.Snapshot{Sessions: []storage.Session{{ID: 1, ThreadID: "native", Cwd: "/first", AutoTitle: "清理磁盘空间", Draft: "继续", Active: true, TurnID: "old-turn"}}, Selected: 1, OpenTabs: []int{1}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		a := New(backend, "test", "/first", nil)
		if err := a.AttachStore(store); err != nil {
			t.Fatal(err)
		}
		q := make(chan func(), 8)
		a.dispatch = func(f func()) { q <- f }
		a.recoverSession(a.session)
		pumpUpdate(t, q)
		if !a.canSend() || a.State.ThreadID != "continued" || len(a.State.Messages) != 3 || a.State.Notice != "" || a.State.Error != "" || a.title() != "清理磁盘空间" || backend.continuations != 1 {
			t.Fatalf("open %d: send=%t id=%s count=%d phase=%s notice=%s error=%s", i, a.canSend(), a.State.ThreadID, len(a.State.Messages), a.State.Phase, a.State.Notice, a.State.Error)
		}
	}
}

func (backend *failingHistoryBackend) ListThreads(ctx context.Context, cursor *string) (agent.ThreadsPage, error) {
	if backend.failure != nil {
		return agent.ThreadsPage{}, backend.failure
	}
	return backend.threadPagesBackend.ListThreads(ctx, cursor)
}

func TestHistoryDisplaysFastSourceWhileOtherSourceIsPending(t *testing.T) {
	codex := &threadPagesBackend{threadPages: []agent.ThreadsPage{{Data: []agent.ThreadMeta{{ID: "codex", Cwd: "/project", Preview: "Codex history"}}}}}
	claude := &delayedHistoryBackend{
		threadPagesBackend: threadPagesBackend{threadPages: []agent.ThreadsPage{{Data: []agent.ThreadMeta{{ID: "claude", Cwd: "/project", Preview: "Claude history"}}}}},
		release:            make(chan struct{}),
	}
	released := false
	t.Cleanup(func() {
		if !released {
			close(claude.release)
		}
	})
	a := New(codex, "test", "/project", nil)
	if err := a.RegisterBackend(agent.Claude, "/claude", claude); err != nil {
		t.Fatal(err)
	}
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.historyOpen = true
	a.openThreadList()
	pumpUpdate(t, queue)
	tester := native.NewTester(a.view, 1400, 800)
	if !a.threadList.loading || !tester.HasText("Codex history") || tester.HasText("Claude history") {
		t.Fatal("fast source was not visible while the other source was pending")
	}
	close(claude.release)
	released = true
	pumpUpdate(t, queue)
	tester.Frame()
	if a.threadList.loading || !tester.HasText("Codex history") || !tester.HasText("Claude history") {
		t.Fatal("slow source did not join the visible catalog")
	}
}

func TestHistoryCombinesAgentsWithIndependentPagination(t *testing.T) {
	cursor := "codex-next"
	codex := &threadPagesBackend{threadPages: []agent.ThreadsPage{
		{Data: []agent.ThreadMeta{{ID: "same", Cwd: "/project", Preview: "Codex task"}}, NextCursor: &cursor},
		{Data: []agent.ThreadMeta{{ID: "same", Cwd: "/project", Preview: "Updated Codex"}, {ID: "other", Cwd: "/other", Preview: "Other project"}}},
	}}
	claude := &threadPagesBackend{threadPages: []agent.ThreadsPage{
		{Data: []agent.ThreadMeta{{ID: "same", Cwd: "/project", Preview: "Claude task"}}},
	}}
	application := New(codex, "test", "/project", nil)
	if err := application.RegisterBackend(agent.Claude, "/claude", claude); err != nil {
		t.Fatal(err)
	}
	queue := make(chan func(), 4)
	application.dispatch = func(update func()) { queue <- update }
	application.loadThreadList()
	application.loadThreadList()
	pumpUpdate(t, queue)
	pumpUpdate(t, queue)
	if len(application.threadList.threads) != 2 || len(codex.cursors) != 1 || len(claude.cursors) != 1 {
		t.Fatal("both Agents were not loaded once or shared IDs were merged")
	}
	application.loadThreadList()
	pumpUpdate(t, queue)
	application.loadThreadList()
	if len(application.threadList.threads) != 3 || len(claude.cursors) != 1 || len(codex.cursors) != 2 || codex.cursors[1] != cursor || application.threadList.cursor != nil {
		t.Fatal("source cursors or exhausted pagination were lost")
	}
	application.historyOpen = true
	tester := native.NewTester(application.view, 1400, 800)
	for _, title := range []string{"Claude task", "Updated Codex"} {
		if !tester.HasText(title) {
			t.Fatal("mixed history row missing", title)
		}
	}
	if tester.HasText("Other project") {
		t.Fatal("current project filter leaked another project")
	}
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		icon, exists := tester.Find("历史 Agent " + kind.String())
		if !exists || icon.W != 12 || icon.H != 12 {
			t.Fatal("history lost its Agent icon", kind, icon)
		}
	}
	if err := tester.Click("全部项目"); err != nil {
		t.Fatal(err)
	}
	if !tester.HasText("Other project") {
		t.Fatal("all projects omitted history")
	}
	application.historyQuery = "Claude"
	tester.Frame()
	if !tester.HasText("Claude task") || tester.HasText("Updated Codex") {
		t.Fatal("mixed history search failed")
	}
	application.historyQuery = ""
	application.deletedThreads = []storage.DeletedThread{{Agent: agent.Claude, Runtime: "/claude", ThreadID: "same"}}
	tester.Frame()
	if tester.HasText("Claude task") || !tester.HasText("Updated Codex") {
		t.Fatal("hidden history crossed Agent identity")
	}
}

func TestHistoryKeepsSuccessfulSourceAndRetriesFailure(t *testing.T) {
	codex := &threadPagesBackend{threadPages: []agent.ThreadsPage{{Data: []agent.ThreadMeta{{ID: "codex", Cwd: "/project"}}}}}
	claude := &failingHistoryBackend{
		failure:            errors.New("temporarily unavailable"),
		threadPagesBackend: threadPagesBackend{threadPages: []agent.ThreadsPage{{Data: []agent.ThreadMeta{{ID: "claude", Cwd: "/project"}}}}},
	}
	application := New(codex, "test", "/project", nil)
	if err := application.RegisterBackend(agent.Claude, "/claude", claude); err != nil {
		t.Fatal(err)
	}
	queue := make(chan func(), 4)
	application.dispatch = func(update func()) { queue <- update }
	application.loadThreadList()
	pumpUpdate(t, queue)
	pumpUpdate(t, queue)
	if len(application.threadList.threads) != 1 || application.threadList.threads[0].Agent != agent.Codex || application.threadList.err == "" {
		t.Fatal("failed source hid available history or lost its error")
	}
	claude.failure = nil
	application.loadThreadList()
	pumpUpdate(t, queue)
	if len(application.threadList.threads) != 2 || len(codex.cursors) != 1 || application.threadList.err != "" {
		t.Fatal("retry reloaded the exhausted source or lost history")
	}
}

func TestHistoryOpensTheRowAgentInsteadOfDefault(t *testing.T) {
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(string(kind), func(t *testing.T) {
			application := New(stubBackend{}, "test", "/project", nil)
			application.defaultAgent = agent.Claude
			application.lastModels = map[string]string{modelPreferenceKey(agent.Claude, "/claude"): "claude-model"}
			application.agentErrors = map[agent.AgentKind]string{agent.Claude: "unavailable"}
			runtime := ""
			if kind == agent.Claude {
				runtime = "/claude"
			}
			application.threadList.threads = []agent.ThreadMeta{{Agent: kind, Runtime: runtime, ID: "target", Cwd: "/project", Preview: "History target"}}
			application.historyOpen = true
			tester := native.NewTester(application.view, 1400, 800)
			if err := tester.RightClick("打开历史 target"); err != nil {
				t.Fatal(err)
			}
			if err := tester.ChooseMenuItem("重命名"); err != nil {
				t.Fatal(err)
			}
			if application.sessionRenameTarget.kind != kind || application.sessionRenameTarget.runtimeKey != runtime {
				t.Fatal("rename targeted the current Agent instead of the row")
			}
			application.sessionRenameOpen = false
			tester.Frame()
			if err := tester.Click("打开历史 target"); err != nil {
				t.Fatal(err)
			}
			if application.kind != kind || application.runtimeKey != runtime || application.State.Agent != kind || application.State.ThreadID != "target" {
				t.Fatal("opened history under the wrong Agent or runtime")
			}
			if kind == agent.Codex && (application.selectedModel != "" || application.State.Disconnected) {
				t.Fatal("Claude default model or failure leaked into Codex history")
			}
		})
	}
}

func TestHistoryPanelRemovesProjectCaption(t *testing.T) {
	application := New(stubBackend{}, "test", "/project/Sasa", nil)
	tester := native.NewTester(application.historyPanel, 360, 600)
	if tester.HasText("Sasa") || !tester.HasText("当前项目") || !tester.HasText("全部项目") {
		t.Fatal("history scope retained the redundant project caption or lost the controls")
	}
}

func TestHistoryEmptySourcesAreNotReloaded(t *testing.T) {
	codex := &threadPagesBackend{threadPages: []agent.ThreadsPage{{}}}
	claude := &threadPagesBackend{threadPages: []agent.ThreadsPage{{}}}
	application := New(codex, "test", "/project", nil)
	if err := application.RegisterBackend(agent.Claude, "/claude", claude); err != nil {
		t.Fatal(err)
	}
	queue := make(chan func(), 4)
	application.dispatch = func(update func()) { queue <- update }
	application.loadThreadList()
	pumpUpdate(t, queue)
	pumpUpdate(t, queue)
	application.loadThreadList()
	if application.threadList.loading || len(codex.cursors) != 1 || len(claude.cursors) != 1 {
		t.Fatal("empty sources restarted at the first page")
	}
}

func TestHistoryHeadRefreshPrependsAndKeepsPagination(t *testing.T) {
	next := "next"
	codex := &threadPagesBackend{threadPages: []agent.ThreadsPage{
		{Data: []agent.ThreadMeta{{ID: "one", Cwd: "/project", Preview: "one old"}}, NextCursor: &next},
		{Data: []agent.ThreadMeta{{ID: "two", Cwd: "/project", Preview: "two"}}},
	}}
	application := New(codex, "test", "/project", nil)
	queue := make(chan func(), 4)
	application.dispatch = func(update func()) { queue <- update }
	application.loadThreadList()
	pumpUpdate(t, queue)
	application.loadThreadList()
	pumpUpdate(t, queue)
	if len(application.threadList.threads) != 2 || application.threadList.cursor != nil {
		t.Fatal("fixture did not load both pages")
	}
	// The head page gains a new thread and a renamed one; the older page stays.
	codex.threadPages[0].Data = []agent.ThreadMeta{
		{ID: "new", Cwd: "/project", Preview: "brand new"},
		{ID: "one", Cwd: "/project", Preview: "one new"},
	}
	codex.cursors = nil
	application.openThreadList()
	if !application.threadList.loading || len(application.threadList.threads) != 2 {
		t.Fatal("head refresh hid or moved the loaded list")
	}
	pumpUpdate(t, queue)
	threads := application.threadList.threads
	if len(threads) != 3 || threads[0].ID != "new" || threads[1].ID != "one" || threads[1].Preview != "one new" || threads[2].ID != "two" {
		t.Fatal("head refresh did not prepend new rows or update in place", threads)
	}
	if len(codex.cursors) != 1 || codex.cursors[0] != "" || application.threadList.cursor != nil {
		t.Fatal("head refresh paginated or restarted the catalog")
	}
	if state := application.threadList.sources[backendKey{kind: agent.Codex}]; !state.loaded || state.cursor != nil {
		t.Fatal("head refresh rewrote source pagination state")
	}
}

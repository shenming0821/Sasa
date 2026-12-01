package ui

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
	"github.com/shenming0821/Sasa/internal/storage"
)

type delegationTestBackend struct {
	thread  string
	started chan agent.ThreadLaunch
	sent    chan string
	stopped chan string
}

func (b *delegationTestBackend) StartThread(ctx context.Context, cwd string) (agent.Thread, error) {
	var thread agent.Thread
	thread.Thread.ID, thread.Cwd = b.thread, cwd
	b.started <- agent.ThreadLaunchFrom(ctx)
	return thread, nil
}

func (b *delegationTestBackend) Send(_ context.Context, _, text string) (agent.Turn, error) {
	b.sent <- text
	return agent.Turn{ID: b.thread + "-turn"}, nil
}

func (b *delegationTestBackend) Interrupt(_ context.Context, _, turn string) error {
	b.stopped <- turn
	return nil
}

func (b *delegationTestBackend) Events() <-chan agent.Event { return nil }

func TestDelegatedCompletionStartsParentAfterItsTurnEnds(t *testing.T) {
	testDelegatedLifecycle(t, false, false)
}

func TestDelegatedCancellationWaitsForNativeTerminal(t *testing.T) {
	testDelegatedLifecycle(t, true, false)
}

type delegatedTerminalCleanupBackend struct {
	delegationTestBackend
	startedCleanup chan string
	cleanupResult  chan error
}

func (b *delegatedTerminalCleanupBackend) StopBackgroundTerminals(ctx context.Context, thread string) error {
	b.startedCleanup <- thread
	select {
	case err := <-b.cleanupResult:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestCodexDelegatedCancellationWaitsForTerminalCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	backend := &delegatedTerminalCleanupBackend{startedCleanup: make(chan string, 1), cleanupResult: make(chan error)}
	desktop := New(backend, "", t.TempDir(), nil)
	if err := desktop.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	updates := make(chan func(), 4)
	desktop.dispatch = func(update func()) { updates <- update }
	if err := desktop.startDelegation(); err != nil {
		t.Fatal(err)
	}
	defer desktop.delegation.close()
	defer close(desktop.shutdown)
	child := desktop.session
	child.State.ThreadID, child.State.TurnID, child.State.Busy = "child-thread", "child-turn", true
	child.open = false
	child.State.Messages = []*app.Message{{Role: "tool", TurnID: child.State.TurnID,
		Tool: &app.Tool{Kind: "commandExecution", Status: "inProgress"}}}
	task := delegation.Task{ID: "cleanup", Parent: 2, ParentThread: "parent-thread", ParentTurn: "parent-turn",
		Child: child.id, ChildThread: "child-thread", ChildTurn: "child-turn", Runtime: agent.Codex, Status: delegation.Cancelling}
	if err := desktop.saveDelegation(task); err != nil {
		t.Fatal(err)
	}
	desktop.applyBatch([]agent.Event{delegationTestEvent(agent.Codex, "", "child-thread", "turn/completed",
		`{"turn":{"id":"child-turn","status":"interrupted"}}`)})
	if thread := takeDelegationTestEvent(t, ctx, updates, backend.startedCleanup); thread != task.ChildThread {
		t.Fatalf("wrong thread cleaned: %s", thread)
	}
	if current, _ := desktop.findDelegation(task.ID); current.Status != delegation.Cancelling || !desktop.quitTaskPending(child) {
		t.Fatalf("cleanup pending must delay settlement and quit: %+v", current)
	}
	backend.cleanupResult <- errors.New("failed to verify")
	takeDelegationTestEvent(t, ctx, nil, updates)()
	current, _ := desktop.findDelegation(task.ID)
	if current.Status != delegation.Unknown || current.CleanupTurnStatus != delegation.Interrupted {
		t.Fatalf("unconfirmed cleanup: %+v", current)
	}
	desktop.recoverDelegatedTurns([]agent.HistoryTurn{{ID: task.ChildTurn, Status: "interrupted"}})
	current, _ = desktop.findDelegation(task.ID)
	if current.Status != delegation.Unknown {
		t.Fatalf("history falsely confirmed cleanup: %+v", current)
	}
	if _, err := desktop.cancelDelegation(current); err != nil {
		t.Fatal(err)
	}
	takeDelegationTestEvent(t, ctx, updates, backend.startedCleanup)
	backend.cleanupResult <- nil
	takeDelegationTestEvent(t, ctx, nil, updates)()
	if result, _ := desktop.findDelegation(task.ID); result.Status != delegation.Interrupted ||
		result.CleanupTurnStatus != "" || desktop.quitTaskPending(child) || !child.canReleaseRuntime() {
		t.Fatalf("cleanup confirmed: %+v", result)
	}
}

func TestDelegatedWaitTimeoutStillWakesParent(t *testing.T) {
	testDelegatedLifecycle(t, false, true)
}

func testDelegatedLifecycle(t *testing.T, cancelChild, waitTimeout bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	parentBackend := &delegationTestBackend{thread: "parent", sent: make(chan string, 2)}
	childBackend := &delegationTestBackend{
		thread: "child", started: make(chan agent.ThreadLaunch, 1), sent: make(chan string, 1), stopped: make(chan string, 1),
	}
	a := New(parentBackend, "", t.TempDir(), nil)
	if err := a.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	if err := a.RegisterBackend(agent.Claude, "test", childBackend); err != nil {
		t.Fatal(err)
	}
	ui := make(chan func(), 32)
	a.dispatch = func(run func()) { ui <- run }
	if err := a.startDelegation(); err != nil {
		t.Fatal(err)
	}
	defer a.delegation.close()
	defer close(a.shutdown)
	a.State.ThreadID, a.State.TurnID, a.State.Busy = "parent", "parent-turn", true
	a.State.Policy, a.State.Sandbox = `"on-request"`, `{"type":"workspaceWrite"}`
	a.open = true
	owner := a.id
	runTool := func(name, args string) delegation.Result {
		t.Helper()
		done := make(chan delegationCallResult[any], 1)
		go func() {
			value, err := a.callDelegation(ctx, owner, name, json.RawMessage(args))
			done <- delegationCallResult[any]{value, err}
		}()
		result := takeDelegationTestEvent(t, ctx, ui, done)
		if result.err != nil {
			t.Fatal(result.err)
		}
		return result.value.(delegation.Result)
	}
	args := `{"target":{"runtime":"claude"},"task":"Only this child prompt","clientRequestId":"once"}`
	if waitTimeout {
		args = strings.TrimSuffix(args, "}") + `,"mode":"wait","timeoutMs":1}`
	}
	initial := runTool("delegate_task", args)
	if initial.ChildSession == 0 || initial.ChildSession != a.delegation.tasks[0].Child {
		t.Errorf("initial delegation receipt lost its allocated child: %+v", initial)
	}
	if waitTimeout && (!initial.WaitTimedOut || initial.Next == "") {
		t.Fatalf("timeout must preserve the completion wake: %+v", initial)
	}
	if duplicate := runTool("delegate_task", args); duplicate.TaskID != initial.TaskID {
		t.Fatalf("duplicate delegate created another task: %+v", duplicate)
	}
	if launch := takeDelegationTestEvent(t, ctx, ui, childBackend.started); !launch.Delegated || !launch.ReadOnly || launch.MCPURL == "" {
		t.Fatal("child launch lost its restricted delegation tools")
	}
	if text := takeDelegationTestEvent(t, ctx, ui, childBackend.sent); text != "Only this child prompt" {
		t.Fatalf("child prompt: %q", text)
	}
	if len(a.delegationPanes) != 1 || a.delegationPanes[0].parent != a.session || !a.delegationPanes[0].view.sideVisible {
		t.Fatal("delegation did not open one child pane beside its parent")
	}
	a.applyBatch([]agent.Event{delegationTestEvent(agent.Claude, "test", "child", "turn/started", `{"turn":{"id":"child-turn"}}`)})

	a.preferences.DelegationDisabled = true
	if retry := runTool("delegate_task", args); retry.TaskID != initial.TaskID || len(a.delegation.tasks) != 1 {
		t.Fatalf("retry did not return the accepted task: %+v", retry)
	}
	taskArgs := `{"taskId":"` + initial.TaskID + `"}`
	if cancelChild {
		result := runTool("task_cancel", taskArgs)
		if result.Status != delegation.Cancelling {
			t.Fatalf("cancel requested: %+v", result)
		}
		if turn := takeDelegationTestEvent(t, ctx, ui, childBackend.stopped); turn != "child-turn" {
			t.Fatalf("wrong turn interrupted: %s", turn)
		}
		a.applyBatch([]agent.Event{delegationTestEvent(agent.Claude, "test", "child", "turn/completed", `{"turn":{"id":"child-turn","status":"interrupted"}}`)})
		result = runTool("task_status", taskArgs)
		if result.Status != delegation.Interrupted {
			t.Fatalf("cancel terminal: %+v", result)
		}
		return
	}
	a.applyBatch([]agent.Event{delegationTestEvent(agent.Codex, "", "parent", "turn/completed", `{"turn":{"id":"parent-turn","status":"completed"}}`)})
	if a.State.Busy {
		t.Fatal("parent should be idle before child finishes")
	}
	a.State.Draft = "keep this draft"
	a.applyBatch([]agent.Event{
		delegationTestEvent(agent.Claude, "test", "child", "item/completed", `{"turnId":"child-turn","item":{"id":"reply","type":"agentMessage","text":"verified answer"}}`),
		delegationTestEvent(agent.Claude, "test", "child", "turn/completed", `{"turn":{"id":"child-turn","status":"completed"}}`),
	})
	if text := takeDelegationTestEvent(t, ctx, ui, parentBackend.sent); !strings.Contains(text, initial.TaskID) || strings.Contains(text, "verified answer") {
		t.Fatalf("wake message: %q", text)
	}
	if a.State.Draft != "keep this draft" {
		t.Fatal("wake consumed the user draft")
	}
	result := runTool("task_status", taskArgs)
	if result.Status != delegation.Completed || result.Summary != "verified answer" {
		t.Fatalf("result: %+v", result)
	}
	tasks, err := store.DelegatedTasks()
	if err != nil || len(tasks) != 1 || tasks[0].Delivery != "read" {
		t.Fatalf("persisted delivery: %+v %v", tasks, err)
	}
}

func TestDelegatedWorktreeUsesParentCommitAndRelativeDirectory(t *testing.T) {
	repo, dataDir := t.TempDir(), t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	runGit("init", "-q")
	cwd := filepath.Join(repo, "nested")
	if err := os.Mkdir(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(cwd, "test.txt")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("committed")
	runGit("add", ".")
	runGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-qm", "base")
	write("working edit")
	checkout, err := createDelegationWorktree(context.Background(), dataDir, delegation.Task{ID: "fixture", Cwd: cwd})
	if err != nil || filepath.Base(checkout) != "nested" {
		t.Fatalf("checkout: %s %v", checkout, err)
	}
	raw, err := os.ReadFile(filepath.Join(checkout, "test.txt"))
	if err != nil || string(raw) != "committed" {
		t.Fatalf("isolated source: %q %v", raw, err)
	}
	raw, err = os.ReadFile(file)
	if err != nil || string(raw) != "working edit" {
		t.Fatalf("parent checkout changed: %q %v", raw, err)
	}
}

func TestDelegationRecoverySettlesOnlyMatchingNativeTurn(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	task := delegation.Task{
		ID: "recover", Parent: 1, ParentThread: "parent", ParentTurn: "parent-turn",
		Child: 2, ChildThread: "child", ChildTurn: "child-turn", Status: delegation.Running,
	}
	if err := store.SaveDelegatedTask(task); err != nil {
		t.Fatal(err)
	}
	a := New(nil, "", t.TempDir(), nil)
	if err := a.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	if err := a.startDelegation(); err != nil {
		t.Fatal(err)
	}
	defer a.delegation.close()
	child := &session{id: 2, State: app.New(t.TempDir())}
	child.State.ThreadID = "child"
	child.State.Messages = []*app.Message{{Role: "assistant", TurnID: "child-turn", Text: "native result"}}
	a.sessions = append(a.sessions, child)
	bound := a.forSession(child)
	bound.recoverDelegatedTurns([]agent.HistoryTurn{{ID: "unrelated-turn", Status: "completed"}})
	if pending, _ := a.findDelegation(task.ID); pending.Status != delegation.Unknown {
		t.Fatalf("unrelated turn settled task: %+v", pending)
	}
	bound.recoverDelegatedTurns([]agent.HistoryTurn{{ID: "child-turn", Status: "completed"}})
	if result, _ := a.findDelegation(task.ID); result.Status != delegation.Completed || result.Summary != "native result" || result.Delivery != "pending" {
		t.Fatalf("recovered task result: %+v", result)
	}
}

func takeDelegationTestEvent[T any](t *testing.T, ctx context.Context, ui <-chan func(), events <-chan T) T {
	t.Helper()
	for {
		select {
		case operation := <-ui:
			operation()
		case event := <-events:
			return event
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func delegationTestEvent(kind agent.AgentKind, runtime, thread, method, params string) agent.Event {
	return agent.Event{Method: method, Params: json.RawMessage(params), Session: agent.SessionKey{
		Agent: kind, Runtime: runtime, SessionID: thread,
	}}
}

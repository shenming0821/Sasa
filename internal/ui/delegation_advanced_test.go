package ui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestDelegationBranchWaitsForNestedResultDelivery(t *testing.T) {
	desktop := advancedDelegationTestDesktop(t)
	parent := delegation.Task{ID: "parent", Parent: desktop.id, ParentThread: "root-thread", Child: 10, ChildThread: "child-thread",
		Status: delegation.Running, Wake: true}
	nested := delegation.Task{ID: "nested", Parent: parent.Child, ParentThread: parent.ChildThread, Status: delegation.Running, Wake: true, Title: "Nested review"}
	for _, task := range []delegation.Task{parent, nested} {
		if err := desktop.saveDelegation(task); err != nil {
			t.Fatal(err)
		}
	}
	if depth := desktop.delegationDepth(nested); depth != 2 {
		t.Fatalf("nesting depth=%d", depth)
	}
	desktop.finishDelegation(parent, delegation.Completed, "first reply")
	parent, _ = desktop.findDelegation(parent.ID)
	if parent.Terminal() || parent.BranchStatus != delegation.Completed || parent.Delivery != "" {
		t.Fatalf("ancestor should wait: %+v", parent)
	}
	desktop.finishDelegation(nested, delegation.Completed, "nested result")
	desktop.settleDelegationBranch(parent)
	parent, _ = desktop.findDelegation(parent.ID)
	if parent.Terminal() {
		t.Fatal("ancestor settled before delivering the nested result")
	}
	nested, _ = desktop.findDelegation(nested.ID)
	nested.Delivery = "read"
	if err := desktop.saveDelegation(nested); err != nil {
		t.Fatal(err)
	}
	desktop.finishDelegation(parent, delegation.Completed, "final reply")
	parent, _ = desktop.findDelegation(parent.ID)
	if parent.Status != delegation.Completed || parent.Delivery != "pending" || !strings.Contains(parent.Summary, "nested result") {
		t.Fatalf("ancestor lost aggregated result: %+v", parent)
	}
}

func TestCancellingIdleDelegationCancelsPreparingDescendant(t *testing.T) {
	desktop := advancedDelegationTestDesktop(t)
	child := &session{id: 10, loaded: true, State: app.New(t.TempDir())}
	child.State.ThreadID = "child-thread"
	desktop.sessions = append(desktop.sessions, child)
	parent := delegation.Task{ID: "parent", Parent: desktop.id, Child: child.id, ChildThread: child.State.ThreadID, Status: delegation.Running, BranchStatus: delegation.Completed}
	nested := delegation.Task{ID: "nested", Parent: child.id, ParentThread: child.State.ThreadID, Status: delegation.Preparing}
	for _, task := range []delegation.Task{parent, nested} {
		if err := desktop.saveDelegation(task); err != nil {
			t.Fatal(err)
		}
	}
	parent, err := desktop.cancelDelegation(parent)
	if err != nil {
		t.Fatal(err)
	}
	nested, _ = desktop.findDelegation(nested.ID)
	if parent.Status != delegation.Interrupted || nested.Status != delegation.Interrupted || nested.Delivery != "read" {
		t.Fatalf("recursive cancellation failed: parent=%+v nested=%+v", parent, nested)
	}
}

func TestDelegatedQuestionValidatesOptionsAndKeepsSecretRequestsLocal(t *testing.T) {
	request := &app.Interaction{Status: "待处理", Answers: []string{"original draft"}, Request: agent.Interaction{
		ID: json.RawMessage(`"ask"`), TurnID: "child-turn", Method: "item/tool/requestUserInput",
		Questions: []agent.Question{{ID: "choice", Options: []agent.Option{{Label: "First"}, {Label: "Second"}}}},
	}}
	if !relayableQuestion(request) {
		t.Fatal("non-secret question cannot be relayed")
	}
	if _, err := delegatedQuestionResponse(request, map[string][]string{"choice": {"Invented"}}); err == nil {
		t.Fatal("accepted an unsupported choice")
	}
	result, err := delegatedQuestionResponse(request, map[string][]string{"choice": {"Second"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	if string(raw) != `{"answers":{"choice":{"answers":["Second"]}}}` || request.Answers[0] != "original draft" || request.Status != "待处理" {
		t.Fatalf("invalid relay payload or modified form: %s", raw)
	}
	request.Request.Questions[0].IsSecret = true
	if relayableQuestion(request) {
		t.Fatal("secret questions must be handled in the native form")
	}
}

func TestDelegatedQuestionWakesIdleParentAndRoutesResponse(t *testing.T) {
	desktop := advancedDelegationTestDesktop(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	parentBackend := &delegationTestBackend{thread: "parent", sent: make(chan string, 2)}
	childBackend := &delegationApprovalBackend{responses: make(chan string, 1)}
	desktop.backend = parentBackend
	if err := desktop.RegisterBackend(agent.Claude, "test", childBackend); err != nil {
		t.Fatal(err)
	}
	updates := make(chan func(), 16)
	desktop.dispatch = func(operation func()) { updates <- operation }
	parent := desktop.session
	parent.State.ThreadID, parent.State.TurnID, parent.loaded = "parent", "previous-turn", true
	parent.State.Draft = "preserve draft"
	child := &session{id: parent.id + 1, kind: agent.Claude, runtimeKey: "test", loaded: true, State: app.New(t.TempDir())}
	child.State.ThreadID, child.State.TurnID, child.State.Busy = "child", "child-turn", true
	request := &app.Interaction{Status: "待处理", Request: agent.Interaction{
		ID: json.RawMessage(`"child-question"`), ThreadID: "child", TurnID: "child-turn", Method: "item/tool/requestUserInput",
		Questions: []agent.Question{{ID: "choice", Question: "Which option?", Options: []agent.Option{{Label: "First"}}}},
	}}
	child.State.Messages = append(child.State.Messages, &app.Message{Role: "interaction", Interaction: request})
	desktop.sessions = append(desktop.sessions, child)
	task := delegation.Task{ID: "task", Parent: parent.id, ParentThread: "parent", Child: child.id,
		ChildThread: "child", ChildTurn: "child-turn", Status: delegation.Waiting}
	if err := desktop.saveDelegation(task); err != nil {
		t.Fatal(err)
	}
	desktop.progressDelegations()
	questionID := delegationQuestionID(task, request.Request)
	if text := takeDelegationTestEvent(t, ctx, updates, parentBackend.sent); text != delegationQuestionNotice(task.ID, questionID) {
		t.Fatalf("incorrect wake: %q", text)
	}
	desktop.applyBatch([]agent.Event{delegationTestEvent(agent.Codex, "", "parent", "turn/started", `{"turn":{"id":"parent-turn"}}`)})
	if parent.State.Draft != "preserve draft" {
		t.Fatal("question wake replaced the draft")
	}
	done := make(chan error, 1)
	go func() {
		args, _ := json.Marshal(map[string]any{
			"taskId": task.ID, "questionId": questionID, "action": "respond", "answers": map[string][]string{"choice": {"First"}},
		})
		_, err := desktop.callDelegation(ctx, parent.id, "task_question", args)
		done <- err
	}()
	if err := takeDelegationTestEvent(t, ctx, updates, done); err != nil {
		t.Fatal(err)
	}
	if id := takeDelegationTestEvent(t, ctx, updates, childBackend.responses); id != `"child-question"` {
		t.Fatalf("answer sent to %s", id)
	}
	for request.Status == "提交中" {
		takeDelegationTestEvent(t, ctx, nil, updates)()
	}
	if request.Status != "已响应" {
		t.Fatalf("response status=%s", request.Status)
	}
}

func TestNativeCodexAgentCardTracksTerminalActivityAndOriginalTurn(t *testing.T) {
	desktop := New(nil, "", t.TempDir(), nil)
	desktop.State.ThreadID = "parent"
	desktop.State.Begin("parent asked")
	apply := func(method, params string) {
		desktop.State.Apply(agent.Event{Method: method, Params: json.RawMessage(params)})
	}
	apply("turn/started", `{"threadId":"parent","turn":{"id":"native-turn"}}`)
	desktop.State.Messages[0].TurnID = "native-turn"
	apply("item/completed", `{"threadId":"parent","turnId":"native-turn","item":{"type":"collabAgentToolCall","id":"spawn","tool":"spawnAgent","recipient":"ignored","receiverThreadIds":["child"],"agentsStates":{"child":{"status":"running"}},"prompt":"Review this change","status":"completed"}}`)
	apply("turn/completed", `{"threadId":"parent","turn":{"id":"native-turn","status":"completed"}}`)
	apply("item/completed", `{"threadId":"parent","turnId":"native-turn","item":{"type":"subAgentActivity","id":"late","agentThreadId":"child","kind":"completed"}}`)
	rows := desktop.conversationRows()
	cards := desktop.delegationTimeline(rows)
	if items := cards[0]; len(items) != 1 || items[0].native == nil || items[0].task.Status != delegation.Completed || items[0].task.Title != "Review this change" {
		t.Fatalf("native card missing or incorrect: %+v", cards)
	}
	if _, err := nativeSubagentHistory(json.RawMessage(`{"thread":{"id":"child","parentThreadId":"other"}}`), "parent", "child"); err == nil {
		t.Fatal("accepted a thread with a mismatching parent")
	}
}

func TestNativeSubagentLaunchOpensRightPanesOnce(t *testing.T) {
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(kind.String(), func(t *testing.T) {
			desktop := New(nil, "", t.TempDir(), nil)
			desktop.kind = kind
			desktop.State.ThreadID = "parent"
			tester := native.NewTester(desktop.view, 1200, 800)
			var events []agent.Event
			for _, id := range []string{"one", "two", "three"} {
				item := `"type":"collabAgentToolCall","tool":"spawnAgent","receiverThreadIds":["` + id + `"]`
				if kind == agent.Claude {
					item = `"type":"dynamicToolCall","tool":"Agent"`
				}
				events = append(events, delegationTestEvent(kind, "", "parent", "item/started", `{"threadId":"parent","turnId":"turn","item":{"id":"`+id+`",`+item+`}}`))
			}
			desktop.applyBatch(events)
			tester.Frame()
			var last native.Rect
			for _, id := range []string{"one", "two", "three"} {
				bounds, ok := tester.Find("子代理时间线 native:" + id)
				if !ok || bounds.X < 600 || bounds.H < 200 || bounds.Y < last.Y+last.H {
					t.Fatalf("%s not stacked on the right: %+v", id, bounds)
				}
				last = bounds
			}
			desktop.closeDelegationPane(desktop.delegationPanes[1])
			desktop.applyBatch(events)
			tester.Frame()
			if len(desktop.delegationPanes) != 2 || desktop.delegationPanes[1].native.child.task.ID != "native:three" {
				t.Fatal("replayed launch replaced a sibling or reopened a closed pane")
			}
			if kind == agent.Codex {
				desktop.applyBatch([]agent.Event{delegationTestEvent(kind, "", "", "item/completed", `{"threadId":"parent","turnId":"turn","item":{"id":"wait","type":"collabAgentToolCall","tool":"wait","agentsStates":{"one":{"status":"completed","message":"first answer"},"three":{"status":"completed","message":"third answer"}}}}`)})
				tester.Frame()
				for i, reply := range []string{"first answer", "third answer"} {
					child := desktop.delegationPanes[i].native.child
					if child.task.Status != delegation.Completed || child.task.Summary != reply || !tester.HasText(reply) {
						t.Fatalf("Codex pane missed its completion: %+v", child.task)
					}
				}
			}
			desktop.newSession(desktop.State.Cwd)
			tester.Frame()
			if len(desktop.delegationPanes) != 0 {
				t.Fatal("child panes leaked into another chat")
			}
		})
	}
}

func TestNativeClaudeSubagentSharesRightSplitWithDelegatedSession(t *testing.T) {
	desktop := New(nil, "", t.TempDir(), nil)
	desktop.kind = agent.Claude
	desktop.State.ThreadID = "parent"
	desktop.saved.CustomTitle = "Parent chat"
	desktop.State.Messages = []*app.Message{
		{ID: "user", TurnID: "turn", Role: "user", Text: "Review the file"},
		{ID: "agent-call", TurnID: "turn", Role: "tool", Tool: &app.Tool{Kind: "dynamicToolCall", Name: "Agent",
			Input: `{"description":"Inspect the changes","prompt":"Review this file"}`, Status: "completed"}},
		{ID: "native-reply", TurnID: "turn", Role: "tool", Tool: &app.Tool{Kind: "subagentMessage", ParentToolID: "agent-call", Output: "Read-only child content"}},
	}
	tester := native.NewTester(desktop.view, 1000, 650)
	tester.SetPreferences(native.Preferences{ReduceMotion: true})
	if tester.HasText("Read-only child content") {
		t.Fatal("native child narration was rendered in the parent")
	}
	if err := tester.Click("打开子代理"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if !tester.HasText("Review the file") || !tester.HasText("Read-only child content") {
		t.Fatalf("missing parent or native timeline: %v", tester.Texts())
	}
	child := &session{id: 42, loaded: true, State: app.New(desktop.State.Cwd)}
	desktop.sessions = append(desktop.sessions, child)
	desktop.openDelegationChild(child)
	tester.Frame()
	left, okLeft := tester.Find("Review the file")
	top, okTop := tester.Find("子代理时间线 native:agent-call")
	bottom, okBottom := tester.Find("子会话分屏 42")
	if !okLeft || !okTop || !okBottom || left.X >= top.X || top.X != bottom.X || top.Y+top.H > bottom.Y || top.H < 200 || bottom.H < 200 {
		t.Fatalf("unexpected split geometry: parent=%+v native=%+v delegated=%+v", left, top, bottom)
	}
	if err := tester.Click("打开子代理"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if len(desktop.delegationPanes) != 2 {
		t.Fatal("reopening a native child duplicated its pane")
	}
	tester.Key(native.Cmd, native.KeyW)
	tester.Frame()
	remaining, found := tester.Find("子会话分屏 42")
	if tester.HasText("Read-only child content") || !found || remaining.H <= bottom.H || !child.sideVisible {
		t.Fatalf("closing focused native pane affected sibling: %+v", remaining)
	}
}

func advancedDelegationTestDesktop(t *testing.T) *App {
	t.Helper()
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	desktop := New(nil, "", t.TempDir(), nil)
	if err := desktop.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	if err := desktop.startDelegation(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(desktop.delegation.close)
	return desktop
}

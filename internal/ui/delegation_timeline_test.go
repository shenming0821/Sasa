package ui

import (
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestDelegationTimelineUsesOriginatingTurn(t *testing.T) {
	desktop := New(nil, "", t.TempDir(), nil)
	desktop.State.ThreadID = "parent"
	wrongTurn := &app.Tool{Kind: "mcpToolCall", Name: "sasa/delegate_task", Output: `{"taskId":"one"}`}
	codexCall := &app.Tool{Kind: "mcpToolCall", Name: "sasa/delegate_task", Output: `{"content":[{"type":"text","text":"{\"taskId\":\"one\"}"}]}`}
	claudeCall := &app.Tool{Kind: "dynamicToolCall", Name: "mcp__sasa__delegate_task", Output: `[{"type":"text","text":"{\"taskId\":\"two\"}"}]`}
	desktop.State.Messages = []*app.Message{
		{ID: "older", Role: "user", TurnID: "earlier"},
		{ID: "wrong-call", Role: "tool", TurnID: "earlier", Tool: wrongTurn},
		{ID: "question", Role: "user", TurnID: "launch", Timing: &app.TurnTiming{Finished: time.Now()}},
		{ID: "codex-call", Role: "tool", TurnID: "launch", Tool: codexCall},
		{ID: "claude-call", Role: "tool", TurnID: "launch", Tool: claudeCall},
		{ID: "answer", Role: "assistant", TurnID: "launch", Text: "子任务已派出"},
		{ID: "later", Role: "user", TurnID: "next"},
	}
	first := delegation.Task{ID: "one", Parent: desktop.id, ParentThread: "parent", ParentTurn: "launch", Status: delegation.Running}
	second := first
	second.ID, second.Status = "two", delegation.Completed
	unloaded := first
	unloaded.ID, unloaded.ParentTurn = "unloaded", "past"
	otherThread := first
	otherThread.ID, otherThread.ParentThread = "unrelated", "replaced"
	desktop.delegation = &delegationState{tasks: []delegation.Task{first, second, unloaded, otherThread}}

	for _, expanded := range []bool{false, true} {
		desktop.expandedProcesses = map[string]bool{"question": expanded}
		rows := desktop.conversationRows()
		items := desktop.delegationTimeline(rows)
		if len(items) != 1 {
			t.Fatalf("expanded=%v: cards appeared in other turns: %+v", expanded, items)
		}
		for index, tasks := range items {
			if rows[index].message.ID != "question" || len(tasks) != 2 || tasks[0].call != codexCall || tasks[1].call != claudeCall {
				t.Fatalf("expanded=%v: wrong anchor, order or call details: %+v", expanded, tasks)
			}
		}
	}
}

func TestDelegationTimelineRestoredCardDetailsAndActions(t *testing.T) {
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	desktop := New(nil, "", t.TempDir(), nil)
	if err := desktop.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	parent := desktop.session
	parent.State.ThreadID = "parent"
	child := &session{id: parent.id + 1, kind: agent.Claude, loaded: true, State: app.New(parent.State.Cwd)}
	desktop.sessions = append(desktop.sessions, child)
	now := time.Now()
	completed := delegation.Task{
		ID: "finished", Parent: parent.id, ParentThread: "parent", ParentTurn: "launch",
		Child: child.id, Runtime: agent.Claude, Title: "找出漏测场景", Model: "provider/model",
		Status: delegation.Completed, Summary: "空列表缺少测试", StartedAt: now.Add(-18 * time.Second), FinishedAt: now, Delivery: "read",
	}
	if err := store.SaveDelegatedTask(completed); err != nil {
		t.Fatal(err)
	}
	if err := desktop.startDelegation(); err != nil {
		t.Fatal(err)
	}
	defer desktop.delegation.close()
	preparing := delegation.Task{
		ID: "preparing", Parent: parent.id, ParentThread: "parent", ParentTurn: "launch",
		Runtime: agent.Codex, Title: "准备检查文档", Status: delegation.Preparing, StartedAt: now,
	}
	if err := desktop.saveDelegation(preparing); err != nil {
		t.Fatal(err)
	}
	parent.State.Messages = []*app.Message{
		{ID: "question", Role: "user", TurnID: "launch", Text: "请派一个子任务", Timing: &app.TurnTiming{Started: now.Add(-time.Minute), Finished: now}},
		{ID: "tool", Role: "tool", TurnID: "launch", Tool: &app.Tool{Kind: "mcpToolCall", Name: "sasa/delegate_task",
			Input: `{"task":"找出漏测场景"}`, Output: `{"taskId":"finished"}`, Status: "completed"}},
		{ID: "answer", Role: "assistant", TurnID: "launch", Text: "已派出任务"},
		{ID: "next", Role: "user", TurnID: "next", Text: "继续其他工作"},
	}
	tester := native.NewTester(func(c *native.Context) {
		native.Column(c).Fill().Children(func() { desktop.conversation(c) })
	}, 640, 720)
	tester.SetPreferences(native.Preferences{ReduceMotion: true})
	tester.Frame()
	for _, text := range []string{"找出漏测场景", "Claude Code · provider/model", "已完成", "用时 18秒", "空列表缺少测试", "准备检查文档"} {
		if !tester.HasText(text) {
			t.Fatalf("missing %q in %v", text, tester.Texts())
		}
	}
	card, cardFound := tester.Find("委派任务 找出漏测场景")
	next, nextFound := tester.Find("继续其他工作")
	if !cardFound || !nextFound || card.Y+card.H > next.Y {
		t.Fatalf("card is not above the next turn: card=%+v next=%+v", card, next)
	}
	if err := tester.Click("委派调用详情 找出漏测场景"); err != nil {
		t.Fatal(err)
	}
	tester.Advance(200 * time.Millisecond)
	if !tester.HasText("输入") || !tester.HasText("结果") {
		t.Fatalf("call details did not expand: %v", tester.Texts())
	}
	if err := tester.Click("停止子任务"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	task, _ := desktop.findDelegation(preparing.ID)
	if task.Status != delegation.Interrupted || task.FinishedAt.IsZero() {
		t.Fatalf("stop did not settle the preparing task: %+v", task)
	}
	if err := tester.Click("打开子会话"); err != nil {
		t.Fatal(err)
	}
	if desktop.session != child {
		t.Fatal("open did not select the child session")
	}
}

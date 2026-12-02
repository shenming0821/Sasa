package ui

import (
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
	if !tester.HasText("2 个子任务 · 1 准备中 · 1 已完成") || tester.HasText("找出漏测场景") {
		t.Fatalf("multi-task cards did not start collapsed: %v", tester.Texts())
	}
	if err := tester.Click("子任务分组 question"); err != nil {
		t.Fatal(err)
	}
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
	if err := tester.RightClick("委派任务 找出漏测场景"); err != nil {
		t.Fatal(err)
	}
	if err := tester.ChooseMenuItem("复制Agent ID"); err != nil || tester.Clipboard() != completed.ID {
		t.Fatalf("copy Agent ID: %q (%v)", tester.Clipboard(), err)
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
	if desktop.session != parent || !child.sideVisible {
		t.Fatal("restored card did not open beside the parent")
	}
}

type delegationApprovalBackend struct {
	stubBackend
	responses chan string
}

func (backend *delegationApprovalBackend) Respond(id json.RawMessage, _ any) error {
	backend.responses <- string(id)
	return nil
}

func TestDelegationPendingActionsOpenQuestionAndRouteApproval(t *testing.T) {
	parentBackend := &delegationApprovalBackend{responses: make(chan string, 1)}
	childBackend := &delegationApprovalBackend{responses: make(chan string, 1)}
	desktop := New(parentBackend, "", t.TempDir(), nil)
	if err := desktop.RegisterBackend(agent.Claude, "child", childBackend); err != nil {
		t.Fatal(err)
	}
	updates := make(chan func(), 1)
	desktop.dispatch = func(update func()) { updates <- update }
	parent := desktop.session
	parent.State.ThreadID = "parent"
	parent.State.Messages = []*app.Message{{ID: "parent-question", Role: "user", Text: "检查配置", TurnID: "parent-turn"}}
	child := &session{id: parent.id + 1, kind: agent.Claude, runtimeKey: "child", loaded: true, State: app.New(parent.State.Cwd)}
	child.State.ThreadID, child.State.TurnID, child.State.Busy = "child", "child-turn", true
	approval := &app.Interaction{Status: "待处理", Request: agent.Interaction{
		ID: json.RawMessage(`"child-approval"`), ThreadID: "child", TurnID: "child-turn", Method: "item/commandExecution/requestApproval", Command: "git status",
	}}
	question := &app.Interaction{Status: "待处理", Request: agent.Interaction{
		ID: json.RawMessage(`"child-question"`), ThreadID: "child", TurnID: "child-turn", Method: "item/tool/requestUserInput",
		Questions: []agent.Question{{ID: "option", Header: "范围", Question: "选择核对范围", Options: []agent.Option{{Label: "仅检查配置"}}}},
	}, Answers: make([]string, 1)}
	stale := &app.Interaction{Status: "待处理", Request: agent.Interaction{
		ID: json.RawMessage(`"stale"`), ThreadID: "child", TurnID: "older-turn", Method: "item/commandExecution/requestApproval",
	}}
	child.State.Messages = []*app.Message{
		{ID: "child-prompt", Role: "user", Text: "分析", TurnID: "child-turn"},
		{ID: "stale", Role: "interaction", Interaction: stale},
		{ID: "approval", Role: "interaction", Interaction: approval},
		{ID: "question", Role: "interaction", Interaction: question},
	}
	desktop.sessions = append(desktop.sessions, child)
	desktop.delegation = &delegationState{tasks: []delegation.Task{{
		ID: "task", Parent: parent.id, ParentThread: "parent", ParentTurn: "parent-turn",
		Child: child.id, ChildTurn: "child-turn", Title: "核对配置", Status: delegation.Waiting,
	}}}
	pending := desktop.delegationInteractions()
	if len(pending) != 2 || pending[0].label() != "等待审批" || pending[1].label() != "等待回答" {
		t.Fatalf("incorrect parent pending requests: %+v", pending)
	}
	tester := native.NewTester(desktop.view, 640, 600)
	tester.SetPreferences(native.Preferences{ReduceMotion: true})
	if err := tester.Click("查看子任务审批"); err != nil {
		t.Fatal(err)
	}
	if !tester.HasText("需要批准命令") {
		t.Fatalf("approval did not open: %v", tester.Texts())
	}
	if err := tester.Click(approval.Request.Decisions()[0].Label); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-childBackend.responses:
		if id != `"child-approval"` {
			t.Fatalf("wrong child request: %s", id)
		}
	case id := <-parentBackend.responses:
		t.Fatalf("approval was sent to the parent: %s", id)
	case <-time.After(2 * time.Second):
		t.Fatal("approval was not sent")
	}
	select {
	case update := <-updates:
		update()
	case <-time.After(2 * time.Second):
		t.Fatal("response completion was not dispatched")
	}
	if desktop.session != parent || approval.Status != "已响应" || question.Status != "待处理" {
		t.Fatal("approval changed the active session or the wrong request")
	}
	approval.Status, approval.Error = "发送待核验", "响应回执丢失"
	tester.Frame()
	if !tester.HasText("核对配置 · 响应待核验") || !tester.HasText("响应回执丢失") {
		t.Fatalf("unconfirmed approval disappeared from parent: %v", tester.Texts())
	}
	approval.Status, approval.Error = "已响应", ""
	tester.Frame()
	if err := tester.Click("回答子任务提问"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	if desktop.session != parent || !child.sideVisible || child.open || !tester.HasText("检查配置") || !tester.HasText("选择核对范围") {
		t.Fatalf("question did not open beside the parent: %v", tester.Texts())
	}
	for _, label := range []string{"仅检查配置", "提交回答"} {
		if err := tester.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case id := <-childBackend.responses:
		if id != `"child-question"` {
			t.Fatalf("wrong child question: %s", id)
		}
	case id := <-parentBackend.responses:
		t.Fatalf("answer sent to parent: %s", id)
	case <-time.After(2 * time.Second):
		t.Fatal("answer was not sent")
	}
	pumpUpdate(t, updates)
	if err := tester.Click("关闭子会话分屏"); err != nil {
		t.Fatal(err)
	}
	if child.sideVisible || child.open || child.stopOnClose || !child.State.Busy || desktop.session != parent {
		t.Fatal("closing the panel affected the session or its task")
	}
	if err := tester.Click("打开子会话"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	tester.Key(native.Cmd, native.KeyW)
	if child.sideVisible || !child.State.Busy || desktop.session != parent || !parent.open {
		t.Fatal("the close shortcut did not close only the focused side panel")
	}
	if err := tester.Click("打开子会话"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	desktop.selectSession(child)
	tester.Frame()
	if child.sideVisible || !child.open || desktop.session != child {
		t.Fatal("moving the side view failed to open a main tab")
	}
}

func TestDelegationNoticeSearchAndNavigationUseDisplayedContent(t *testing.T) {
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(kind.String(), func(t *testing.T) {
			desktop := New(nil, "", t.TempDir(), nil)
			desktop.kind = kind
			desktop.State.ThreadID = "parent"
			task := delegation.Task{ID: "task123", Title: "核对配置", Status: delegation.Completed, Parent: desktop.id, ParentThread: "parent"}
			notice := &app.Message{ID: "native-restored-notice", Role: "user", TurnID: "automatic", Text: task.Notice()}
			desktop.State.Messages = []*app.Message{
				{ID: "first", Role: "user", TurnID: "first", Text: "查一下"},
				{ID: "first-answer", Role: "assistant", TurnID: "first", Text: "已派出"},
				notice,
				{ID: "automatic-answer", Role: "assistant", TurnID: "automatic", Text: "收到结果"},
				{ID: "next", Role: "user", TurnID: "next", Text: "继续"},
			}
			desktop.delegation = &delegationState{tasks: []delegation.Task{task}}
			rows := desktop.conversationRows()
			messages := desktop.projectedMessages
			notices := desktop.delegationNoticeTexts(messages)
			entries := conversationEntries(rows, notices)
			if len(entries) != 2 || entries[0].reply.ID != "first-answer" || entries[1].user.ID != "next" {
				t.Fatalf("internal notification changed navigation: %+v", entries)
			}
			if matches := sessionFindMatches(messages, "核对配置", notices); len(matches) != 1 || messages[matches[0].row] != notice {
				t.Fatalf("displayed notice was not searchable: %+v", matches)
			}
			if matches := sessionFindMatches(messages, "task123", notices); len(matches) != 0 {
				t.Fatal("raw notification leaked into search")
			}
			desktop.find.open, desktop.find.query = true, "核对配置"
			tester := native.NewTester(func(c *native.Context) { desktop.conversation(c) }, 640, 500)
			if got := desktop.sessionFindResult(); got != "1/1" {
				t.Fatalf("find result = %q", got)
			}
			if strings.Contains(strings.Join(tester.Texts(), " "), "task123") {
				t.Fatal("raw notification leaked into the conversation")
			}
		})
	}
}

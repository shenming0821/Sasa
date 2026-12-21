package ui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

type backgroundTerminalTestBackend struct {
	stubBackend
	active                 []agent.BackgroundTerminal
	listErr                error
	stopped                [2]string
	stopStarted, stopReply chan struct{}
}

func (b *backgroundTerminalTestBackend) ListBackgroundTerminals(context.Context, string) ([]agent.BackgroundTerminal, error) {
	return b.active, b.listErr
}

func (b *backgroundTerminalTestBackend) TerminateBackgroundTerminal(_ context.Context, thread, process string) error {
	b.stopped = [2]string{thread, process}
	close(b.stopStarted)
	<-b.stopReply
	return nil
}

func backgroundTerminalTester(a *App) *native.Tester {
	return native.NewTester(func(c *native.Context) {
		native.Column(c).Fill().Children(func() {
			native.Box(c).Grow(1)
			native.Column(c).FillWidth().Padding(0, 24).Children(func() {
				a.backgroundTerminalsView(c.Key("terminals"), 500)
				native.Text(c, "输入任务").Label("输入任务").Height(64)
			})
		})
	}, 290, 500)
}

func TestBackgroundTerminalDrawerShowsOnlyActiveCommands(t *testing.T) {
	backend := &backgroundTerminalTestBackend{active: []agent.BackgroundTerminal{
		{ItemID: "dev", ProcessID: "process-1", Command: "wnrun dev", Cwd: "/workspace"},
		{ItemID: "watch", ProcessID: "process-2", Command: "npm run watch", Cwd: "/workspace"},
	}, stopStarted: make(chan struct{}), stopReply: make(chan struct{})}
	defer func() {
		if backend.stopReply != nil {
			close(backend.stopReply)
		}
	}()
	desktop := New(backend, "test", t.TempDir(), nil)
	desktop.State.ThreadID = "thread"
	desktop.loaded, desktop.open = true, true
	desktop.State.Messages = []*app.Message{
		{ID: "dev", Role: "tool", Tool: &app.Tool{Kind: "commandExecution", Output: strings.Repeat("dev output\n", 40)}},
		{ID: "watch", Role: "tool", Tool: &app.Tool{Kind: "commandExecution", Output: "watch output"}},
	}
	updates := make(chan func(), 1)
	desktop.dispatch = func(fn func()) { updates <- fn }
	deliver := func() {
		t.Helper()
		select {
		case fn := <-updates:
			fn()
		case <-time.After(2 * time.Second):
			t.Fatal("background terminal update did not arrive")
		}
	}
	poll := func() {
		desktop.maintainBackgroundTerminals(time.Now().Add(backgroundTerminalRefresh))
		deliver()
	}
	poll()
	tester := backgroundTerminalTester(desktop)
	click := func(label string) {
		t.Helper()
		if err := tester.Click(label); err != nil {
			t.Fatal(err)
		}
		tester.Frame()
	}
	composer, _ := tester.Find("输入任务")
	click("后台终端 · 2 个运行中")
	drawer, found := tester.Find("活动后台终端")
	trigger, _ := tester.Find("后台终端 · 2 个运行中")
	if !found || drawer.Y+drawer.H > trigger.Y || drawer.H > 200 || !tester.HasText("dev output") {
		t.Fatalf("drawer did not open above the entry within the pane: drawer=%+v trigger=%+v texts=%v", drawer, trigger, tester.Texts())
	}
	if after, _ := tester.Find("输入任务"); after != composer {
		t.Fatalf("opening the drawer moved the composer: %+v → %+v", composer, after)
	}
	list, _ := tester.Find("运行中的后台命令")
	secondRow, found := tester.Find("npm run watch")
	if !found || secondRow.Y+secondRow.H > list.Y+list.H {
		t.Fatalf("log output clipped the second command: list=%+v second=%+v", list, secondRow)
	}
	tester.SetSize(240, 500)
	if resized, _ := tester.Find("活动后台终端"); resized.W != 192 {
		t.Fatalf("drawer did not resize with the composer column: %+v", resized)
	}
	original := desktop.session
	desktop.session = &session{State: app.New(t.TempDir()), loaded: true, open: true}
	desktop.State.ThreadID = "other-thread"
	tester.Frame()
	if tester.HasText("dev output") || tester.HasText("后台终端 · 2 个运行中") {
		t.Fatal("background commands leaked between sessions")
	}
	desktop.session = original
	tester.Frame()
	if !tester.HasText("dev output") {
		t.Fatal("returning to the original session lost its open drawer")
	}
	click("npm run watch")
	idleStop, found := tester.Find("停止 wnrun dev")
	watchStop, watchFound := tester.Find("停止 npm run watch")
	status, statusFound := tester.Find("运行中")
	if !found || !watchFound || !statusFound || idleStop.W != 20 || idleStop.H != 20 ||
		watchStop.X != idleStop.X || watchStop.Y <= idleStop.Y || status.X+status.W > idleStop.X {
		t.Fatalf("stop icon control has unexpected bounds: %+v", idleStop)
	}
	click("停止 wnrun dev")
	pendingStop, found := tester.Find("正在停止 wnrun dev")
	if !found || pendingStop != idleStop || !tester.HasText("watch output") {
		t.Fatalf("pending state moved the stop control: idle=%+v pending=%+v", idleStop, pendingStop)
	}
	select {
	case <-backend.stopStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("stop request did not start")
	}
	if backend.stopped != [2]string{"thread", "process-1"} {
		t.Fatalf("stopped the wrong command: %v", backend.stopped)
	}
	backend.active = backend.active[1:]
	poll()
	tester.Frame()
	if !tester.HasText("后台终端 · 1 个运行中") || !tester.HasText("watch output") || tester.HasText("dev output") {
		t.Fatalf("drawer kept the completed command or lost the new selection: %v", tester.Texts())
	}
	close(backend.stopReply)
	deliver()
	backend.stopReply = nil
	backend.listErr = errors.New("disconnected")
	poll()
	tester.Frame()
	if !tester.HasText("状态待核验") || tester.HasText("watch output") {
		t.Fatalf("drawer showed unverified activity: %v", tester.Texts())
	}
	backend.listErr, backend.active = nil, nil
	poll()
	tester.Frame()
	if _, found := tester.Find("活动后台终端"); found || tester.HasText("后台终端") {
		t.Fatalf("drawer did not disappear after the final command ended: %v", tester.Texts())
	}
}

type claudeTerminalOutputStub struct {
	output                string
	truncated, recognized bool
	ok                    bool
}

func (stub *claudeTerminalOutputStub) ReadLiveBackgroundOutput(string, string, string) (string, bool, bool, bool) {
	return stub.output, stub.truncated, stub.recognized, stub.ok
}

func TestClaudeTerminalOutputFailureKeepsLogAndShowsTruncation(t *testing.T) {
	desktop := New(stubBackend{}, "test", t.TempDir(), nil)
	desktop.kind = agent.Claude
	desktop.State.ThreadID = "thread"
	desktop.loaded, desktop.open = true, true
	receipt := "Command running in background with ID: live. Output is being written to: /tmp/claude-0/session/tasks/live.output. You will be notified when it completes."
	tool := &app.Tool{Kind: "commandExecution", Status: "inProgress", ProcessID: "live",
		Command: "npm run watch", Cwd: "/workspace", Output: receipt}
	desktop.State.Messages = []*app.Message{{ID: "watch", Role: "tool", Tool: tool}}
	updates := make(chan func(), 2)
	desktop.dispatch = func(fn func()) { updates <- fn }
	panel := desktop.backgroundTerminalDrawer()
	panel.open, panel.selected = true, "live"
	reader := &claudeTerminalOutputStub{output: "latest live output\n", truncated: true, recognized: true, ok: true}
	poll := func(now time.Time) {
		t.Helper()
		desktop.pollClaudeTerminalOutput(now, reader)
		select {
		case apply := <-updates:
			apply()
		case <-time.After(2 * time.Second):
			t.Fatal("Claude terminal output poll did not update")
		}
	}
	poll(time.Now())
	entry := panel.claudeOutput
	if entry == nil || entry.text != "latest live output\n" || !entry.truncated || !entry.recognized {
		t.Fatalf("live output or truncation was not adopted: %+v", entry)
	}
	reader.output, reader.truncated, reader.recognized, reader.ok = "", false, false, false
	poll(time.Now().Add(backgroundTerminalRefresh))
	if entry.text != "latest live output\n" || !entry.truncated || !entry.recognized {
		t.Fatalf("failed live output read replaced the displayed log: %+v", entry)
	}
	tester := backgroundTerminalTester(desktop)
	tester.Frame()
	if !tester.HasText("latest live output") || !tester.HasText("输出已截断") {
		t.Fatalf("live truncated output was not shown: %v", tester.Texts())
	}
}

func TestBackgroundTerminalDrawerClaudeTurnAndLogScroll(t *testing.T) {
	desktop := New(stubBackend{}, "test", t.TempDir(), nil)
	desktop.kind = agent.Claude
	desktop.State.ThreadID = "thread"
	desktop.loaded, desktop.open = true, true
	tool := &app.Tool{Kind: "commandExecution", Status: "inProgress", ProcessID: "live-1",
		Command: "npm run watch", Cwd: "/workspace", Output: strings.Repeat("build output\n", 40)}
	message := &app.Message{ID: "watch", Role: "tool", Tool: tool}
	desktop.State.Messages = []*app.Message{message, {Done: true, Tool: &app.Tool{
		Kind: "commandExecution", Status: "completed", ProcessID: "ended", Command: "npm run build",
	}}}
	tester := backgroundTerminalTester(desktop)
	if err := tester.Click("后台终端 · 1 个运行中"); err != nil {
		t.Fatal(err)
	}
	tester.Frame()
	panel := desktop.backgroundTerminalDrawer()
	if desktop.State.Busy || panel.log.scroll.MaxY <= 0 || panel.log.scroll.Y != panel.log.scroll.MaxY {
		t.Fatalf("active Claude command did not follow the log after the turn: %+v", panel.log.scroll)
	}
	if tester.HasText("npm run build") {
		t.Fatal("completed Claude command was visible")
	}
	desktop.recoveryEpoch++
	desktop.recovering = true
	tester.Frame()
	if !tester.HasText("状态待核验") {
		t.Fatal("Claude drawer treated an in-progress recovery as verified")
	}
	desktop.recovering = false
	tester.Frame()
	if tester.HasText("状态待核验") || !tester.HasText("后台终端 · 1 个运行中") {
		t.Fatal("Claude drawer stayed unverified after recovery")
	}
	scrollArea, found := tester.Find("后台终端输出")
	if !found {
		t.Fatal("missing log scroll area")
	}
	tester.Scroll(scrollArea.X+16, scrollArea.Y+16, 0, -80)
	before := panel.log.scroll.Y
	tool.Output += "new output\n"
	tester.Frame()
	if before >= panel.log.scroll.MaxY || panel.log.scroll.Y != before {
		t.Fatalf("new output moved the reading position %v → %v", before, panel.log.scroll.Y)
	}
	if err := tester.Click("跳到最新"); err != nil {
		t.Fatal(err)
	}
	if panel.log.scroll.Y != panel.log.scroll.MaxY {
		t.Fatalf("jump did not reach the end: %+v", panel.log.scroll)
	}
	message.Done, tool.Status = true, "completed"
	tester.Frame()
	if tester.HasText("后台终端") || panel.open {
		t.Fatal("finished Claude task left the drawer open")
	}
}

func TestBackgroundTerminalPollFindsCommandsAfterIdleAndWaitsForStop(t *testing.T) {
	backend := &backgroundTerminalTestBackend{}
	desktop := New(backend, "test", t.TempDir(), nil)
	desktop.State.ThreadID = "thread"
	desktop.loaded, desktop.open = true, true
	updates := make(chan func(), 1)
	desktop.dispatch = func(fn func()) { updates <- fn }
	panel := desktop.backgroundTerminalDrawer()
	poll := func() {
		t.Helper()
		now := time.Now()
		if now.Before(panel.next) {
			now = panel.next
		}
		desktop.maintainBackgroundTerminals(now)
		select {
		case apply := <-updates:
			apply()
		case <-time.After(2 * time.Second):
			t.Fatal("background terminal list was not refreshed")
		}
	}
	poll()
	if len(panel.active) != 0 || time.Until(panel.next) < backgroundTerminalRefresh {
		t.Fatal("an empty idle list did not use a longer refresh interval")
	}
	backend.active = []agent.BackgroundTerminal{{ItemID: "late", ProcessID: "late-process"}}
	poll()
	if !hasBackgroundTerminal(panel.active, "late-process") {
		t.Fatal("a terminal registered after an idle check was missed")
	}
	panel.waitingForExit = "late-process"
	panel.stopCheckUntil = time.Now().Add(backgroundTerminalStopTimeout)
	poll()
	if panel.waitingForExit == "" || panel.stopError != "" {
		t.Fatal("the first list refresh reported a stop error before the deadline")
	}
	backend.active = nil
	poll()
	if panel.waitingForExit != "" || panel.stopError != "" {
		t.Fatal("a terminal that exited within the grace period still had a pending stop or error")
	}
	backend.active = []agent.BackgroundTerminal{{ItemID: "late", ProcessID: "late-process"}}
	panel.waitingForExit = "late-process"
	panel.stopCheckUntil = time.Now().Add(-time.Second)
	poll()
	if panel.waitingForExit != "" || panel.stopError == "" {
		t.Fatal("a terminal still listed after the deadline did not report an unconfirmed stop")
	}
}

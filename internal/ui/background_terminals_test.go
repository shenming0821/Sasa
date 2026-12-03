package ui

import (
	"context"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

type terminalPanelBackend struct {
	stubBackend
	active  []agent.BackgroundTerminal
	stopped [2]string
}

func (b *terminalPanelBackend) ListBackgroundTerminals(context.Context, string) ([]agent.BackgroundTerminal, error) {
	return b.active, nil
}

func (b *terminalPanelBackend) TerminateBackgroundTerminal(_ context.Context, thread, process string) error {
	b.stopped = [2]string{thread, process}
	b.active = nil
	return nil
}

func TestBackgroundTerminalPanelKeepsOutputAfterStop(t *testing.T) {
	backend := &terminalPanelBackend{active: []agent.BackgroundTerminal{
		{ItemID: "command", ProcessID: "process", Command: "sleep 120", Cwd: "/workspace"},
	}}
	a := New(backend, "test", t.TempDir(), nil)
	a.State.ThreadID = "thread"
	a.loaded, a.open = true, true
	a.State.Messages = []*app.Message{{ID: "command", Role: "tool", Tool: &app.Tool{
		Kind: "commandExecution", Output: "service output",
	}}}
	updates := make(chan func(), 2)
	a.dispatch = func(fn func()) { updates <- fn }
	deliver := func() {
		t.Helper()
		select {
		case fn := <-updates:
			fn()
		case <-time.After(2 * time.Second):
			t.Fatal("background terminal update did not arrive")
		}
	}
	a.maintainBackgroundTerminals(time.Now())
	deliver()
	tester := native.NewTester(func(c *native.Context) { a.backgroundTerminalsView(c) }, 640, 360)
	if err := tester.Click("后台终端（1 个运行中）"); err != nil {
		t.Fatal(err)
	}
	if !tester.HasText("service output") {
		t.Fatal("terminal panel did not show command output")
	}
	if err := tester.Click("停止后台命令"); err != nil {
		t.Fatal(err)
	}
	deliver()
	if backend.stopped != [2]string{"thread", "process"} {
		t.Fatalf("wrong terminal selected for stop: %v", backend.stopped)
	}
	a.maintainBackgroundTerminals(time.Now())
	deliver()
	tester.Frame()
	if !tester.HasText("已退出") || !tester.HasText("service output") {
		t.Fatal("terminal panel lost the exit status or final output")
	}
	a.State.ThreadID = "other-thread"
	tester.Frame()
	if tester.HasText("service output") {
		t.Fatal("terminal panel leaked output into another thread")
	}
}

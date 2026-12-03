package codex

import (
	"testing"

	"github.com/shenming0821/Sasa/internal/agent"
)

func TestBackgroundTerminalPanelProtocol(t *testing.T) {
	client := fixture(t, "background-panel")
	ctx, cancel := agent.RequestContext()
	defer cancel()
	terminals, err := client.ListBackgroundTerminals(ctx, "thread")
	if err != nil || len(terminals) != 2 || terminals[1] != (agent.BackgroundTerminal{
		ItemID: "item-second", ProcessID: "process-second", Command: "sleep 120", Cwd: "/workspace",
	}) {
		t.Fatalf("terminal list: %v, %v", terminals, err)
	}
	if err := client.TerminateBackgroundTerminal(ctx, "thread", "process-second"); err != nil {
		t.Fatal(err)
	}
	if err := client.TerminateBackgroundTerminal(ctx, "thread", "missing"); err == nil {
		t.Fatal("unconfirmed termination was treated as successful")
	}
}

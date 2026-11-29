package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/claude"
	"github.com/shenming0821/Sasa/internal/codex"
	"github.com/shenming0821/Sasa/internal/delegation"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestLiveLocalDelegation(t *testing.T) {
	if os.Getenv("SASA_LIVE_DELEGATION_MODELS") != "1" {
		t.Skip("requires local Codex and Claude credentials and model calls")
	}
	for _, runtime := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(string(runtime), func(t *testing.T) {
			testLiveLocalDelegation(t, runtime)
		})
	}
}

func testLiveLocalDelegation(t *testing.T, runtime agent.AgentKind) {
	t.Helper()
	rounds := 1
	if raw := os.Getenv("SASA_TEST_DELEGATION_ROUNDS"); raw != "" {
		var err error
		rounds, err = strconv.Atoi(raw)
		if err != nil || rounds < 1 || rounds > 10 {
			t.Fatal("SASA_TEST_DELEGATION_ROUNDS must be 1–10")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(rounds)*150*time.Second)
	defer cancel()
	cwd := t.TempDir()
	codexClient, err := codex.Start(ctx, "codex", cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer codexClient.Close()
	executable, err := claude.ResolveExecutable()
	if err != nil {
		t.Fatal(err)
	}
	claudeClient, err := claude.New(executable, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer claudeClient.Close()
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	a := New(codexClient, "live delegation", cwd, nil)
	if err := a.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	if err := a.RegisterBackend(agent.Claude, claudeClient.Home(), claudeClient); err != nil {
		t.Fatal(err)
	}
	updates := make(chan func(), 128)
	a.dispatch = func(work func()) {
		select {
		case updates <- work:
		case <-a.shutdown:
		}
	}
	if err := a.startDelegation(); err != nil {
		t.Fatal(err)
	}
	defer a.delegation.close()
	defer close(a.shutdown)
	target := agent.Claude
	model := os.Getenv("SASA_TEST_CLAUDE_MODEL")
	if runtime == agent.Claude {
		a.newSessionForAgent(cwd, agent.Claude, claudeClient.Home())
		a.session.selectedModel = model
		target = agent.Codex
		model = ""
	}
	parent := a.session
	targetInput, err := json.Marshal(delegation.Target{Runtime: target, Model: model})
	if err != nil {
		t.Fatal(err)
	}
	codexEvents, claudeEvents := codexClient.Events(), claudeClient.Events()
	pump := func() {
		t.Helper()
		select {
		case update := <-updates:
			update()
		case event, ok := <-codexEvents:
			if !ok {
				codexEvents = nil
				return
			}
			event.Session.Agent = agent.Codex
			a.applyBatch([]agent.Event{event})
		case event, ok := <-claudeEvents:
			if !ok {
				claudeEvents = nil
				return
			}
			event.Session.Agent, event.Session.Runtime = agent.Claude, claudeClient.Home()
			a.applyBatch([]agent.Event{event})
		case <-ctx.Done():
			_, reply := parent.latestReply()
			t.Fatalf("live delegation timed out: parent=%s error=%s lastReply=%q tasks=%d", parent.State.Phase, parent.State.Error, reply, len(a.delegation.tasks))
		}
	}
	if rounds > 1 {
		t.Logf("resource baseline pid=%d direction=%s", os.Getpid(), runtime)
		time.Sleep(3 * time.Second)
	}
	for round := 1; round <= rounds; round++ {
		token := fmt.Sprintf("SASA_PARENT_READ_716_%d", round)
		parent.State.Draft = fmt.Sprintf(`Call the Sasa MCP tool orchestrator_capabilities. Then use the Sasa MCP tool delegate_task once with target=%s, mode="async", clientRequestId="live-check-%d", and task="Reply with SASA_CHILD_TOKEN_716. Use no tools or files." After receiving the taskId, end this turn. When the application sends the completion notification, call the Sasa MCP tool task_status for that taskId. If its summary contains the requested token, reply %s. Do not use any other tools or write files.`, targetInput, round, token)
		a.send()
		for {
			pump()
			if parent.State.Error != "" && !parent.State.Busy {
				t.Fatalf("parent failed: %s", parent.State.Error)
			}
			if len(a.delegation.tasks) > round {
				t.Fatalf("parent created %d tasks, wanted %d", len(a.delegation.tasks), round)
			}
			if len(a.delegation.tasks) != round {
				if !parent.State.Busy && parent.State.TurnID != "" {
					_, reply := parent.latestReply()
					t.Fatalf("parent completed without starting a child: %q", reply)
				}
				continue
			}
			task := a.delegation.tasks[round-1]
			if task.Status == delegation.Failed {
				child := a.findDelegationSession(task.Child)
				if child != nil {
					t.Fatalf("child %s: %s (%s)", task.Status, task.Summary, child.State.Error)
				}
				t.Fatalf("child %s: %s", task.Status, task.Summary)
			}
			if task.Status == delegation.Completed && task.Delivery == "read" && !parent.State.Busy {
				_, reply := parent.latestReply()
				if !strings.Contains(task.Summary, "SASA_CHILD_TOKEN_716") || !strings.Contains(reply, token) {
					t.Fatalf("child result or parent continuation missing: child=%q parent=%q", task.Summary, reply)
				}
				rows := parent.conversationRows()
				cards := a.forSession(parent).delegationTimeline(rows)
				cardFound := false
				for index, items := range cards {
					if len(items) == 1 && items[0].task.ID == task.ID && items[0].call != nil && rows[index].message.TurnID == task.ParentTurn {
						cardFound = true
						break
					}
				}
				if !cardFound {
					t.Fatalf("missing original-turn card or native tool details: %+v", cards)
				}
				child := a.findDelegationSession(task.Child)
				if child == nil {
					t.Fatal("missing child")
				}
				for child.loaded || child.releasing {
					pump()
				}
				if len(child.State.Messages) != 0 || len(child.rows) != 0 {
					t.Fatal("settled, closed child retained its message or rendering cache")
				}
				t.Logf("%s -> %s round=%d: result read, original card retained, closed child released", runtime, target, round)
				if rounds > 1 {
					time.Sleep(3 * time.Second)
				}
				break
			}
		}
	}
	a.closeSession(parent)
	for parent.loaded || parent.releasing {
		pump()
	}
	if rounds > 1 {
		t.Logf("resource idle pid=%d direction=%s", os.Getpid(), runtime)
		time.Sleep(10 * time.Second)
	}
}

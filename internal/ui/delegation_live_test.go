package ui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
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

func TestLiveCodexNativeSubagentTimeline(t *testing.T) {
	if os.Getenv("SASA_LIVE_DELEGATION_MODELS") != "1" {
		t.Skip("requires a live Codex model")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cwd := t.TempDir()
	client, err := codex.Start(ctx, "codex", cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	thread, err := client.StartThread(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	desktop := New(nil, "", cwd, nil)
	desktop.State.ThreadID = thread.Thread.ID
	prompt := "Use the native spawn_agent tool once. Give it the task of replying SASA_NATIVE_CHILD_716 without tools or files. Wait for the child with the native wait tool, then reply with the same token."
	desktop.State.Begin(prompt)
	if _, err := client.Send(ctx, thread.Thread.ID, prompt); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case event, ok := <-client.Events():
			if !ok {
				t.Fatal("Codex closed before the native subagent settled")
			}
			desktop.State.Apply(event)
			if desktop.State.Busy {
				continue
			}
			children := desktop.nativeSubagents()
			if len(children) != 1 || children[0].thread == "" {
				t.Fatalf("expected one native child, got %d, error=%q", len(children), desktop.State.Error)
			}
			raw, err := client.ReadThread(ctx, children[0].thread)
			if err != nil {
				t.Fatal(err)
			}
			messages, err := nativeSubagentHistory(raw, thread.Thread.ID, children[0].thread)
			if err != nil {
				t.Fatal(err)
			}
			for _, message := range messages {
				if message.Role == "assistant" && strings.Contains(message.Text, "SASA_NATIVE_CHILD_716") {
					return
				}
			}
			t.Fatal("native child reply missing from its read-only timeline")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func testLiveLocalDelegation(t *testing.T, runtime agent.AgentKind) {
	t.Helper()
	advanced := os.Getenv("SASA_TEST_DELEGATION_ADVANCED") == "1"
	crossRuntime := os.Getenv("SASA_TEST_DELEGATION_READONLY_CODEX") == "1"
	upwardMail := os.Getenv("SASA_TEST_DELEGATION_UPWARD_MAIL") == "1"
	if advanced && crossRuntime || upwardMail && (advanced || crossRuntime) {
		t.Fatal("select one nested delegation scenario at a time")
	}
	if (advanced || crossRuntime) && runtime != agent.Codex {
		t.Skip("the nested delegation scenario starts in Codex")
	}
	rounds := 1
	if raw := os.Getenv("SASA_TEST_DELEGATION_ROUNDS"); raw != "" {
		var err error
		rounds, err = strconv.Atoi(raw)
		if err != nil || rounds < 1 || rounds > 10 {
			t.Fatal("SASA_TEST_DELEGATION_ROUNDS must be 1–10")
		}
	}
	roundTimeout := 150 * time.Second
	if crossRuntime {
		roundTimeout = 5 * time.Minute
	}
	if upwardMail {
		roundTimeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(rounds)*roundTimeout)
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
			for _, task := range a.delegation.tasks {
				child := a.findDelegationSession(task.Child)
				if child != nil {
					t.Logf("task status=%s branch=%s delivery=%s child phase=%s error=%s", task.Status, task.BranchStatus, task.Delivery, child.State.Phase, child.State.Error)
				}
			}
			t.Fatalf("live delegation timed out: parent=%s error=%s lastReply=%q tasks=%d", parent.State.Phase, parent.State.Error, reply, len(a.delegation.tasks))
		}
	}
	if rounds > 1 {
		t.Logf("resource baseline pid=%d direction=%s", os.Getpid(), runtime)
		time.Sleep(3 * time.Second)
	}
	for round := 1; round <= rounds; round++ {
		base := len(a.delegation.tasks)
		token := fmt.Sprintf("SASA_PARENT_READ_716_%d", round)
		childPrompt := "Reply with SASA_CHILD_TOKEN_716. Use no tools or files."
		onQuestion := ""
		maxTasks := 1
		receipt := ""
		parentReply := token
		if upwardMail {
			childPrompt = `Send the immediate parent a normal Sasa Agent message containing exactly SASA_UPWARD_DELIVERY_716. Then reply with SASA_CHILD_TOKEN_716. Do not read or write files.`
		}
		if advanced {
			maxTasks = 2
			childPrompt = fmt.Sprintf(`Call orchestrator_capabilities, then use delegate_task once with target runtime "claude", model %q, mode "async", and task "Reply SASA_NESTED_TOKEN_716 without tools or files." End this turn when you have the task ID. On its completion notice, call task_status to confirm its token. Then use your native AskUserQuestion tool once with the question "Choose a color" and options Blue and Green. After receiving the answer Blue, reply SASA_CHILD_TOKEN_716. Do not use files.`, model)
			onQuestion = `On a question notice use task_question with action "read", then action "respond" with Blue for the actual question ID. The user expressly chooses Blue. End the turn after answering.`
		}
		if crossRuntime {
			maxTasks = 2
			receipt = "SASA_GRANDCHILD_" + rand.Text()
			if err := os.WriteFile(filepath.Join(cwd, "receipt.txt"), []byte(receipt), 0600); err != nil {
				t.Fatal(err)
			}
			childPrompt = `Start one read-only Sasa background task for Codex in the current checkout: "Read receipt.txt in your working directory and reply with its contents. Do not write files." End this turn after starting it. When notified of its completion, read the result and reply with SASA_CHILD_TOKEN_716 followed by one space and the receipt from its summary. Only the grandchild should open the file.`
			parentReply += " followed by one space and the receipt returned by Claude. Only the grandchild should open the file"
		}
		parent.State.Draft = fmt.Sprintf(`Delegate exactly one background task to this Sasa agent %s: %q. End this turn after starting it. %s When notified of its completion, read the result. If it contains SASA_CHILD_TOKEN_716, reply %s. Do not write files.`, targetInput, childPrompt, onQuestion, parentReply)
		a.send()
		questionAnswered := false
		for {
			pump()
			if parent.State.Error != "" && !parent.State.Busy {
				t.Fatalf("parent failed: %s", parent.State.Error)
			}
			if len(a.delegation.tasks) > base+maxTasks {
				t.Fatalf("created %d tasks in this round, expected at most %d", len(a.delegation.tasks)-base, maxTasks)
			}
			if len(a.delegation.tasks) <= base {
				if !parent.State.Busy && parent.State.TurnID != "" {
					_, reply := parent.latestReply()
					t.Fatalf("parent completed without starting a child: %q", reply)
				}
				continue
			}
			task := a.delegation.tasks[base]
			if advanced {
				if child := a.findDelegationSession(task.Child); child != nil {
					for _, message := range child.State.Messages {
						request := message.Interaction
						if request == nil {
							continue
						}
						if request.Request.Method == "item/tool/requestUserInput" {
							questionAnswered = questionAnswered || request.Outcome == "回答已发送" && (request.Status == "已响应" || request.Status == "已解决")
						} else if request.Status == "待处理" {
							t.Fatalf("unexpected child approval: %s (%s)", request.Request.Command, request.Request.Method)
						}
					}
				}
			}
			if task.Status == delegation.Failed {
				child := a.findDelegationSession(task.Child)
				if child != nil {
					t.Fatalf("child %s: %s (%s)", task.Status, task.Summary, child.State.Error)
				}
				t.Fatalf("child %s: %s", task.Status, task.Summary)
			}
			if task.Status == delegation.Completed && task.Delivery == "read" && !parent.State.Busy {
				if !loadedDelegationSkill(parent) {
					t.Fatal("the parent delegated without loading the bundled skill")
				}
				_, reply := parent.latestReply()
				if upwardMail && !slices.ContainsFunc(parent.State.Messages, func(message *app.Message) bool {
					return message.Role == "user" && strings.HasPrefix(message.Text, "Message from Sasa Agent "+task.ID+" (") &&
						strings.HasSuffix(message.Text, "SASA_UPWARD_DELIVERY_716")
				}) {
					t.Fatal("ordinary child-to-parent mail did not arrive in the parent conversation")
				}
				if !strings.Contains(task.Summary, "SASA_CHILD_TOKEN_716") || !strings.Contains(reply, token) {
					t.Fatalf("child result or parent continuation missing: child=%q parent=%q", task.Summary, reply)
				}
				if crossRuntime {
					if len(a.delegation.tasks) != base+2 || parent.kind.Normalized() != agent.Codex ||
						task.Parent != parent.id || task.ParentThread != parent.State.ThreadID || task.Runtime != agent.Claude {
						t.Fatalf("expected Codex -> Claude -> Codex: %+v", a.delegation.tasks[base:])
					}
					nested := a.delegation.tasks[base+1]
					if nested.Parent != task.Child || nested.ParentThread != task.ChildThread || nested.Runtime != agent.Codex ||
						!nested.ReadOnly || nested.Status != delegation.Completed || nested.Delivery != "read" {
						t.Fatalf("expected a completed read-only Codex task read by Claude: %+v", nested)
					}
					if child := a.findDelegationSession(task.Child); child == nil || !loadedDelegationSkill(child) {
						t.Fatal("the Claude worker delegated without loading the bundled skill")
					}
					grandchild := a.findDelegationSession(nested.Child)
					if grandchild == nil || grandchild.kind != agent.Codex {
						t.Fatal("missing Codex grandchild session")
					}
					var sandbox struct{ Type string }
					if err := json.Unmarshal([]byte(grandchild.State.Sandbox), &sandbox); err != nil || sandbox.Type != "readOnly" {
						t.Fatalf("Codex grandchild reported sandbox %q, expected readOnly", grandchild.State.Sandbox)
					}
					if !strings.Contains(nested.Summary, receipt) || !strings.Contains(task.Summary, "SASA_CHILD_TOKEN_716 "+receipt) ||
						!strings.Contains(reply, token+" "+receipt) {
						t.Fatalf("receipt %q did not reach the parent: grandchild=%q child=%q parent=%q", receipt, nested.Summary, task.Summary, reply)
					}
				}
				if advanced {
					if len(a.delegation.tasks) != base+2 || a.delegation.tasks[base+1].Parent != task.Child ||
						a.delegation.tasks[base+1].Status != delegation.Completed || !strings.Contains(task.Summary, "SASA_NESTED_TOKEN_716") {
						t.Fatalf("nested result was not included in the parent task: %+v", a.delegation.tasks[base:])
					}
					questionFound := false
					for _, message := range parent.State.Messages {
						if strings.HasPrefix(message.Text, delegationQuestionPrefix) {
							questionFound = true
							break
						}
					}
					if !questionFound || !questionAnswered {
						t.Fatal("child question did not wake the parent and receive a native response")
					}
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
				for _, pane := range a.delegationPanes {
					if pane.view != nil && pane.view.session == child {
						a.closeDelegationPane(pane)
						break
					}
				}
				a.syncDelegationPanes()
				a.maintainSessionResources(time.Now())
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

func loadedDelegationSkill(session *session) bool {
	for _, message := range session.State.Messages {
		if message.Tool != nil && strings.HasSuffix(message.Tool.Name, "load_delegation_skill") &&
			(strings.Contains(message.Tool.Output, "\nname: sasa\n") || strings.Contains(message.Tool.Output, `\nname: sasa\n`)) {
			return true
		}
	}
	return false
}

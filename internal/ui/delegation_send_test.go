package ui

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestDelegationSendTargetsExistingAgentAndDelaysSettlement(t *testing.T) {
	for _, runtime := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(string(runtime), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			codex := &followupBackend{calls: make(chan followupCall, 1), reply: make(chan error, 1)}
			claude := &delegationTestBackend{thread: "child", sent: make(chan string, 1)}
			a := New(codex, "", t.TempDir(), nil)
			store := imageStore(t, a)
			if err := a.RegisterBackend(agent.Claude, "fixture", claude); err != nil {
				t.Fatal(err)
			}
			ui := make(chan func(), 16)
			a.dispatch = func(fn func()) { ui <- fn }
			if err := a.startDelegation(); err != nil {
				t.Fatal(err)
			}
			defer a.delegation.close()
			defer close(a.shutdown)
			parent := a.session
			parent.State.ThreadID, parent.State.TurnID, parent.State.Busy = "parent", "parent-turn", true
			child := &session{id: 2, kind: runtime, loaded: true, State: app.New(parent.State.Cwd)}
			child.State.Agent = runtime
			if runtime == agent.Claude {
				child.runtimeKey = "fixture"
			}
			child.State.ThreadID, child.State.TurnID, child.State.Busy = "child", "first", true
			child.State.Draft = "preserve my draft"
			other := &session{id: 3, kind: runtime, runtimeKey: child.runtimeKey, loaded: true, State: app.New(parent.State.Cwd)}
			other.State.ThreadID, other.State.TurnID, other.State.Busy = "other", "other-turn", true
			a.sessions = append(a.sessions, child, other)
			task := delegation.Task{ID: "agent-2", Parent: parent.id, ParentThread: "parent",
				Child: child.id, ChildThread: "child", ChildTurn: "first", Runtime: runtime, Status: delegation.Running}
			if err := a.saveDelegation(task); err != nil {
				t.Fatal(err)
			}
			runTool := func(owner int, message string) (delegationMessageReceipt, error) {
				t.Helper()
				raw, _ := json.Marshal(map[string]string{"taskId": task.ID, "message": message, "clientRequestId": "once"})
				done := make(chan delegationCallResult[any], 1)
				go func() {
					value, err := a.callDelegation(ctx, owner, "task_send", raw)
					done <- delegationCallResult[any]{value, err}
				}()
				result := takeDelegationTestEvent(t, ctx, ui, done)
				return result.value.(delegationMessageReceipt), result.err
			}
			if _, err := runTool(other.id, "unauthorized"); err == nil {
				t.Fatal("another session sent to the child")
			}
			receipt, err := runTool(parent.id, "Check sign-out too.")
			if err != nil || receipt.TaskID != task.ID || receipt.MessageID == "" || receipt.Status != "accepted" {
				t.Fatalf("unexpected acceptance receipt: %+v (%v)", receipt, err)
			}
			if replay, err := runTool(parent.id, "Check sign-out too."); err != nil || !reflect.DeepEqual(replay, receipt) {
				t.Fatalf("idempotent retry: %+v (%v)", replay, err)
			}
			if _, err := runTool(parent.id, "Different text."); err == nil {
				t.Fatal("same request ID accepted different text")
			}
			if len(child.pendingInputs) != 1 || len(other.pendingInputs) != 0 || child.State.Draft != "preserve my draft" {
				t.Fatal("follow-up reached the wrong destination or changed the draft")
			}
			event := func(method, body string) agent.Event {
				return delegationTestEvent(runtime, child.runtimeKey, "child", method, body)
			}
			if runtime == agent.Claude {
				a.applyBatch([]agent.Event{
					event("item/completed", `{"turnId":"first","item":{"id":"before","type":"agentMessage","text":"partial"}}`),
					event("turn/completed", `{"turn":{"id":"first","status":"completed"}}`),
				})
				if before, _ := a.findDelegation(task.ID); before.Terminal() {
					t.Fatalf("published a result before the follow-up: %+v", before)
				}
				if text := takeDelegationTestEvent(t, ctx, ui, claude.sent); !strings.HasSuffix(text, "Check sign-out too.") {
					t.Fatalf("wrong queued text: %q", text)
				}
				a.applyBatch([]agent.Event{
					event("turn/started", `{"turn":{"id":"child-turn"}}`),
					event("item/completed", `{"turnId":"child-turn","item":{"id":"answer","type":"agentMessage","text":"checked sign-out"}}`),
					event("turn/completed", `{"turn":{"id":"child-turn","status":"completed"}}`),
				})
			} else {
				call := takeDelegationTestEvent(t, ctx, ui, codex.calls)
				if call.thread != "child" || call.turn != "first" || call.id != receipt.MessageID || !strings.HasSuffix(call.text, "Check sign-out too.") {
					t.Fatalf("wrong steer: %+v", call)
				}
				codex.reply <- nil
				takeDelegationTestEvent(t, ctx, nil, ui)()
				raw, _ := json.Marshal(map[string]any{"turnId": "first", "item": map[string]any{
					"id": "appended", "type": "userMessage", "content": []map[string]string{{"type": "text", "text": call.text}},
				}})
				a.applyBatch([]agent.Event{
					event("item/completed", string(raw)),
					event("item/completed", `{"turnId":"first","item":{"id":"answer","type":"agentMessage","text":"checked sign-out"}}`),
					event("turn/completed", `{"turn":{"id":"first","status":"completed"}}`),
				})
			}
			result, _ := a.findDelegation(task.ID)
			if result.Status != delegation.Completed || result.Summary != "checked sign-out" || len(child.pendingInputs) != 0 {
				t.Fatalf("follow-up did not settle: %+v, pending=%+v", result, child.pendingInputs)
			}
			snapshot, err := store.Load()
			if err != nil {
				t.Fatal(err)
			}
			persisted := false
			for _, saved := range snapshot.Sessions {
				if saved.ID == parent.id && saved.DelegationInputs[receipt.MessageID] != "" {
					persisted = true
					break
				}
			}
			if !persisted {
				t.Fatal("retry receipt was not persisted")
			}
		})
	}
}

func TestDelegationFollowupRecoveryRequiresTheNewTurn(t *testing.T) {
	a := New(nil, "", t.TempDir(), nil)
	imageStore(t, a)
	if err := a.startDelegation(); err != nil {
		t.Fatal(err)
	}
	defer a.delegation.close()
	a.State.ThreadID = "child"
	a.pendingInputs = []storage.PendingInput{{
		ID: "followup", Text: "follow-up", TurnID: "first", Status: "starting", Delegated: true,
	}}
	task := delegation.Task{ID: "agent", Child: a.id, ChildThread: "child", ChildTurn: "first",
		Status: delegation.Unknown, BranchStatus: delegation.Completed}
	if err := a.saveDelegation(task); err != nil {
		t.Fatal(err)
	}
	turns := []agent.HistoryTurn{{ID: "first", Status: "completed"}}
	a.recoverDelegatedTurns(turns)
	if state, _ := a.findDelegation(task.ID); state.Status != delegation.Unknown || len(a.pendingInputs) != 1 {
		t.Fatalf("original turn settled an unconfirmed follow-up: %+v", state)
	}
	a.State.Messages = []*app.Message{
		{Role: "user", NativeID: "native-followup", TurnID: "second", Text: "follow-up"},
		{Role: "assistant", TurnID: "second", Text: "follow-up complete"},
	}
	a.recoverDelegatedTurns(append(turns, agent.HistoryTurn{ID: "second", Status: "completed"}))
	if state, _ := a.findDelegation(task.ID); state.Status != delegation.Completed || state.Summary != "follow-up complete" || len(a.pendingInputs) != 0 {
		t.Fatalf("new turn did not settle follow-up: %+v", state)
	}
}

func TestDelegationAgentMailRoutesUpwardAndAcrossSiblings(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	backend := &delegationTestBackend{thread: "coordinator", sent: make(chan string, 2), stopped: make(chan string, 1)}
	a := New(backend, "", t.TempDir(), nil)
	imageStore(t, a)
	ui := make(chan func(), 16)
	a.dispatch = func(fn func()) { ui <- fn }
	if err := a.startDelegation(); err != nil {
		t.Fatal(err)
	}
	defer a.delegation.close()
	defer close(a.shutdown)
	root := a.session
	root.State.ThreadID, root.State.TurnID = "coordinator", "old"
	makeAgent := func(id int, name string) *session {
		s := &session{id: id, kind: agent.Codex, loaded: true, State: app.New(root.State.Cwd)}
		s.State.ThreadID, s.State.TurnID, s.State.Busy = name, name+"-turn", true
		a.sessions = append(a.sessions, s)
		return s
	}
	child, sibling, external := makeAgent(2, "child"), makeAgent(3, "sibling"), makeAgent(4, "external")
	for _, s := range []*session{child, sibling} {
		if err := a.saveDelegation(delegation.Task{
			ID: s.State.ThreadID, Parent: root.id, ParentThread: root.State.ThreadID, Child: s.id,
			ChildThread: s.State.ThreadID, ChildTurn: s.State.TurnID, Status: delegation.Running,
		}); err != nil {
			t.Fatal(err)
		}
	}
	call := func(owner *session, tool, args string) (any, error) {
		done := make(chan delegationCallResult[any], 1)
		go func() {
			value, err := a.callDelegation(ctx, owner.id, tool, json.RawMessage(args))
			done <- delegationCallResult[any]{value, err}
		}()
		result := takeDelegationTestEvent(t, ctx, ui, done)
		return result.value, result.err
	}
	if _, err := call(external, "task_send", `{"to":"child","message":"outside tree"}`); err == nil {
		t.Fatal("unrelated session delivered a message")
	}
	up, err := call(child, "task_send", `{"to":"parent","message":"found an issue","clientRequestId":"finding"}`)
	if err != nil || !reflect.DeepEqual(up.(delegationMessageReceipt).Recipients, []string{"coordinator"}) {
		t.Fatalf("upward routing: %+v, %v", up, err)
	}
	if text := takeDelegationTestEvent(t, ctx, ui, backend.sent); !strings.Contains(text, "Sasa Agent child") || !strings.HasSuffix(text, "found an issue") {
		t.Fatalf("coordinator did not receive the attributed message: %q", text)
	}
	root.State.TurnID = "coordinator-turn"
	mail, err := call(root, "task_messages", `{}`)
	if err != nil || len(mail.([]storage.AgentMessage)) != 1 || mail.([]storage.AgentMessage)[0].From != "child" {
		t.Fatalf("coordinator inbox: %+v, %v", mail, err)
	}
	mail, err = call(root, "task_messages", `{"ack":"`+up.(delegationMessageReceipt).MessageID+`"}`)
	if err != nil || len(mail.([]storage.AgentMessage)) != 0 {
		t.Fatalf("acknowledgement: %+v, %v", mail, err)
	}
	mail, err = call(root, "task_messages", `{"includeRead":true}`)
	if err != nil || len(mail.([]storage.AgentMessage)) != 1 || !mail.([]storage.AgentMessage)[0].Read {
		t.Fatalf("read inbox history: %+v, %v", mail, err)
	}
	down, err := call(child, "task_send", `{"to":"sibling","message":"recheck the route","interrupt":true}`)
	if err != nil || !reflect.DeepEqual(down.(delegationMessageReceipt).Recipients, []string{"sibling"}) {
		t.Fatalf("sibling routing: %+v, %v", down, err)
	}
	if turn := takeDelegationTestEvent(t, ctx, ui, backend.stopped); turn != "sibling-turn" {
		t.Fatalf("wrong turn interrupted: %q", turn)
	}
	a.applyBatch([]agent.Event{delegationTestEvent(agent.Codex, "", "sibling", "turn/completed",
		`{"turn":{"id":"sibling-turn","status":"interrupted"}}`)})
	if task, _ := a.findDelegation("sibling"); task.Terminal() {
		t.Fatal("mail interrupt settled the task")
	}
	if text := takeDelegationTestEvent(t, ctx, ui, backend.sent); !strings.HasSuffix(text, "recheck the route") {
		t.Fatalf("sibling did not continue with saved mail: %q", text)
	}
	peers, err := call(child, "task_agents", `{}`)
	if err != nil || len(peers.([]delegationPeer)) != 2 {
		t.Fatalf("unexpected peer roster: %+v, %v", peers, err)
	}
	group, err := call(child, "task_send", `{"to":"@codex","message":"team update"}`)
	if err != nil || !reflect.DeepEqual(group.(delegationMessageReceipt).Recipients, []string{"coordinator", "sibling"}) {
		t.Fatalf("group routing: %+v, %v", group, err)
	}
}

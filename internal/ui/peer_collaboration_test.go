package ui

import (
	"encoding/json"
	"strings"
	"testing"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/attachment"
	"github.com/shenming0821/Sasa/internal/peer"
)

func TestPeerParallelMentionAndSummary(t *testing.T) {
	a, backend, updates := peerApp(t)
	main := a.session
	main.State.Busy = false
	one, two := fixtureSide(a, a.State.Cwd), fixtureSide(a, a.State.Cwd)
	one.State.Busy, two.State.Busy = true, true
	main.State.Draft = "@" + one.saved.Alias + ": @" + two.saved.Alias + " 并行检查"
	a.send()
	if len(a.pending) != 2 || main.State.Draft != "" || main.peer.outstanding != 2 {
		t.Fatal("dispatch", len(a.pending), main.State.Error)
	}
	first, second := one.peer.queue[0], two.peer.queue[0]
	if first.budget == second.budget || first.budget.limit != 3 || first.budget.parent != second.budget.parent {
		t.Fatal("round limits must be independent")
	}
	a.bindPeerTurn(second, "second")
	a.finishPeer(second, "replied", "", "result2")
	if main.State.Busy || main.peer.outstanding != 1 || len(main.peer.notices) != 1 {
		t.Fatal("summary started before all results")
	}
	main.State.Draft = "draft in progress"
	a.bindPeerTurn(first, "first")
	a.finishPeer(first, "replied", "", "result1")
	if !main.State.Busy || main.State.Draft != "draft in progress" {
		t.Fatal("no summary or draft changed")
	}
	pumpUpdate(t, updates)
	frame := <-backend.frames
	if frame.thread != "origin" || !strings.Contains(frame.text, "result1") || !strings.Contains(frame.text, "result2") || len(main.peer.notices) != 0 {
		t.Fatal("summary", frame)
	}
}

func TestPeerClarificationBudgetAndReplay(t *testing.T) {
	a, _, _ := peerApp(t)
	main := a.session
	x, y := fixtureSide(a, a.State.Cwd), fixtureSide(a, a.State.Cwd)
	a.peer.nextPartner = x.saved.PeerID
	a.peer.nextLimit = 2
	a.preferences.PeerRounds = 5
	a.beginHumanBudget()
	call := peer.Call{Name: "agent_ask", Arguments: peer.Arguments{Message: "question"}}
	ask := func(from, to *session) *peerJob {
		t.Helper()
		job, _, err := a.acceptPeer(from, to, peer.Target{Alias: to.saved.Alias}, call)
		if err != nil {
			t.Fatal(err)
		}
		return job
	}
	first, other := ask(main, x), ask(main, y)
	if first.budget.limit != 2 || other.budget.limit != 5 {
		t.Fatal("overrides leaked")
	}
	a.bindPeerTurn(first, "task")
	x.peer.active, x.peer.budget = first, first.budget
	reverse := ask(x, main)
	if reverse.budget != first.budget {
		t.Fatal("lost shared quota")
	}
	a.bindPeerTurn(reverse, "clarify")
	a.finishPeer(reverse, "replied", "", "detail")
	a.finishPeer(first, "replied", "", "done")
	if _, _, err := a.acceptPeer(main, x, peer.Target{Alias: x.saved.Alias}, call); err == nil {
		t.Fatal("exceeded shared limit")
	}
	if other.Terminal() {
		t.Fatal("sibling cancelled")
	}
}

func TestPeerReferencesAndPanel(t *testing.T) {
	a, _, _ := peerApp(t)
	main := a.session
	main.State.Busy = false
	main.State.Messages = []*app.Message{
		{Role: "user", ID: "old", Text: "old request"},
		{Role: "assistant", ID: "answer", Text: "old answer"},
		{Role: "user", ID: "latest", Text: "new request", Images: []attachment.Image{{Name: "proof"}}},
		{Role: "assistant", ID: "result", Text: "new result"},
	}
	text, images, err := main.shareContext("task", &peer.ContextSelection{RecentTurns: 1, Messages: []string{"answer"}, Images: []string{"latest"}, Skills: []string{"review"}, Code: "code", Diff: "+change", Files: []string{"file.go"}})
	if err != nil || strings.Contains(text, "old request") || len(images) != 1 {
		t.Fatal(err, text, images)
	}
	for _, part := range []string{"new result", "new request", "old answer", "$review", "code", "+change", "@file.go"} {
		if strings.Count(text, part) != 1 {
			t.Fatal(part, text)
		}
	}
	for _, invalid := range []*peer.ContextSelection{{Messages: []string{"missing"}}, {Files: []string{"../other"}}, {Images: []string{"result"}}} {
		if _, _, err := main.shareContext("task", invalid); err == nil {
			t.Fatal("invalid context accepted")
		}
	}
	main.State.Messages = nil
	side := fixtureSide(a, a.State.Cwd)
	side.peer.link.Ready.Store(false)
	side.releasedThread = side.State.ThreadID
	if side.online() || !side.reachable() || len(a.addresses(main, true)) != 2 || side.peer.link.Pinned.Load() {
		t.Fatal("sleeping agent was pinned or unreachable")
	}
	closed, _ := json.Marshal(map[string]string{"threadId": side.State.ThreadID})
	link := side.peer.link
	a.peerEvent(side, agent.Event{Method: "thread/closed", Params: closed})
	if side.peer.link != link || !link.Valid() {
		t.Fatal("late close revoked a new connection")
	}
	usage := agent.Event{Method: "thread/tokenUsage/updated", Params: json.RawMessage(`{"threadId":"origin","turnId":"one","tokenUsage":{"last":{"totalTokens":123}}}`)}
	a.applySessionBatch([]agent.Event{usage, usage})
	if main.saved.TokenTotal != 123 {
		t.Fatal("duplicate usage")
	}
	a.board = main
	a.dispatch = nil
	tester := native.NewTester(a.view, 1200, 760)
	tester.Frame()
	if !tester.HasText("智能体协作") {
		t.Fatal(tester.Texts())
	}
	if err := tester.Click("设为协作对象"); err != nil || a.preferredPartner(main) != side.saved.PeerID {
		t.Fatal(err)
	}
	if err := tester.Click("@ 提及"); err != nil || !strings.HasPrefix(main.State.Draft, "@"+side.saved.Alias+":") {
		t.Fatal(err, main.State.Draft)
	}
}

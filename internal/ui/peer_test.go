package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/peer"
	"github.com/shenming0821/Sasa/internal/storage"
)

type peerFixture struct {
	stubBackend
	frames chan peerFrame
}
type peerStartBackend struct {
	stubBackend
}

func (peerStartBackend) StartThread(context.Context, string) (agent.Thread, error) {
	var thread agent.Thread
	thread.Thread.ID = "started-side"
	return thread, nil
}

type peerFrame struct {
	thread, text, notes string
}

func (f *peerFixture) Send(ctx context.Context, id, text string) (agent.Turn, error) {
	f.frames <- peerFrame{id, text, peer.Notes(ctx)}
	return agent.Turn{ID: "target-turn"}, nil
}

func peerApp(t *testing.T) (*App, *peerFixture, chan func()) {
	t.Helper()
	backend := &peerFixture{frames: make(chan peerFrame, 5)}
	a := New(backend, "test", t.TempDir(), nil)
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.store = store
	if err := a.startPeers(); err != nil {
		t.Fatal(err)
	}
	updates := make(chan func(), 32)
	a.dispatch = func(fn func()) { updates <- fn }
	t.Cleanup(func() {
		close(a.shutdown)
		a.endpoint.Close()
		a.ledger.Close()
		store.Close()
		a.closeWorkspaceResources()
	})
	a.State.ThreadID = "origin"
	a.State.TurnID = "human"
	a.peer.callerTurn = "human"
	a.State.Busy = true
	a.ensurePeer(a.session).Ready.Store(true)
	a.beginHumanBudget()
	return a, backend, updates
}

func fixtureSide(a *App, root string) *session {
	s := a.makeSide(root, agent.Codex, "")
	a.sessions = append(a.sessions, s)
	a.placeSide(s, nil)
	s.State.ThreadID = fmt.Sprint("thread-", s.id)
	link := a.ensurePeer(s)
	link.Ready.Store(true)
	return s
}

func TestPeerQueueProofAndHumanInput(t *testing.T) {
	a, backend, updates := peerApp(t)
	side := fixtureSide(a, a.State.Cwd)
	other := fixtureSide(a, t.TempDir())
	if len(a.addresses(a.session, false)) != 2 || a.aliasTaken(a.session, other.saved.Alias+"-other") {
		t.Fatal("workspace isolation")
	}
	if !a.aliasTaken(a.session, strings.ToUpper(side.saved.Alias)) {
		t.Fatal("case-insensitive alias")
	}
	dest := peer.Target{Alias: side.saved.Alias}
	ask := peer.Call{Name: "agent_ask", Arguments: peer.Arguments{Message: "/clear", ClientRequestID: "first"}}
	note := peer.Call{Name: "agent_note", Arguments: peer.Arguments{Message: "remember", ClientRequestID: "note"}}
	if _, _, err := a.acceptPeer(a.session, side, dest, note); err != nil || side.State.Busy {
		t.Fatal(err)
	}
	side.State.Draft = "unfinished draft"
	side.State.Busy = true
	job, _, err := a.acceptPeer(a.session, side, dest, ask)
	if err != nil {
		t.Fatal(err)
	}
	if again, receipt, err := a.acceptPeer(a.session, side, dest, ask); err != nil || again != nil || receipt == nil {
		t.Fatal("idempotency")
	}
	ask.ClientRequestID = "second"
	if _, _, err := a.acceptPeer(a.session, side, dest, ask); err == nil {
		t.Fatal("exceeded human budget")
	}
	a.drainPeer(side)
	if len(side.peer.queue) != 1 || side.peer.active != nil {
		t.Fatal("preemption")
	}
	side.State.Busy = false
	a.drainPeer(side)
	select {
	case frame := <-backend.frames:
		if !strings.Contains(frame.notes, "remember") || !strings.HasPrefix(frame.text, "【Sasa Agent") || side.State.Draft != "unfinished draft" {
			t.Fatal(frame)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("send missing", side.State.Error)
	}
	emit := func(method string, p map[string]any) {
		p["threadId"] = side.State.ThreadID
		raw, _ := json.Marshal(p)
		a.forSession(side).applySessionBatch([]agent.Event{{Method: method, Params: raw}})
	}
	emit("turn/started", map[string]any{"turn": agent.Turn{ID: "target-turn"}})
	emit("item/completed", map[string]any{"turnId": "old", "item": map[string]string{"type": "agentMessage", "text": "wrong", "id": "old"}})
	emit("item/completed", map[string]any{"turnId": "target-turn", "item": map[string]string{"type": "agentMessage", "text": "verified", "id": "answer"}})
	emit("turn/completed", map[string]any{"turn": agent.Turn{ID: "target-turn", Status: "completed"}})
	if job.Terminal() {
		t.Fatal("completed before send confirmation")
	}
	for side.submitCancel != nil {
		select {
		case fn := <-updates:
			fn()
		case <-time.After(time.Second):
			t.Fatal("missing acknowledgement")
		}
	}
	if job.Status != "replied" || job.Body != "verified" || len(side.peer.notices) != 0 || len(a.peer.notices) != 1 {
		t.Fatal(job.Receipt, side.peer.notices)
	}
	if !side.agentMessage(side.State.Messages[0]) || side.agentMessage(&app.Message{Role: "user", Text: job.Input.Prompt()}) {
		t.Fatal("untrusted sender label")
	}
	a.State.Busy = false
	a.sendInput("follow up", nil, false)
	select {
	case frame := <-backend.frames:
		if frame.text != "follow up" || !strings.Contains(frame.notes, "verified") {
			t.Fatal("missing delayed reply", frame)
		}
	case <-time.After(time.Second):
		t.Fatal("human message blocked")
	}
	for a.submitCancel != nil {
		select {
		case fn := <-updates:
			fn()
		case <-time.After(time.Second):
			t.Fatal("missing human submission acknowledgement")
		}
	}
	if len(a.peer.notices) != 0 {
		t.Fatal("reply queued twice")
	}
}

type peerOpenBackend struct {
	modelCaptureBackend
}

func (*peerOpenBackend) StartThread(ctx context.Context, _ string) (agent.Thread, error) {
	link := peer.Link(ctx)
	link.Ready.Store(true)
	var thread agent.Thread
	thread.Thread.ID = link.ID
	return thread, nil
}

func (*peerOpenBackend) ListModels(context.Context) ([]agent.Model, error) {
	return []agent.Model{{
		Model: "provider/codex/gpt-6.3-astra", DisplayName: "GPT-6.3 Astra",
		SupportedReasoningEfforts: []agent.ReasoningEffortOption{{ReasoningEffort: "low"}, {ReasoningEffort: "high"}},
	}, {Model: "provider/other", IsDefault: true}}, nil
}

func TestPeerOpenFreshAndDispatch(t *testing.T) {
	a, _, updates := peerApp(t)
	backend := &peerOpenBackend{}
	backend.request = make(chan modelRequest, 1)
	a.backend = backend
	main := a.session
	const model = "provider/codex/gpt-6.3-astra"
	a.rememberModel("provider/other")
	a.rememberModelEffort(model, "high")
	run := func(call peer.Call) peerResponse {
		t.Helper()
		call.Proof = peer.Proof{Thread: "origin", Turn: "human"}
		done := make(chan peerResponse, 1)
		go func() {
			value, err := a.peerCall(t.Context(), main.peer.link, call)
			done <- peerResponse{value, err}
		}()
		timeout := time.After(3 * time.Second)
		for {
			select {
			case fn := <-updates:
				fn()
			case response := <-done:
				return response
			case <-timeout:
				t.Fatal("peer call timed out")
			}
		}
	}
	call := peer.Call{Name: "agent_open", Arguments: peer.Arguments{
		To: json.RawMessage(`{"runtime":"codex","model":"gpt6.3","effort":"Low"}`), ClientRequestID: "first",
	}}
	result := run(call)
	opened, ok := result.value.(peer.Receipt)
	if result.err != nil || !ok || opened.Status != "opened" || opened.Model != model || opened.Effort != "low" || len(a.sessions) != 2 {
		t.Fatal(result, result.err)
	}
	side := a.sessions[1]
	for side.peer.starting {
		pumpUpdate(t, updates)
	}
	if !side.online() || a.session != main || a.sessionPane(side) == a.sessionPane(main) || a.selectedPeers[a.activeWorkspace] != side.saved.PeerID {
		t.Fatal("side was not opened in its own pane", side.State.Error)
	}
	if messages, err := a.ledger.List(side.saved.PeerID, ""); err != nil || len(messages) != 0 || side.State.Sequence != 0 || len(a.pending) != 0 {
		t.Fatal("opening an empty tab sent a message", messages, err)
	}
	retry := run(call)
	if retry.err != nil || *retry.value.(*peer.Receipt) != opened || len(a.sessions) != 2 {
		t.Fatal("retry created another tab", retry)
	}
	bad := call
	bad.To = json.RawMessage(`{"runtime":"codex","model":"gpt-6.3","effort":"high"}`)
	if result := run(bad); result.err == nil || !strings.Contains(result.err.Error(), "idempotency_conflict") {
		t.Fatal("effort change must invalidate the retry", result)
	}
	bad.ClientRequestID = "invalid"
	bad.To = json.RawMessage(`{"runtime":"codex","model":"gpt-6.3","effort":"invalid"}`)
	if result := run(bad); result.err == nil || len(a.sessions) != 2 {
		t.Fatal("invalid effort opened another tab", result)
	}
	a.peerDefaults[modelPreferenceKey(agent.Codex, "")] = "provider/other"
	call.To = json.RawMessage(`{"runtime":"codex"}`)
	call.ClientRequestID = "inherit"
	result = run(call)
	if result.err != nil || result.value.(peer.Receipt).Model != model || len(a.sessions) != 3 {
		t.Fatal("new tab lost the original peer's model", result)
	}
	for a.sessions[2].peer.starting {
		pumpUpdate(t, updates)
	}
	call.To = json.RawMessage(`{"runtime":"codex","effort":"low"}`)
	call.ClientRequestID, call.Message = "second", "review"
	result = run(call)
	if result.err != nil || len(a.sessions) != 4 || result.value.(peer.Receipt).To == opened.To {
		t.Fatal("expected a fresh target despite an exact online match", result, result.err)
	}
	next := a.sessions[3]
	for next.peer.starting || next.submitCancel != nil {
		pumpUpdate(t, updates)
	}
	select {
	case req := <-backend.request:
		if req.options.Model != model || req.options.Effort != "low" || a.lastModels[modelPreferenceKey(agent.Codex, "")] != "provider/other" || a.rememberedModelEffort(agent.Codex, "", model) != "high" {
			t.Fatal("turn options or preferences changed", req)
		}
	default:
		t.Fatal("missing initial task", next.State.Error)
	}
	a.catalogWrites.Wait()
}

func TestPeerModelFollowsOriginalSplit(t *testing.T) {
	a, _, _ := peerApp(t)
	main := a.session
	root := a.activeWorkspace
	first := fixtureSide(a, root)
	first.selectedModel = "provider/first"
	other := fixtureSide(a, root)
	other.selectedModel = "provider/other"
	a.showSide(first)
	a.selectedPeers[root] = other.saved.PeerID
	foreign := fixtureSide(a, t.TempDir())
	foreign.selectedModel = "provider/foreign"
	if got := a.preferredPeerModel(main, agent.Codex); got != first.selectedModel {
		t.Fatalf("expected the selected tab in the original split, got %q", got)
	}
	other.runtimeKey = "another-runtime"
	a.showSide(other)
	if got := a.preferredPeerModel(main, agent.Codex); got != first.selectedModel {
		t.Fatalf("expected the last compatible peer, got %q", got)
	}
	if got := a.preferredPeerModel(main, agent.Claude); got != "" {
		t.Fatalf("unexpected cross-agent model %q", got)
	}
}

func TestPeerModelRequiresUniqueMatch(t *testing.T) {
	models := []agent.Model{{Model: "a/gpt-6.3-astra"}, {Model: "b/gpt-6.3-astra"}}
	if _, err := peerModel(models, "gpt6.3"); err == nil {
		t.Fatal("ambiguous shorthand")
	}
	models[1].Hidden = true
	if model, err := peerModel(models, "gpt6.3"); err != nil || model.Model != models[0].Model {
		t.Fatal(model, err)
	}
	if _, err := peerModel(models, models[1].Model); err == nil {
		t.Fatal("hidden model selected")
	}
}

func TestClosedPeerModelSurvivesRestart(t *testing.T) {
	a, _, _ := peerApp(t)
	a.State.Busy = false
	a.rememberModel("provider/main")
	side := fixtureSide(a, a.State.Cwd)
	side.selectedModel = "provider/side"
	a.closeSessionTab(side)
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	restored := New(stubBackend{}, "restore", "", nil)
	if err := restored.AttachStore(a.store); err != nil {
		t.Fatal(err)
	}
	if got := restored.preferredPeerModel(restored.session, agent.Codex); got != "provider/side" {
		t.Fatalf("lost last closed peer model: %q", got)
	}
	restored.modelCatalogs = map[agent.CacheKey]*modelCatalogEntry{
		{Agent: agent.Codex}: {loaded: true, models: []agent.Model{{Model: "provider/main"}}},
	}
	if got := restored.preferredPeerModel(restored.session, agent.Codex); got != "provider/main" {
		t.Fatalf("reused a removed model: %q", got)
	}
	restored.modelCatalogs = nil
	restored.newSession(t.TempDir())
	if got := restored.preferredPeerModel(restored.session, agent.Codex); got != "provider/main" {
		t.Fatalf("model leaked into another workspace: %q", got)
	}
}

func TestPeerAutoCreateUsesRememberedModel(t *testing.T) {
	a, _, _ := peerApp(t)
	runtime := "claude-runtime"
	if err := a.RegisterBackend(agent.Claude, runtime, peerStartBackend{}); err != nil {
		t.Fatal(err)
	}
	key := modelPreferenceKey(agent.Claude, runtime)
	a.lastModels = map[string]string{}
	a.lastModels[key] = "provider/remembered"
	call := peer.Call{Name: "agent_ask", Arguments: peer.Arguments{
		To: json.RawMessage(`{"runtime":"claude"}`), Message: "review", ClientRequestID: "first",
	}}
	job, early, err := a.acceptPeer(a.session, nil, peer.Target{Runtime: "claude"}, call)
	if err != nil || early != nil || job == nil {
		t.Fatalf("job=%v early=%v err=%v", job, early, err)
	}
	if len(a.sessions) != 2 || a.sessions[1].kind != agent.Claude || a.sessions[1].selectedModel != "provider/remembered" {
		t.Fatalf("created side did not use remembered model: %+v", a.sessions)
	}
}

func TestPeerAutoCreatePrefersDefaultModel(t *testing.T) {
	a, _, _ := peerApp(t)
	runtime := "claude-runtime"
	if err := a.RegisterBackend(agent.Claude, runtime, peerStartBackend{}); err != nil {
		t.Fatal(err)
	}
	key := modelPreferenceKey(agent.Claude, runtime)
	a.lastModels = map[string]string{}
	a.lastModels[key] = "provider/remembered"
	a.peerDefaults[key] = "provider/default"
	call := peer.Call{Name: "agent_ask", Arguments: peer.Arguments{
		To: json.RawMessage(`{"runtime":"claude"}`), Message: "review", ClientRequestID: "first",
	}}
	job, early, err := a.acceptPeer(a.session, nil, peer.Target{Runtime: "claude"}, call)
	if err != nil || early != nil || job == nil {
		t.Fatalf("job=%v early=%v err=%v", job, early, err)
	}
	if len(a.sessions) != 2 || a.sessions[1].selectedModel != "provider/default" {
		t.Fatalf("created side did not prefer default model: %+v", a.sessions)
	}
}

func TestPeerCycleCancellationAndRestore(t *testing.T) {
	a, _, _ := peerApp(t)
	x := fixtureSide(a, a.State.Cwd)
	y := fixtureSide(a, a.State.Cwd)
	a.showSide(x)
	x.State.Draft = "draft"
	main := a.session
	if x.saved.Alias == y.saved.Alias || !a.rightEditing() {
		t.Fatal("duplicate alias or lost draft")
	}
	j, _, err := a.acceptPeer(main, y, peer.Target{Alias: y.saved.Alias}, peer.Call{Name: "agent_ask", Arguments: peer.Arguments{Message: "a"}})
	if err != nil || a.selectedPeers[a.activeWorkspace] != x.saved.PeerID {
		t.Fatal("switched while editing", err)
	}
	j.Waiting = true
	j.finish = func(peer.Receipt) {}
	if !a.waitCycle(main, y, map[*session]bool{}) || a.waitCycle(y, main, map[*session]bool{}) {
		t.Fatal("cycle")
	}
	a.pending["second"] = &peerJob{Request: &peer.Request{Waiting: true}, from: y, to: x}
	if !a.waitCycle(main, x, map[*session]bool{}) {
		t.Fatal("three-way cycle")
	}
	delete(a.pending, "second")
	a.disconnectPeer(y, "connection_lost")
	if j.Status != "cancelled" || j.Waiting || len(y.peer.queue) != 0 {
		t.Fatal(j.Receipt)
	}
	a.State.Busy = false
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	restored := New(stubBackend{}, "restore", "", nil)
	if err := restored.AttachStore(a.store); err != nil {
		t.Fatal(err)
	}
	if len(restored.sideSessions()) != 2 || restored.session.saved.Side || restored.selectedPeers[restored.activeWorkspace] != x.saved.PeerID {
		t.Fatal("side selection lost", restored.activeWorkspace, restored.selectedPeers)
	}
	for _, s := range restored.sideSessions() {
		if !s.peer.dormant || s.online() || len(s.peer.queue) > 0 {
			t.Fatal("automatic startup")
		}
	}
}

func TestPeerOpensHorizontalSplit(t *testing.T) {
	a, _, _ := peerApp(t)
	a.State.Busy = false
	a.dispatch = nil
	a.State.Draft = "main draft"
	main := a.session
	owner := focusedPane(a.layoutFor(a.activeWorkspace))
	tt := native.NewTester(a.view, 1420, 800)
	if err := tt.Click("智能体分屏"); err != nil {
		t.Fatal(err)
	}
	split := owner.TabSplits[sessionTabID(main.id)]
	if split == nil || split.Right.ID != a.setupPane || split.Ratio != 50 || a.historyOpen || main.State.Draft != "main draft" {
		t.Fatal("expected a native horizontal tab split", split, a.setupPane)
	}
	if a.setupKind != agent.Codex {
		t.Fatal("missing model picker")
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("新建智能体"); err != nil || a.setupPane != split.Right.ID || len(paneLeaves(owner)) != 2 {
		t.Fatal("manual pane was not reused", err)
	}
}

func TestPeerPanelAndFocus(t *testing.T) {
	a, _, _ := peerApp(t)
	main := a.session
	a.State.Busy = false
	a.dispatch = nil
	a.sidebarOpen = false
	a.historyOpen = true
	a.rightTab = "files"
	owner := focusedPane(a.layoutFor(a.activeWorkspace))
	a.splitCurrentTab(a.activeWorkspace, owner)
	right := owner.TabSplits[owner.Active].Right
	a.focusPane(a.activeWorkspace, owner)
	a.paneFocusPending = ""
	x := fixtureSide(a, a.State.Cwd)
	y := fixtureSide(a, a.State.Cwd)
	a.showSide(x)
	if a.session != main || a.sessionPane(x) != right || a.sessionPane(y) != right || len(right.Tabs) != 2 || a.rightTab != "files" || !a.historyOpen {
		t.Fatal("agent tabs must use the manual split without changing the sidebar or main focus")
	}
	tt := native.NewTester(a.view, 1200, 800)
	tt.Frame()
	if err := tt.Click(y.saved.Alias); err != nil {
		t.Fatal(err)
	}
	if a.session != y || owner.Active != sessionTabID(main.id) || right.Active != sessionTabID(y.id) || a.selectedPeers[a.activeWorkspace] != y.saved.PeerID {
		t.Fatal("normal tab focus or main selection lost")
	}
	if err := tt.Click("智能体分屏"); err != nil {
		t.Fatal(err)
	}
	if len(visiblePaneLeaves(a.layoutFor(a.activeWorkspace).Root)) != 1 || !y.online() || !x.online() {
		t.Fatal("collapsing the split affected the agents")
	}
	if err := tt.Click("智能体分屏"); err != nil {
		t.Fatal(err)
	}
	if len(visiblePaneLeaves(a.layoutFor(a.activeWorkspace).Root)) != 2 || right.Active != sessionTabID(y.id) {
		t.Fatal("split did not reopen at the selected tab")
	}
	tt.Frame()
	tt.Frame()
	if err := tt.Click("关闭智能体 " + y.saved.Alias); err != nil {
		t.Fatal(err)
	}
	if y.open || !x.online() || !main.open {
		t.Fatal("close affected unrelated sessions", y.open, x.online(), main.open, right.Tabs)
	}
	z := fixtureSide(a, a.State.Cwd)
	a.selectSession(z)
	a.disconnectPeer(x, "restart")
	x.peer.dormant = true
	x.loaded = false
	a.closeSession(z)
	if !x.peer.dormant || x.recovering || x.peer.link != nil {
		t.Fatal("automatic neighbor selection resumed a dormant tab")
	}
}

func TestPeerConcurrentWaitAndTimeout(t *testing.T) {
	a, _, updates := peerApp(t)
	side := fixtureSide(a, a.State.Cwd)
	side.State.Busy = true
	link := a.peer.link
	target, _ := json.Marshal(side.saved.Alias)
	proof := peer.Proof{Thread: a.State.ThreadID, Turn: a.State.TurnID}
	wait := 200
	send := func(call peer.Call) <-chan peerResponse {
		ch := make(chan peerResponse, 1)
		call.Proof = proof
		go func() {
			result, err := a.peerCall(context.Background(), link, call)
			ch <- peerResponse{result, err}
		}()
		return ch
	}
	dispatch := func() {
		t.Helper()
		select {
		case fn := <-updates:
			fn()
		case <-time.After(time.Second):
			t.Fatal("missing update")
		}
	}
	ask := peer.Call{Name: "agent_ask", Arguments: peer.Arguments{To: target, ClientRequestID: "one", Message: "test", WaitMS: &wait}}
	reply := send(ask)
	dispatch()
	if len(side.peer.queue) != 1 || !side.peer.queue[0].Waiting {
		t.Fatal("expected queued waiter")
	}
	for _, call := range []peer.Call{{Name: "agent_list"}, {Name: "agent_inbox", Arguments: peer.Arguments{Action: "list"}}, ask} {
		read := send(call)
		dispatch()
		if result := <-read; result.err != nil {
			t.Fatal(result.err)
		}
	}
	dispatch()
	r := (<-reply).value.(peer.Receipt)
	if r.Reason != "wait_timeout" || len(side.peer.queue) != 1 {
		t.Fatal(r)
	}
	j := side.peer.queue[0]
	a.bindPeerTurn(j, "turn")
	a.finishPeer(j, "replied", "", "later")
	a.finishPeer(j, "failed", "", "")
	if len(a.peer.notices) != 1 || a.peer.notices[0].Body != "later" {
		t.Fatal("duplicate delivery")
	}
}

func TestPeerRouteLatency(t *testing.T) {
	a, _, updates := peerApp(t)
	x, y := fixtureSide(a, a.State.Cwd), fixtureSide(a, a.State.Cwd)
	x.State.Busy, y.State.Busy = true, true
	link := a.peer.link
	config := link.Config(false)
	invoke := func(body string) error {
		req, err := http.NewRequestWithContext(t.Context(), "POST", config["url"].(string), strings.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", config["http_headers"].(map[string]string)["Authorization"])
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		var reply struct{ Result *struct{ IsError bool } }
		if err := json.NewDecoder(res.Body).Decode(&reply); err != nil {
			return err
		}
		if reply.Result == nil || reply.Result.IsError {
			return fmt.Errorf("MCP failed, HTTP %d", res.StatusCode)
		}
		return nil
	}
	for _, mode := range []string{"idle", "snapshot", "two-targets", "inbox"} {
		var accepted, completed []time.Duration
		for i := range 100 {
			a.beginHumanBudget()
			dest := x
			if mode == "two-targets" && i%2 == 1 {
				dest = y
			}
			id := fmt.Sprintf("%s-%d", mode, i)
			link.Confirm(id, peer.Proof{Thread: "origin", Turn: "human", Name: "agent_ask"})
			body := fmt.Sprintf(`{"id":1,"method":"tools/call","params":{"name":"agent_ask",
 "arguments":{"to":%q,"message":"review","clientRequestId":%q},
 "_meta":{"callId":%q,"x-codex-turn-metadata":{"thread_id":"origin","turn_id":"human"}}}}`, dest.saved.Alias, id, id)
			done := make(chan error, 1)
			start := time.Now()
			go func() { done <- invoke(body) }()
			if mode == "snapshot" {
				a.State.Draft = fmt.Sprint(i)
				if err := a.persist(); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case update := <-updates:
				update()
			case err := <-done:
				t.Fatal("MCP returned before routing", err)
			case <-time.After(5 * time.Second):
				t.Fatal("MCP dispatch timed out")
			}
			accepted = append(accepted, time.Since(start))
			if len(dest.peer.queue) != 1 {
				t.Fatal("missing job")
			}
			j := dest.peer.queue[0]
			a.bindPeerTurn(j, fmt.Sprint(i))
			if mode == "inbox" {
				if _, err := a.ledger.List(link.ID, ""); err != nil {
					t.Fatal(err)
				}
			}
			start = time.Now()
			a.finishPeer(j, "replied", "", "done")
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			completed = append(completed, time.Since(start))
		}
		for name, samples := range map[string][]time.Duration{"accept": accepted, "reply": completed} {
			slices.Sort(samples)
			t.Logf("%s %s n=100 p50=%v p95=%v max=%v", mode, name, samples[49], samples[94], samples[99])
		}
	}
}

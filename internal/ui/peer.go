package ui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/peer"
)

type peerState struct {
	grantTarget           *session
	setupPane             string
	revealSide            map[string]string
	endpoint              *peer.Endpoint
	ledger                *peer.Ledger
	selectedPeers         map[string]string
	peerDefaults          map[string]string
	pending               map[string]*peerJob
	choices               map[string]*peerChoice
	setupKind             agent.AgentKind
	aliasTarget           *session
	aliasDraft, peerError string
	mailbox               *session
	mail                  []peer.Message
	detail                *peer.Message
}

type peerChoice struct {
	source       *session
	create       agent.AgentKind
	addresses    []peer.Address
	selectTarget func(string)
}

type peerSession struct {
	link                                 *peer.Connection
	callerTurn                           string
	startCancel                          context.CancelFunc
	starting, dormant, composing, paused bool
	focused                              bool
	queue                                []*peerJob
	active                               *peerJob
	notices                              []peer.Message
	budget                               *peerBudget
	nextPartner                          string
	nextLimit                            int
	outstanding                          int
	sending                              bool
}

type peerBudget struct {
	id, first, second string
	limit             int
	stopped           bool
}

type peerJob struct {
	*peer.Request
	from, to                          *session
	budget                            *peerBudget
	finish                            func(peer.Receipt)
	result, completion                string
	authorized, needsApproval, verify bool
}

func (a *App) startPeers() error {
	if a.store == nil {
		return nil
	}
	ledger, err := peer.Open(a.store.Directory())
	if err != nil {
		return err
	}
	a.ledger = ledger
	a.pending = map[string]*peerJob{}
	a.choices = map[string]*peerChoice{}
	a.endpoint, err = peer.Listen(a.peerCall)
	if err != nil {
		ledger.Close()
		return err
	}
	return nil
}

func (a *App) ensurePeer(s *session) *peer.Connection {
	a = a.application()
	if a.endpoint == nil || s == nil || !s.open || s.State.Cwd == "" {
		return nil
	}
	if s.peer.link.Valid() {
		return s.peer.link
	}
	if s.saved.PeerID == "" {
		s.saved.PeerID = rand.Text()
	}
	if s.saved.Alias == "" {
		s.saved.Alias = a.defaultAlias(s)
	}
	s.peer.link = a.endpoint.Issue(s.saved.PeerID)
	s.pinPeer()
	return s.peer.link
}

func (s *session) pinPeer() {
	if s.peer.link != nil {
		s.peer.link.Pinned.Store(s.open && (s.saved.Side || s.peer.outstanding > 0 || len(s.peer.queue) > 0))
	}
}

func (a *App) aliasTaken(s *session, name string) bool {
	root := a.workspaceRoot(s.State.Cwd)
	for _, other := range a.sessions {
		if s != other && strings.EqualFold(name, other.saved.Alias) && root == a.workspaceRoot(other.State.Cwd) {
			return true
		}
	}
	return false
}
func (a *App) defaultAlias(s *session) string {
	base := string(s.kind.Normalized())
	if !s.saved.Side {
		base += "-main"
		if !a.aliasTaken(s, base) {
			return base
		}
	}
	for i := 1; ; i++ {
		if !s.saved.Side && i == 1 {
			continue
		}
		alias := fmt.Sprintf("%s-%d", base, i)
		if !a.aliasTaken(s, alias) {
			return alias
		}
	}
}
func (s *session) online() bool {
	return s.open && s.loaded && s.peer.link.Valid() && s.peer.link.Ready.Load() && !s.peer.starting && !s.peer.dormant && !s.recovering && !s.releasing && !s.recoveryBlocked && !s.writerOccupied && !s.State.Disconnected && s.State.ThreadID != "" && s.releasedThread != s.State.ThreadID
}
func (s *session) peerStatus() string {
	switch {
	case s.peer.starting || s.recovering:
		return "starting"
	case len(s.State.PendingInteractions()) > 0 || s.peer.paused || len(s.peer.queue) > 0 && s.peer.queue[0].needsApproval:
		return "blocked"
	case s.saved.Unread:
		return "unread"
	case s.State.Busy || len(s.peer.queue) > 0:
		return "working"
	case s.online():
		return "idle"
	default:
		return "offline"
	}
}
func (s *session) attention() int {
	if !s.open {
		return 0
	}
	switch s.peerStatus() {
	case "blocked":
		return 4
	case "unread":
		return 3
	case "working", "starting":
		return 2
	case "idle":
		return 1
	}
	return 0
}
func (a *App) address(s *session, self bool) peer.Address {
	loc := "main"
	if s.saved.Side {
		loc = "right"
	}
	bound := a.forSession(s)
	model := bound.turnModel()
	if model == "" {
		model = s.State.Model
	}
	return peer.Address{
		ID: s.saved.PeerID, Alias: s.saved.Alias, Runtime: string(s.kind.Normalized()),
		Model: model, Effort: bound.chosenModelEffort(), Location: loc, Status: s.peerStatus(), Self: self,
		Workspace: a.workspaceRoot(s.State.Cwd), Config: s.runtimeKey, Thread: s.State.ThreadID,
	}
}
func (a *App) findPeer(id string) *session {
	for _, s := range a.sessions {
		if id != "" && s.saved.PeerID == id {
			return s
		}
	}
	return nil
}
func (a *App) addresses(s *session, creating bool) []peer.Address {
	root := a.workspaceRoot(s.State.Cwd)
	var list []peer.Address
	for _, target := range a.sessions {
		if (target.online() || creating && target.peer.starting && target.open) && root == a.workspaceRoot(target.State.Cwd) {
			list = append(list, a.address(target, s == target))
		}
	}
	return list
}

type peerResponse struct {
	value any
	err   error
}

// Only short registry operations run on the session owner. HTTP waiters never
// hold a window callback, a runtime reader or a database transaction open.
func (a *App) peerCall(ctx context.Context, link *peer.Connection, call peer.Call) (any, error) {
	wait := 30000
	if call.WaitMS != nil {
		wait = *call.WaitMS
	}
	if call.Name == "agent_open" {
		wait = 0
	}
	if wait < 0 || wait > 45000 {
		return nil, errors.New("等待时间应为 0 到 45000 毫秒")
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Millisecond)
	done := make(chan peerResponse, 1)
	var job *peerJob
	var selection *peerChoice
	var root string
	var timer *time.Timer
	finish := func(value any, err error) {
		if timer != nil {
			timer.Stop()
		}
		if selection != nil && a.choices[root] == selection {
			delete(a.choices, root)
		}
		select {
		case done <- peerResponse{value, err}:
		default:
		}
	}
	var dispatch func()
	dispatch = func() {
		if ctx.Err() != nil {
			return
		}
		s := a.findPeer(link.ID)
		if s == nil || s.peer.link != link || !s.online() || !s.State.Busy || s.State.Stopping() || s.State.ThreadID != call.Proof.Thread || s.State.TurnID != call.Proof.Turn || call.Proof.Turn == "" || s.peer.callerTurn != call.Proof.Turn || a.quitting || a.quitStopping {
			finish(nil, errors.New("调用会话或轮次已失效"))
			return
		}
		root = a.workspaceRoot(s.State.Cwd)
		if info, err := os.Stat(root); err != nil || !info.IsDir() {
			finish(nil, errors.New("工作区不可用"))
			return
		}
		switch call.Name {
		case "agent_list":
			finish(map[string]any{"agents": a.addresses(s, true)}, nil)
			return
		case "agent_inbox":
			value, err := a.ledger.Inbox(link.ID, call.Arguments)
			if err == nil && call.Action == "ack" {
				key, _, _ := strings.Cut(call.ID, ":")
				s.ackMessage(key)
			}
			finish(value, err)
			return
		case "agent_open":
			if s.peer.active != nil || s.peer.budget == nil || s.peer.budget.stopped {
				finish(nil, errors.New("仅支持用户发起的轮次新建会话"))
				return
			}
		case "agent_note", "agent_ask":
		default:
			finish(nil, errors.New("未知工具"))
			return
		}
		t, err := call.Target()
		if err != nil {
			finish(nil, err)
			return
		}
		replay, err := a.ledger.Replay(link.ID, call, t)
		if replay != nil || err != nil {
			finish(replay, err)
			return
		}
		ask := call.Name == "agent_ask"
		open := call.Name == "agent_open"
		var candidates []peer.Address
		if !open {
			candidates, err = peer.Select(t, a.addresses(s, ask), a.selectedPeers[root])
			if err != nil {
				finish(nil, err)
				return
			}
		}
		// Existing exact matches can be reached even during a catalog refresh.
		needsDefault := open && a.preferredPeerModel(agent.AgentKind(t.Runtime)) == ""
		if len(candidates) == 0 && (t.Model != "" || t.Effort != "" || needsDefault) {
			var loading bool
			t, loading, err = a.resolvePeerTarget(root, t, dispatch)
			if loading {
				dispatch = nil // Only wait once, including when the catalog request failed.
				return
			}
			if err != nil {
				finish(nil, err)
				return
			}
			if !open {
				candidates, err = peer.Select(t, a.addresses(s, ask), a.selectedPeers[root])
				if err != nil {
					finish(nil, err)
					return
				}
			}
		}
		accept := func(id string) {
			if ctx.Err() != nil || s.peer.link != link || !s.online() || s.State.TurnID != call.Proof.Turn || s.peer.callerTurn != call.Proof.Turn || !s.State.Busy || s.State.Stopping() || a.quitting || a.quitStopping || a.workspaceRoot(s.State.Cwd) != root {
				finish(nil, errors.New("发起轮次已结束"))
				return
			}
			dest := a.findPeer(id)
			if id != "" && (dest == nil || !dest.open || !dest.online() && !dest.peer.starting || a.workspaceRoot(dest.State.Cwd) != root) {
				finish(nil, errors.New("目标已变化"))
				return
			}
			var early any
			job, early, err = a.acceptPeer(s, dest, t, call)
			if early != nil || err != nil {
				finish(early, err)
				return
			}
			if wait == 0 || !time.Now().Before(deadline) || job.to.peerStatus() == "blocked" || a.waitCycle(job.to, s, map[*session]bool{}) {
				r := job.Receipt
				if job.to.peerStatus() == "blocked" {
					r.Reason = "target_blocked"
				} else if wait > 0 && a.waitCycle(job.to, s, map[*session]bool{}) {
					r.Reason = "wait_cycle"
				}
				finish(r, nil)
			} else {
				job.Waiting = true
				job.finish = func(r peer.Receipt) { finish(r, nil) }
				timer = time.AfterFunc(time.Until(deadline), func() { a.update(func() { job.wake("wait_timeout") }) })
			}
			a.drainPeer(job.to)
		}
		if len(candidates) > 1 {
			result := map[string]any{"accepted": false, "reason": "selection_required", "candidates": candidates}
			if !ask || a.choices[root] != nil {
				finish(result, nil)
				return
			}
			selection = &peerChoice{addresses: candidates, source: s}
			preserve := func() {
				choice := &peerChoice{addresses: candidates, source: s}
				choice.selectTarget = func(id string) {
					if a.choices[root] != choice {
						return
					}
					delete(a.choices, root)
					if target := a.findPeer(id); target != nil && target.saved.Side && target.online() && a.workspaceRoot(target.State.Cwd) == root && root == a.activeWorkspace {
						a.selectSession(target)
					}
				}
				a.choices[root] = choice
				finish(result, nil)
			}
			if wait == 0 {
				preserve()
				return
			}
			selection.selectTarget = func(id string) {
				if a.choices[root] != selection {
					return
				}
				delete(a.choices, root)
				timer.Stop()
				if id == "" || time.Now().After(deadline) {
					finish(result, nil)
					return
				}
				accept(id)
			}
			a.choices[root] = selection
			timer = time.AfterFunc(time.Until(deadline), func() {
				a.update(func() {
					if a.choices[root] == selection {
						preserve()
					}
				})
			})
			return
		}
		if len(candidates) == 0 {
			accept("")
		} else {
			accept(candidates[0].ID)
		}
	}
	a.update(dispatch)
	select {
	case result := <-done:
		return result.value, result.err
	case <-a.shutdown:
		return nil, errors.New("Sasa 正在退出")
	case <-ctx.Done():
		a.update(func() {
			if job != nil {
				job.wake("cancelled_wait")
			}
			finish(nil, ctx.Err())
		})
		return nil, ctx.Err()
	}
}

func (s *session) ackMessage(id string) {
	s.peer.notices = slices.DeleteFunc(s.peer.notices, func(m peer.Message) bool { return m.ID == id })
	s.pinPeer()
}

// A human turn can also collect delayed results if automatic read-only
// execution was unavailable. A peer request must never absorb another reply.
func (s *session) peerMessages(notes, replies bool) (string, []peer.Message) {
	var text strings.Builder
	var batch []peer.Message
	for _, m := range s.peer.notices {
		if m.Kind == "note" && !notes || m.Kind != "note" && !replies {
			continue
		}
		prompt := m.Prompt()
		if text.Len()+len(prompt)+2 > 64<<10 {
			prompt = fmt.Sprintf("Agent 消息 %s，请通过 agent_inbox read 读取全文", m.ID)
			if text.Len()+len(prompt)+2 > 64<<10 {
				break
			}
		}
		if text.Len() > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString(prompt)
		batch = append(batch, m)
	}
	return text.String(), batch
}

func (a *App) deliveredPeer(s *session, batch []peer.Message) {
	for _, m := range batch {
		s.ackMessage(m.ID)
		if err := a.ledger.Delivered(m.Request); err != nil {
			s.State.Error = err.Error()
		}
	}
}
func (j *peerJob) wake(reason string) {
	if !j.Waiting {
		return
	}
	j.Waiting = false
	r := j.Receipt
	if reason != "" {
		r.Reason = reason
	}
	j.finish(r)
	j.finish = nil
}

func (a *App) waitCycle(s, caller *session, visited map[*session]bool) bool {
	if s == caller {
		return true
	}
	if visited[s] {
		return false
	}
	visited[s] = true
	for _, j := range a.pending {
		if j.Waiting && j.from == s && a.waitCycle(j.to, caller, visited) {
			return true
		}
	}
	return false
}

func (a *App) acceptPeer(s, dest *session, t peer.Target, call peer.Call) (*peerJob, any, error) {
	if dest != nil && (dest == s || a.workspaceRoot(s.State.Cwd) != a.workspaceRoot(dest.State.Cwd)) {
		return nil, nil, errors.New("仅支持同一工作区的其他会话")
	}
	ask := call.Asks()
	budget := s.peer.budget
	if ask && (budget == nil || budget.stopped || s.peer.active != nil && s.peer.active.budget != budget) {
		return nil, nil, errors.New("本轮没有自动发问授权")
	}
	if old, err := a.ledger.Replay(s.saved.PeerID, call, t); old != nil || err != nil {
		return nil, old, err
	}
	fresh := dest == nil
	if fresh {
		if call.Name == "agent_note" || t.Runtime == "" {
			return nil, nil, errors.New("目标尚未连接")
		}
		kind := agent.AgentKind(t.Runtime)
		model := t.Model
		if model == "" {
			model = a.preferredPeerModel(kind)
		}
		if model == "" {
			if root := a.workspaceRoot(s.State.Cwd); a.choices[root] == nil {
				a.choices[root] = &peerChoice{source: s, create: agent.AgentKind(t.Runtime)}
			}
			return nil, map[string]any{"accepted": false, "reason": "selection_required", "runtime": t.Runtime}, nil
		}
		dest = a.makeSide(a.workspaceRoot(s.State.Cwd), kind, model)
		if t.Effort != "" {
			dest.selectedEffort = t.Effort
		}
		if a.forSession(dest).sessionBackend() == nil {
			return nil, nil, errors.New("目标 Runtime 不可用")
		}
	}
	target := a.address(dest, false)
	if t.Model != "" && target.Model != t.Model {
		return nil, nil, errors.New("目标模型已变更")
	}
	if t.Effort != "" && target.Effort != t.Effort {
		return nil, nil, errors.New("目标推理强度已变更")
	}
	var key string
	var limit int
	if ask {
		if s.peer.active != nil && s.peer.active.Status != "running" {
			return nil, nil, errors.New("当前请求尚未运行或已暂停")
		}
		for _, existing := range a.pending {
			if existing.budget == budget && existing.from == s {
				return nil, nil, errors.New("当前往返已有未完成请求")
			}
		}
		if budget.second != "" && !((budget.first == s.saved.PeerID && budget.second == target.ID) || (budget.first == target.ID && budget.second == s.saved.PeerID)) {
			return nil, nil, errors.New("目标超出授权范围")
		}
		key, limit = budget.id, budget.limit
		if call.MaxAutoRounds != nil {
			limit = min(limit, *call.MaxAutoRounds)
		}
	}
	r, err := a.ledger.Accept(a.address(s, true), target, call, t, key, limit)
	if err != nil {
		return nil, nil, err
	}
	if call.Name == "agent_note" {
		dest.peer.notices = append(dest.peer.notices, r.Input)
		dest.saved.Unread = true
		dest.pinPeer()
		return nil, r.Receipt, nil
	}
	var j *peerJob
	if ask {
		budget.limit = limit
		if budget.second == "" {
			budget.second = target.ID
		}
		j = &peerJob{Request: r, from: s, to: dest, budget: budget}
		a.pending[r.Request] = j
		s.peer.outstanding++
		dest.peer.queue = append(dest.peer.queue, j)
		s.pinPeer()
	}
	if fresh {
		a.sessions = append(a.sessions, dest)
		a.placeSide(dest, s)
		if err := a.persist(); err != nil {
			dest.peer.dormant = true
			if j == nil {
				dest.State.Error = err.Error()
				return nil, nil, errors.Join(err, a.ledger.FailOpen(r.Request))
			}
			a.finishPeer(j, "failed", "storage_error", "")
			return nil, j.Receipt, nil
		}
		a.startSide(dest)
	}
	dest.pinPeer()
	if dest.saved.Side && a.workspaceRoot(dest.State.Cwd) == a.activeWorkspace && !a.rightEditing() {
		a.showSide(dest)
	}
	if j == nil {
		return nil, r.Receipt, nil
	}
	return j, nil, nil
}

func (a *App) drainPeer(s *session) {
	if a.ledger == nil || !s.online() || s.peer.active != nil || s.peer.paused || s.State.Busy || s.submitCancel != nil || s.followupSending || len(s.pendingInputs) > 0 || s.edit != nil || len(s.State.PendingInteractions()) > 0 || s.State.NeedsSnapshot || s.State.Incomplete || a.quitting || a.quitStopping {
		return
	}
	bound := a.forSession(s)
	if !bound.canSubmitTask() {
		return
	}
	if len(s.peer.queue) > 0 {
		j := s.peer.queue[0]
		target := a.address(s, false)
		if j.Target != s.saved.PeerID || a.workspaceRoot(j.from.State.Cwd) != target.Workspace ||
			j.RequestedModel != "" && j.RequestedModel != target.Model || j.RequestedEffort != "" && j.RequestedEffort != target.Effort {
			a.finishPeer(j, "cancelled", "target_changed", "")
			if j.Terminal() {
				a.drainPeer(s)
			}
			return
		}
		if !j.authorized && !s.peer.link.ReadOnlyCapable.Load() {
			j.needsApproval = true
			j.budget.stopped = true
			j.wake("target_blocked")
			return
		}
		if err := a.ledger.BindTarget(j.Request.Request, s.State.ThreadID); err != nil {
			s.State.Error = err.Error()
			s.peer.paused = true
			j.wake("storage_error")
			return
		}
		s.peer.active = j
		s.peer.budget = j.budget
		s.peer.sending = true
		bound.sendInputForMessage(j.Input.Prompt(), nil, false, j.Message, bound.selectedTurnOptions())
		s.peer.sending = false
		if !s.State.Busy && s.peer.active == j {
			a.finishPeer(j, "failed", "send_rejected", "")
		}
		return
	}
	text, _ := s.peerMessages(false, true)
	if len(text) == 0 || s.State.Draft != "" || s.peer.composing || !s.peer.link.ReadOnlyCapable.Load() {
		return
	}
	s.peer.sending = true
	s.peer.budget = nil
	bound.sendInputForMessage(text, nil, false, "notice-"+rand.Text(), bound.selectedTurnOptions())
	s.peer.sending = false
	s.pinPeer()
}

func (a *App) finishPeer(j *peerJob, status, reason, body string) {
	if j.Terminal() {
		return
	}
	wasWaiting := j.Waiting
	result, err := a.ledger.Change(j.Request, status, reason, j.Turn, body)
	if err != nil {
		j.to.State.Error = err.Error()
		j.to.peer.paused = true
		j.wake("storage_error")
		return
	}
	if status != "replied" {
		j.budget.stopped = true
	}
	j.wake("")
	delete(a.pending, j.Request.Request)
	s := j.to
	s.peer.queue = slices.DeleteFunc(s.peer.queue, func(other *peerJob) bool { return j == other })
	if s.peer.active == j {
		s.peer.active = nil
	}
	s.pinPeer()
	from := j.from
	from.peer.outstanding = max(0, from.peer.outstanding-1)
	if result != nil && !wasWaiting && from.saved.PeerID == j.Source {
		from.saved.Unread = true
		if from.online() && from.peer.budget == j.budget && !from.peer.paused && !from.State.Stopping() {
			from.peer.notices = append(from.peer.notices, *result)
			a.drainPeer(from)
		}
	}
	from.pinPeer()
}

func (a *App) disconnectPeer(s *session, reason string) {
	if a.ledger == nil {
		return
	}
	s.peer.link.Revoke()
	if s.peer.startCancel != nil {
		s.peer.startCancel()
		s.peer.startCancel = nil
	}
	s.peer.callerTurn = ""
	s.peer.link = nil
	s.peer.nextPartner = ""
	s.peer.paused = false
	s.peer.notices = nil
	if root := a.workspaceRoot(s.State.Cwd); a.choices[root] != nil && a.choices[root].source == s {
		choice := a.choices[root]
		if choice.selectTarget != nil {
			choice.selectTarget("")
		}
		delete(a.choices, root)
	}
	if s.peer.budget != nil {
		s.peer.budget.stopped = true
	}
	s.peer.budget = nil
	for _, j := range a.pending {
		if j.from == s {
			j.wake(reason)
		}
		if j.to == s {
			status := "cancelled"
			if j == s.peer.active {
				status = "interrupted"
			}
			a.finishPeer(j, status, reason, "")
		}
	}
}

func (a *App) peerEvent(s *session, e agent.Event) {
	if a.ledger == nil || s.peer.link == nil {
		return
	}
	if e.Method == "sasa/peerOffline" && s.peer.link.Ready.Load() {
		return
	}
	if e.Method == "thread/closed" {
		var event struct{ ThreadID string }
		if json.Unmarshal(e.Params, &event) != nil || event.ThreadID != s.State.ThreadID || s.releasing {
			return
		}
		a.disconnectPeer(s, "thread_closed")
		s.releasedThread = s.State.ThreadID
		s.peer.dormant = s.saved.Side
		return
	}
	if e.Method == "sasa/disconnected" || e.Method == "sasa/eventGap" || e.Method == "sasa/peerOffline" {
		a.disconnectPeer(s, e.Method)
		if s.saved.Side {
			s.peer.dormant = true
			s.State.Error = "智能体连接已断开，请重新核验会话"
		}
		return
	}
	j := s.peer.active
	var p struct {
		ThreadID, TurnID string
		Turn             agent.Turn
		Item             struct{ Type, Text, Phase string }
	}
	if json.Unmarshal(e.Params, &p) != nil || p.ThreadID != s.State.ThreadID {
		return
	}
	if len(s.State.PendingInteractions()) > 0 {
		for _, queued := range s.peer.queue {
			if queued != j {
				queued.wake("target_blocked")
			}
		}
	}
	if j == nil {
		return
	}
	if e.Method == "turn/started" && j.Status == "queued" && p.Turn.ID != "" && p.Turn.ID == s.State.TurnID {
		if _, err := a.ledger.Change(j.Request, "running", "", p.Turn.ID, ""); err != nil {
			s.State.Error = err.Error()
		}
	}
	if j.Turn == "" || j.Turn != s.State.TurnID {
		return
	}
	if e.Method == "item/completed" && p.TurnID == j.Turn && p.Item.Type == "agentMessage" && !e.Truncated && p.Item.Phase != "commentary" {
		j.result = p.Item.Text
	}
	if e.Method == "item/completed" && p.TurnID == j.Turn && p.Item.Type == "agentMessage" && e.Truncated {
		j.result = ""
	}
	if e.Method == "turn/completed" && p.Turn.ID == j.Turn {
		j.completion = p.Turn.Status
		a.settlePeer(s)
		return
	}
	blocked := false
	for _, item := range s.State.PendingInteractions() {
		if item.Request.TurnID == j.Turn {
			blocked = true
		}
	}
	if blocked && j.Status == "running" {
		if _, err := a.ledger.Change(j.Request, "blocked", "user_required", j.Turn, ""); err != nil {
			s.State.Error = err.Error()
		}
		j.budget.stopped = true
		for _, other := range s.peer.queue {
			other.wake("target_blocked")
		}
	} else if !blocked && j.Status == "blocked" && e.Method == "serverRequest/resolved" {
		if _, err := a.ledger.Change(j.Request, "running", "", j.Turn, ""); err != nil {
			s.State.Error = err.Error()
		}
	}
}
func (a *App) settlePeer(s *session) {
	j := s.peer.active
	if j == nil || j.completion == "" || s.followupSending || s.submitCancel != nil || j.verify {
		return
	}
	switch j.completion {
	case "completed":
		if strings.TrimSpace(j.result) != "" {
			a.finishPeer(j, "replied", "", j.result)
			return
		}
		backend, ok := a.forSession(s).sessionBackend().(agent.HistoryBackend)
		if !ok {
			a.finishPeer(j, "interrupted", "unproven", "")
			return
		}
		j.verify = true
		thread, turn := s.State.ThreadID, j.Turn
		go func() {
			ctx, cancel := agent.RequestContext()
			defer cancel()
			page, err := backend.ListTurns(ctx, thread, nil)
			var body string
			if err == nil {
				for _, row := range page.Data {
					if row.ID != turn || row.Status != "completed" {
						continue
					}
					for _, raw := range row.Items {
						var item struct{ Type, Text, Phase string }
						if json.Unmarshal(raw, &item) == nil && item.Type == "agentMessage" && item.Phase != "commentary" {
							body = item.Text
						}
					}
				}
			}
			a.update(func() {
				if j != s.peer.active {
					return
				}
				if strings.TrimSpace(body) == "" {
					a.finishPeer(j, "interrupted", "unproven", "")
				} else {
					a.finishPeer(j, "replied", "", body)
				}
				a.drainPeer(s)
			})
		}()
	case "failed":
		a.finishPeer(j, "failed", "runtime_failure", "")
	default:
		a.finishPeer(j, "interrupted", "turn_interrupted", "")
	}
}

func peerDigest(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }

func (s *session) agentMessage(m *app.Message) bool {
	if m == nil || m.Role != "user" {
		return false
	}
	if m.AgentSource {
		return true
	}
	return strings.HasPrefix(m.Text, "【Sasa Agent 消息 · ") && m.TurnID != "" && s.saved.PeerTurns[m.TurnID] == peerDigest(m.Text)
}

func (s *session) lastAgentSubmission() bool {
	for _, m := range slices.Backward(s.State.Messages) {
		if m.Role == "user" && m.Timing != nil {
			return s.agentMessage(m)
		}
	}
	return false
}

func (a *App) branchConnection() *peer.Connection {
	if endpoint := a.application().endpoint; endpoint != nil {
		return endpoint.Issue(rand.Text())
	}
	return nil
}

func (a *App) installPeerBranch(link *peer.Connection) {
	if link == nil {
		return
	}
	root := a.application()
	root.disconnectPeer(a.session, "conversation_replaced")
	a.peer = peerSession{link: link}
	a.saved.PeerID = link.ID
	if a.saved.Side {
		root.selectedPeers[root.workspaceRoot(a.State.Cwd)] = link.ID
	}
	a.pinPeer()
}

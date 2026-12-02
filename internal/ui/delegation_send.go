package ui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
	"github.com/shenming0821/Sasa/internal/storage"
)

type delegationMessageReceipt struct {
	TaskID     string   `json:"taskId,omitempty"`
	MessageID  string   `json:"messageId"`
	Status     string   `json:"status"`
	Recipients []string `json:"recipients,omitempty"`
}

func (a *App) callDelegationSend(ctx context.Context, owner int, args json.RawMessage) (delegationMessageReceipt, error) {
	var input struct {
		TaskID          string `json:"taskId"`
		To              string `json:"to"`
		Message         string `json:"message"`
		ClientRequestID string `json:"clientRequestId"`
		Interrupt       bool   `json:"interrupt"`
	}
	if err := delegation.DecodeArguments(args, &input); err != nil {
		return delegationMessageReceipt{}, err
	}
	input.Message = strings.TrimSpace(input.Message)
	if input.To == "" {
		input.To = input.TaskID
	}
	if input.To == "" || input.TaskID != "" && input.To != input.TaskID || input.Message == "" ||
		len(input.Message) > min(64<<10, app.MaxMessageBytes-256) || len(input.ClientRequestID) > 128 {
		return delegationMessageReceipt{}, fmt.Errorf("Agent ID、消息正文或请求 ID 无效")
	}
	return delegationOnUI(ctx, a, func() (delegationMessageReceipt, error) {
		caller, err := a.delegationCaller(owner)
		if err != nil {
			return delegationMessageReceipt{}, err
		}
		for _, task := range a.delegationAncestry(caller) {
			if !taskAcceptsMail(task) {
				return delegationMessageReceipt{}, fmt.Errorf("当前 Agent 的委派已停止或待核验")
			}
		}
		peers := a.delegationPeers(caller)
		targets := delegationRecipients(peers, input.To)
		if input.Interrupt && strings.HasPrefix(input.To, "@") {
			return delegationMessageReceipt{}, fmt.Errorf("中断须指定一个 Agent")
		}
		raw, _ := json.Marshal(struct {
			Message   string
			Interrupt bool
		}{input.Message, input.Interrupt})
		digest := fmt.Sprintf("%x", sha256.Sum256(raw))
		receipt := delegationMessageReceipt{TaskID: input.TaskID, MessageID: "delegation-input-" + rand.Text(), Status: "accepted"}
		if input.ClientRequestID != "" {
			receipt.MessageID = fmt.Sprintf("delegation-input-%x", sha256.Sum256([]byte(caller.State.ThreadID+"\x00"+input.To+"\x00"+input.ClientRequestID)))
			if previous, exists := caller.saved.DelegationInputs[receipt.MessageID]; exists {
				var fingerprint string
				if json.Unmarshal([]byte(previous), &struct {
					*delegationMessageReceipt
					Fingerprint *string `json:"fingerprint"`
				}{&receipt, &fingerprint}) == nil && fingerprint == digest {
					return receipt, nil
				}
				return delegationMessageReceipt{}, fmt.Errorf("该请求 ID 已用于其他消息")
			}
		}
		if len(targets) == 0 {
			return delegationMessageReceipt{}, fmt.Errorf("没有匹配的 Agent")
		}
		for _, target := range targets {
			if !target.Available {
				return delegationMessageReceipt{}, fmt.Errorf("Agent %s 当前无法接收消息", target.Address)
			}
		}
		sender := "coordinator"
		if own, ok := a.forSession(caller).activeDelegation(); ok {
			sender = own.ID
		}
		now := time.Now()
		for _, target := range targets {
			recipient := target.session
			options := a.forSession(recipient).delegationContinuationOptions()
			if recipient.State.Busy {
				options = recipient.activeOptions
			}
			pending := storage.PendingInput{
				ID: receipt.MessageID, Text: "Message from Sasa Agent " + sender + " (" + receipt.MessageID + "):\n\n" + input.Message,
				CreatedAt: now, Status: "queued", Options: options, Delegated: target.child, AgentMail: true,
			}
			if recipient.State.Busy && len(recipient.State.PendingInteractions()) == 0 {
				pending.TurnID = recipient.State.TurnID
			}
			if input.Interrupt && recipient.State.Busy {
				if recipient.State.TurnID == "" {
					return delegationMessageReceipt{}, fmt.Errorf("Agent %s 的当前轮次尚未确认", target.Address)
				}
				pending.TurnID = ""
				pending.InterruptTurn = recipient.State.TurnID
			}
			receipt.Recipients = append(receipt.Recipients, target.Address)
			recipient.pendingInputs = append(recipient.pendingInputs, pending)
			recipient.saved.AgentMessages = append(recipient.saved.AgentMessages, storage.AgentMessage{
				ID: receipt.MessageID, From: sender, Text: input.Message, CreatedAt: now,
			})
		}
		if input.ClientRequestID != "" {
			if caller.saved.DelegationInputs == nil {
				caller.saved.DelegationInputs = make(map[string]string)
			}
			record, _ := json.Marshal(struct {
				delegationMessageReceipt
				Fingerprint string `json:"fingerprint"`
			}{receipt, digest})
			caller.saved.DelegationInputs[receipt.MessageID] = string(record)
		}
		if err := a.persist(); err != nil {
			for _, target := range targets {
				target.session.pendingInputs = target.session.pendingInputs[:len(target.session.pendingInputs)-1]
				target.session.saved.AgentMessages = target.session.saved.AgentMessages[:len(target.session.saved.AgentMessages)-1]
			}
			delete(caller.saved.DelegationInputs, receipt.MessageID)
			return delegationMessageReceipt{}, fmt.Errorf("保存 Agent 消息失败：%w", err)
		}
		for _, target := range targets {
			bound := a.forSession(target.session)
			last := target.session.pendingInputs[len(target.session.pendingInputs)-1]
			bound.restorePendingMessages()
			if last.InterruptTurn != "" {
				bound.interruptForAgentMail(last)
			}
		}
		a.progressDelegations()
		return receipt, nil
	})
}

func (a *App) callDelegationInbox(ctx context.Context, owner int, args json.RawMessage) ([]storage.AgentMessage, error) {
	var input struct {
		IncludeRead bool   `json:"includeRead"`
		Ack         string `json:"ack"`
		After       string `json:"after"`
	}
	if err := delegation.DecodeArguments(args, &input); err != nil {
		return nil, err
	}
	return delegationOnUI(ctx, a, func() ([]storage.AgentMessage, error) {
		caller, err := a.delegationCaller(owner)
		if err != nil {
			return nil, err
		}
		messages := caller.saved.AgentMessages
		start := 0
		if input.After != "" {
			index := slices.IndexFunc(messages, func(message storage.AgentMessage) bool { return message.ID == input.After })
			if index < 0 {
				return nil, fmt.Errorf("当前会话没有该 Agent 消息")
			}
			start = index + 1
		}
		if input.Ack != "" {
			index := slices.IndexFunc(messages, func(message storage.AgentMessage) bool { return message.ID == input.Ack })
			if index < 0 {
				return nil, fmt.Errorf("当前会话没有该 Agent 消息")
			}
			wasRead := messages[index].Read
			messages[index].Read = true
			if err := a.persist(); err != nil {
				messages[index].Read = wasRead
				return nil, err
			}
		}
		result := make([]storage.AgentMessage, 0, min(len(messages), 16))
		bytes := 0
		for _, message := range messages[start:] {
			if input.IncludeRead || !message.Read {
				if len(result) == 16 || bytes+len(message.Text) > 72<<10 {
					break
				}
				result = append(result, message)
				bytes += len(message.Text)
			}
		}
		return result, nil
	})
}

type delegationPeer struct {
	Address   string          `json:"address"`
	Runtime   agent.AgentKind `json:"runtime"`
	Title     string          `json:"title"`
	Cwd       string          `json:"cwd"`
	Parent    bool            `json:"parent,omitempty"`
	Busy      bool            `json:"busy"`
	Available bool            `json:"available"`
	session   *session
	child     bool
}

func (a *App) delegationPeers(caller *session) []delegationPeer {
	if a.delegation == nil {
		return nil
	}
	tasks := a.delegation.tasks
	path := a.delegationAncestry(caller)
	root := caller
	var parent *session
	for _, task := range path {
		owner := a.findDelegationSession(task.Parent)
		if owner == nil || owner.State.ThreadID != task.ParentThread {
			return nil
		}
		if parent == nil {
			parent = owner
		}
		root = owner
	}
	var peers []delegationPeer
	peer := func(target *session, address string, child, active bool) delegationPeer {
		return delegationPeer{
			Address: address, Runtime: target.kind, Title: target.title(), Cwd: target.State.Cwd, Parent: target == parent, Busy: target.State.Busy,
			Available: active && !target.State.Disconnected && !target.State.Stopping() && !target.historyReadOnly &&
				!target.recoveryBlocked && !target.writerOccupied && a.forSession(target).sessionBackend() != nil,
			session: target, child: child,
		}
	}
	if root != caller {
		peers = append(peers, peer(root, "coordinator", false, true))
	}
	for _, task := range tasks {
		target := a.findDelegationSession(task.Child)
		if target == nil || target == caller || task.ChildThread == "" || target.State.ThreadID != task.ChildThread {
			continue
		}
		ancestry := a.delegationAncestry(target)
		if len(ancestry) == 0 || ancestry[len(ancestry)-1].Parent != root.id || ancestry[len(ancestry)-1].ParentThread != root.State.ThreadID {
			continue
		}
		active := !slices.ContainsFunc(ancestry, func(branch delegation.Task) bool { return !taskAcceptsMail(branch) })
		peers = append(peers, peer(target, task.ID, true, active))
	}
	return peers
}

func taskAcceptsMail(task delegation.Task) bool {
	return (task.Status == delegation.Running || task.Status == delegation.Waiting) &&
		!task.CancelRequested && task.CleanupTurnStatus == ""
}

func (a *App) delegationAncestry(target *session) []delegation.Task {
	var path []delegation.Task
	for range 4 {
		index := slices.IndexFunc(a.delegation.tasks, func(task delegation.Task) bool {
			return task.Child == target.id && task.ChildThread == target.State.ThreadID
		})
		if index < 0 {
			break
		}
		task := a.delegation.tasks[index]
		path = append(path, task)
		target = a.findDelegationSession(task.Parent)
		if target == nil || target.State.ThreadID != task.ParentThread {
			break
		}
	}
	return path
}

func delegationRecipients(peers []delegationPeer, to string) []delegationPeer {
	var targets []delegationPeer
	for _, peer := range peers {
		if to == peer.Address || to == "parent" && peer.Parent {
			return []delegationPeer{peer}
		}
		if peer.Available && (to == "@all" || to == "@idle" && !peer.Busy || to == "@"+string(peer.Runtime) || to == "@worktree:"+peer.Cwd) {
			targets = append(targets, peer)
		}
	}
	return targets
}

func (s *session) hasAgentMail() bool {
	return slices.ContainsFunc(s.pendingInputs, func(input storage.PendingInput) bool {
		return input.AgentMail && input.Status == "queued"
	})
}

func (s *session) hasBlockingInputs() bool {
	return slices.ContainsFunc(s.pendingInputs, func(input storage.PendingInput) bool {
		return !input.AgentMail || input.Status != "failed"
	})
}

func (s *session) failStartingAgentMail() {
	for i := range s.pendingInputs {
		input := &s.pendingInputs[i]
		if input.AgentMail && input.Status == "starting" {
			input.Status, input.Error = "failed", "这条 Agent 消息未送达。"
		}
	}
}

func (s *session) agentInterruptPending(turn string) bool {
	return turn != "" && slices.ContainsFunc(s.pendingInputs, func(input storage.PendingInput) bool {
		return input.AgentMail && input.Status == "queued" && input.InterruptTurn == turn
	})
}

func (a *App) interruptForAgentMail(message storage.PendingInput) {
	thread := a.State.ThreadID
	backend := a.sessionBackend()
	for _, pending := range a.pendingInputs {
		if pending.ID != message.ID && pending.Status == "queued" && pending.InterruptTurn == message.InterruptTurn {
			return
		}
	}
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		if err := backend.Interrupt(ctx, thread, message.InterruptTurn); err != nil {
			a.update(func() {
				if a.State.ThreadID != thread {
					return
				}
				for i := range a.pendingInputs {
					if a.pendingInputs[i].InterruptTurn == message.InterruptTurn {
						a.pendingInputs[i].InterruptTurn = ""
					}
				}
				a.State.Notice = "未确认中断，Agent 消息仍在队列中。"
				a.application().progressDelegations()
			})
		}
	}()
}

func (s *session) hasDelegatedInputs() bool {
	return slices.ContainsFunc(s.pendingInputs, func(input storage.PendingInput) bool {
		return input.Delegated && input.Status != "failed" && input.Status != "paused"
	})
}

// A starting entry keeps its preceding turn ID until its new turn is confirmed.
func (a *App) confirmDelegatedInput(turnID string) {
	if turnID == "" {
		return
	}
	for index, pending := range a.pendingInputs {
		if (pending.Delegated || pending.AgentMail) && pending.Status == "starting" && pending.TurnID != turnID {
			a.pendingInputs = slices.Delete(a.pendingInputs, index, index+1)
			return
		}
	}
}

func (a *App) failQueuedDelegatedInputs() {
	for index := range a.pendingInputs {
		input := &a.pendingInputs[index]
		if (input.Delegated || input.AgentMail) && (input.Status == "starting" || input.Status == "queued" || input.Status == "paused") {
			input.Status, input.Error = "failed", "子任务已结束，这条补充消息未送达。"
		}
	}
}

func (a *App) recoverDelegatedInput(turns []agent.HistoryTurn, taskTurn string) (string, bool) {
	for _, pending := range a.pendingInputs {
		if (!pending.Delegated && !pending.AgentMail) || pending.Status != "starting" {
			continue
		}
		if taskTurn != pending.TurnID && slices.ContainsFunc(turns, func(turn agent.HistoryTurn) bool { return turn.ID == taskTurn }) {
			return taskTurn, true
		}
		baseline := slices.IndexFunc(turns, func(turn agent.HistoryTurn) bool { return turn.ID == pending.TurnID })
		if baseline >= 0 {
			for _, turn := range turns[baseline+1:] {
				for _, message := range a.State.Messages {
					if message.Role == "user" && message.NativeID != "" && message.TurnID == turn.ID && message.Text == pending.Text {
						return turn.ID, true
					}
				}
			}
		}
		return "", true
	}
	return "", false
}

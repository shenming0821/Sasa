package ui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
	gitview "github.com/shenming0821/Sasa/internal/git"
	"github.com/shenming0821/Sasa/internal/project"
)

type delegationState struct {
	server    *delegation.Server
	tasks     []delegation.Task
	changed   chan struct{}
	preparing map[string]context.CancelFunc
	recovered map[int]bool
	cleaning  map[string]bool
	workers   sync.WaitGroup
}

func (state *delegationState) close() {
	state.server.Close()
	for _, cancel := range state.preparing {
		cancel()
	}
	state.workers.Wait()
}

func (a *App) startDelegation() error {
	if a.store == nil {
		return nil
	}
	tasks, err := a.store.DelegatedTasks()
	if err != nil {
		return err
	}
	a.delegation = &delegationState{
		tasks: tasks, changed: make(chan struct{}), preparing: map[string]context.CancelFunc{},
		recovered: map[int]bool{}, cleaning: map[string]bool{},
	}
	server, err := delegation.Listen(a.callDelegation)
	if err != nil {
		return err
	}
	a.delegation.server = server
	for _, task := range tasks {
		a.nextSession = max(a.nextSession, task.Parent, task.Child)
		child := a.findDelegationSession(task.Child)
		switch {
		case task.CleanupTurnStatus != "":
			task.Status, task.Summary = delegation.Unknown, "后台命令退出待核验。"
		case !task.Terminal() && task.ChildThread == "" && (child == nil || child.State.ThreadID == ""):
			task.Status, task.Summary = delegation.Failed, "Sasa 在子会话提交前退出。请检查已准备的工作树。"
			if task.Delivery == "" {
				task.Wake = true
				task.Delivery = "pending"
			}
		case !task.Terminal():
			task.Status, task.Summary = delegation.Unknown, "等待核验子会话的原生结果。"
			task.Wake = true
		case task.Delivery == "":
			task.Wake, task.Delivery = true, "pending"
		default:
			continue
		}
		if err := a.saveDelegation(task); err != nil {
			server.Close()
			return err
		}
	}
	return nil
}

func (a *App) threadLaunch() agent.ThreadLaunch {
	state := a.application().delegation
	if state == nil {
		return agent.ThreadLaunch{}
	}
	for _, task := range state.tasks {
		if task.Child == a.id {
			return agent.ThreadLaunch{Delegated: true, ReadOnly: task.ReadOnly}
		}
	}
	return state.server.Launch(a.id)
}

func (a *App) findDelegationSession(id int) *session {
	for _, session := range a.sessions {
		if session.id == id {
			return session
		}
	}
	return nil
}

func (a *App) findDelegation(id string) (delegation.Task, bool) {
	for _, task := range a.delegation.tasks {
		if task.ID == id {
			return task, true
		}
	}
	return delegation.Task{}, false
}

func (a *App) saveDelegation(task delegation.Task) error {
	if task.Terminal() && !task.StartedAt.IsZero() && task.FinishedAt.IsZero() {
		task.FinishedAt = time.Now()
	}
	if err := a.store.SaveDelegatedTask(task); err != nil {
		if parent := a.findDelegationSession(task.Parent); parent != nil {
			parent.State.Error = "保存委派任务失败：" + err.Error()
		}
		return err
	}
	state := a.delegation
	updated := false
	for index, old := range state.tasks {
		if old.ID == task.ID {
			state.tasks[index], updated = task, true
			break
		}
	}
	if !updated {
		state.tasks = append(state.tasks, task)
	}
	close(state.changed)
	state.changed = make(chan struct{})
	return nil
}

type delegationCallResult[T any] struct {
	value T
	err   error
}

func delegationOnUI[T any](ctx context.Context, a *App, fn func() (T, error)) (T, error) {
	done := make(chan delegationCallResult[T], 1)
	a.update(func() {
		if ctx.Err() == nil && !a.quitting {
			value, err := fn()
			done <- delegationCallResult[T]{value, err}
		}
	})
	select {
	case result := <-done:
		return result.value, result.err
	case <-a.shutdown:
		var zero T
		return zero, context.Canceled
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

type delegationTarget struct {
	kind    agent.AgentKind
	runtime string
	backend Backend
	model   string
	cwd     string
	thread  string
	turn    string
}

func (a *App) delegationTargets(owner int) ([]delegationTarget, error) {
	parent := a.findDelegationSession(owner)
	if parent == nil || !parent.State.Busy || parent.State.ThreadID == "" || parent.State.TurnID == "" ||
		parent.State.Stopping() || parent.State.Disconnected || a.quitStopping {
		return nil, fmt.Errorf("委派工具需要当前会话拥有活动的原生轮次")
	}
	var targets []delegationTarget
	if a.backend != nil {
		targets = append(targets, delegationTarget{kind: agent.Codex, backend: a.backend})
	}
	for key, backend := range a.backends {
		targets = append(targets, delegationTarget{kind: key.kind, runtime: key.runtime, backend: backend})
	}
	for index := range targets {
		target := &targets[index]
		target.cwd, target.thread, target.turn = parent.State.Cwd, parent.State.ThreadID, parent.State.TurnID
		target.model = a.lastModels[modelPreferenceKey(target.kind, target.runtime)]
		if target.kind == parent.kind.Normalized() && target.runtime == parent.runtimeKey {
			target.model = parent.activeOptions.Model
			if target.model == "" {
				target.model = parent.State.Model
			}
		}
	}
	return targets, nil
}

func (target delegationTarget) models(ctx context.Context) ([]agent.Model, error) {
	if backend, ok := target.backend.(interface {
		ListModelsForDirectory(context.Context, string) ([]agent.Model, error)
	}); ok {
		return backend.ListModelsForDirectory(ctx, target.cwd)
	}
	if backend, ok := target.backend.(agent.ModelCatalog); ok {
		return backend.ListModels(ctx)
	}
	return nil, fmt.Errorf("目标 Runtime 不提供模型列表")
}

func (a *App) callDelegation(ctx context.Context, owner int, tool string, args json.RawMessage) (any, error) {
	switch tool {
	case "orchestrator_capabilities":
		targets, err := delegationOnUI(ctx, a, func() ([]delegationTarget, error) { return a.delegationTargets(owner) })
		if err != nil {
			return nil, err
		}
		result := make([]map[string]any, 0, len(targets))
		for _, target := range targets {
			models, err := target.models(ctx)
			entry := map[string]any{"runtime": target.kind, "models": models}
			if err != nil {
				entry["error"] = err.Error()
			}
			result = append(result, entry)
		}
		return map[string]any{"runtimes": result, "isolation": []string{"shared", "worktree"}}, nil
	case "delegate_task":
		var request delegation.Request
		if err := delegation.DecodeArguments(args, &request); err != nil {
			return nil, err
		}
		if err := request.Validate(); err != nil {
			return nil, err
		}
		task, err := a.delegateLocal(ctx, owner, request)
		if err != nil {
			return nil, err
		}
		if request.Mode == "wait" && !task.Terminal() {
			return a.waitDelegation(ctx, owner, task.ID, delegation.WaitDuration(request.TimeoutMS))
		}
		return task.Result(), nil
	case "task_status", "task_cancel":
		var input struct {
			TaskID string `json:"taskId"`
		}
		if err := delegation.DecodeArguments(args, &input); err != nil {
			return nil, err
		}
		return delegationOnUI(ctx, a, func() (delegation.Result, error) {
			task, err := a.ownedDelegation(owner, input.TaskID)
			if err != nil {
				return delegation.Result{}, err
			}
			if tool == "task_cancel" {
				task, err = a.cancelDelegation(task)
			} else if task.Terminal() && task.Delivery != "read" {
				task.Delivery = "read"
				err = a.saveDelegation(task)
			}
			return task.Result(), err
		})
	}
	return nil, fmt.Errorf("未知委派工具")
}

func (a *App) ownedDelegation(owner int, id string) (delegation.Task, error) {
	task, found := a.findDelegation(id)
	parent := a.findDelegationSession(owner)
	if !found || parent == nil || task.Parent != owner || task.ParentThread != parent.State.ThreadID {
		return delegation.Task{}, fmt.Errorf("当前会话没有该委派任务")
	}
	return task, nil
}

func (a *App) delegateLocal(ctx context.Context, owner int, request delegation.Request) (delegation.Task, error) {
	target, err := delegationOnUI(ctx, a, func() (delegationTarget, error) {
		targets, err := a.delegationTargets(owner)
		if err != nil {
			return delegationTarget{}, err
		}
		if request.Target.Runtime == "" {
			request.Target.Runtime = a.findDelegationSession(owner).kind.Normalized()
		}
		for _, target := range targets {
			if target.kind == request.Target.Runtime {
				return target, nil
			}
		}
		return delegationTarget{}, fmt.Errorf("目标 Runtime %s 未连接", request.Target.Runtime)
	})
	if err != nil {
		return delegation.Task{}, err
	}
	raw, _ := json.Marshal(request)
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	model := request.Target.Model
	if model == "" {
		model = target.model
	}
	if request.Target.Model != "" || request.Target.Effort != "" {
		models, err := target.models(ctx)
		if err != nil {
			return delegation.Task{}, err
		}
		var matched bool
		for _, candidate := range models {
			if candidate.Model != model && candidate.ID != model && !(model == "" && candidate.IsDefault) {
				continue
			}
			model = candidate.Model
			matched = request.Target.Effort == ""
			for _, effort := range candidate.SupportedReasoningEfforts {
				matched = matched || effort.ReasoningEffort == request.Target.Effort
			}
			break
		}
		customClaudeModel := target.kind == agent.Claude && request.Target.Effort == "" &&
			claudeCustomModelPattern.MatchString(request.Target.Model)
		if !matched && !customClaudeModel {
			return delegation.Task{}, fmt.Errorf("目标 Runtime 未提供所请求的模型或推理强度")
		}
	}
	return delegationOnUI(ctx, a, func() (delegation.Task, error) {
		parent := a.findDelegationSession(owner)
		if parent == nil || parent.State.ThreadID != target.thread || parent.State.TurnID != target.turn ||
			!parent.State.Busy || parent.State.Stopping() || parent.State.Disconnected || a.quitStopping {
			return delegation.Task{}, fmt.Errorf("发起委派的原生轮次已结束")
		}
		if request.ClientRequestID != "" {
			for _, task := range a.delegation.tasks {
				if task.Parent == owner && task.ParentThread == target.thread && task.RequestKey == request.ClientRequestID {
					if task.RequestDigest != digest {
						return delegation.Task{}, fmt.Errorf("该请求 ID 已用于其他委派")
					}
					return task, nil
				}
			}
		}
		readOnly, canCreateWorktree, err := delegationAccess(parent)
		if err != nil {
			return delegation.Task{}, err
		}
		if !canCreateWorktree && request.Isolation == "worktree" {
			return delegation.Task{}, fmt.Errorf("父会话的权限仅允许在共享目录执行只读任务")
		}
		title := request.Title
		if title == "" {
			title = strings.TrimSpace(strings.SplitN(request.Task, "\n", 2)[0])
			runes := []rune(title)
			title = string(runes[:min(len(runes), 60)])
		}
		task := delegation.Task{
			ID: rand.Text(), Parent: owner, ParentThread: target.thread, ParentTurn: target.turn,
			Runtime: target.kind, RuntimeKey: target.runtime, Model: model, Title: title, Cwd: target.cwd,
			Isolation: request.Isolation, Status: delegation.Preparing, ReadOnly: readOnly,
			RequestKey: request.ClientRequestID, RequestDigest: digest, Wake: request.Mode == "async", StartedAt: time.Now(),
		}
		if err := a.saveDelegation(task); err != nil {
			return delegation.Task{}, err
		}
		a.prepareDelegation(task, request.Task, request.Target.Effort)
		return task, nil
	})
}

var claudeCustomModelPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}/[a-zA-Z0-9][a-zA-Z0-9._:/\[\]-]{0,127}$`)

func delegationAccess(parent *session) (readOnly, canCreateWorktree bool, err error) {
	var policy string
	plan := parent.activeOptions.Mode == agent.ModePlan
	_ = json.Unmarshal([]byte(parent.State.Policy), &policy)
	if parent.kind.Normalized() == agent.Claude {
		switch policy {
		case "bypassPermissions":
			return plan, !plan, nil
		case "default", "acceptEdits", "auto":
			return true, !plan, nil
		case "dontAsk", "plan":
			return true, false, nil
		}
	} else {
		var sandbox struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(parent.State.Sandbox), &sandbox)
		switch sandbox.Type {
		case "dangerFullAccess":
			return policy != "never" || plan, !plan, nil
		case "workspaceWrite":
			return true, !plan, nil
		case "readOnly":
			return true, false, nil
		}
	}
	return false, false, fmt.Errorf("父会话的权限尚无法核验，本次没有启动子会话")
}

func (a *App) prepareDelegation(task delegation.Task, prompt, effort string) {
	if task.Isolation == "shared" {
		a.startDelegatedSession(task, prompt, effort)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	a.delegation.preparing[task.ID] = cancel
	dataDir := a.store.Directory()
	a.delegation.workers.Add(1)
	go func() {
		defer a.delegation.workers.Done()
		defer cancel()
		cwd, err := createDelegationWorktree(ctx, dataDir, task)
		select {
		case <-a.shutdown:
			return
		default:
		}
		a.update(func() {
			delete(a.delegation.preparing, task.ID)
			current, _ := a.findDelegation(task.ID)
			if current.Status != delegation.Preparing || a.quitting || a.quitStopping {
				return
			}
			if err != nil {
				a.finishDelegation(current, delegation.Failed, err.Error())
				return
			}
			current.Cwd = cwd
			a.startDelegatedSession(current, prompt, effort)
		})
	}()
}

func createDelegationWorktree(ctx context.Context, dataDir string, task delegation.Task) (string, error) {
	repo, err := project.Discover(ctx, task.Cwd)
	if err != nil {
		return "", fmt.Errorf("读取父会话 Git 工作区：%w", err)
	}
	folder := "delegate-" + task.ID
	dir := gitview.WorktreeDirectory(dataDir, repo.CommonDir, folder)
	checkout, relative := "", ""
	for _, tree := range repo.Worktrees {
		path := project.Canonical(tree.Path)
		rel, err := filepath.Rel(path, project.Canonical(task.Cwd))
		if err == nil && filepath.IsLocal(rel) && len(path) > len(checkout) {
			checkout, relative = path, rel
		}
	}
	if checkout == "" {
		return "", fmt.Errorf("无法确认父目录所属的 Git 工作树")
	}
	if _, err := gitview.CreateWorktree(ctx, checkout, "HEAD", "sasa/"+folder, dir); err != nil {
		return "", err
	}
	cwd := filepath.Join(dir, relative)
	resolved, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", fmt.Errorf("子工作树目录 %s 无法读取：%w", cwd, err)
	}
	rel, err := filepath.Rel(dir, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("子工作目录在新工作树之外：%s", cwd)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("子工作目录不可用：%s", cwd)
	}
	return resolved, nil
}

func (a *App) startDelegatedSession(task delegation.Task, prompt, effort string) {
	a.nextSession++
	child := &session{id: a.nextSession, kind: task.Runtime, runtimeKey: task.RuntimeKey, loaded: true,
		State: app.New(task.Cwd), modelsCwd: task.Cwd, selectedModel: task.Model, selectedEffort: effort}
	child.State.Agent = task.Runtime
	child.saved.Title, child.saved.CustomTitle = task.Title, task.Title
	task.Child = child.id
	if err := a.saveDelegation(task); err != nil {
		return
	}
	a.sessions = append(a.sessions, child)
	bound := a.forSession(child)
	child.delegationDispatch = true
	bound.sendInputForMessage(prompt, nil, false, "", agent.TurnOptions{Model: task.Model, Effort: effort})
	child.delegationDispatch = false
	if !child.State.Busy {
		a.finishDelegation(task, delegation.Failed, "子会话未提交。"+child.State.Error)
	}
}

type delegationWaitState struct {
	task    delegation.Task
	changed <-chan struct{}
}

func (a *App) waitDelegation(ctx context.Context, owner int, id string, timeout time.Duration) (delegation.Result, error) {
	delivered := false
	defer func() {
		if delivered {
			return
		}
		select {
		case <-a.shutdown:
			return
		default:
		}
		a.update(func() {
			task, err := a.ownedDelegation(owner, id)
			if err == nil && !task.Wake && task.Delivery != "read" {
				task.Wake = true
				if task.Terminal() {
					task.Delivery = "pending"
				}
				if a.saveDelegation(task) == nil {
					a.progressDelegations()
				}
			}
		})
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	timedOut := false
	for {
		state, err := delegationOnUI(ctx, a, func() (delegationWaitState, error) {
			task, err := a.ownedDelegation(owner, id)
			if err == nil {
				switch {
				case task.Terminal():
					task.Delivery = "read"
					err = a.saveDelegation(task)
				case (timedOut || task.Status == delegation.Waiting) && !task.Wake:
					task.Wake = true
					err = a.saveDelegation(task)
				}
			}
			return delegationWaitState{task: task, changed: a.delegation.changed}, err
		})
		if err != nil {
			return delegation.Result{}, err
		}
		if state.task.Terminal() || state.task.Status == delegation.Waiting || state.task.Status == delegation.Unknown || timedOut {
			delivered = state.task.Terminal()
			result := state.task.Result()
			result.WaitTimedOut = timedOut && !delivered
			return result, nil
		}
		select {
		case <-state.changed:
		case <-timer.C:
			timedOut = true
		case <-ctx.Done():
			return delegation.Result{}, ctx.Err()
		case <-a.shutdown:
			return delegation.Result{}, context.Canceled
		}
	}
}

func (a *App) cancelDelegation(task delegation.Task) (delegation.Task, error) {
	if task.Terminal() {
		return task, nil
	}
	if cancel := a.delegation.preparing[task.ID]; cancel != nil {
		cancel()
	}
	child := a.findDelegationSession(task.Child)
	if child != nil && task.CleanupTurnStatus != "" {
		return a.forSession(child).stopDelegatedTerminals(task, task.CleanupTurnStatus)
	}
	if task.Child == 0 {
		task.Status, task.Summary, task.Delivery = delegation.Interrupted, "已取消，子会话尚未提交。", "read"
		return task, a.saveDelegation(task)
	}
	if child == nil || !child.State.Busy || (task.ChildTurn != "" && child.State.TurnID != task.ChildTurn) {
		return task, fmt.Errorf("子会话的活动轮次无法确认，请打开子会话核验")
	}
	task.Status, task.Delivery = delegation.Cancelling, "read"
	if err := a.saveDelegation(task); err != nil {
		return task, err
	}
	a.forSession(child).stop()
	return task, nil
}

func (a *App) cancelOwnedDelegations() {
	root := a.application()
	if root.delegation == nil {
		return
	}
	for _, task := range root.delegation.tasks {
		if task.Parent == a.id && task.ParentThread == a.State.ThreadID && !task.Terminal() && task.Status != delegation.Cancelling {
			if _, err := root.cancelDelegation(task); err != nil {
				a.State.Notice = "委派任务待核验：" + err.Error()
			}
		}
	}
}

func (a *App) finishDelegation(task delegation.Task, status, summary string) {
	task.Status = status
	runes := []rune(summary)
	task.Summary = string(runes[:min(len(runes), 12000)])
	if task.Wake && task.Delivery == "" {
		task.Delivery = "pending"
	}
	_ = a.saveDelegation(task)
}

func (a *App) activeDelegation() (delegation.Task, bool) {
	root := a.application()
	if root.delegation != nil {
		for _, task := range root.delegation.tasks {
			if task.Child == a.id && !task.Terminal() {
				return task, true
			}
		}
	}
	return delegation.Task{}, false
}

func (a *App) recordDelegatedModel(model string) {
	if task, ok := a.activeDelegation(); ok && task.Model == "" && model != "" {
		task.Model = model
		_ = a.application().saveDelegation(task)
	}
}

func (a *App) updateDelegatedTurn(event agent.Event, wasBusy bool) {
	task, child := a.activeDelegation()
	if !child {
		return
	}
	root := a.application()
	switch event.Method {
	case "sasa/disconnected":
		if task.CleanupTurnStatus != "" {
			return
		}
		task.Status, task.Summary = delegation.Unknown, "连接失效，原生任务结果待核验。"
	case "turn/started", "turn/completed":
		if !wasBusy || a.State.ThreadID == "" || a.State.TurnID == "" {
			return
		}
		var info struct{ Turn agent.Turn }
		if json.Unmarshal(event.Params, &info) != nil || info.Turn.ID != a.State.TurnID ||
			(task.ChildTurn != "" && task.ChildTurn != info.Turn.ID) {
			return
		}
		task.ChildThread, task.ChildTurn = a.State.ThreadID, info.Turn.ID
		if event.Method == "turn/completed" && !a.State.Busy {
			if a.State.Incomplete || a.State.NeedsSnapshot {
				task.Status, task.Summary = delegation.Unknown, "等待核验原生任务输出。"
				break
			}
			a.settleDelegatedTurn(task, info.Turn.Status)
			return
		}
		if event.Method == "turn/started" && task.Status == delegation.Preparing {
			task.Status = delegation.Running
		}
	default:
		if !a.State.Busy || task.Status != delegation.Running && task.Status != delegation.Waiting {
			return
		}
		waiting := len(a.State.PendingInteractions()) > 0
		if waiting && task.Status == delegation.Running {
			task.Status = delegation.Waiting
		} else if !waiting && task.Status == delegation.Waiting {
			task.Status = delegation.Running
		} else {
			return
		}
	}
	_ = root.saveDelegation(task)
}

func (a *App) settleDelegatedTurn(task delegation.Task, status string) {
	switch status {
	case "completed", "failed", "interrupted":
	default:
		return
	}
	if task.Runtime == agent.Codex && (status == "interrupted" || task.Status == delegation.Cancelling) {
		if _, err := a.stopDelegatedTerminals(task, status); err != nil {
			a.State.Error = "停止后台命令失败：" + err.Error()
		}
		return
	}
	a.finishDelegatedTurn(task, status)
}

func (a *App) stopDelegatedTerminals(task delegation.Task, status string) (delegation.Task, error) {
	root := a.application()
	if root.delegation.cleaning[task.ID] {
		return task, nil
	}
	task.CleanupTurnStatus = status
	cleaner, ok := a.sessionBackend().(interface {
		StopBackgroundTerminals(context.Context, string) error
	})
	if !ok || task.ChildThread == "" || a.State.ThreadID != task.ChildThread {
		task.Status, task.Summary = delegation.Unknown, "当前连接无法核验后台命令是否退出。"
		return task, root.saveDelegation(task)
	}
	task.Status, task.Summary = delegation.Cancelling, "正在停止子会话的后台命令。"
	if err := root.saveDelegation(task); err != nil {
		return task, err
	}
	root.delegation.cleaning[task.ID] = true
	root.delegation.workers.Add(1)
	go func() {
		defer root.delegation.workers.Done()
		ctx, cancel := agent.RequestContext()
		defer cancel()
		err := cleaner.StopBackgroundTerminals(ctx, task.ChildThread)
		_, _ = delegationOnUI(context.Background(), root, func() (struct{}, error) {
			delete(root.delegation.cleaning, task.ID)
			if current, found := root.findDelegation(task.ID); found && current.CleanupTurnStatus == status {
				if err != nil {
					current.Status, current.Summary = delegation.Unknown, "后台命令退出待核验："+err.Error()
					_ = root.saveDelegation(current)
				} else {
					current.CleanupTurnStatus, current.Summary = "", ""
					a.finishDelegatedTurn(current, status)
				}
			}
			root.progressDelegations()
			root.advanceQuit()
			return struct{}{}, nil
		})
	}()
	return task, nil
}

func (a *App) finishDelegatedTurn(task delegation.Task, status string) {
	if status == delegation.Interrupted && !a.open {
		a.stopOnClose = true
	}
	result := a.State.Error
	for index := len(a.State.Messages) - 1; index >= 0; index-- {
		message := a.State.Messages[index]
		if message.TurnID == task.ChildTurn && message.Role == "assistant" && !message.Plan && !message.ContextCompaction && strings.TrimSpace(message.Text) != "" {
			result = message.Text
			break
		}
	}
	a.application().finishDelegation(task, status, result)
}

func (a *App) delegatedSubmissionFailed(confirmedUnsent bool) {
	task, ok := a.activeDelegation()
	if !ok {
		return
	}
	if confirmedUnsent && !a.State.Disconnected {
		status := delegation.Failed
		if task.Status == delegation.Cancelling {
			status = delegation.Interrupted
		}
		a.application().finishDelegation(task, status, a.State.Error)
	} else {
		task.Status, task.Summary = delegation.Unknown, "无法确认子任务是否提交，请打开子会话核验。"
		_ = a.application().saveDelegation(task)
	}
}

func (a *App) recoverDelegatedTurns(turns []agent.HistoryTurn) {
	if task, ok := a.activeDelegation(); ok && task.Status == delegation.Unknown && task.CleanupTurnStatus == "" {
		if task.ChildThread == "" {
			task.ChildThread = a.State.ThreadID
		}
		if task.ChildThread == a.State.ThreadID {
			for _, turn := range turns {
				if turn.ID == task.ChildTurn || (task.ChildTurn == "" && !turnIsUnknown(turn) && len(turns) == 1) {
					task.ChildTurn = turn.ID
					a.settleDelegatedTurn(task, turn.Status)
					break
				}
			}
		}
	}
	root := a.application()
	if root.delegation == nil {
		return
	}
	for _, task := range root.delegation.tasks {
		if task.Parent == a.id && task.ParentThread == a.State.ThreadID && task.Delivery == "sending" {
			for _, message := range a.State.Messages {
				if message.Role == "user" && message.Text == task.Notice() {
					task.Delivery = "sent"
					_ = root.saveDelegation(task)
					break
				}
			}
		}
	}
	root.progressDelegations()
}

func turnIsUnknown(turn agent.HistoryTurn) bool {
	return turn.Status != "completed" && turn.Status != "failed" && turn.Status != "interrupted"
}

func (a *App) progressDelegations() {
	if a.delegation == nil || a.quitting || a.quitStopping || a.win == nil && a.dispatch == nil {
		return
	}
	for _, task := range a.delegation.tasks {
		if task.Status == delegation.Unknown {
			a.recoverDelegationSession(a.findDelegationSession(task.Child))
		}
		if !task.Terminal() || (task.Delivery != "pending" && task.Delivery != "sending") {
			continue
		}
		parent := a.findDelegationSession(task.Parent)
		if parent == nil || parent.State.ThreadID != task.ParentThread {
			continue
		}
		if !parent.loaded {
			a.recoverDelegationSession(parent)
			continue
		}
		bound := a.forSession(parent)
		parent.delegationDispatch = true
		if task.Delivery == "pending" && bound.canSubmitTask() && len(parent.pendingInputs) == 0 {
			a.sendDelegationNotice(bound, task)
		}
		parent.delegationDispatch = false
	}
}

func (a *App) recoverDelegationSession(target *session) {
	if target == nil || target.loaded || target.recovering || target.State.ThreadID == "" ||
		a.delegation.recovered[target.id] || a.forSession(target).sessionBackend() == nil {
		return
	}
	a.delegation.recovered[target.id] = true
	a.recoverSession(target)
}

func (a *App) sendDelegationNotice(bound *App, task delegation.Task) {
	task.Delivery = "sending"
	if a.saveDelegation(task) != nil {
		return
	}
	bound.stopOnClose = false
	bound.sendInputForMessage(task.Notice(), nil, false, "delegation-"+task.ID, bound.selectedTurnOptions())
	if !bound.State.Busy {
		bound.delegationNoticeFailed(task.Notice(), true)
	}
}

func (a *App) hasDelegationWork(sessionID int) bool {
	if a.delegation != nil {
		for _, task := range a.delegation.tasks {
			if (!task.Terminal() && (task.Parent == sessionID || task.Child == sessionID)) ||
				task.Parent == sessionID && task.Delivery == "pending" {
				return true
			}
		}
	}
	return false
}

func (a *App) delegationCleanupPending(sessionID int) bool {
	if a.delegation != nil {
		for _, task := range a.delegation.tasks {
			if task.Child == sessionID && a.delegation.cleaning[task.ID] {
				return true
			}
		}
	}
	return false
}

func (a *App) delegationNotice(text string) (delegation.Task, bool) {
	root := a.application()
	if root.delegation != nil && strings.HasPrefix(text, "Sasa delegated task ") {
		for _, task := range root.delegation.tasks {
			if task.Parent == a.id && task.ParentThread == a.State.ThreadID && text == task.Notice() {
				return task, true
			}
		}
	}
	return delegation.Task{}, false
}

func (a *App) delegationNoticeFailed(text string, confirmedUnsent bool) {
	task, ok := a.delegationNotice(text)
	if ok && task.Delivery == "sending" && confirmedUnsent {
		task.Delivery = "blocked"
		_ = a.application().saveDelegation(task)
	}
}

func (a *App) delegationNoticeSubmitted(messageID string) {
	root := a.application()
	id, ok := strings.CutPrefix(messageID, "delegation-")
	if !ok || root.delegation == nil {
		return
	}
	task, err := root.ownedDelegation(a.id, id)
	if err == nil && task.Delivery == "sending" {
		task.Delivery = "sent"
		_ = root.saveDelegation(task)
	}
}

func delegationStatusLabel(task delegation.Task) string {
	switch task.Status {
	case delegation.Preparing:
		return "准备中"
	case delegation.Waiting:
		return "等待确认"
	case delegation.Cancelling:
		return "正在停止"
	case delegation.Completed:
		return "已完成"
	case delegation.Interrupted:
		return "已中断"
	case delegation.Failed:
		return "失败"
	case delegation.Unknown:
		if task.CleanupTurnStatus != "" {
			return "进程退出待核验"
		}
		return "结果待核验"
	default:
		return "执行中"
	}
}

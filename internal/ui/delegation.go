package ui

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	questions map[string]bool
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
		case task.BranchStatus != "":
			task.Status = delegation.Running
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
	root := a.application()
	state := root.delegation
	if state == nil {
		return agent.ThreadLaunch{}
	}
	hasTasks := false
	for _, task := range state.tasks {
		if task.Child == a.id {
			launch := state.server.Launch(a.id)
			launch.Delegated, launch.ReadOnly = true, task.ReadOnly
			return launch
		}
		hasTasks = hasTasks || task.Parent == a.id
	}
	if root.preferences.DelegationDisabled && !hasTasks {
		return agent.ThreadLaunch{}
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

func (a *App) delegationRuntimes() []delegationTarget {
	var targets []delegationTarget
	if a.backend != nil {
		targets = append(targets, delegationTarget{kind: agent.Codex, backend: a.backend})
	}
	for key, backend := range a.backends {
		targets = append(targets, delegationTarget{kind: key.kind, runtime: key.runtime, backend: backend})
	}
	slices.SortFunc(targets, func(left, right delegationTarget) int {
		if order := cmp.Compare(left.kind, right.kind); order != 0 {
			return order
		}
		return cmp.Compare(left.runtime, right.runtime)
	})
	return targets
}

func (a *App) delegationCaller(owner int) (*session, error) {
	parent := a.findDelegationSession(owner)
	if parent == nil || !parent.State.Busy || parent.State.ThreadID == "" || parent.State.TurnID == "" ||
		parent.State.Stopping() || parent.State.Disconnected || a.quitStopping {
		return nil, fmt.Errorf("委派工具需要当前会话拥有活动的原生轮次")
	}
	return parent, nil
}

func (a *App) delegationTargets(owner int) ([]delegationTarget, error) {
	parent, err := a.delegationCaller(owner)
	if err != nil {
		return nil, err
	}
	return a.delegationTargetsFor(parent)
}

func (a *App) delegationTargetsFor(parent *session) ([]delegationTarget, error) {
	if a.preferences.DelegationDisabled {
		return nil, fmt.Errorf("本机委派已停用，请在设置 → 智能体中启用")
	}
	targets := a.delegationRuntimes()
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
		if model := *a.delegationModelPreference(target.kind); model != "" {
			target.model = model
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

func (target delegationTarget) instanceID() string {
	if target.runtime == "" {
		return string(target.kind)
	}
	digest := sha256.Sum256([]byte(target.runtime))
	return fmt.Sprintf("%s:%x", target.kind, digest[:12])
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
			entry := map[string]any{"runtime": target.kind, "providerInstanceId": target.instanceID(), "models": models}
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
	case "task_question":
		return a.callDelegationQuestion(ctx, owner, args)
	case "task_send":
		return a.callDelegationSend(ctx, owner, args)
	case "task_messages":
		return a.callDelegationInbox(ctx, owner, args)
	case "task_agents":
		return delegationOnUI(ctx, a, func() ([]delegationPeer, error) {
			caller, err := a.delegationCaller(owner)
			if err != nil {
				return nil, err
			}
			return a.delegationPeers(caller), nil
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

func (a *App) acceptedDelegation(parent *session, key, digest string) (delegation.Task, error) {
	if key != "" {
		for _, task := range a.delegation.tasks {
			if task.Parent == parent.id && task.ParentThread == parent.State.ThreadID && task.RequestKey == key {
				if task.RequestDigest != digest {
					return delegation.Task{}, fmt.Errorf("该请求 ID 已用于其他委派")
				}
				return task, nil
			}
		}
	}
	return delegation.Task{}, nil
}

func (a *App) delegateLocal(ctx context.Context, owner int, request delegation.Request) (delegation.Task, error) {
	raw, _ := json.Marshal(request)
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	var accepted delegation.Task
	target, err := delegationOnUI(ctx, a, func() (delegationTarget, error) {
		parent, err := a.delegationCaller(owner)
		if err != nil {
			return delegationTarget{}, err
		}
		accepted, err = a.acceptedDelegation(parent, request.ClientRequestID, digest)
		if err != nil || accepted.ID != "" {
			return delegationTarget{}, err
		}
		targets, err := a.delegationTargetsFor(parent)
		if err != nil {
			return delegationTarget{}, err
		}
		var selected delegationTarget
		runtime := request.Target.Runtime
		if runtime == "" && request.Target.ProviderInstance == "" {
			runtime = parent.kind.Normalized()
		}
		for _, target := range targets {
			if runtime != "" && target.kind != runtime {
				continue
			}
			if request.Target.ProviderInstance != "" {
				if target.instanceID() == request.Target.ProviderInstance {
					return target, nil
				}
				continue
			}
			if target.kind == parent.kind.Normalized() && target.runtime == parent.runtimeKey {
				return target, nil
			}
			if selected.backend == nil {
				selected = target
			}
		}
		if selected.backend != nil {
			return selected, nil
		}
		return delegationTarget{}, fmt.Errorf("目标 Runtime 或 Provider 实例未连接")
	})
	if err != nil {
		return delegation.Task{}, err
	}
	if accepted.ID != "" {
		return accepted, nil
	}
	options := agent.TurnOptions{Model: request.Target.Model, Effort: request.Target.Effort, ServiceTier: request.Target.Options["serviceTier"]}
	if options.Model == "" {
		options.Model = target.model
	}
	if effort := request.Target.Options["reasoningEffort"]; effort != "" {
		options.Effort = effort
	}
	if request.Target.Model != "" || options.Effort != "" || options.ServiceTier != "" {
		models, err := target.models(ctx)
		if err != nil {
			return delegation.Task{}, err
		}
		var matched bool
		for _, candidate := range models {
			if candidate.Model != options.Model && candidate.ID != options.Model && !(options.Model == "" && candidate.IsDefault) {
				continue
			}
			options.Model = candidate.Model
			matched = options.Effort == ""
			for _, effort := range candidate.SupportedReasoningEfforts {
				matched = matched || effort.ReasoningEffort == options.Effort
			}
			tierSupported := options.ServiceTier == "" || target.kind == agent.Codex && modelHasTier(&candidate, options.ServiceTier)
			matched = matched && tierSupported
			break
		}
		customClaudeModel := target.kind == agent.Claude && options.Effort == "" && options.ServiceTier == "" &&
			claudeCustomModelPattern.MatchString(request.Target.Model)
		if !matched && !customClaudeModel {
			return delegation.Task{}, fmt.Errorf("目标 Runtime 未提供所请求的模型或模型选项")
		}
	}
	return delegationOnUI(ctx, a, func() (delegation.Task, error) {
		parent := a.findDelegationSession(owner)
		if parent == nil || parent.State.ThreadID != target.thread || parent.State.TurnID != target.turn ||
			!parent.State.Busy || parent.State.Stopping() || parent.State.Disconnected || a.quitStopping {
			return delegation.Task{}, fmt.Errorf("发起委派的原生轮次已结束")
		}
		// Another call may have committed this request while we loaded the model catalog.
		if task, err := a.acceptedDelegation(parent, request.ClientRequestID, digest); err != nil || task.ID != "" {
			return task, err
		}
		if a.preferences.DelegationDisabled {
			return delegation.Task{}, fmt.Errorf("本机委派已停用，请在设置 → 智能体中启用")
		}
		readOnly, canCreateWorktree, err := delegationAccess(parent)
		if err != nil {
			return delegation.Task{}, err
		}
		if !canCreateWorktree && request.Isolation == "worktree" {
			return delegation.Task{}, fmt.Errorf("父会话的权限仅允许在共享目录执行只读任务")
		}
		if parentTask, ok := a.forSession(parent).activeDelegation(); ok {
			if parentTask.CancelRequested || parentTask.Status == delegation.Cancelling {
				return delegation.Task{}, fmt.Errorf("上级委派正在停止")
			}
			if a.delegationDepth(parentTask) >= 4 {
				return delegation.Task{}, fmt.Errorf("本机委派最多支持四层")
			}
		}
		if request.RuntimeMode == "approval-required" && readOnly {
			return delegation.Task{}, fmt.Errorf("父会话的权限仅允许只读子任务")
		}
		options.Mode = parent.activeOptions.Mode
		if request.InteractionMode != "" && request.InteractionMode != "inherit" {
			options.Mode = agent.InteractionMode(request.InteractionMode)
		}
		if parent.activeOptions.Mode == agent.ModePlan && options.Mode != agent.ModePlan {
			return delegation.Task{}, fmt.Errorf("计划模式的父会话只能启动计划模式子任务")
		}
		if request.RuntimeMode == "approval-required" && options.Mode == agent.ModePlan {
			return delegation.Task{}, fmt.Errorf("计划模式只允许只读子任务")
		}
		readOnly = readOnly || request.RuntimeMode == "read-only" || options.Mode == agent.ModePlan
		title := request.Title
		if title == "" {
			title = strings.TrimSpace(strings.SplitN(request.Task, "\n", 2)[0])
			runes := []rune(title)
			title = string(runes[:min(len(runes), 60)])
		}
		task := delegation.Task{
			ID: rand.Text(), Parent: owner, ParentThread: target.thread, ParentTurn: target.turn,
			Runtime: target.kind, RuntimeKey: target.runtime, Model: options.Model, Title: title, Cwd: target.cwd, Role: request.Role,
			Isolation: request.Isolation, Status: delegation.Preparing, ReadOnly: readOnly,
			TurnOptions: options,
			RequestKey:  request.ClientRequestID, RequestDigest: digest, Wake: request.Mode == "async", StartedAt: time.Now(),
		}
		if err := a.saveDelegation(task); err != nil {
			return delegation.Task{}, err
		}
		a.prepareDelegation(task, request.Task, options)
		return a.ownedDelegation(owner, task.ID)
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

func (a *App) prepareDelegation(task delegation.Task, prompt string, options agent.TurnOptions) {
	if task.Isolation == "shared" {
		a.startDelegatedSession(task, prompt, options)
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
			a.startDelegatedSession(current, prompt, options)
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

func (a *App) startDelegatedSession(task delegation.Task, prompt string, options agent.TurnOptions) {
	a.nextSession++
	child := &session{id: a.nextSession, kind: task.Runtime, runtimeKey: task.RuntimeKey, loaded: true,
		State: app.New(task.Cwd), modelsCwd: task.Cwd, selectedModel: options.Model, selectedEffort: options.Effort,
		selectedTier: options.ServiceTier, selectedMode: options.Mode}
	child.State.Agent = task.Runtime
	child.saved.Title, child.saved.CustomTitle = task.Title, task.Title
	task.Child = child.id
	if err := a.saveDelegation(task); err != nil {
		return
	}
	a.sessions = append(a.sessions, child)
	bound := a.forSession(child)
	if task.Role != "" && task.Role != "general" {
		prompt = "Your role for this delegated task is " + task.Role + ".\n\n" + prompt
	}
	child.delegationDispatch = true
	bound.sendInputForMessage(prompt, nil, false, "", options)
	child.delegationDispatch = false
	if parent := a.findDelegationSession(task.Parent); a.delegationParentVisible(parent) {
		a.forSession(parent).showDelegationChild(child, false)
	}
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
	if !task.CancelRequested {
		task.CancelRequested, task.Delivery = true, "read"
		if err := a.saveDelegation(task); err != nil {
			return task, err
		}
	}
	if cancel := a.delegation.preparing[task.ID]; cancel != nil {
		cancel()
	}
	child := a.findDelegationSession(task.Child)
	if child != nil && task.CleanupTurnStatus != "" {
		a.forSession(child).cancelOwnedDelegations()
		return a.forSession(child).stopDelegatedTerminals(task, task.CleanupTurnStatus)
	}
	if task.Child == 0 {
		task.Status, task.Summary, task.Delivery = delegation.Interrupted, "已取消，子会话尚未提交。", "read"
		return task, a.saveDelegation(task)
	}
	if child != nil && !child.State.Busy && task.BranchStatus != "" {
		bound := a.forSession(child)
		bound.cancelOwnedDelegations()
		bound.failQueuedDelegatedInputs()
		a.finishDelegation(task, delegation.Interrupted, task.Summary)
		current, _ := a.findDelegation(task.ID)
		return current, nil
	}
	if child == nil || !child.State.Busy || (task.ChildTurn != "" && child.State.TurnID != task.ChildTurn && task.BranchStatus == "") {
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
	runes := []rune(summary)
	task.Summary = string(runes[:min(len(runes), 12000)])
	if task.CancelRequested {
		status = delegation.Interrupted
	}
	task.BranchStatus = status
	a.settleDelegationBranch(task)
}

func (a *App) delegationDepth(task delegation.Task) int {
	for depth := 1; depth <= 4; depth++ {
		index := slices.IndexFunc(a.delegation.tasks, func(candidate delegation.Task) bool {
			return candidate.Child == task.Parent && candidate.ChildThread == task.ParentThread
		})
		if index < 0 {
			return depth
		}
		task = a.delegation.tasks[index]
	}
	return 5
}

func (a *App) settleDelegationBranch(task delegation.Task) {
	if child := a.findDelegationSession(task.Child); task.BranchStatus == delegation.Completed &&
		!task.CancelRequested && child != nil && child.hasDelegatedInputs() {
		task.Status = delegation.Running
		if current, ok := a.findDelegation(task.ID); !ok || current != task {
			_ = a.saveDelegation(task)
		}
		return
	}
	for _, child := range a.delegation.tasks {
		if task.Child == 0 || child.Parent != task.Child || child.ParentThread != task.ChildThread {
			continue
		}
		if !child.Terminal() || !task.CancelRequested && (child.Delivery == "pending" || child.Delivery == "sending") {
			task.Status = delegation.Running
			if child.Status == delegation.Waiting {
				task.Status = delegation.Waiting
			}
			if task.CancelRequested {
				task.Status = delegation.Cancelling
			}
			if current, ok := a.findDelegation(task.ID); !ok || current != task {
				_ = a.saveDelegation(task)
			}
			return
		}
	}
	task.Status, task.BranchStatus = task.BranchStatus, ""
	summary := []rune(task.Summary)
	for _, child := range a.delegation.tasks {
		if len(summary) >= 12000 {
			break
		}
		if task.Child != 0 && child.Parent == task.Child && child.ParentThread == task.ChildThread {
			result := []rune(fmt.Sprintf("\n\n%s (%s): %s", child.Title, child.Status, child.Summary))
			summary = append(summary, result[:min(len(result), 12000-len(summary))]...)
		}
	}
	task.Summary = strings.TrimSpace(string(summary))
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
			(task.ChildTurn != "" && task.ChildTurn != info.Turn.ID && task.BranchStatus == "") {
			return
		}
		if info.Turn.ID != task.ChildTurn {
			task.BranchStatus = ""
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
	a.confirmDelegatedInput(task.ChildTurn)
	a.settleInputs()
	if status == delegation.Interrupted && !task.CancelRequested && a.agentInterruptPending(task.ChildTurn) {
		task.BranchStatus = delegation.Completed
		task.Status, task.Summary = delegation.Running, ""
		_ = a.application().saveDelegation(task)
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
	if status != delegation.Completed || task.CancelRequested {
		a.failQueuedDelegatedInputs()
	}
	if status == delegation.Interrupted && !a.open && !a.sideVisible {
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
		a.failQueuedDelegatedInputs()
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
	task, active := a.activeDelegation()
	if !active {
		if followup, _ := a.recoverDelegatedInput(turns, ""); followup != "" {
			a.confirmDelegatedInput(followup)
		}
	}
	if active && (task.Status == delegation.Unknown || task.BranchStatus != "") && task.CleanupTurnStatus == "" {
		if task.ChildThread == "" {
			task.ChildThread = a.State.ThreadID
		}
		if task.ChildThread == a.State.ThreadID {
			if followup, pending := a.recoverDelegatedInput(turns, task.ChildTurn); pending {
				if followup == "" {
					task.Status, task.Summary = delegation.Unknown, "补充消息的原生轮次待核验。"
					_ = a.application().saveDelegation(task)
					return
				}
				task.ChildTurn = followup
			}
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
	for _, target := range a.sessions {
		if target.hasAgentMail() {
			if !target.loaded {
				a.recoverDelegationSession(target)
			} else {
				a.forSession(target).drainInputs()
			}
		}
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
		if parentTask, ok := bound.activeDelegation(); ok && parentTask.CancelRequested {
			task.Delivery = "read"
			_ = a.saveDelegation(task)
			continue
		}
		parent.delegationDispatch = true
		if task.Delivery == "pending" && bound.canSubmitTask() && !parent.hasBlockingInputs() {
			a.sendDelegationNotice(bound, task)
		}
		parent.delegationDispatch = false
	}
	for index := len(a.delegation.tasks) - 1; index >= 0; index-- {
		task := a.delegation.tasks[index]
		if task.BranchStatus != "" {
			child := a.findDelegationSession(task.Child)
			if child != nil && !child.loaded {
				a.recoverDelegationSession(child)
			} else if child == nil || !child.State.Busy {
				if child != nil && task.BranchStatus == delegation.Completed && !task.CancelRequested && child.hasDelegatedInputs() {
					a.forSession(child).drainInputs()
					continue
				}
				a.settleDelegationBranch(task)
			}
		}
	}
	a.progressDelegationQuestions()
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
	bound.sendInputForMessage(task.Notice(), nil, false, "delegation-"+task.ID, bound.delegationContinuationOptions())
	if !bound.State.Busy {
		bound.delegationNoticeFailed(task.Notice(), true)
	}
}

func (a *App) delegationContinuationOptions() agent.TurnOptions {
	if task, ok := a.activeDelegation(); ok {
		options := task.TurnOptions
		if options.Model == "" {
			options.Model = task.Model
		}
		return options
	}
	return a.selectedTurnOptions()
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

package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/delegation"
)

func TestDelegationSettingsPersistIndependentlyOfAuxiliaryTitle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	codex := &sharedModelsBackend{requests: make(chan string, 1), results: make(chan []agent.Model, 1)}
	claude := &sharedModelsBackend{requests: make(chan string, 1), results: make(chan []agent.Model, 1)}
	desktop := New(codex, "", t.TempDir(), nil)
	store := imageStore(t, desktop)
	if err := desktop.RegisterBackend(agent.Claude, "delegation-runtime", claude); err != nil {
		t.Fatal(err)
	}
	updates := make(chan func(), 8)
	desktop.dispatch = func(update func()) { updates <- update }
	desktop.preferences.AuxiliaryRuntime = "title-runtime"
	desktop.preferences.AuxiliaryModel = "title-model"
	desktop.preferences.AutoSessionTitle = true
	desktop.titlePending = true
	cancelled := false
	desktop.titleJob = &titleJob{target: desktop.session, cancel: func() { cancelled = true }}
	tester := native.NewTester(func(c *native.Context) { desktop.settingsPanel(c, false) }, 640, 480)
	click := func(label string) {
		t.Helper()
		if err := tester.Click(label); err != nil {
			t.Fatal(err)
		}
		tester.Frame()
	}
	click("设置分类 智能体")
	if desktop.preferences.DelegationDisabled || tester.HasText("子会话打开位置") ||
		desktop.preferences.DelegationCodexModel != "" || desktop.preferences.DelegationClaudeModel != "" {
		t.Fatal("unexpected defaults for an existing settings record")
	}
	for _, target := range []struct {
		label, model string
		backend      *sharedModelsBackend
	}{
		{"Codex", "codex-model", codex},
		{"Claude", "claude-model", claude},
	} {
		click("选择" + target.label + " 默认委派模型")
		takeDelegationTestEvent(t, ctx, nil, target.backend.requests)
		target.backend.results <- []agent.Model{{Model: target.model, DisplayName: target.label + " Choice"}}
		takeDelegationTestEvent(t, ctx, nil, updates)()
		tester.Frame()
		click("委派模型 " + target.label + " Choice")
	}
	click("切换启用本机委派")
	desktop.catalogWrites.Wait()
	restored := New(nil, "", desktop.State.Cwd, nil)
	if err := restored.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	prefs := restored.preferences
	if !prefs.DelegationDisabled || prefs.DelegationCodexModel != "codex-model" || prefs.DelegationClaudeModel != "claude-model" {
		t.Fatalf("delegation settings did not persist: %+v", prefs)
	}
	if cancelled || desktop.titleJob.discard || !desktop.titlePending || !prefs.AutoSessionTitle ||
		prefs.AuxiliaryRuntime != "title-runtime" || prefs.AuxiliaryModel != "title-model" {
		t.Fatal("delegation settings affected automatic titles")
	}
	click("选择Claude 默认委派模型")
	click("委派模型 自动选择")
	if desktop.preferences.DelegationClaudeModel != "" || desktop.preferences.DelegationCodexModel != "codex-model" {
		t.Fatal("resetting Claude affected the Codex default")
	}
}

func TestDelegationModelPriorityAndDisableDuringCatalogLookup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	claude := &sharedModelsBackend{requests: make(chan string), results: make(chan []agent.Model)}
	desktop := New(stubBackend{}, "", t.TempDir(), nil)
	store := imageStore(t, desktop)
	if err := desktop.RegisterBackend(agent.Claude, "child", claude); err != nil {
		t.Fatal(err)
	}
	parent := desktop.session
	parent.State.ThreadID, parent.State.TurnID, parent.State.Busy = "parent", "launch", true
	parent.State.Sandbox, parent.State.Policy = `{"type":"readOnly"}`, `"never"`
	parent.activeOptions.Model = "parent-model"
	desktop.lastModels[modelPreferenceKey(agent.Claude, "child")] = "last-claude"
	desktop.preferences.AuxiliaryModel = "title-model"
	checkTargets := func(wantCodex, wantClaude string) {
		t.Helper()
		targets, err := desktop.delegationTargets(parent.id)
		if err != nil || len(targets) != 2 {
			t.Fatalf("targets: %+v, %v", targets, err)
		}
		for _, target := range targets {
			if target.kind == agent.Codex && target.model != wantCodex || target.kind == agent.Claude && target.model != wantClaude {
				t.Fatalf("wrong %s model: %q", target.kind, target.model)
			}
		}
	}
	checkTargets("parent-model", "last-claude")
	delete(desktop.lastModels, modelPreferenceKey(agent.Claude, "child"))
	checkTargets("parent-model", "")
	desktop.preferences.DelegationCodexModel, desktop.preferences.DelegationClaudeModel = "default-codex", "default-claude"
	checkTargets("default-codex", "default-claude")

	updates := make(chan func(), 8)
	desktop.dispatch = func(update func()) { updates <- update }
	if err := desktop.startDelegation(); err != nil {
		t.Fatal(err)
	}
	defer desktop.delegation.close()
	defer close(desktop.shutdown)
	request := delegation.Request{Task: "Review fixture", Isolation: "shared", Mode: "async", ClientRequestID: "catalog-retry",
		Target: delegation.Target{Runtime: agent.Claude, Model: "catalog-id"}}
	result := make(chan delegationCallResult[delegation.Task], 1)
	run := func() {
		go func() {
			task, err := desktop.delegateLocal(ctx, parent.id, request)
			result <- delegationCallResult[delegation.Task]{task, err}
		}()
		takeDelegationTestEvent(t, ctx, nil, updates)()
	}
	desktop.preferences.DelegationDisabled = true
	if launch := desktop.threadLaunch(); launch.MCPURL != "" {
		t.Fatal("disabled delegation registered on a new session")
	}
	run()
	if denied := takeDelegationTestEvent(t, ctx, nil, result); denied.err == nil || !strings.Contains(denied.err.Error(), "已停用") {
		t.Fatalf("disabled delegation was accepted: %+v", denied)
	}
	desktop.preferences.DelegationDisabled = false
	run()
	takeDelegationTestEvent(t, ctx, nil, claude.requests)
	desktop.preferences.DelegationDisabled = true
	claude.results <- []agent.Model{{ID: "catalog-id", Model: "explicit-claude"}}
	takeDelegationTestEvent(t, ctx, nil, updates)()
	if denied := takeDelegationTestEvent(t, ctx, nil, result); denied.err == nil || !strings.Contains(denied.err.Error(), "已停用") {
		t.Fatalf("delegation was accepted after disabling: %+v", denied)
	}
	if tasks, err := store.DelegatedTasks(); err != nil || len(tasks) != 0 {
		t.Fatalf("disabled request saved a task: %+v, %v", tasks, err)
	}
	desktop.preferences.DelegationDisabled = false
	run()
	takeDelegationTestEvent(t, ctx, nil, claude.requests)
	claude.results <- []agent.Model{{ID: "catalog-id", Model: "explicit-claude"}}
	takeDelegationTestEvent(t, ctx, nil, updates)()
	accepted := takeDelegationTestEvent(t, ctx, nil, result)
	if accepted.err != nil || accepted.value.Model != "explicit-claude" {
		t.Fatalf("explicit model did not override the default: %+v", accepted)
	}
	// No catalog response is available on retry. The accepted task is already authoritative.
	run()
	if replay := takeDelegationTestEvent(t, ctx, nil, result); replay.err != nil || replay.value.ID != accepted.value.ID || replay.value.Child != accepted.value.Child {
		t.Fatalf("retry failed to recover the accepted task: %+v", replay)
	}
	request.Task = "different task"
	run()
	if conflict := takeDelegationTestEvent(t, ctx, nil, result); conflict.err == nil || !strings.Contains(conflict.err.Error(), "该请求 ID 已用于其他委派") || len(desktop.delegation.tasks) != 1 {
		t.Fatalf("reused request key accepted different input: %+v", conflict)
	}
}

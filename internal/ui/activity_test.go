package ui

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/codex"
)

func TestSubmissionFailuresSeparateRejectedCreationFromUncertainExecution(t *testing.T) {
	for _, tc := range []struct {
		name      string
		submitted bool
		err       error
		retry     bool
	}{
		{"creation rejected", false, &codex.RPCError{Code: -32600, Message: "cloud config timed out"}, true},
		{"creation response lost", false, context.DeadlineExceeded, false},
		{"turn response lost", true, context.DeadlineExceeded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New(stubBackend{}, "test", "/tmp", nil)
			a.State.Begin("task")
			a.applySubmissionFailure(a.State.Sequence, "task", tc.err, tc.submitted)
			if a.canSend() != tc.retry || a.State.Draft != "task" || a.State.Busy {
				t.Fatalf("retry=%v state=%+v", a.canSend(), a.State)
			}
			if !tc.retry && !strings.Contains(a.State.Error, "核验原生记录") {
				t.Fatal("uncertain execution has no recovery instruction")
			}
		})
	}
}

func TestApprovalButtonsKeepNativeDecisionAndDisableAfterSubmit(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{Status: "待处理", Request: codex.Interaction{
		Method: "item/commandExecution/requestApproval", Command: "go test ./...", Cwd: "/tmp",
		AvailableDecisions: []json.RawMessage{json.RawMessage(`"decline"`), json.RawMessage(`"accept"`)},
	}}
	count := 0
	a.respond = func(prompt *app.Interaction, value any) {
		result, err := prompt.Submit(value)
		if err != nil {
			return
		}
		raw, _ := json.Marshal(result)
		if string(raw) != `{"decision":"decline"}` {
			t.Fatal(string(raw))
		}
		count++
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 640, 480)
	if _, ok := tt.Find("本会话允许"); ok {
		t.Fatal("invented decision")
	}
	if err := tt.Click("拒绝操作"); err != nil {
		t.Fatal(err)
	}
	tt.Click("拒绝操作")
	if count != 1 || r.Status != "提交中" {
		t.Fatalf("count=%d status=%s", count, r.Status)
	}
}

func TestQuestionFormMapsOptionsAndValidatesBeforeSending(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{Status: "待处理", Answers: make([]string, 1), Request: codex.Interaction{
		Method: "item/tool/requestUserInput", IsBlocking: false,
		Questions: []codex.Question{{ID: "design", Header: "方案", Question: "选择方案", Options: []codex.Option{{Label: "紧凑", Description: "更少留白"}, {Label: "宽松", Description: "更多留白"}}}},
	}}
	var sent any
	a.respond = func(prompt *app.Interaction, value any) {
		result, err := prompt.Submit(value)
		if err == nil {
			sent = result
		}
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 640, 600)
	if err := tt.Click("提交"); err != nil {
		t.Fatal(err)
	}
	if sent != nil || r.Error == "" {
		t.Fatal("empty form sent")
	}
	tt.Frame()
	if !tt.Focused("紧凑") || r.FocusInvalid {
		t.Fatalf("invalid single choice did not focus the first option: focus=%v invalid=%v", tt.Focused("紧凑"), r.FocusInvalid)
	}
	if err := tt.Click("宽松"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("提交"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sent)
	if string(raw) != `{"answers":{"design":{"answers":["宽松"]}}}` {
		t.Fatal(string(raw))
	}
}

func TestQuestionCardKeepsWholeOptionClickableAndActionsAtBottomRight(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{Status: "待处理", Answers: make([]string, 1), Request: codex.Interaction{
		Method: "item/tool/requestUserInput", IsBlocking: true, Cwd: "/tmp/project",
		Questions: []codex.Question{{
			ID: "report", Header: "报告处理", Question: "如何处理当前报告？",
			Options: []codex.Option{
				{Label: "补全预期", Description: "只追加缺失的第六项"},
				{Label: "停止处理", Description: "保持报告内容不变"},
			},
		}},
	}}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 800, 520)
	if _, ok := tt.Find("工作目录路径"); !ok {
		t.Fatal("working directory context is missing")
	}
	if err := tt.Click("复制工作目录"); err != nil {
		t.Fatal(err)
	}
	if tt.Clipboard() != "/tmp/project" {
		t.Fatalf("working directory copy = %q", tt.Clipboard())
	}
	if err := tt.Click("只追加缺失的第六项"); err != nil {
		t.Fatal(err)
	}
	if r.Answers[0] != "补全预期" {
		t.Fatalf("clicking the description did not select its option: %q", r.Answers[0])
	}

	cancel, ok := tt.Find("取消")
	if !ok {
		t.Fatal("cancel action is missing")
	}
	submit, ok := tt.Find("提交")
	if !ok {
		t.Fatal("submit action is missing")
	}
	if cancel.X < 600 || submit.X+submit.W < 760 {
		t.Fatalf("actions are not grouped at the bottom right: cancel=%+v submit=%+v", cancel, submit)
	}
	if math.Abs(float64(cancel.Y+cancel.H/2)-float64(submit.Y+submit.H/2)) > 1 {
		t.Fatalf("actions do not share one row: cancel=%+v submit=%+v", cancel, submit)
	}
}

func TestQuestionCardFocusesFreeAnswerAfterEmptySubmit(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{Status: "待处理", Answers: make([]string, 1), Request: codex.Interaction{
		Method: "item/tool/requestUserInput",
		Questions: []codex.Question{{
			ID: "note", Header: "补充说明", Question: "请输入处理说明", IsOther: true, Options: []codex.Option{},
		}},
	}}
	a.respond = func(prompt *app.Interaction, value any) {
		_, _ = prompt.Submit(value)
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 640, 420)
	if err := tt.Click("提交"); err != nil {
		t.Fatal(err)
	}
	if r.Error == "" {
		t.Fatal("empty free answer was accepted")
	}
	tt.Type("我已改为五条")
	if r.Answers[0] != "我已改为五条" || r.Error != "" {
		t.Fatalf("invalid submit did not focus the free answer: answer=%q error=%q", r.Answers[0], r.Error)
	}
}

func TestQuestionCardSupportsMultiSelectAndBlocksDuplicateSubmit(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{Status: "待处理", Answers: make([]string, 1), Request: codex.Interaction{
		Method: "item/tool/requestUserInput",
		Questions: []codex.Question{{
			ID: "scope", Header: "范围", Question: "选择范围", MultiSelect: true, IsOther: true,
			Options: []codex.Option{{Label: "界面"}, {Label: "交互"}},
		}},
	}}
	sent := 0
	a.respond = func(prompt *app.Interaction, value any) {
		if _, err := prompt.Submit(value); err == nil {
			sent++
		}
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 640, 520)
	for _, label := range []string{"界面", "交互", "交互"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	if !r.AnswerSelected(r.Request.Questions[0], "界面") ||
		r.AnswerSelected(r.Request.Questions[0], "交互") {
		t.Fatal("multi-select did not toggle each choice independently")
	}
	if err := tt.Click("提交"); err != nil {
		t.Fatal(err)
	}
	if sent != 1 || r.Status != "提交中" {
		t.Fatalf("submit count=%d status=%q", sent, r.Status)
	}
	tt.Frame()
	if err := tt.Click("界面"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("提交"); err != nil {
		t.Fatal(err)
	}
	if sent != 1 || len(r.Selections) != 0 {
		t.Fatal("submitting form accepted another change or click")
	}
}

func TestResolvedQuestionCardReviewsAnswersWithoutControls(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{
		Status: "已解决", Outcome: "回答已发送", Answers: []string{"secret-never-display"},
		Answered: []app.AnsweredQuestion{{ID: "q", Values: []string{"方案 A"}}, {ID: "secret"}},
		Request: codex.Interaction{
			Method: "item/tool/requestUserInput",
			Questions: []codex.Question{
				{ID: "q", Header: "方案", Question: "选择方案",
					Options: []codex.Option{{Label: "方案 A"}, {Label: "未选选项"}}},
				{ID: "secret", Header: "口令", Question: "输入口令", IsSecret: true},
			},
		},
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 640, 360)
	for _, text := range []string{"选择方案", "已选：方案 A", "输入口令", "回答已隐藏", "回答已发送"} {
		if !tt.HasText(text) {
			t.Fatalf("resolved question lost reviewable text %q", text)
		}
	}
	for _, hidden := range []string{"secret-never-display", "未选选项"} {
		if tt.HasText(hidden) {
			t.Fatalf("resolved question exposed %q", hidden)
		}
	}
	for _, label := range []string{"提交", "取消", "自定义回答"} {
		if _, ok := tt.Find(label); ok {
			t.Fatalf("resolved question kept editable control %q", label)
		}
	}
}

func TestPermissionsGrantOnlyRequestedProfile(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{Status: "待处理", Request: codex.Interaction{Method: "item/permissions/requestApproval", Permissions: json.RawMessage(`{"network":{"enabled":true}}`)}}
	var sent any
	a.respond = func(prompt *app.Interaction, value any) { sent, _ = prompt.Submit(value) }
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 640, 480)
	if err := tt.Click("允许本轮请求的权限"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sent)
	if string(raw) != `{"permissions":{"network":{"enabled":true}},"scope":"turn"}` {
		t.Fatal(string(raw))
	}
}

func TestLargeToolOutputKeepsComposerAndStopUsable(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(map[bool]string{false: "light", true: "dark"}[dark], func(t *testing.T) {
			a := New(stubBackend{}, "test", "/tmp", nil)
			a.State.ThreadID, a.State.TurnID, a.State.Busy = "thread", "turn", true
			a.State.Messages = []*app.Message{{ID: "tool", Role: "tool", Tool: &app.Tool{
				Kind: "commandExecution", Command: "go test ./...", Status: "inProgress", Expanded: true, Output: strings.Repeat("long output with unicode 中文\n", 4000),
			}}}
			*a.commandGroupOpen("tool") = true
			tt := native.NewTester(a.view, 640, 480)
			tt.SetDark(dark)
			for _, label := range []string{"任务输入", "停止"} {
				b, ok := tt.Find(label)
				if !ok || b.Y < 0 || b.Y+b.H > 480 || b.X < 0 || b.X+b.W > 640 {
					t.Fatalf("%s outside minimum window: %+v", label, b)
				}
			}
			if err := tt.Click("任务输入"); err != nil {
				t.Fatal(err)
			}
			tt.Type("unsent draft")
			if a.State.Draft != "unsent draft" {
				t.Fatal("output blocked input")
			}
		})
	}
}

func TestOwnResponseContinuesWorkflowWhileUnrelatedResolutionPreservesReading(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	a.State.ThreadID = "thread"
	a.State.Messages = []*app.Message{{ID: "old", Role: "assistant", Done: true, Text: strings.Repeat("A garden paragraph.\n\n", 150)}}
	tt := native.NewTester(a.view, 640, 480)
	tt.Scroll(300, 200, 0, -400)
	if a.list.AtEnd() {
		t.Fatal("did not leave latest")
	}
	a.applyBatch([]codex.Event{{Method: "serverRequest/resolved", Params: json.RawMessage(`{"threadId":"thread","requestId":42}`)}})
	tt.Frame()
	if a.list.AtEnd() {
		t.Fatal("unrelated resolution interrupted reading")
	}
	a.followResponses = map[string]bool{"42": true}
	a.applyBatch([]codex.Event{{Method: "serverRequest/resolved", Params: json.RawMessage(`{"threadId":"thread","requestId":42}`)}})
	tt.Frame()
	if !a.list.AtEnd() || len(a.followResponses) != 0 {
		t.Fatal("own response did not position next workflow step")
	}
}

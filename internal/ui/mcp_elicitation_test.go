package ui

import (
	"encoding/json"
	"testing"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/codex"
)

func approvalInteraction(persist string) *app.Interaction {
	meta := `{"codex_approval_kind":"mcp_tool_call","tool_name":"tfs_get_workitem","tool_title":"读取工作项","tool_description":"按 ID 读取 TFS 工作项","tool_params":{"id":1701585},"tool_params_display":[{"name":"id","display_name":"工作项 ID","value":1701585}]`
	if persist != "" {
		meta += `,"persist":` + persist
	}
	meta += `}`
	return &app.Interaction{
		Status: "待处理",
		Request: codex.Interaction{
			ID: json.RawMessage(`"approval-1"`), Method: agent.InteractionMCPElicitation,
			ThreadID: "thread", ServerName: "tfs-mcp", Mode: agent.ElicitationForm,
			Message:         "Allow the tfs-mcp MCP server to run tool?",
			RequestedSchema: json.RawMessage(`{"type":"object","properties":{}}`),
			Meta:            json.RawMessage(meta),
		},
	}
}

func TestMCPApprovalCardShowsOnlyAdvertisedPersistenceAndSubmitsOnce(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := approvalInteraction(`["session","always"]`)
	var sent any
	count := 0
	a.respond = func(prompt *app.Interaction, value any) {
		result, err := prompt.Submit(value)
		if err == nil {
			sent, count = result, count+1
		}
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 800, 900)
	for _, text := range []string{"需要批准 MCP 工具调用", "tfs-mcp", "读取工作项", "按 ID 读取 TFS 工作项", "工作项 ID", "1701585"} {
		if !tt.HasText(text) {
			t.Fatalf("approval card lacks %q", text)
		}
	}
	for _, label := range []string{"允许本次", "本会话允许", "始终允许", "拒绝本次", "拒绝并停止"} {
		if _, ok := tt.Find(label); !ok {
			t.Fatalf("approval card lacks %q", label)
		}
	}
	if err := tt.Click("本会话允许"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sent)
	if count != 1 || string(raw) != `{"_meta":{"persist":"session"},"action":"accept","content":{}}` ||
		r.Status != "提交中" || r.Outcome != "已允许本会话调用" {
		t.Fatalf("count=%d response=%s status=%q outcome=%q", count, raw, r.Status, r.Outcome)
	}
	_ = tt.Click("本会话允许")
	if count != 1 {
		t.Fatal("approval accepted another click after submission")
	}

	a = New(stubBackend{}, "test", "/tmp", nil)
	r = approvalInteraction(`"always"`)
	a.respond = func(prompt *app.Interaction, value any) {
		result, err := prompt.Submit(value)
		if err == nil {
			sent = result
		}
	}
	tt = native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 800, 900)
	if _, ok := tt.Find("本会话允许"); ok {
		t.Fatal("session persistence was offered without native opt-in")
	}
	if _, ok := tt.Find("始终允许"); !ok {
		t.Fatal("always persistence was not offered")
	}
	if err := tt.Click("始终允许"); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(sent)
	if string(raw) != `{"_meta":{"persist":"always"},"action":"accept","content":{}}` {
		t.Fatal(string(raw))
	}
}

func TestMCPApprovalCardCancelCarriesUserCancellationReason(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := approvalInteraction("")
	var sent any
	a.respond = func(prompt *app.Interaction, value any) {
		sent, _ = prompt.Submit(value)
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 800, 900)
	if err := tt.Click("拒绝并停止"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sent)
	if string(raw) != `{"_meta":{"codex_approval_cancellation_reason":"user"},"action":"cancel"}` ||
		r.Outcome != "已拒绝并停止当前任务" {
		t.Fatalf("response=%s outcome=%q", raw, r.Outcome)
	}
}

func TestMCPFormCardSubmitsTypedSchemaValues(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{
		Status: "待处理", Answers: []string{"", "生产"},
		Request: codex.Interaction{
			ID: json.RawMessage(`"form-1"`), Method: agent.InteractionMCPElicitation,
			ThreadID: "thread", ServerName: "tfs-mcp", Mode: agent.ElicitationForm,
			Message: "请确认工作项信息",
			Questions: []agent.Question{
				{ID: "name", Header: "名称", Question: "请输入名称", Type: "string", Required: true},
				{ID: "environment", Header: "环境", Type: "string", Required: true, Options: []agent.Option{
					{Label: "生产", Value: json.RawMessage(`"prod"`)},
					{Label: "测试", Value: json.RawMessage(`"test"`)},
				}},
			},
		},
	}
	var sent any
	a.respond = func(prompt *app.Interaction, value any) {
		result, err := prompt.Submit(value)
		if err == nil {
			sent = result
		}
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 700, 700)
	if !tt.HasText("MCP 服务请求输入") || !tt.HasText("请确认工作项信息") || !tt.HasText("名称 *") {
		t.Fatal("MCP form context is missing")
	}
	if err := tt.Click("提交回答"); err != nil {
		t.Fatal(err)
	}
	if sent != nil || r.Error == "" || r.InvalidQuestion != "name" {
		t.Fatal("empty required field was submitted")
	}
	tt.Frame()
	tt.Type("张三")
	if r.Answers[0] != "张三" || r.Error != "" {
		t.Fatalf("invalid input did not focus answer field: %+v %q", r.Answers, r.Error)
	}
	if err := tt.Click("提交回答"); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(sent)
	if string(raw) != `{"action":"accept","content":{"environment":"prod","name":"张三"}}` {
		t.Fatalf("response = %s", raw)
	}
}

func TestMCPURLCardRequiresExplicitActionAndRejectsUnsafeOpen(t *testing.T) {
	newRequest := func(destination string) *app.Interaction {
		return &app.Interaction{
			Status: "待处理",
			Request: codex.Interaction{
				ID: json.RawMessage(`"url-1"`), Method: agent.InteractionMCPElicitation,
				ThreadID: "thread", ServerName: "remote", Mode: agent.ElicitationURL,
				Message: "请在浏览器完成授权", URL: destination, ElicitationID: "connect-1",
			},
		}
	}
	for _, tc := range []struct {
		name, url, button, action, outcome string
		unsafe                             bool
	}{
		{"safe complete", "https://example.test/auth", "已完成", "accept", "已完成链接流程", false},
		{"unsafe decline", "javascript:alert(1)", "拒绝", "decline", "已拒绝请求", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := New(stubBackend{}, "test", "/tmp", nil)
			r := newRequest(tc.url)
			var sent any
			a.respond = func(prompt *app.Interaction, value any) {
				sent, _ = prompt.Submit(value)
			}
			tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 700, 520)
			if !tt.HasText("MCP 服务需要打开链接") || !tt.HasText(tc.url) {
				t.Fatal("URL details are missing")
			}
			_, hasOpen := tt.Find("打开链接")
			if hasOpen == tc.unsafe {
				t.Fatalf("open link present=%v for %q", hasOpen, tc.url)
			}
			if tc.unsafe && !tt.HasText("链接协议不受支持") {
				t.Fatal("unsafe URL warning is missing")
			}
			if err := tt.Click(tc.button); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(sent)
			if string(raw) != `{"action":"`+tc.action+`"}` || r.Outcome != tc.outcome {
				t.Fatalf("response=%s outcome=%q", raw, r.Outcome)
			}
		})
	}
}

func TestResolvedMCPCardHidesAnswersAndControls(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{
		Status: "已解决", Outcome: "回答已提交", Answers: []string{"secret-answer"},
		Request: codex.Interaction{
			ID: json.RawMessage(`"done"`), Method: agent.InteractionMCPElicitation,
			ThreadID: "thread", ServerName: "tfs-mcp", Mode: agent.ElicitationForm,
			Message: "请填写密钥",
			Questions: []agent.Question{{
				ID: "secret", Header: "密钥", Type: "string", Required: true,
			}},
		},
	}
	tt := native.NewTester(func(c *native.Context) { a.interactionCard(c, r) }, 700, 500)
	if !tt.HasText("回答已提交") || !tt.HasText("tfs-mcp") {
		t.Fatal("resolved outcome is missing")
	}
	for _, hidden := range []string{"secret-answer", "提交回答", "取消请求", "密钥 *"} {
		if tt.HasText(hidden) {
			t.Fatalf("resolved MCP card exposed %q", hidden)
		}
	}
	for _, label := range []string{"提交回答", "拒绝", "取消请求"} {
		if _, ok := tt.Find(label); ok {
			t.Fatalf("resolved MCP card kept control %q", label)
		}
	}
}

func TestMCPStandaloneInteractionCanBeAnsweredWithoutActiveTurn(t *testing.T) {
	a := New(stubBackend{}, "test", "/tmp", nil)
	r := &app.Interaction{
		Status: "待处理",
		Request: codex.Interaction{
			ID: json.RawMessage(`"standalone"`), Method: agent.InteractionMCPElicitation,
			ThreadID: "thread", ServerName: "remote", Mode: agent.ElicitationForm,
			Message: "confirm", RequestedSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		},
	}
	if !a.answerAllowed(r) {
		t.Fatal("standalone MCP elicitation required an active turn")
	}
	r.Request.TurnID = "ended-turn"
	if a.answerAllowed(r) {
		t.Fatal("turn-bound interaction was answerable without an active turn")
	}
	a.State.Busy = true
	if !a.answerAllowed(r) {
		t.Fatal("active-turn interaction was not answerable")
	}
	a.State.Disconnected = true
	if a.answerAllowed(r) {
		t.Fatal("disconnected session accepted an interaction response")
	}
}

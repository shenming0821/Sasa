package app

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/shenming0821/Sasa/internal/codex"
)

func addMCPInteraction(s *State, id, params string) *Interaction {
	s.Apply(codex.Event{ID: json.RawMessage(id), Method: "mcpServer/elicitation/request", Params: json.RawMessage(params)})
	return s.Messages[len(s.Messages)-1].Interaction
}

func approvalParams(persist string) string {
	extra := ""
	if persist != "" {
		extra = `,"persist":` + persist
	}
	return `{
		"threadId":"thread","serverName":"tfs-mcp","mode":"form","message":"Allow the tfs-mcp MCP server to run tool?",
		"requestedSchema":{"type":"object","properties":{}},
		"_meta":{
			"codex_approval_kind":"mcp_tool_call","tool_name":"tfs_get_workitem",
			"tool_title":"读取工作项","tool_params":{"id":1701585},
			"tool_params_display":[{"name":"id","display_name":"工作项 ID","value":1701585}]` + extra + `
		}
	}`
}

func TestMCPToolApprovalResponsesRespectAdvertisedPersistence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		persist  string
		response any
		want     string
		outcome  string
	}{
		{
			name: "once", persist: `["session","always"]`,
			response: map[string]any{"action": "accept", "content": map[string]any{}},
			want:     `{"action":"accept","content":{}}`, outcome: "已允许本次调用",
		},
		{
			name: "session", persist: `["session","always"]`,
			response: map[string]any{"action": "accept", "content": map[string]any{}, "_meta": map[string]any{"persist": "session"}},
			want:     `{"_meta":{"persist":"session"},"action":"accept","content":{}}`, outcome: "已允许本会话调用",
		},
		{
			name: "always", persist: `"always"`,
			response: map[string]any{"action": "accept", "content": map[string]any{}, "_meta": map[string]any{"persist": "always"}},
			want:     `{"_meta":{"persist":"always"},"action":"accept","content":{}}`, outcome: "已允许，并请求保存持久规则",
		},
		{
			name: "decline", persist: `["session","always"]`,
			response: map[string]any{"action": "decline"},
			want:     `{"action":"decline"}`, outcome: "已拒绝本次调用，任务可继续",
		},
		{
			name: "cancel", persist: `["session","always"]`,
			response: map[string]any{"action": "cancel"},
			want:     `{"_meta":{"codex_approval_cancellation_reason":"user"},"action":"cancel"}`, outcome: "已拒绝并停止当前任务",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := activeState()
			r := addMCPInteraction(&s, `"approval"`, approvalParams(tc.persist))
			if !r.Active() {
				t.Fatalf("turnless approval was not active: %+v", r)
			}
			response, err := r.Submit(tc.response)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(response)
			if string(raw) != tc.want || r.Status != "提交中" || r.Outcome != tc.outcome {
				t.Fatalf("response=%s status=%q outcome=%q", raw, r.Status, r.Outcome)
			}
			if _, err := r.Submit(tc.response); err == nil {
				t.Fatal("duplicate approval response accepted")
			}
		})
	}

	for _, tc := range []struct {
		name     string
		persist  string
		response map[string]any
	}{
		{"session not offered", `"always"`, map[string]any{"action": "accept", "_meta": map[string]any{"persist": "session"}}},
		{"always not offered", `"session"`, map[string]any{"action": "accept", "_meta": map[string]any{"persist": "always"}}},
		{"unknown persist", `true`, map[string]any{"action": "accept", "_meta": map[string]any{"persist": true}}},
		{"unexpected content", `["session"]`, map[string]any{"action": "accept", "content": map[string]any{"extra": true}}},
		{"meta on decline", `["session"]`, map[string]any{"action": "decline", "_meta": map[string]any{"persist": "session"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := activeState()
			r := addMCPInteraction(&s, `"invalid"`, approvalParams(tc.persist))
			if _, err := r.Submit(tc.response); err == nil || r.Status != "待处理" {
				t.Fatalf("err=%v status=%q", err, r.Status)
			}
		})
	}
}

func TestMCPFormBuildsTypedContentFromDefaultsAndValidatesFields(t *testing.T) {
	schema := `{
		"type":"object",
		"properties":{
			"name":{"type":"string","title":"名称","default":"王五","minLength":2,"maxLength":20},
			"count":{"type":"integer","title":"数量","minimum":1,"maximum":5,"default":2},
			"enabled":{"type":"boolean","title":"启用","default":true},
			"environment":{"type":"string","title":"环境","oneOf":[{"const":"prod","title":"生产"},{"const":"test","title":"测试"}],"default":"prod"},
			"labels":{"type":"array","title":"标签","minItems":1,"maxItems":2,"items":{"anyOf":[{"const":"urgent","title":"紧急"},{"const":"internal","title":"内部"}]},"default":["internal"]},
			"email":{"type":"string","title":"邮箱","format":"email"},
			"note":{"type":"string","title":"备注"}
		},
		"required":["name","count","enabled","environment","labels"]
	}`
	params := `{"threadId":"thread","serverName":"tfs-mcp","mode":"form","message":"填写工单","requestedSchema":` + schema + `}`

	s := activeState()
	r := addMCPInteraction(&s, `"form"`, params)
	if !r.Active() {
		t.Fatal("turnless form was not active")
	}
	if r.Answers[0] != "王五" || r.Answers[1] != "2" || r.Answers[2] != "是" ||
		r.Answers[3] != "生产" || len(r.Selections["labels"]) != 1 || r.Selections["labels"][0] != "内部" {
		t.Fatalf("defaults not initialized: answers=%v selections=%v", r.Answers, r.Selections)
	}
	response, err := r.Submit(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(response)
	want := `{"action":"accept","content":{"count":2,"enabled":true,"environment":"prod","labels":["internal"],"name":"王五"}}`
	if string(raw) != want || r.Outcome != "回答已提交" {
		t.Fatalf("response=%s outcome=%q", raw, r.Outcome)
	}
	if len(r.Selections) != 0 || r.Status != "提交中" {
		t.Fatal("submitted form retained answers")
	}
	for _, answer := range r.Answers {
		if answer != "" {
			t.Fatal("submitted form retained answer values")
		}
	}

	for _, tc := range []struct {
		name, field, value, errorContains string
		reset                             func(*Interaction)
	}{
		{"required string", "name", "", "请填写", nil},
		{"string length", "name", "王", "at least", nil},
		{"email format", "email", "not-an-email", "email", nil},
		{"integer fraction", "count", "1.5", "integer", nil},
		{"integer maximum", "count", "9", "at most", nil},
		{"invalid enum", "environment", "staging", "选项", nil},
		{"required array", "labels", "", "请选择", func(r *Interaction) { r.Selections["labels"] = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := activeState()
			r := addMCPInteraction(&s, `"invalid-form"`, params)
			if tc.reset != nil {
				tc.reset(r)
			}
			if tc.field == "name" || tc.field == "count" || tc.field == "environment" || tc.field == "email" {
				for index, question := range r.Request.Questions {
					if question.ID == tc.field {
						r.Answers[index] = tc.value
					}
				}
			}
			if _, err := r.Submit(nil); err == nil || r.InvalidQuestion != tc.field ||
				r.Status != "待处理" || !strings.Contains(r.Error, tc.errorContains) {
				t.Fatalf("err=%v invalid=%q error=%q status=%q", err, r.InvalidQuestion, r.Error, r.Status)
			}
		})
	}
}

func TestMCPElicitationDeclineCancelAndURLActions(t *testing.T) {
	form := `{"threadId":"thread","serverName":"s","mode":"form","message":"confirm","requestedSchema":{"type":"object","properties":{}}}`
	for _, tc := range []struct {
		response map[string]any
		want     string
		outcome  string
	}{
		{map[string]any{"action": "decline"}, `{"action":"decline"}`, "已拒绝请求"},
		{map[string]any{"action": "cancel"}, `{"action":"cancel"}`, "已取消请求"},
	} {
		s := activeState()
		r := addMCPInteraction(&s, `"decision"`, form)
		response, err := r.Submit(tc.response)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(response)
		if string(raw) != tc.want || r.Outcome != tc.outcome {
			t.Fatalf("response=%s outcome=%q", raw, r.Outcome)
		}
	}

	urlParams := `{"threadId":"thread","serverName":"remote","mode":"url","message":"open browser","url":"https://example.test/auth","elicitationId":"e-1"}`
	for _, tc := range []struct {
		response map[string]any
		want     string
		outcome  string
	}{
		{map[string]any{"action": "accept"}, `{"action":"accept"}`, "已完成链接流程"},
		{map[string]any{"action": "decline"}, `{"action":"decline"}`, "已拒绝请求"},
		{map[string]any{"action": "cancel"}, `{"action":"cancel"}`, "已取消请求"},
	} {
		s := activeState()
		r := addMCPInteraction(&s, `"url"`, urlParams)
		if _, err := r.Submit(nil); err == nil {
			t.Fatal("URL elicitation accepted empty implicit submission")
		}
		response, err := r.Submit(tc.response)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(response)
		if string(raw) != tc.want || r.Outcome != tc.outcome {
			t.Fatalf("response=%s outcome=%q", raw, r.Outcome)
		}
	}
}

func TestMCPFormRejectsBypassingValidatedSubmission(t *testing.T) {
	s := activeState()
	params := `{"threadId":"thread","serverName":"s","mode":"form","message":"fill","requestedSchema":{"type":"object","properties":{"required":{"type":"string"}},"required":["required"]}}`
	r := addMCPInteraction(&s, `"bypass"`, params)
	if _, err := r.Submit(map[string]any{"action": "accept", "content": map[string]any{"required": "x"}}); err == nil {
		t.Fatal("explicit content bypassed schema validation")
	}
	if r.Status != "待处理" {
		t.Fatal(r.Status)
	}
}

func TestStandaloneMCPInteractionSurvivesUnrelatedTurnCompletion(t *testing.T) {
	s := New("/tmp")
	s.ThreadID = "thread"
	params := `{"threadId":"thread","serverName":"remote","mode":"form","message":"confirm","requestedSchema":{"type":"object","properties":{}}}`
	r := addMCPInteraction(&s, `"standalone"`, params)
	if !r.Active() || len(s.PendingInteractions()) != 1 {
		t.Fatalf("standalone interaction was not active: %+v", r)
	}
	s.Apply(codex.Event{Method: "turn/started", Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"inProgress"}}`)})
	s.Apply(codex.Event{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`)})
	if !r.Active() || len(s.PendingInteractions()) != 1 {
		t.Fatalf("unrelated turn completion expired standalone elicitation: %+v", r)
	}
	if _, err := r.Submit(nil); err != nil {
		t.Fatal(err)
	}
	s.Apply(codex.Event{Method: "serverRequest/resolved", Params: json.RawMessage(`{"threadId":"thread","requestId":"standalone"}`)})
	if r.Status != "已解决" {
		t.Fatal(r.Status)
	}
}

func TestMCPNumberValidationAndOutputRemainExactBeyondFloatPrecision(t *testing.T) {
	params := `{
		"threadId":"thread","serverName":"remote","mode":"form","message":"reference",
		"requestedSchema":{
			"type":"object",
			"properties":{
				"reference":{"type":"integer","minimum":9007199254740993,"maximum":9007199254740993,"default":9007199254740993}
			},
			"required":["reference"]
		}
	}`
	s := activeState()
	r := addMCPInteraction(&s, `"exact"`, params)
	if r.Answers[0] != "9007199254740993" {
		t.Fatal(r.Answers)
	}
	response, err := r.Submit(nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(response)
	if string(raw) != `{"action":"accept","content":{"reference":9007199254740993}}` {
		t.Fatal(string(raw))
	}

	s = activeState()
	r = addMCPInteraction(&s, `"rounded"`, params)
	r.Answers[0] = "9007199254740992"
	if _, err := r.Submit(nil); err == nil || r.InvalidQuestion != "reference" {
		t.Fatalf("rounded boundary accepted: err=%v invalid=%q", err, r.InvalidQuestion)
	}
}

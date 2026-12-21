package agent

import (
	"encoding/json"
	"testing"
)

func TestDecodeMCPFormElicitationPreservesOrderedFieldsAndConstraints(t *testing.T) {
	raw := json.RawMessage(`{
		"threadId": "thread",
		"turnId": null,
		"serverName": "tfs-mcp",
		"mode": "form",
		"message": "请填写工单信息",
		"requestedSchema": {
			"type": "object",
			"properties": {
				"name": {
					"type": "string", "title": "名称", "description": "项目名",
					"default": "alpha", "minLength": 2, "maxLength": 20
				},
				"count": {
					"type": "integer", "minimum": 1, "maximum": 5, "default": 2
				},
				"enabled": {
					"type": "boolean", "default": true
				},
				"environment": {
					"type": "string", "title": "环境",
					"oneOf": [
						{"const": "prod", "title": "生产"},
						{"const": "test", "title": "测试"}
					],
					"default": "prod"
				},
				"labels": {
					"type": "array", "minItems": 1, "maxItems": 2,
					"items": {
						"anyOf": [
							{"const": "urgent", "title": "紧急"},
							{"const": "internal", "title": "内部"}
						]
					},
					"default": ["internal"]
				},
				"email": {
					"type": "string", "description": "接收邮箱", "format": "email"
				}
			},
			"required": ["name", "environment"]
		}
	}`)
	request, err := DecodeInteraction(Event{
		ID: json.RawMessage(`"server-request-1"`), Method: InteractionMCPElicitation, Params: raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	if request.ThreadID != "thread" || request.TurnID != "" || request.ItemID != "" ||
		request.ServerName != "tfs-mcp" || request.Mode != ElicitationForm || request.Message != "请填写工单信息" {
		t.Fatalf("decoded request = %+v", request)
	}
	wantOrder := []string{"name", "count", "enabled", "environment", "labels", "email"}
	if len(request.Questions) != len(wantOrder) {
		t.Fatalf("questions = %+v", request.Questions)
	}
	for index, id := range wantOrder {
		if request.Questions[index].ID != id {
			t.Fatalf("question order = %+v", request.Questions)
		}
	}
	name := request.Questions[0]
	if name.Header != "名称" || name.Question != "项目名" || !name.Required ||
		name.MinLength == nil || *name.MinLength != 2 || name.MaxLength == nil || *name.MaxLength != 20 ||
		string(name.Default) != `"alpha"` {
		t.Fatalf("name field = %+v", name)
	}
	count := request.Questions[1]
	if count.Required || count.Minimum == nil || count.Minimum.String() != "1" ||
		count.Maximum == nil || count.Maximum.String() != "5" {
		t.Fatalf("count field = %+v", count)
	}
	enabled := request.Questions[2]
	if enabled.Type != "boolean" || len(enabled.Options) != 2 ||
		enabled.Options[0].Label != "是" || string(enabled.Options[0].Value) != "true" {
		t.Fatalf("boolean field = %+v", enabled)
	}
	environment := request.Questions[3]
	if !environment.Required || len(environment.Options) != 2 ||
		environment.Options[0].Label != "生产" || string(environment.Options[0].Value) != `"prod"` {
		t.Fatalf("enum field = %+v", environment)
	}
	labels := request.Questions[4]
	if !labels.MultiSelect || labels.MinItems == nil || *labels.MinItems != 1 ||
		labels.MaxItems == nil || *labels.MaxItems != 2 || len(labels.Options) != 2 ||
		labels.Options[1].Label != "内部" || string(labels.Options[1].Value) != `"internal"` {
		t.Fatalf("array field = %+v", labels)
	}
	email := request.Questions[5]
	if email.Format != "email" || email.Header != "email" || email.Required {
		t.Fatalf("email field = %+v", email)
	}
}

func TestDecodeMCPURLElicitationAndApprovalMetadata(t *testing.T) {
	urlRequest, err := DecodeInteraction(Event{
		ID: json.RawMessage(`7`), Method: InteractionMCPElicitation,
		Params: json.RawMessage(`{
			"threadId": "thread", "serverName": "remote", "mode": "url",
			"message": "请在浏览器完成授权", "url": "https://example.test/connect",
			"elicitationId": "connect-123"
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if urlRequest.Mode != ElicitationURL || urlRequest.URL != "https://example.test/connect" ||
		urlRequest.ElicitationID != "connect-123" || len(urlRequest.Questions) != 0 {
		t.Fatalf("url request = %+v", urlRequest)
	}

	approvalRequest, err := DecodeInteraction(Event{
		ID: json.RawMessage(`"approval"`), Method: InteractionMCPElicitation,
		Params: json.RawMessage(`{
			"threadId": "thread", "serverName": "tfs-mcp", "mode": "form", "message": "Allow tool?",
			"requestedSchema": {"type":"object","properties":{}},
			"_meta": {
				"codex_approval_kind": "mcp_tool_call",
				"tool_name": "tfs_get_workitem",
				"tool_title": "读取工作项",
				"tool_description": "按 ID 读取 TFS 工作项",
				"tool_params": {"id": 1701585},
				"tool_params_display": [
					{"name":"id","display_name":"工作项 ID","value":1701585}
				],
				"persist": ["session", "always"]
			}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	approval, ok := approvalRequest.MCPApproval()
	if !ok || approval.ToolName != "tfs_get_workitem" || approval.ToolTitle != "读取工作项" ||
		approval.ToolDescription != "按 ID 读取 TFS 工作项" ||
		!approval.AllowsSession || !approval.AllowsAlways || len(approval.Params) != 1 ||
		approval.Params[0].DisplayName != "工作项 ID" || string(approval.Params[0].Value) != "1701585" ||
		string(approval.ToolParams) != `{"id": 1701585}` {
		t.Fatalf("approval = %+v, ok=%v", approval, ok)
	}

	withoutMeta := approvalRequest
	withoutMeta.Meta = nil
	if _, ok := withoutMeta.MCPApproval(); ok {
		t.Fatal("ordinary elicitation was treated as privileged approval")
	}
}

func TestRejectMalformedMCPElicitations(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params string
	}{
		{"missing thread", `{"serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{}}}`},
		{"missing server", `{"threadId":"thread","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{}}}`},
		{"missing message", `{"threadId":"thread","serverName":"s","mode":"form","requestedSchema":{"type":"object","properties":{}}}`},
		{"null meta", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{}},"_meta":[]}`},
		{"unsupported mode", `{"threadId":"thread","serverName":"s","mode":"openai/form","message":"m","requestedSchema":{}}`},
		{"missing schema", `{"threadId":"thread","serverName":"s","mode":"form","message":"m"}`},
		{"schema array", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":[]}`},
		{"schema type", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"array","properties":{}}}`},
		{"schema properties", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object"}}`},
		{"object property", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{"nested":{"type":"object"}}}}`},
		{"unknown format", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{"email":{"type":"string","format":"hostname"}}}}`},
		{"undefined required", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{},"required":["missing"]}}`},
		{"unsupported array", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{"tags":{"type":"array","items":{"type":"number"}}}}}`},
		{"default out of range", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{"count":{"type":"integer","minimum":2,"default":1}}}}`},
		{"default wrong enum", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","enum":["a","b"],"default":"c"}}}}`},
		{"duplicate option titles", `{"threadId":"thread","serverName":"s","mode":"form","message":"m","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","enum":["a","b"],"enumNames":["相同","相同"]}}}}`},
		{"url missing", `{"threadId":"thread","serverName":"s","mode":"url","message":"m"}`},
		{"url missing id", `{"threadId":"thread","serverName":"s","mode":"url","message":"m","url":"https://example.test"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DecodeInteraction(Event{
				ID: json.RawMessage(`1`), Method: InteractionMCPElicitation, Params: json.RawMessage(tc.params),
			}); err == nil {
				t.Fatal("malformed elicitation accepted")
			}
		})
	}
}

func TestDecodeMCPExactNumberBoundsAndDefault(t *testing.T) {
	request, err := DecodeInteraction(Event{
		ID: json.RawMessage(`1`), Method: InteractionMCPElicitation,
		Params: json.RawMessage(`{
			"threadId":"thread","serverName":"s","mode":"form","message":"m",
			"requestedSchema":{
				"type":"object",
				"properties":{
					"reference":{
						"type":"integer","minimum":9007199254740993,
						"maximum":9007199254740993,"default":9007199254740993
					}
				}
			}
		}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	reference := request.Questions[0]
	if reference.Minimum == nil || reference.Minimum.String() != "9007199254740993" ||
		reference.Maximum == nil || reference.Maximum.String() != "9007199254740993" ||
		string(reference.Default) != "9007199254740993" {
		t.Fatalf("exact bounds lost: %+v", reference)
	}
}

func TestMCPStringAndNumberValidation(t *testing.T) {
	minimum, maximum := json.Number("1"), json.Number("3")
	minLength, maxLength := 6, 20
	question := Question{
		Type: "string", MinLength: &minLength, MaxLength: &maxLength, Format: "email",
	}
	if question.ValidateString("a@b.test") != nil {
		t.Fatal("valid email rejected")
	}
	for _, invalid := range []string{"a@", "a@b.test ", "a"} {
		if question.ValidateString(invalid) == nil {
			t.Fatalf("invalid email %q accepted", invalid)
		}
	}
	number := Question{Type: "integer", Minimum: &minimum, Maximum: &maximum}
	for _, invalid := range []json.Number{"0", "4", "1.5"} {
		if number.ValidateNumber(invalid) == nil {
			t.Fatalf("invalid number %v accepted", invalid)
		}
	}
	if number.ValidateNumber("2") != nil {
		t.Fatal("valid integer rejected")
	}
	reference := json.Number("9007199254740993")
	exact := Question{Type: "integer", Minimum: &reference, Maximum: &reference}
	if exact.ValidateNumber("9007199254740993") != nil {
		t.Fatal("exact integer rejected")
	}
	if exact.ValidateNumber("9007199254740992") == nil {
		t.Fatal("rounded integer bypassed exact range")
	}
}

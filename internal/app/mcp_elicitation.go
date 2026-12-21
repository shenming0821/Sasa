package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
)

func (r *Interaction) initMCPDefaults() {
	if r.Request.Mode != agent.ElicitationForm {
		return
	}
	for index, question := range r.Request.Questions {
		if len(question.Default) == 0 {
			continue
		}
		if question.Type == "array" {
			var values []string
			if json.Unmarshal(question.Default, &values) != nil {
				continue
			}
			for _, value := range values {
				if option, ok := mcpOptionByValue(question, rawJSONString(value)); ok {
					if r.Selections == nil {
						r.Selections = make(map[string][]string)
					}
					r.Selections[question.ID] = append(r.Selections[question.ID], option.Label)
				}
			}
			continue
		}
		if option, ok := mcpOptionByValue(question, question.Default); ok {
			r.Answers[index] = option.Label
			continue
		}
		switch question.Type {
		case "string":
			var value string
			if json.Unmarshal(question.Default, &value) == nil {
				r.Answers[index] = value
			}
		case "number", "integer":
			var value json.Number
			if json.Unmarshal(question.Default, &value) == nil {
				r.Answers[index] = value.String()
			}
		}
	}
}

func rawJSONString(value string) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

func mcpOptionByValue(question agent.Question, value json.RawMessage) (agent.Option, bool) {
	for _, option := range question.Options {
		if jsonValuesEqual(option.Value, value) {
			return option, true
		}
	}
	return agent.Option{}, false
}

func jsonValuesEqual(left, right json.RawMessage) bool {
	var a, b any
	if json.Unmarshal(left, &a) != nil || json.Unmarshal(right, &b) != nil {
		return false
	}
	return reflect.DeepEqual(a, b)
}

type mcpElicitationResponse struct {
	Action  string          `json:"action"`
	Content json.RawMessage `json:"content,omitempty"`
	Meta    json.RawMessage `json:"_meta,omitempty"`
}

func (r *Interaction) submitMCPElicitation(result any) (any, error) {
	approval, isApproval := r.Request.MCPApproval()
	var action, persist string
	var content map[string]any
	if result == nil {
		if r.Request.Mode != agent.ElicitationForm {
			return nil, errors.New("当前交互需要明确选择响应")
		}
		action = "accept"
		if isApproval {
			content = map[string]any{}
		} else {
			var err error
			content, err = r.mcpFormContent()
			if err != nil {
				return nil, err
			}
		}
	} else {
		var err error
		action, persist, err = r.validateMCPResult(result, approval, isApproval)
		if err != nil {
			return nil, err
		}
		if action == "accept" && isApproval {
			content = map[string]any{}
		}
	}
	response := map[string]any{"action": action}
	if action == "accept" && r.Request.Mode == agent.ElicitationForm {
		response["content"] = content
	}
	if isApproval {
		switch {
		case action == "accept" && persist != "":
			response["_meta"] = map[string]any{"persist": persist}
		case action == "cancel":
			response["_meta"] = map[string]any{"codex_approval_cancellation_reason": "user"}
		}
	}
	r.Outcome = mcpElicitationOutcome(r.Request, isApproval, action, persist)
	r.Status, r.Error = "提交中", ""
	r.InvalidQuestion, r.FocusInvalid = "", false
	clear(r.Answers)
	clear(r.Selections)
	r.Feedback = ""
	return response, nil
}

func (r *Interaction) validateMCPResult(result any, approval agent.MCPApproval, isApproval bool) (string, string, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return "", "", errors.New("无效的交互响应")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var response mcpElicitationResponse
	if err := decoder.Decode(&response); err != nil {
		return "", "", errors.New("无效的交互响应")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return "", "", errors.New("无效的交互响应")
	}
	if response.Action != "accept" && response.Action != "decline" && response.Action != "cancel" {
		return "", "", errors.New("响应不在当前允许选项中")
	}
	if len(response.Content) > 0 && string(response.Content) != "null" {
		if !isApproval || !rawObjectEmpty(response.Content) || response.Action != "accept" {
			return "", "", errors.New("无效的交互响应内容")
		}
	}
	persist := ""
	if len(response.Meta) > 0 && string(response.Meta) != "null" {
		if !isApproval || response.Action != "accept" {
			return "", "", errors.New("无效的交互响应元数据")
		}
		var meta map[string]json.RawMessage
		if json.Unmarshal(response.Meta, &meta) != nil || meta == nil {
			return "", "", errors.New("无效的交互响应元数据")
		}
		for key := range meta {
			if key != "persist" {
				return "", "", errors.New("无效的交互响应元数据")
			}
		}
		if rawPersist, ok := meta["persist"]; ok {
			if json.Unmarshal(rawPersist, &persist) != nil {
				return "", "", errors.New("无效的持久授权范围")
			}
			if persist == "session" && !approval.AllowsSession ||
				persist == "always" && !approval.AllowsAlways ||
				persist != "session" && persist != "always" {
				return "", "", errors.New("当前请求不允许该持久授权范围")
			}
		}
	}
	if !isApproval && r.Request.Mode == agent.ElicitationForm && response.Action == "accept" {
		return "", "", errors.New("请提交表单回答")
	}
	return response.Action, persist, nil
}

func rawObjectEmpty(raw json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil && len(object) == 0
}

func (r *Interaction) mcpFormContent() (map[string]any, error) {
	content := map[string]any{}
	for index, question := range r.Request.Questions {
		if question.MultiSelect {
			selected := r.Selections[question.ID]
			if len(selected) == 0 {
				if question.Required {
					return nil, r.invalidMCPAnswer(question, "请选择："+question.Header)
				}
				continue
			}
			if question.MinItems != nil && len(selected) < *question.MinItems {
				return nil, r.invalidMCPAnswer(question, fmt.Sprintf("%s：至少选择 %d 项", question.Header, *question.MinItems))
			}
			if question.MaxItems != nil && len(selected) > *question.MaxItems {
				return nil, r.invalidMCPAnswer(question, fmt.Sprintf("%s：最多选择 %d 项", question.Header, *question.MaxItems))
			}
			values := make([]any, 0, len(selected))
			seen := map[string]bool{}
			for _, label := range selected {
				option, ok := mcpOptionByLabel(question, label)
				if !ok {
					return nil, r.invalidMCPAnswer(question, "请从选项中选择："+question.Header)
				}
				value, err := optionJSONValue(option)
				if err != nil {
					return nil, r.invalidMCPAnswer(question, "选项无效："+question.Header)
				}
				key := string(option.Value)
				if seen[key] {
					continue
				}
				seen[key] = true
				values = append(values, value)
			}
			content[question.ID] = values
			continue
		}
		answer := r.Answers[index]
		if len(question.Options) > 0 {
			if answer == "" {
				if question.Required {
					return nil, r.invalidMCPAnswer(question, "请选择："+question.Header)
				}
				continue
			}
			option, ok := mcpOptionByLabel(question, answer)
			if !ok {
				return nil, r.invalidMCPAnswer(question, "请从选项中选择："+question.Header)
			}
			value, err := optionJSONValue(option)
			if err != nil {
				return nil, r.invalidMCPAnswer(question, "选项无效："+question.Header)
			}
			content[question.ID] = value
			continue
		}
		if answer == "" {
			if question.Required {
				label := "请填写：" + question.Header
				if question.Type == "number" || question.Type == "integer" {
					label = "请输入数字：" + question.Header
				}
				return nil, r.invalidMCPAnswer(question, label)
			}
			continue
		}
		switch question.Type {
		case "string":
			if err := question.ValidateString(answer); err != nil {
				return nil, r.invalidMCPAnswer(question, question.Header+"："+err.Error())
			}
			content[question.ID] = answer
		case "number", "integer":
			number, err := parseJSONNumber(answer)
			if err != nil {
				return nil, r.invalidMCPAnswer(question, "请输入有效数字："+question.Header)
			}
			if err := question.ValidateNumber(number); err != nil {
				return nil, r.invalidMCPAnswer(question, question.Header+"："+err.Error())
			}
			content[question.ID] = number
		default:
			return nil, r.invalidMCPAnswer(question, "暂不支持该字段类型："+question.Header)
		}
	}
	return content, nil
}

func (r *Interaction) invalidMCPAnswer(question agent.Question, message string) error {
	r.Error = message
	r.InvalidQuestion, r.FocusInvalid = question.ID, true
	return errors.New(message)
}

func mcpOptionByLabel(question agent.Question, label string) (agent.Option, bool) {
	for _, option := range question.Options {
		if option.Label == label {
			return option, true
		}
	}
	return agent.Option{}, false
}

func optionJSONValue(option agent.Option) (any, error) {
	if len(option.Value) == 0 {
		return option.Label, nil
	}
	var value any
	if err := json.Unmarshal(option.Value, &value); err != nil {
		return nil, err
	}
	return value, nil
}

func parseJSONNumber(text string) (json.Number, error) {
	trimmed := strings.TrimSpace(text)
	decoder := json.NewDecoder(strings.NewReader(trimmed))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return "", err
	}
	number, ok := decoded.(json.Number)
	if !ok {
		return "", errors.New("not a JSON number")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return "", errors.New("trailing data")
	}
	return number, nil
}

func mcpElicitationOutcome(request agent.Interaction, isApproval bool, action, persist string) string {
	if isApproval {
		switch action {
		case "accept":
			switch persist {
			case "session":
				return "已允许本会话调用"
			case "always":
				return "已允许，并请求保存持久规则"
			default:
				return "已允许本次调用"
			}
		case "decline":
			return "已拒绝本次调用，任务可继续"
		case "cancel":
			return "已拒绝并停止当前任务"
		}
	}
	switch action {
	case "accept":
		if request.Mode == agent.ElicitationURL {
			return "已完成链接流程"
		}
		return "回答已提交"
	case "decline":
		return "已拒绝请求"
	case "cancel":
		return "已取消请求"
	default:
		return ""
	}
}

package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	InteractionMCPElicitation = "mcpServer/elicitation/request"
	ElicitationForm           = "form"
	ElicitationURL            = "url"
)

type MCPApproval struct {
	ToolName        string
	ToolTitle       string
	ToolDescription string
	ToolParams      json.RawMessage
	Params          []MCPApprovalParam
	AllowsSession   bool
	AllowsAlways    bool
}

type MCPApprovalParam struct {
	Name        string
	DisplayName string
	Value       json.RawMessage
}

func (r Interaction) MCPApproval() (MCPApproval, bool) {
	var out MCPApproval
	if r.Method != InteractionMCPElicitation || r.Mode != ElicitationForm || len(r.Meta) == 0 {
		return out, false
	}
	var meta struct {
		Kind            string          `json:"codex_approval_kind"`
		ToolName        string          `json:"tool_name"`
		ToolTitle       string          `json:"tool_title"`
		ToolDescription string          `json:"tool_description"`
		ToolParams      json.RawMessage `json:"tool_params"`
		Display         json.RawMessage `json:"tool_params_display"`
		Persist         json.RawMessage `json:"persist"`
	}
	if json.Unmarshal(r.Meta, &meta) != nil || meta.Kind != "mcp_tool_call" {
		return out, false
	}
	out.ToolName = meta.ToolName
	if out.ToolName == "" {
		out.ToolName = r.ServerName
	}
	out.ToolTitle = meta.ToolTitle
	out.ToolDescription = meta.ToolDescription
	out.ToolParams = meta.ToolParams
	var display []struct {
		Name        string          `json:"name"`
		DisplayName string          `json:"display_name"`
		Value       json.RawMessage `json:"value"`
	}
	if len(meta.Display) > 0 && string(meta.Display) != "null" && json.Unmarshal(meta.Display, &display) == nil {
		for _, item := range display {
			name := item.DisplayName
			if name == "" {
				name = item.Name
			}
			out.Params = append(out.Params, MCPApprovalParam{Name: item.Name, DisplayName: name, Value: item.Value})
		}
	}
	for _, persist := range decodePersist(meta.Persist) {
		switch persist {
		case "session":
			out.AllowsSession = true
		case "always":
			out.AllowsAlways = true
		}
	}
	return out, true
}

func decodePersist(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		return []string{one}
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		return many
	}
	return nil
}

func decodeElicitation(r *Interaction, params json.RawMessage) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(params, &fields) != nil || fields == nil {
		return fmt.Errorf("elicitation params must be an object")
	}
	if _, ok := fields["message"]; !ok {
		return fmt.Errorf("elicitation lacks message")
	}
	var message string
	if json.Unmarshal(fields["message"], &message) != nil {
		return fmt.Errorf("elicitation message must be a string")
	}
	if len(r.Meta) > 0 && string(r.Meta) != "null" {
		var object map[string]json.RawMessage
		if json.Unmarshal(r.Meta, &object) != nil || object == nil {
			return fmt.Errorf("elicitation _meta must be an object")
		}
	}
	switch r.Mode {
	case ElicitationForm:
		questions, err := decodeElicitationSchema(r.RequestedSchema)
		if err != nil {
			return err
		}
		r.Questions = questions
	case ElicitationURL:
		if r.URL == "" {
			return fmt.Errorf("url elicitation lacks url")
		}
		if r.ElicitationID == "" {
			return fmt.Errorf("url elicitation lacks elicitationId")
		}
	default:
		return fmt.Errorf("unsupported elicitation mode %q", r.Mode)
	}
	return nil
}

type jsonField struct {
	name string
	raw  json.RawMessage
}

func orderedFields(raw json.RawMessage) ([]jsonField, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("expected object")
	}
	var fields []jsonField
	seen := map[string]bool{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("expected object property")
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate object property %q", name)
		}
		seen[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields = append(fields, jsonField{name: name, raw: value})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, fmt.Errorf("trailing object data")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		return nil, fmt.Errorf("trailing data")
	}
	return fields, nil
}

func fieldMap(fields []jsonField) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		out[field.name] = field.raw
	}
	return out
}

func decodeElicitationSchema(raw json.RawMessage) ([]Question, error) {
	fields, err := orderedFields(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid requestedSchema: %w", err)
	}
	root := fieldMap(fields)
	var schemaType string
	if json.Unmarshal(root["type"], &schemaType) != nil || schemaType != "object" {
		return nil, fmt.Errorf("requestedSchema must have type object")
	}
	propertiesRaw, ok := root["properties"]
	if !ok {
		return nil, fmt.Errorf("requestedSchema lacks properties")
	}
	properties, err := orderedFields(propertiesRaw)
	if err != nil {
		return nil, fmt.Errorf("requestedSchema properties: %w", err)
	}
	required := map[string]bool{}
	if rawRequired, ok := root["required"]; ok && string(rawRequired) != "null" {
		var names []string
		if json.Unmarshal(rawRequired, &names) != nil {
			return nil, fmt.Errorf("requestedSchema required must be a string array")
		}
		for _, name := range names {
			if name == "" || required[name] {
				return nil, fmt.Errorf("invalid or duplicate required property %q", name)
			}
			required[name] = true
		}
	}
	questions := make([]Question, 0, len(properties))
	seen := map[string]bool{}
	for _, property := range properties {
		if property.name == "" || seen[property.name] {
			return nil, fmt.Errorf("invalid or duplicate property name %q", property.name)
		}
		seen[property.name] = true
		question, err := decodeElicitationField(property.name, property.raw)
		if err != nil {
			return nil, fmt.Errorf("property %q: %w", property.name, err)
		}
		question.Required = required[property.name]
		if err := validateDefault(question); err != nil {
			return nil, fmt.Errorf("property %q default: %w", property.name, err)
		}
		questions = append(questions, question)
	}
	for name := range required {
		if !seen[name] {
			return nil, fmt.Errorf("required property %q is not defined", name)
		}
	}
	return questions, nil
}

func decodeElicitationField(name string, raw json.RawMessage) (Question, error) {
	fields, err := orderedFields(raw)
	if err != nil {
		return Question{}, fmt.Errorf("schema must be an object")
	}
	object := fieldMap(fields)
	question := Question{ID: name}
	var fieldType string
	if json.Unmarshal(object["type"], &fieldType) != nil {
		return question, fmt.Errorf("lacks a primitive type")
	}
	var title *string
	if err := optionalText(object, "title", &title); err != nil {
		return question, err
	}
	if title != nil && strings.TrimSpace(*title) != "" {
		question.Header = strings.TrimSpace(*title)
	} else {
		question.Header = name
	}
	var description *string
	if err := optionalText(object, "description", &description); err != nil {
		return question, err
	}
	if description != nil {
		question.Question = strings.TrimSpace(*description)
	}
	if rawDefault, ok := object["default"]; ok && string(rawDefault) != "null" {
		question.Default = append(json.RawMessage(nil), rawDefault...)
	}
	question.Type = fieldType
	switch fieldType {
	case "string":
		if options, found, err := decodeEnum(object, ""); err != nil {
			return question, err
		} else if found {
			question.Options = options
			return question, nil
		}
		if err := decodeTextConstraints(object, &question); err != nil {
			return question, err
		}
	case "number", "integer":
		if err := optionalNumber(object, "minimum", &question.Minimum); err != nil {
			return question, err
		}
		if err := optionalNumber(object, "maximum", &question.Maximum); err != nil {
			return question, err
		}
		if question.Minimum != nil && question.Maximum != nil {
			minimum, _ := numberRat(*question.Minimum)
			maximum, _ := numberRat(*question.Maximum)
			if minimum.Cmp(maximum) > 0 {
				return question, fmt.Errorf("minimum exceeds maximum")
			}
		}
	case "boolean":
		question.Options = []Option{
			{Label: "是", Value: json.RawMessage(`true`)},
			{Label: "否", Value: json.RawMessage(`false`)},
		}
	case "array":
		question.MultiSelect = true
		itemsRaw, ok := object["items"]
		if !ok {
			return question, fmt.Errorf("array schema lacks items")
		}
		var items map[string]json.RawMessage
		if json.Unmarshal(itemsRaw, &items) != nil || items == nil {
			return question, fmt.Errorf("array items must be an object")
		}
		options, found, err := decodeEnum(items, "items")
		if err != nil {
			return question, err
		}
		if !found || len(options) == 0 {
			return question, fmt.Errorf("array items must define enum values")
		}
		question.Options = options
		if err := optionalCount(object, "minItems", &question.MinItems); err != nil {
			return question, err
		}
		if err := optionalCount(object, "maxItems", &question.MaxItems); err != nil {
			return question, err
		}
		if question.MinItems != nil && question.MaxItems != nil && *question.MinItems > *question.MaxItems {
			return question, fmt.Errorf("minItems exceeds maxItems")
		}
	default:
		return question, fmt.Errorf("unsupported schema type %q", fieldType)
	}
	return question, nil
}

func optionalText(object map[string]json.RawMessage, key string, out **string) error {
	raw, ok := object[key]
	if !ok || string(raw) == "null" {
		return nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return fmt.Errorf("%s must be a string", key)
	}
	*out = &value
	return nil
}

func optionalNumber(object map[string]json.RawMessage, key string, out **json.Number) error {
	raw, ok := object[key]
	if !ok || string(raw) == "null" {
		return nil
	}
	value, err := decodeJSONNumber(raw)
	if err != nil {
		return fmt.Errorf("%s must be a finite number", key)
	}
	if _, ok := numberRat(value); !ok {
		return fmt.Errorf("%s must be a finite number", key)
	}
	*out = &value
	return nil
}

func optionalCount(object map[string]json.RawMessage, key string, out **int) error {
	raw, ok := object[key]
	if !ok || string(raw) == "null" {
		return nil
	}
	var value float64
	maxInt := int(^uint(0) >> 1)
	if json.Unmarshal(raw, &value) != nil || math.IsNaN(value) || math.IsInf(value, 0) ||
		value < 0 || math.Trunc(value) != value || value >= float64(maxInt) {
		return fmt.Errorf("%s must be a nonnegative integer", key)
	}
	integer := int(value)
	*out = &integer
	return nil
}

func decodeTextConstraints(object map[string]json.RawMessage, question *Question) error {
	if rawFormat, ok := object["format"]; ok && string(rawFormat) != "null" {
		if json.Unmarshal(rawFormat, &question.Format) != nil {
			return fmt.Errorf("format must be a string")
		}
		switch question.Format {
		case "email", "uri", "date", "date-time":
		default:
			return fmt.Errorf("unsupported string format %q", question.Format)
		}
	}
	if err := optionalCount(object, "minLength", &question.MinLength); err != nil {
		return err
	}
	if err := optionalCount(object, "maxLength", &question.MaxLength); err != nil {
		return err
	}
	if question.MinLength != nil && question.MaxLength != nil && *question.MinLength > *question.MaxLength {
		return fmt.Errorf("minLength exceeds maxLength")
	}
	return nil
}

func decodeEnum(object map[string]json.RawMessage, context string) ([]Option, bool, error) {
	enumRaw, hasEnum := object["enum"]
	hasEnum = hasEnum && string(enumRaw) != "null"
	oneOfRaw, hasOneOf := object["oneOf"]
	hasOneOf = hasOneOf && string(oneOfRaw) != "null"
	anyOfRaw, hasAnyOf := object["anyOf"]
	hasAnyOf = hasAnyOf && string(anyOfRaw) != "null"
	if hasEnum && (hasOneOf || hasAnyOf) {
		return nil, false, fmt.Errorf("enum and const options cannot both be present")
	}
	if hasOneOf && hasAnyOf {
		return nil, false, fmt.Errorf("oneOf and anyOf cannot both be present")
	}
	if hasEnum {
		var values []string
		if json.Unmarshal(enumRaw, &values) != nil || len(values) == 0 {
			return nil, false, fmt.Errorf("enum must be a nonempty string array")
		}
		var names []string
		if rawNames, ok := object["enumNames"]; ok && string(rawNames) != "null" {
			if json.Unmarshal(rawNames, &names) != nil || len(names) != len(values) {
				return nil, false, fmt.Errorf("enumNames must match enum length")
			}
		}
		if context == "items" {
			var itemType string
			if json.Unmarshal(object["type"], &itemType) != nil || itemType != "string" {
				return nil, false, fmt.Errorf("array items must be strings")
			}
		}
		options := make([]Option, 0, len(values))
		for index, value := range values {
			label := value
			if index < len(names) && names[index] != "" {
				label = names[index]
			}
			options = append(options, Option{Label: label, Value: rawJSONString(value)})
		}
		return uniqueOptionLabels(options)
	}
	if hasOneOf || hasAnyOf {
		var raw []json.RawMessage
		if hasOneOf {
			if err := json.Unmarshal(oneOfRaw, &raw); err != nil {
				return nil, false, fmt.Errorf("oneOf must be an array")
			}
		} else if err := json.Unmarshal(anyOfRaw, &raw); err != nil {
			return nil, false, fmt.Errorf("anyOf must be an array")
		}
		if len(raw) == 0 {
			return nil, false, fmt.Errorf("enum options must be nonempty")
		}
		options := make([]Option, 0, len(raw))
		seen := map[string]bool{}
		for _, item := range raw {
			var option struct {
				Const *string `json:"const"`
				Title string  `json:"title"`
			}
			if json.Unmarshal(item, &option) != nil || option.Const == nil {
				return nil, false, fmt.Errorf("each enum option needs a string const")
			}
			if seen[*option.Const] {
				return nil, false, fmt.Errorf("duplicate enum const %q", *option.Const)
			}
			seen[*option.Const] = true
			label := option.Title
			if strings.TrimSpace(label) == "" {
				label = *option.Const
			}
			options = append(options, Option{Label: label, Value: rawJSONString(*option.Const)})
		}
		return uniqueOptionLabels(options)
	}
	return nil, false, nil
}

func uniqueOptionLabels(options []Option) ([]Option, bool, error) {
	seen := map[string]bool{}
	for index := range options {
		label := options[index].Label
		if label == "" {
			label = "（空）"
			options[index].Label = label
		}
		if seen[label] {
			return nil, false, fmt.Errorf("duplicate option title %q", label)
		}
		seen[label] = true
	}
	return options, true, nil
}

func rawJSONString(value string) json.RawMessage {
	raw, _ := json.Marshal(value)
	return raw
}

func validateDefault(question Question) error {
	if len(question.Default) == 0 {
		return nil
	}
	switch question.Type {
	case "string":
		var value string
		if json.Unmarshal(question.Default, &value) != nil {
			return fmt.Errorf("must be a string")
		}
		if len(question.Options) > 0 {
			if _, ok := optionByValue(question.Options, question.Default); !ok {
				return fmt.Errorf("is not an allowed option")
			}
			return nil
		}
		return question.ValidateString(value)
	case "number", "integer":
		value, err := decodeJSONNumber(question.Default)
		if err != nil {
			return fmt.Errorf("must be a finite number")
		}
		return question.ValidateNumber(value)
	case "boolean":
		var value bool
		if json.Unmarshal(question.Default, &value) != nil {
			return fmt.Errorf("must be a boolean")
		}
		if _, ok := optionByValue(question.Options, question.Default); !ok {
			return fmt.Errorf("is not an allowed boolean")
		}
	case "array":
		var values []string
		if json.Unmarshal(question.Default, &values) != nil {
			return fmt.Errorf("must be a string array")
		}
		if question.MinItems != nil && len(values) < *question.MinItems ||
			question.MaxItems != nil && len(values) > *question.MaxItems {
			return fmt.Errorf("violates item count constraints")
		}
		seen := map[string]bool{}
		for _, value := range values {
			if seen[value] {
				return fmt.Errorf("contains duplicate option %q", value)
			}
			seen[value] = true
			if _, ok := optionByValue(question.Options, rawJSONString(value)); !ok {
				return fmt.Errorf("contains disallowed option %q", value)
			}
		}
	}
	return nil
}

func optionByValue(options []Option, raw json.RawMessage) (Option, bool) {
	var want any
	if json.Unmarshal(raw, &want) != nil {
		return Option{}, false
	}
	wantRaw, _ := json.Marshal(want)
	for _, option := range options {
		var got any
		if json.Unmarshal(option.Value, &got) == nil {
			gotRaw, _ := json.Marshal(got)
			if bytes.Equal(gotRaw, wantRaw) {
				return option, true
			}
		}
	}
	return Option{}, false
}

func (question Question) ValidateString(value string) error {
	length := utf8.RuneCountInString(value)
	if question.MinLength != nil && length < *question.MinLength {
		return fmt.Errorf("must contain at least %d characters", *question.MinLength)
	}
	if question.MaxLength != nil && length > *question.MaxLength {
		return fmt.Errorf("must contain at most %d characters", *question.MaxLength)
	}
	switch question.Format {
	case "":
	case "email":
		address, err := mail.ParseAddress(value)
		if err != nil || address.Address != value {
			return fmt.Errorf("must be a valid email address")
		}
	case "uri":
		parsed, err := url.Parse(value)
		if err != nil || !parsed.IsAbs() || strings.ContainsAny(value, " \t\r\n") {
			return fmt.Errorf("must be a valid absolute URI")
		}
	case "date":
		if _, err := time.Parse("2006-01-02", value); err != nil {
			return fmt.Errorf("must be a valid date")
		}
	case "date-time":
		if _, err := time.Parse(time.RFC3339, value); err != nil {
			return fmt.Errorf("must be a valid date-time")
		}
	}
	return nil
}

func (question Question) ValidateNumber(value json.Number) error {
	number, ok := numberRat(value)
	if !ok {
		return fmt.Errorf("must be a finite number")
	}
	if question.Type == "integer" && !number.IsInt() {
		return fmt.Errorf("must be an integer")
	}
	if question.Minimum != nil {
		minimum, ok := numberRat(*question.Minimum)
		if !ok {
			return fmt.Errorf("invalid minimum")
		}
		if number.Cmp(minimum) < 0 {
			return fmt.Errorf("must be at least %s", question.Minimum.String())
		}
	}
	if question.Maximum != nil {
		maximum, ok := numberRat(*question.Maximum)
		if !ok {
			return fmt.Errorf("invalid maximum")
		}
		if number.Cmp(maximum) > 0 {
			return fmt.Errorf("must be at most %s", question.Maximum.String())
		}
	}
	return nil
}

func decodeJSONNumber(raw json.RawMessage) (json.Number, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return "", err
	}
	number, ok := decoded.(json.Number)
	if !ok {
		return "", fmt.Errorf("not a number")
	}
	return number, nil
}

func numberRat(value json.Number) (*big.Rat, bool) {
	text := value.String()
	if len(text) > 128 {
		return nil, false
	}
	if index := strings.IndexAny(text, "eE"); index >= 0 {
		exponent, err := strconv.Atoi(text[index+1:])
		if err != nil || exponent < -1000 || exponent > 1000 {
			return nil, false
		}
	}
	return new(big.Rat).SetString(text)
}

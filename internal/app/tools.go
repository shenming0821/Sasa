package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const MaxToolBytes = 256 * 1024
const MaxDisplayBytes = 2 * 1024 * 1024
const MaxMessages = 200

type FileChange struct {
	Path      string          `json:"path"`
	Kind      json.RawMessage `json:"kind"`
	Diff      string          `json:"diff"`
	Truncated bool            `json:"-"`
}

type Tool struct {
	Kind, Command, Cwd, Status, ProcessID, Name, Input, Output string
	ParentToolID                                               string
	NativeSubagentID                                           string
	NativeAgents                                               *NativeAgentCall
	ExitCode                                                   *int
	DurationMs                                                 *int64
	Changes                                                    []FileChange
	CommandActions                                             []CommandAction
	Truncated                                                  bool
	Expanded                                                   bool
	AwaitingFinal                                              bool
	DisplayCache                                               ToolDisplayCache `json:"-"`
}

type NativeAgentCall struct {
	IDs    []string                    `json:"receiverThreadIds"`
	States map[string]NativeAgentState `json:"agentsStates"`
	Prompt string                      `json:"prompt"`
	Model  string                      `json:"model"`
	Path   string                      `json:"agentPath"`
	Thread string                      `json:"agentThreadId"`
	Kind   string                      `json:"kind"`
}

type NativeAgentState struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

type CommandAction struct {
	Type string `json:"type"`
	Path string `json:"path"`
}

type ToolDisplayCache struct {
	CaptionKey                    [5]string
	Caption, OperationCaption     string
	OperationPath                 string
	InputRaw                      string
	InputParsed                   bool
	Code, Parameters              string
	OutputRaw                     string
	OutputKind                    string
	OutputParsed                  bool
	OutputFormatted               bool
	FormattedOutput, ErrorSummary string
	ResultFailed                  bool
}

func (t *Tool) Title() string {
	switch t.Kind {
	case "commandExecution":
		return "执行命令"
	case "fileChange":
		return "修改文件"
	case "mcpToolCall", "dynamicToolCall":
		return "调用工具 " + t.Name
	case "webSearch":
		return "搜索网页"
	}
	return "工具"
}

func (t *Tool) StatusLabel() string {
	switch t.Status {
	case "inProgress":
		if t.AwaitingFinal {
			return "等待工具终态"
		}
		return "执行中"
	case "completed":
		if t.ExitCode != nil && *t.ExitCode != 0 {
			return "非零退出"
		}
		return "已完成"
	case "failed":
		return "执行失败"
	case "declined":
		return "已拒绝"
	}
	return "状态：" + t.Status
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.ValidString(s[:n]) {
		n--
	}
	return s[:n]
}

func appendOutput(old, delta string, truncated bool) (string, bool) {
	if truncated {
		return old, true
	}
	room := MaxToolBytes - len(old)
	if len(delta) <= room {
		return old + delta, false
	}
	return old + clip(delta, room), true
}

// DisplayBytes estimates the retained display payload without serializing it.
func (m *Message) DisplayBytes() int {
	n := len(m.Text) + len(m.ID) + 128
	if m.TaskList != nil {
		n += len(m.TaskList.Explanation)
		for _, step := range m.TaskList.Steps {
			n += len(step.Text) + len(step.Status) + 32
		}
	}
	for _, image := range m.Images {
		n += len(image.Path) + len(image.URL) + len(image.Name)
	}
	if t := m.Tool; t != nil {
		n += len(t.Input) + len(t.Output) + len(t.Command) + len(t.Cwd) + len(t.Name) + len(t.ProcessID) + len(t.ParentToolID) + len(t.NativeSubagentID)
		if call := t.NativeAgents; call != nil {
			n += len(call.Prompt) + len(call.Model)
			for _, id := range call.IDs {
				n += len(id)
			}
			for id, state := range call.States {
				n += len(id) + len(state.Status) + len(state.Message)
			}
		}
		for _, f := range t.Changes {
			n += len(f.Path) + len(f.Kind) + len(f.Diff) + 64
		}
		for _, action := range t.CommandActions {
			n += len(action.Type) + len(action.Path) + 32
		}
	}
	if r := m.Interaction; r != nil {
		raw, _ := json.Marshal(r.Request)
		n += len(raw)
		for _, v := range r.Answers {
			n += len(v)
		}
	}
	return n
}

// Evict the oldest display entries while retaining unresolved interactions
// and messages whose delivery still depends on the live projection.
func (s *State) limitDisplay() {
	total := 0
	for _, m := range s.Messages {
		total += m.DisplayBytes()
	}
	s.limitDisplayBytes(total)
}

func (s *State) limitDisplayBytes(total int) {
	if total <= MaxDisplayBytes && len(s.Messages) <= MaxMessages {
		return
	}
	kept, count := s.Messages[:0], len(s.Messages)
	for _, message := range s.Messages {
		protected := message.Interaction != nil && message.Interaction.Active() ||
			message.Delivery == "pending" || message.Delivery == "queued" || message.Delivery == "unsent" ||
			message.TaskList != nil && s.Busy && message.TurnID == s.TurnID
		if !protected && (total > MaxDisplayBytes || count > MaxMessages) {
			total -= message.DisplayBytes()
			count--
			continue
		}
		kept = append(kept, message)
	}
	s.DisplayTrimmed = s.DisplayTrimmed || len(kept) < len(s.Messages)
	clear(s.Messages[len(kept):])
	s.Messages = kept
}

func (f FileChange) Summary() string {
	var kind struct {
		Type     string `json:"type"`
		MovePath string `json:"move_path"`
	}
	_ = json.Unmarshal(f.Kind, &kind)
	name := map[string]string{"add": "新增", "delete": "删除", "update": "修改"}[kind.Type]
	if name == "" {
		name = "变更"
	}
	added, removed := 0, 0
	if kind.Type == "add" || kind.Type == "delete" {
		if f.Diff != "" {
			lines := len(strings.Split(strings.TrimSuffix(f.Diff, "\n"), "\n"))
			if kind.Type == "add" {
				added = lines
			} else {
				removed = lines
			}
		}
	} else {
		for _, line := range strings.Split(f.Diff, "\n") {
			if strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++") {
				added++
			}
			if strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---") {
				removed++
			}
		}
	}
	return fmt.Sprintf("%s %s  +%d −%d", name, f.Path, added, removed)
}

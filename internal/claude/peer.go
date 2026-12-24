package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/peer"
)

func (r *execution) pinned() bool {
	link := r.connection.link
	return link != nil && link.Pinned.Load() && link.Valid()
}

func peerToolAllowed(tool string) bool {
	switch tool {
	case "Read", "Grep", "Glob", "Bash", "ToolSearch", "AskUserQuestion", "mcp__sasa__agent_list", "mcp__sasa__agent_ask", "mcp__sasa__agent_inbox", "mcp__sasa__agent_note":
		return true
	default:
		return false
	}
}

func (c *Client) WarmPeer(ctx context.Context, id string, options agent.TurnOptions) error {
	c.mu.Lock()
	s := c.sessions[id]
	if s == nil || s.run != nil || s.retiring != nil || !peer.Link(ctx).Valid() {
		c.mu.Unlock()
		return fmt.Errorf("Claude 会话尚不可用")
	}
	if s.idle != nil {
		same := s.idle.connection.link == peer.Link(ctx)
		c.mu.Unlock()
		if same {
			return nil
		}
		return fmt.Errorf("Claude 仍有旧连接")
	}
	model := options.Model
	if model == "" {
		model = s.Model
	}
	c.mu.Unlock()
	r, _, err := c.spawn(ctx, s, agent.TurnIdentity{}, model, options.Effort)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if c.closed || c.failed || !c.executions[r] || !peer.Link(ctx).Valid() || s.run != nil || s.idle != nil {
		c.mu.Unlock()
		r.stopProcess()
		return fmt.Errorf("Claude 会话在连接期间已变化")
	}
	s.idle = r
	r.idleSince = time.Now()
	r.idleTimer = time.AfterFunc(sessionIdleTimeout, r.expireIdle)
	c.mu.Unlock()
	return nil
}

func (r *execution) attachPeer(ctx context.Context, raw json.RawMessage) error {
	var init struct {
		Applied bool `json:"hooks_applied"`
	}
	if json.Unmarshal(raw, &init) != nil || !init.Applied {
		return fmt.Errorf("Claude 未确认 Agent 工具权限检查")
	}
	result, err := r.control(ctx, map[string]any{"subtype": "mcp_set_servers", "servers": map[string]any{"sasa": r.connection.link.Config(true)}})
	if err != nil {
		return fmt.Errorf("Claude 智能体服务连接失败")
	}
	var outcome struct {
		Added  []string
		Errors map[string]any
	}
	if json.Unmarshal(result, &outcome) == nil && len(outcome.Errors) == 0 {
		for _, name := range outcome.Added {
			if name == "sasa" {
				link := r.connection.link
				if link.Ready.Load() {
					link.ReadOnlyCapable.Store(true)
					return nil
				}
			}
		}
	}
	return fmt.Errorf("Claude 未接入 Sasa 智能体服务")
}

// Bind the native prompt and top-level tool use before accepting its HTTP call.
func (r *execution) peerHook(msg frame) bool {
	if r.connection.link == nil {
		return false
	}
	var request struct {
		Subtype  string
		Callback string `json:"callback_id"`
		Input    struct {
			Event    string `json:"hook_event_name"`
			Session  string `json:"session_id"`
			Agent    string `json:"agent_id"`
			PromptID string `json:"prompt_id"`
			Prompt   string
			Tool     string `json:"tool_name"`
			ID       string `json:"tool_use_id"`
		}
	}
	if json.Unmarshal(msg.Request, &request) != nil || request.Subtype != "hook_callback" || request.Callback != "sasa-peer" {
		return false
	}
	v := request.Input
	r.mu.Lock()
	active := r.userAttempted && r.result == nil && v.Session == r.session.ID && v.Agent == "" && v.PromptID != ""
	if active && v.Event == "UserPromptSubmit" && v.Prompt == r.promptText && r.promptID == "" {
		r.promptID = v.PromptID
	}
	trusted := active && v.PromptID == r.promptID
	r.mu.Unlock()
	response := map[string]any{}
	if v.Event == "UserPromptSubmit" && trusted && r.notes != "" {
		response["hookSpecificOutput"] = map[string]any{"hookEventName": "UserPromptSubmit", "additionalContext": r.notes}
	}
	if v.Event == "PreToolUse" {
		name, isPeer := strings.CutPrefix(v.Tool, "mcp__sasa__")
		if isPeer && trusted {
			r.connection.link.Confirm(v.ID, peer.Proof{Thread: r.session.ID, Turn: string(r.identity.ID), Name: name})
		}
		if r.restricted && !peerToolAllowed(v.Tool) {
			response["hookSpecificOutput"] = map[string]any{"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": "Agent 请求为只读。修改须由用户在 Sasa 授权。"}
		}
	}
	if err := r.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": msg.RequestID, "response": response}}); err != nil {
		go r.stopProcess()
	}
	return true
}

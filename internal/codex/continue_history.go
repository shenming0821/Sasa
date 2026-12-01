package codex

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/shenming0821/Sasa/internal/agent"
)

// Resume from model-visible history through the native server. It persists a
// new writable thread. Sasa keeps the original projected items for display.
func (r *Runtime) ContinueHistory(ctx context.Context, id string, sources []string) (ResumedThread, error) {
	return withClient(ctx, r, func(c *Client) (ResumedThread, error) {
		return c.continueHistory(ctx, id, sources)
	})
}

func (c *Client) continueHistory(ctx context.Context, id string, sources []string) (ResumedThread, error) {
	var result ResumedThread
	db, err := openHistoryDB(c.codexHome, "state_5.sqlite")
	if err != nil {
		return result, err
	}
	defer db.Close()
	var cwd, policy, provider, model string
	var rawSandbox []byte
	err = db.QueryRowContext(ctx, `SELECT cwd, approval_mode, sandbox_policy,
		model_provider, coalesce(model,'') FROM threads WHERE id=? AND archived=0`, id).
		Scan(&cwd, &policy, &rawSandbox, &provider, &model)
	if err != nil {
		return result, err
	}
	params := map[string]any{"threadId": id, "cwd": cwd, "excludeTurns": true, "modelProvider": provider, "approvalPolicy": policy}
	var sandbox struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(rawSandbox, &sandbox); err != nil {
		return result, err
	}
	switch sandbox.Type {
	case "disabled", "danger-full-access":
		// Resolve the user's current profile when there was no sandbox.
	case "workspace-write":
		params["sandbox"] = "workspace-write"
	case "read-only":
		params["sandbox"] = "read-only"
	default:
		return result, fmt.Errorf("无法恢复沙箱类型 %q", sandbox.Type)
	}
	if model != "" {
		params["model"] = model
	}
	var history []any
	for _, source := range sources {
		turns, err := agent.ReadHistory(ctx, c, source)
		if err != nil {
			return result, err
		}
		for _, turn := range turns {
			for _, raw := range turn.Items {
				items, err := modelHistoryItems(raw)
				if err != nil {
					return result, err
				}
				history = append(history, items...)
			}
		}
	}
	if len(history) == 0 {
		return result, fmt.Errorf("没有可继续的历史对话")
	}
	params["history"] = history
	launch := agent.ThreadLaunchFrom(ctx)
	disabled, err := c.applyThreadLaunch(ctx, params, launch)
	if err != nil {
		return result, err
	}
	if sandbox.Type == "workspace-write" && !launch.Delegated {
		var workspace map[string]any
		if err := json.Unmarshal(rawSandbox, &workspace); err != nil {
			return result, err
		}
		delete(workspace, "type")
		config, ok := params["config"].(map[string]any)
		if !ok {
			config = map[string]any{}
			params["config"] = config
		}
		config["sandbox_workspace_write"] = workspace
	}
	if err := c.Call(ctx, "thread/resume", params, &result); err != nil {
		return result, err
	}
	if result.ThreadMeta.ID == "" || result.Cwd != cwd || result.ThreadMeta.Status.Type != "idle" {
		return result, fmt.Errorf("Codex 未返回同一目录的空闲会话")
	}
	if launch.Delegated {
		err = c.verifyDelegatedThread(ctx, result.ThreadMeta.ID, result.Sandbox, result.Policy, launch, disabled)
	}
	return result, err
}

func modelHistoryItems(raw json.RawMessage) ([]any, error) {
	var item struct {
		ID, Type, Text, Phase string
		Content               []struct{ Type, Text, URL, Path, Name string }
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, err
	}
	switch item.Type {
	case "userMessage":
		var content []map[string]string
		for _, part := range item.Content {
			switch part.Type {
			case "text":
				content = append(content, map[string]string{"type": "input_text", "text": part.Text})
			case "image":
				content = append(content, map[string]string{"type": "input_image", "image_url": part.URL})
			default:
				content = append(content, map[string]string{"type": "input_text", "text": fmt.Sprintf("[%s %s %s]", part.Type, part.Name, part.Path)})
			}
		}
		return []any{map[string]any{"type": "message", "role": "user", "content": content}}, nil
	case "agentMessage":
		message := map[string]any{"type": "message", "role": "assistant", "content": []map[string]string{{"type": "output_text", "text": item.Text}}}
		if item.Phase != "" {
			message["phase"] = item.Phase
		}
		return []any{message}, nil
	case "reasoning":
		return nil, nil
	default:
		// Tool results stay in the tool role, including untrusted command output.
		return []any{
			map[string]any{"type": "function_call", "name": "historical_tool_result", "call_id": item.ID, "arguments": "{}"},
			map[string]any{"type": "function_call_output", "call_id": item.ID, "output": string(raw)},
		}, nil
	}
}

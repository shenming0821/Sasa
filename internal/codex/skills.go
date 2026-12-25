package codex

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/attachment"
	"github.com/shenming0821/Sasa/internal/peer"
)

type Skill = agent.Skill

type SkillsEntry = agent.SkillsEntry

func (c *Client) ListSkills(ctx context.Context, cwd string) ([]SkillsEntry, error) {
	return c.listSkills(ctx, cwd, false)
}

func (c *Client) ReloadSkills(ctx context.Context, cwd string) ([]SkillsEntry, error) {
	return c.listSkills(ctx, cwd, true)
}

func (c *Client) listSkills(ctx context.Context, cwd string, forceReload bool) ([]SkillsEntry, error) {
	var result struct {
		Data []SkillsEntry `json:"data"`
	}
	err := c.Call(ctx, "skills/list", map[string]any{"cwds": []string{cwd}, "forceReload": forceReload}, &result)
	return result.Data, err
}

func (c *Client) SendWithSkills(ctx context.Context, threadID, text string, skills []Skill) (Turn, error) {
	return c.SendWithImages(ctx, threadID, text, skills, nil)
}

func (c *Client) SendWithImages(ctx context.Context, threadID, text string, skills []Skill, images []attachment.Image) (Turn, error) {
	return c.SendWithModel(ctx, threadID, text, skills, images, "")
}

func (c *Client) SendWithModel(ctx context.Context, threadID, text string, skills []Skill, images []attachment.Image, model string) (Turn, error) {
	return c.SendWithOptions(ctx, threadID, text, skills, images, agent.TurnOptions{Model: model})
}

func (c *Client) SendWithOptions(ctx context.Context, threadID, text string, skills []Skill, images []attachment.Image, options agent.TurnOptions) (Turn, error) {
	if !options.Mode.Valid() {
		return Turn{}, &agent.NotSubmittedError{Err: fmt.Errorf("无效的协作模式：%s", options.Mode)}
	}
	input := userInput(text, skills, images)
	var result struct {
		Turn Turn `json:"turn"`
	}
	params := map[string]any{"threadId": threadID, "input": input}
	entry, _ := c.peerLinks.Load(threadID)
	binding, _ := entry.(*peerBinding)
	if binding != nil {
		fragments := map[string]any{}
		if notes := peer.Notes(ctx); notes != "" {
			fragments["sasa"] = map[string]string{"kind": "untrusted", "name": "sasa_agent", "value": notes}
		}
		params["additionalContext"] = fragments
	}
	if peer.Restricted(ctx) {
		if binding == nil || binding.link != peer.Link(ctx) || !binding.link.Valid() || !binding.link.ReadOnlyCapable.Load() || !c.isolatedPeerTools(ctx, threadID) {
			return Turn{}, &agent.NotSubmittedError{Err: fmt.Errorf("无法核验 Codex 外部工具只读权限")}
		}
		params["sandboxPolicy"] = map[string]any{"type": "readOnly", "networkAccess": false}
		params["approvalPolicy"] = "never"
	} else if binding != nil && binding.restore {
		params["sandboxPolicy"], params["approvalPolicy"] = binding.sandbox, binding.approval
	}
	if options.Model != "" {
		params["model"] = options.Model
	}
	if options.Effort != "" {
		params["effort"] = options.Effort
	}
	if options.ServiceTier != "" {
		params["serviceTierForTurn"] = options.ServiceTier
	}
	if options.Mode != "" {
		model := options.Model
		if model == "" {
			return Turn{}, &agent.NotSubmittedError{Err: fmt.Errorf("协作模式需要已确认的模型，本次未发送")}
		}
		var effort any
		if options.Effort != "" {
			effort = options.Effort
		}
		settings := map[string]any{"model": model, "reasoning_effort": effort, "developer_instructions": nil}
		params["collaborationMode"] = map[string]any{
			"mode":     options.Mode,
			"settings": settings,
		}
	}
	err := c.Call(ctx, "turn/start", params, &result)
	var rpc *RPCError
	if errors.As(err, &rpc) && rpc.Code == -32600 && strings.HasPrefix(rpc.Message, "additional context name must match ") {
		return Turn{}, &agent.NotSubmittedError{Err: err}
	}
	if err == nil && binding != nil {
		binding.restore = peer.Restricted(ctx)
	}
	return result.Turn, err
}

func (c *Client) Steer(ctx context.Context, threadID, turnID, messageID, text string, skills []Skill, images []attachment.Image) error {
	var result struct {
		TurnID string `json:"turnId"`
	}
	err := c.Call(ctx, "turn/steer", map[string]any{
		"threadId": threadID, "expectedTurnId": turnID, "clientUserMessageId": messageID,
		"input": userInput(text, skills, images),
	}, &result)
	if err == nil && result.TurnID != turnID {
		return fmt.Errorf("追加响应的任务标识不匹配：%s", result.TurnID)
	}
	return err
}

func userInput(text string, skills []Skill, images []attachment.Image) []any {
	input := []any{map[string]any{"type": "text", "text": text, "textElements": []any{}}}
	for _, skill := range skills {
		input = append(input, map[string]any{"type": "skill", "name": skill.Name, "path": skill.Path})
	}
	for _, image := range images {
		if image.Path != "" {
			input = append(input, map[string]any{"type": "localImage", "path": image.Path})
		} else {
			input = append(input, map[string]any{"type": "image", "url": image.URL})
		}
	}
	return input
}

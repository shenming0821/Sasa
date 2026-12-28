package codex

import (
	"context"
	"strings"
)

const promptSuggestion = `Predict the human user's next message in their own language and voice, under 20 words. Never imitate automatic notifications. If there is no clear follow-up, return nothing. Output only the message. Do not use tools.`

func (c *Client) SamplePromptSuggestion(ctx context.Context, threadID, turnID string) (string, error) {
	if threadID == "" || turnID == "" {
		return "", nil
	}
	var result struct {
		SourceTurnID string `json:"sourceTurnId"`
		Text         string `json:"text"`
	}
	err := c.Call(ctx, "thread/sample", map[string]any{
		"threadId":       threadID,
		"expectedTurnId": turnID,
		"turnTrigger":    "automation",
		"effort":         "low",
		"disableMcp":     true,
		"prompt":         promptSuggestion,
	}, &result)
	if err != nil || result.SourceTurnID != turnID {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return strings.TrimSpace(result.Text), nil
}

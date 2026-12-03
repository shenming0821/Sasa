package codex

import (
	"context"
	"fmt"

	"github.com/shenming0821/Sasa/internal/agent"
)

func (c *Client) ListBackgroundTerminals(ctx context.Context, threadID string) ([]agent.BackgroundTerminal, error) {
	var terminals []agent.BackgroundTerminal
	var cursor *string
	seen := make(map[string]bool)
	for {
		var page struct {
			Data       []agent.BackgroundTerminal `json:"data"`
			NextCursor *string                    `json:"nextCursor"`
		}
		params := map[string]any{"threadId": threadID, "limit": 100}
		if cursor != nil {
			params["cursor"] = *cursor
		}
		if err := c.Call(ctx, "thread/backgroundTerminals/list", params, &page); err != nil {
			return nil, err
		}
		if page.Data == nil || len(page.Data) == 0 && page.NextCursor != nil {
			return nil, fmt.Errorf("Codex 未返回可核验的后台命令列表")
		}
		for _, terminal := range page.Data {
			if terminal.ProcessID == "" || terminal.ItemID == "" {
				return nil, fmt.Errorf("Codex 返回的后台命令缺少标识")
			}
		}
		terminals = append(terminals, page.Data...)
		if page.NextCursor == nil {
			return terminals, nil
		}
		if seen[*page.NextCursor] {
			return nil, fmt.Errorf("Codex 后台命令分页游标重复")
		}
		cursor = page.NextCursor
		seen[*cursor] = true
	}
}

func (c *Client) TerminateBackgroundTerminal(ctx context.Context, threadID, processID string) error {
	var response struct {
		Terminated bool `json:"terminated"`
	}
	err := c.Call(ctx, "thread/backgroundTerminals/terminate",
		map[string]string{"threadId": threadID, "processId": processID}, &response)
	if err == nil && !response.Terminated {
		return fmt.Errorf("Codex 未确认停止后台命令")
	}
	return err
}

package codex

import (
	"context"
	"fmt"
)

func (c *Client) StopBackgroundTerminals(ctx context.Context, threadID string) error {
	if threadID == "" {
		return fmt.Errorf("缺少 Codex 会话 ID")
	}
	attempted := make(map[string]bool)
	for {
		var page struct {
			Data []struct {
				ProcessID string `json:"processId"`
			}
			NextCursor *string `json:"nextCursor"`
		}
		if err := c.Call(ctx, "thread/backgroundTerminals/list", map[string]string{"threadId": threadID}, &page); err != nil {
			return err
		}
		if page.Data == nil || len(page.Data) == 0 && page.NextCursor != nil {
			return fmt.Errorf("Codex 未返回可核验的后台命令列表")
		}
		if len(page.Data) == 0 {
			return nil
		}
		for _, terminal := range page.Data {
			id := terminal.ProcessID
			if id == "" || attempted[id] {
				return fmt.Errorf("Codex 未确认后台命令退出")
			}
			attempted[id] = true
			if err := c.Call(ctx, "thread/backgroundTerminals/terminate",
				map[string]string{"threadId": threadID, "processId": id}, nil); err != nil {
				return err
			}
		}
	}
}

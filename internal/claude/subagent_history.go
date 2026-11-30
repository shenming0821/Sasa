package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
)

var nativeSubagentIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)

func (c *Client) ReadNativeSubagent(ctx context.Context, parent, child string) ([]agent.HistoryTurn, error) {
	if !nativeSubagentIDPattern.MatchString(child) {
		return nil, fmt.Errorf("Claude 子代理标识无效")
	}
	session, err := c.sessionCopy(parent)
	if err != nil {
		return nil, err
	}
	source, err := c.transcriptPath(parent)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Join(filepath.Dir(source), parent, "subagents"))
	if err != nil {
		return nil, fmt.Errorf("找不到 Claude 子代理记录目录")
	}
	defer root.Close()
	name := "agent-" + child + ".jsonl"
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("Claude 子代理记录尚不可读")
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("Claude 子代理记录尚不可读")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, fmt.Errorf("Claude 子代理记录类型无法核验")
	}
	const historyLimit = 8 << 20
	if info.Size() > historyLimit {
		return nil, fmt.Errorf("Claude 子代理记录超过 8 MiB")
	}
	reader := bufio.NewScanner(io.LimitReader(file, historyLimit))
	reader.Buffer(make([]byte, 32<<10), historyLimit)
	turn := agent.HistoryTurn{ID: child, Status: "inProgress", ItemsView: "full"}
	tools := map[string]map[string]any{}
	seen := map[string]bool{}
	for reader.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var entry frame
		if err := json.Unmarshal(reader.Bytes(), &entry); err != nil {
			continue
		}
		if entry.SessionID != "" && entry.SessionID != parent {
			return nil, fmt.Errorf("Claude 子代理记录与父会话不匹配")
		}
		if entry.UUID == "" || seen[entry.UUID] || len(seen) >= agent.MaxQueueEvents {
			continue
		}
		seen[entry.UUID] = true
		for index, block := range entry.Message.Content {
			var item map[string]any
			switch {
			case entry.Type == "assistant" && block.Type == "text":
				item = map[string]any{"id": entry.UUID + "-" + strconv.Itoa(index), "type": "agentMessage", "text": block.Text}
			case entry.Type == "assistant" && block.Type == "tool_use" && block.ID != "":
				item = toolItem(block, session.Cwd)
				tools[block.ID] = item
			case entry.Type == "user" && block.Type == "tool_result" && tools[block.ToolUseID] != nil:
				item = tools[block.ToolUseID]
				item["status"] = "completed"
				if block.IsError {
					item["status"] = "failed"
				}
				if item["type"] == "commandExecution" {
					var output string
					if json.Unmarshal(block.Content, &output) != nil {
						output = strings.TrimSpace(string(block.Content))
					}
					item["aggregatedOutput"] = output
				} else {
					item["result"] = block.Content
				}
			}
			if item != nil {
				raw, err := json.Marshal(item)
				if err != nil {
					return nil, err
				}
				turn.Items = append(turn.Items, raw)
			}
		}
	}
	if err := reader.Err(); err != nil {
		return nil, err
	}
	return []agent.HistoryTurn{turn}, nil
}

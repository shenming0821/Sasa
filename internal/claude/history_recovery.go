package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
)

// A restart can leave only the pre-send checkpoint. Verify the appended
// prompt and its final reply even when compaction replaced the original input.
func (c *Client) recoverFinishedTurn(s session, saved checkpoint, turns []agent.HistoryTurn, current string) (checkpoint, bool) {
	if saved.Command != "" || saved.UserUUID == "" || len(turns) == 0 {
		return saved, false
	}
	raw, err := c.transcript(s.ID)
	if err != nil || digest(raw) != current {
		return saved, false
	}
	offset := checkpointOffset(raw, s.Digest)
	// Older releases lost the digest when a completed transcript crossed
	// 64 MiB. Require both saved UUIDs and the original prompt's stop hook.
	if saved.Status == "completed" && s.Digest == "" {
		offset = completedPromptOffset(raw, saved.UserUUID)
		if offset < 0 {
			return saved, false
		}
	} else if offset == 0 && (len(s.Turns) != 1 || s.Digest != "") {
		return saved, false
	}
	suffix := raw[offset:]
	prompt, summary := "", ""
	for line := range bytes.SplitSeq(suffix, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var entry transcriptEntry
		if json.Unmarshal(line, &entry) != nil {
			return saved, false
		}
		if entry.Type != "user" && entry.Type != "assistant" {
			continue
		}
		if entry.Sidechain || entry.Team != "" || entry.SessionID != s.ID || entry.startsTaskNotificationTurn() {
			return saved, false
		}
		if prompt == "" {
			if entry.Type != "user" || entry.UUID != saved.UserUUID || entry.PromptID == "" || entry.Meta || entry.Summary {
				return saved, false
			}
			prompt = entry.PromptID
		} else if entry.Type == "user" && entry.PromptID != prompt {
			return saved, false
		}
		if entry.Summary {
			summary = entry.UUID
		}
	}
	chain, err := conversation(raw, s.ID)
	if err != nil || len(chain) == 0 || prompt == "" {
		return saved, false
	}
	last := turns[len(turns)-1]
	owner := saved.UserUUID
	if summary != "" && last.ID == "compact-"+summary {
		owner = summary
	} else if last.ID != saved.ID {
		return saved, false
	}
	tail := chain[len(chain)-1]
	if saved.Status == "completed" && tail.UUID != saved.LastUUID {
		return saved, false
	}
	if tail.Type != "assistant" || tail.APIError || tail.Synthetic || tail.Message.StopReason != "end_turn" ||
		!completedStopHooks(suffix, tail.UUID) {
		return saved, false
	}
	for _, entry := range chain {
		if entry.UUID == owner && entry.Type == "user" && entry.PromptID == prompt {
			saved.Status, saved.LastUUID = "completed", tail.UUID
			if owner != saved.UserUUID {
				saved.SummaryUUID = owner
			}
			return saved, true
		}
	}
	return saved, false
}

func completedPromptOffset(raw []byte, userUUID string) int {
	offset := 0
	for line := range bytes.SplitAfterSeq(raw, []byte{'\n'}) {
		if bytes.Contains(line, []byte(userUUID)) {
			var entry transcriptEntry
			if json.Unmarshal(line, &entry) == nil && entry.UUID == userUUID && entry.Type == "user" {
				return offset
			}
		}
		offset += len(line)
	}
	return -1
}

func (c *Client) recoverCheckpoint(s session, saved checkpoint, turns []agent.HistoryTurn) checkpoint {
	if saved.Status != "unknown" {
		return saved
	}
	if saved.Command != "" {
		if uuid, ok := c.localCommandCompletion(s, s.Digest); ok {
			saved.Status, saved.LastUUID = "completed", uuid
		}
		return saved
	}
	for len(turns) > 0 && strings.HasPrefix(turns[len(turns)-1].ID, taskNotificationTurnPrefix) {
		turns = turns[:len(turns)-1]
	}
	if len(turns) == 0 || turns[len(turns)-1].ID != saved.ID {
		return saved
	}
	raw, err := c.transcript(s.ID)
	if err != nil || digest(raw) != s.Digest {
		return saved
	}
	chain, err := conversation(raw, s.ID)
	if err != nil || len(chain) == 0 {
		return saved
	}
	tail := checkpointTurnTail(chain, saved.UserUUID)
	lastTurn := turns[len(turns)-1]
	if saved.LastUUID == "" && tail.Type == "user" && tail.UUID == saved.UserUUID && len(lastTurn.Items) == 1 ||
		endedAfterToolResults(lastTurn, tail, saved.LastUUID) {
		// The process is gone and the verified history ends before a final reply.
		saved.Status = "interrupted"
	}
	if tail.UUID == saved.LastUUID && tail.Type == "assistant" && !tail.APIError &&
		tail.Message.StopReason == "end_turn" && completedStopHooks(raw, tail.UUID) {
		saved.Status = "completed"
	}
	return saved
}

// confirmableToolInterruption reports an unconfirmed turn whose native transcript
// ended at one of its own assistant tool_use messages with a missing tool_result.
// Claude CLI records the unknown-outcome tool receipt itself on the next resume.
func confirmableToolInterruption(turns []agent.HistoryTurn, chain []transcriptEntry, saved checkpoint) bool {
	if (saved.Status != "unknown" && saved.Status != "inProgress") || saved.Command != "" || saved.LastUUID == "" || len(turns) == 0 {
		return false
	}
	lastTurn := turns[len(turns)-1]
	if strings.HasPrefix(lastTurn.ID, taskNotificationTurnPrefix) || lastTurn.ID != saved.ID || lastTurn.Status != "inProgress" {
		return false
	}
	pending := map[string]bool{}
	promptSeen := false
	var lastAction transcriptEntry
	for _, entry := range chain {
		if entry.Meta || entry.Sidechain || entry.Team != "" {
			continue
		}
		if !promptSeen {
			if entry.Type == "user" && (entry.UUID == saved.UserUUID || entry.PromptID == saved.UserUUID) {
				promptSeen = true
			}
			continue
		}
		if entry.startsTaskNotificationTurn() {
			break
		}
		var blocks []contentBlock
		_ = json.Unmarshal(entry.Message.Content, &blocks)
		isResultOnly := entry.Type == "user" && len(blocks) > 0
		for _, block := range blocks {
			if block.Type != "tool_result" {
				isResultOnly = false
			}
		}
		if entry.Type == "user" && !isResultOnly {
			break
		}
		if !isResultOnly {
			lastAction = entry
			if entry.Type == "assistant" {
				for _, block := range blocks {
					if block.Type == "tool_use" && block.ID != "" {
						pending[block.ID] = true
					}
				}
			}
			continue
		}
		for _, block := range blocks {
			if block.Type == "tool_result" {
				delete(pending, block.ToolUseID)
			}
		}
	}
	return promptSeen && lastAction.UUID == saved.LastUUID && lastAction.Type == "assistant" &&
		!lastAction.APIError && !lastAction.Synthetic && lastAction.Message.StopReason == "tool_use" && len(pending) > 0
}

func confirmableTurnID(s session, turns []agent.HistoryTurn, chain []transcriptEntry, currentDigest string) string {
	if s.run != nil || s.idle != nil || s.retiring != nil || s.ResumeSource != "" || s.Digest == "" || s.Digest != currentDigest || len(s.Turns) == 0 || len(turns) == 0 {
		return ""
	}
	last := s.Turns[len(s.Turns)-1]
	if last.Status != "unknown" && last.Status != "inProgress" {
		return ""
	}
	if turns[len(turns)-1].ID != last.ID || strings.HasPrefix(turns[len(turns)-1].ID, taskNotificationTurnPrefix) {
		return ""
	}
	if !confirmableToolInterruption(turns, chain, last) {
		return ""
	}
	return last.ID
}

func (c *Client) ConfirmInterruptedTurn(ctx context.Context, id, turnID string) (agent.ResumedThread, error) {
	if err := ctx.Err(); err != nil {
		return agent.ResumedThread{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sessions[id]
	if c.closed || c.failed || s == nil {
		return agent.ResumedThread{}, fmt.Errorf("Claude 会话不存在或已关闭")
	}
	if turnID != "" && len(s.Turns) > 0 && s.Turns[len(s.Turns)-1].ID == turnID &&
		(s.Turns[len(s.Turns)-1].Status == "interrupted" || s.Turns[len(s.Turns)-1].Status == "completed") &&
		s.run == nil && s.idle == nil && s.retiring == nil {
		if current, err := c.transcriptDigest(id); err == nil && current != s.Digest {
			if _, err := c.recoverBackgroundDigest(s, current); err != nil {
				return agent.ResumedThread{}, err
			}
		}
		return resumedThread(*s), nil
	}
	if turnID == "" || len(s.Turns) == 0 || s.Turns[len(s.Turns)-1].ID != turnID {
		return agent.ResumedThread{}, fmt.Errorf("待确认的旧任务已变化，请重新核验历史")
	}
	if s.run != nil || s.idle != nil || s.retiring != nil {
		return agent.ResumedThread{}, fmt.Errorf("Claude 进程仍在运行，不能确认中断")
	}
	if s.ResumeSource != "" || s.Digest == "" {
		return agent.ResumedThread{}, fmt.Errorf("Claude 原生记录缺少稳定摘要，不能确认中断")
	}
	saved := s.Turns[len(s.Turns)-1]
	chain, hash, err := c.transcriptChain(id)
	if err != nil || hash != s.Digest {
		return agent.ResumedThread{}, fmt.Errorf("Claude 原生记录已变化，请重新核验后再确认")
	}
	turns, _, err := projectTurnsFromChain(*s, chain, hash)
	if err != nil || !confirmableToolInterruption(turns, chain, saved) {
		return agent.ResumedThread{}, fmt.Errorf("Claude 当前记录不满足中断确认条件，请重新核验")
	}
	s.Turns[len(s.Turns)-1].Status = "interrupted"
	if err := c.save(s); err != nil {
		s.Turns[len(s.Turns)-1] = saved
		return agent.ResumedThread{}, fmt.Errorf("保存 Claude 中断确认结果失败：%w", err)
	}
	return resumedThread(*s), nil
}

func checkpointTurnTail(chain []transcriptEntry, userUUID string) transcriptEntry {
	owned := false
	var lastMessage transcriptEntry
	for _, entry := range chain {
		if owned && entry.startsTaskNotificationTurn() {
			return lastMessage
		}
		if entry.Type == "user" && (entry.UUID == userUUID || entry.PromptID == userUUID) {
			owned = true
		}
		if owned && !entry.Meta && (entry.Type == "user" || entry.Type == "assistant") {
			lastMessage = entry
		}
	}
	return chain[len(chain)-1]
}

func endedAfterToolResults(turn agent.HistoryTurn, tail transcriptEntry, lastAssistant string) bool {
	if lastAssistant == "" || tail.Type != "user" || tail.Parent != lastAssistant {
		return false
	}
	var results []contentBlock
	if json.Unmarshal(tail.Message.Content, &results) != nil || len(results) == 0 {
		return false
	}
	for _, block := range results {
		if block.Type != "tool_result" || block.ToolUseID == "" {
			return false
		}
	}
	// A background tool's initial acknowledgement is not its terminal result.
	tools := map[string]string{}
	for _, raw := range turn.Items {
		var item struct {
			ID, Type, Status string
			Arguments        struct {
				Background bool `json:"run_in_background"`
			}
		}
		if json.Unmarshal(raw, &item) != nil {
			return false
		}
		if item.Type != "commandExecution" && item.Type != "dynamicToolCall" {
			continue
		}
		if item.Arguments.Background {
			return false
		}
		tools[item.ID] = item.Status
	}
	for _, result := range results {
		if _, ok := tools[result.ToolUseID]; !ok {
			return false
		}
	}
	for _, status := range tools {
		if status != "completed" && status != "failed" {
			return false
		}
	}
	return true
}

// The conversation chain ends at the last message. Claude can record its Stop
// hook summary after one or more bookkeeping entries linked to that message.
func completedStopHooks(raw []byte, assistantUUID string) bool {
	linked := map[string]bool{}
	confirmed := false
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var entry struct {
			UUID                  string   `json:"uuid"`
			Parent                string   `json:"parentUuid"`
			Type                  string   `json:"type"`
			Subtype               string   `json:"subtype"`
			Sidechain             bool     `json:"isSidechain"`
			Meta                  bool     `json:"isMeta"`
			Team                  string   `json:"teamName"`
			PreventedContinuation *bool    `json:"preventedContinuation"`
			HookErrors            []string `json:"hookErrors"`
			StopReason            string   `json:"stopReason"`
		}
		if json.Unmarshal(line, &entry) != nil || entry.UUID == "" || entry.Meta || entry.Sidechain || entry.Team != "" {
			continue
		}
		if entry.UUID == assistantUUID {
			linked[entry.UUID] = true
			continue
		}
		if !linked[entry.Parent] {
			continue
		}
		switch {
		case entry.Type == "attachment" || entry.Type == "progress":
			linked[entry.UUID] = true
		case entry.Type == "system" && entry.Subtype == "stop_hook_summary":
			if entry.PreventedContinuation == nil || *entry.PreventedContinuation ||
				entry.HookErrors == nil || len(entry.HookErrors) != 0 || entry.StopReason != "" {
				return false
			}
			linked[entry.UUID] = true
			confirmed = true
		}
	}
	return confirmed
}

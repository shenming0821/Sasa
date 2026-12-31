package claude

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
)

// The caller holds c.mu. Only adopt the exact snapshot that was read by
// history or checked before sending. Keep the original user checkpoint.
func (c *Client) recoverBackgroundDigest(s *session, current string) (bool, error) {
	if s.run != nil || s.ResumeSource != "" || len(s.Turns) == 0 || current == s.Digest || s.Digest == "" {
		return false, nil
	}
	last := s.Turns[len(s.Turns)-1]
	if last.Status == "inProgress" || last.LastUUID == "" {
		return false, nil
	}
	raw, err := c.transcript(s.ID)
	if err != nil || digest(raw) != current {
		return false, nil
	}
	background := last.Status == "completed" && verifiedBackgroundAppend(raw, s.Digest, s.ID, last)
	if !background && !verifiedBookkeepingAppend(raw, s.Digest, s.ID, last) {
		return false, nil
	}
	next := *s
	next.Digest = current
	if err := c.save(&next); err != nil {
		return false, err
	}
	s.Digest = current
	return background, nil
}

// Older checkpoints store only a hash. Locate the original JSONL boundary
// with one incremental pass, without trusting offsets in the appended data.
func checkpointOffset(raw []byte, previous string) int {
	hash := sha256.New()
	var sum [sha256.Size]byte
	want, err := hex.DecodeString(previous)
	if err != nil || len(want) != len(sum) {
		return 0
	}
	offset := 0
	for line := range bytes.SplitAfterSeq(raw, []byte{'\n'}) {
		hash.Write(line)
		offset += len(line)
		if bytes.Equal(hash.Sum(sum[:0]), want) {
			return offset
		}
	}
	return 0
}

// The CLI can append session bookkeeping after a completed turn without
// changing the reconstructed conversation.
func verifiedBookkeepingAppend(raw []byte, previous, id string, last checkpoint) bool {
	offset := checkpointOffset(raw, previous)
	if offset == 0 || offset >= len(raw) {
		return false
	}
	before, err := conversation(raw[:offset], id)
	if err != nil || len(before) == 0 || checkpointTurnTail(before, last.UserUUID).UUID != last.LastUUID {
		return false
	}
	after, err := conversation(raw, id)
	if err != nil || len(after) != len(before) {
		return false
	}
	first, err := json.Marshal(before)
	if err != nil {
		return false
	}
	second, err := json.Marshal(after)
	if err != nil {
		return false
	}
	return digest(first) == digest(second)
}

func verifiedBackgroundAppend(raw []byte, previous, id string, last checkpoint) bool {
	offset := checkpointOffset(raw, previous)
	if offset == 0 || offset >= len(raw) {
		return false
	}
	chain, err := conversation(raw[:offset], id)
	if err != nil || len(chain) == 0 || checkpointTurnTail(chain, last.UserUUID).UUID != last.LastUUID {
		return false
	}
	tasks, background := checkpointTasks(chain, last)
	if tasks == nil {
		return false
	}
	return verifyTaskReplies(raw, offset, id, chain[len(chain)-1], tasks, background)
}

func checkpointTasks(chain []transcriptEntry, last checkpoint) (map[string]string, bool) {
	tasks := map[string]string{}
	owned := false
	background := false
	for _, entry := range chain {
		if entry.Type == "user" && (entry.UUID == last.UserUUID || entry.PromptID == last.UserUUID) {
			owned = true
		}
		if entry.startsTaskNotificationTurn() {
			delete(tasks, notificationTask(entry, tasks))
			background = owned
		}
		var result struct {
			Task string `json:"backgroundTaskId"`
		}
		if entry.Type != "user" || json.Unmarshal(entry.ToolUseResult, &result) != nil || result.Task == "" {
			continue
		}
		var blocks []contentBlock
		if json.Unmarshal(entry.Message.Content, &blocks) == nil && len(blocks) == 1 && blocks[0].Type == "tool_result" {
			tasks[result.Task] = blocks[0].ToolUseID
		}
	}
	if !owned {
		return nil, false
	}
	return tasks, background
}

func verifyTaskReplies(raw []byte, offset int, id string, tail transcriptEntry, tasks map[string]string, background bool) bool {
	// conversation omits trailing hook records. Follow them from the last
	// message, allowing attachments that are siblings of tool results.
	parents := map[string]bool{tail.UUID: true}
	seen := map[string]bool{}
	for line := range bytes.SplitSeq(raw[:offset], []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var entry struct {
			UUID    string `json:"uuid"`
			Parent  string `json:"parentUuid"`
			Type    string `json:"type"`
			Subtype string `json:"subtype"`
		}
		if json.Unmarshal(line, &entry) != nil {
			return false
		}
		if parents[entry.Parent] && (entry.Type == "attachment" || entry.Type == "system" && entry.Subtype == "stop_hook_summary") {
			parents[entry.UUID] = true
		}
		seen[entry.UUID] = true
	}
	active := false
	pending := map[string]bool{}
	for line := range bytes.SplitSeq(raw[offset:], []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var entry transcriptEntry
		if json.Unmarshal(line, &entry) != nil || entry.SessionID != "" && entry.SessionID != id {
			return false
		}
		if entry.UUID == "" {
			switch entry.Type {
			case "last-prompt", "cost-state":
				continue
			case "queue-operation", "api-request", "api-request-blob", "mode", "atis-latch":
				background = false
				continue
			}
			return false
		}
		if seen[entry.UUID] || !parents[entry.Parent] || entry.Sidechain || entry.Team != "" || entry.Meta || entry.APIError {
			return false
		}
		seen[entry.UUID] = true
		switch {
		case entry.Type == "attachment" || entry.Type == "system" && entry.Subtype == "stop_hook_summary":
			parents[entry.UUID] = true
			continue
		case entry.startsTaskNotificationTurn():
			task := notificationTask(entry, tasks)
			if task == "" || len(pending) != 0 || active && tail.Message.StopReason != "end_turn" {
				return false
			}
			delete(tasks, task)
			active = true
		case active && tail.Message.StopReason != "end_turn" && (entry.Type == "assistant" || entry.Type == "user"):
			var blocks []contentBlock
			if json.Unmarshal(entry.Message.Content, &blocks) != nil || len(blocks) == 0 {
				return false
			}
			for _, block := range blocks {
				if entry.Type == "user" {
					if block.Type != "tool_result" || !pending[block.ToolUseID] {
						return false
					}
					delete(pending, block.ToolUseID)
				} else if block.Type == "tool_use" {
					pending[block.ID] = true
				}
			}
		default:
			return false
		}
		tail = entry
		parents = map[string]bool{entry.UUID: true}
	}
	return (active || background) && len(pending) == 0 && tail.Type == "assistant" && tail.Message.StopReason == "end_turn" &&
		completedStopHooks(raw, tail.UUID)
}

func notificationTask(entry transcriptEntry, tasks map[string]string) string {
	var text string
	var notice struct {
		XMLName xml.Name `xml:"task-notification"`
		Task    string   `xml:"task-id"`
		Call    string   `xml:"tool-use-id"`
	}
	if json.Unmarshal(entry.Message.Content, &text) != nil || xml.Unmarshal([]byte(text), &notice) != nil ||
		notice.Call == "" || tasks[notice.Task] != notice.Call {
		return ""
	}
	return notice.Task
}

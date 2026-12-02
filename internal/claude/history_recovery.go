package claude

import (
	"bytes"
	"encoding/json"

	"github.com/shenming0821/Sasa/internal/agent"
)

func (c *Client) recoveredCompletion(s session, saved checkpoint, turns []agent.HistoryTurn) string {
	if saved.Status != "unknown" {
		return ""
	}
	if saved.Command != "" {
		uuid, _ := c.localCommandCompletion(s, s.Digest)
		return uuid
	}
	if saved.LastUUID == "" || len(turns) == 0 || turns[len(turns)-1].ID != saved.ID {
		return ""
	}
	raw, err := c.transcript(s.ID)
	if err != nil || digest(raw) != s.Digest {
		return ""
	}
	chain, err := conversation(raw, s.ID)
	if err != nil || len(chain) == 0 {
		return ""
	}
	tail := chain[len(chain)-1]
	if tail.UUID != saved.LastUUID || tail.Type != "assistant" || tail.APIError || tail.Message.StopReason != "end_turn" {
		return ""
	}
	if completedStopHooks(raw, tail.UUID) {
		return tail.UUID
	}
	return ""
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

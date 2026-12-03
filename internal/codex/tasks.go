package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/shenming0821/Sasa/internal/agent"
)

func (c *Client) restoreSnapshotTaskLists(ctx context.Context, id string, raw json.RawMessage) json.RawMessage {
	if c.codexHome == "" {
		return raw
	}
	var snapshot struct {
		Thread struct {
			Turns []struct {
				ID string `json:"id"`
			} `json:"turns"`
		} `json:"thread"`
	}
	if json.Unmarshal(raw, &snapshot) != nil {
		return raw
	}
	turns := make([]HistoryTurn, len(snapshot.Thread.Turns))
	for i, turn := range snapshot.Thread.Turns {
		turns[i].ID = turn.ID
	}
	c.restoreTaskLists(ctx, id, turns)
	lists := make(map[string]*agent.TaskList)
	for _, turn := range turns {
		if turn.TaskList != nil {
			lists[turn.ID] = turn.TaskList
		}
	}
	if len(lists) == 0 {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	fields["sasaTaskLists"], _ = json.Marshal(lists)
	updated, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return updated
}

// Codex's history APIs omit update_plan calls. Recover accepted updates from
// its local rollout when available, restricted to turns in the native page.
func (c *Client) restoreTaskLists(ctx context.Context, threadID string, turns []HistoryTurn) {
	if len(turns) == 0 || c.codexHome == "" {
		return
	}
	db, err := openHistoryDB(c.codexHome, "state_5.sqlite")
	if err != nil {
		return
	}
	defer db.Close()
	var path string
	if db.QueryRowContext(ctx, `SELECT rollout_path FROM threads WHERE id = ?`, threadID).Scan(&path) != nil || !filepath.IsAbs(path) {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 128<<20 {
		return
	}
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	readTaskLists(ctx, io.LimitReader(file, info.Size()), turns)
}

func readTaskLists(ctx context.Context, raw io.Reader, turns []HistoryTurn) {
	targets := make(map[string]*HistoryTurn, len(turns))
	for index := range turns {
		targets[turns[index].ID] = &turns[index]
	}
	scanner := bufio.NewScanner(raw)
	scanner.Buffer(make([]byte, 64<<10), agent.MaxFrameBytes)
	var turn *HistoryTurn
	pending := map[string]agent.TaskList{}
	for scanner.Scan() {
		if ctx.Err() != nil {
			return
		}
		line := scanner.Bytes()
		if !bytes.Contains(line, []byte(`"turn_context"`)) && !bytes.Contains(line, []byte(`"task_started"`)) &&
			!bytes.Contains(line, []byte(`"update_plan"`)) && !bytes.Contains(line, []byte(`"Plan updated"`)) {
			continue
		}
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				Type      string `json:"type"`
				TurnID    string `json:"turn_id"`
				Name      string `json:"name"`
				CallID    string `json:"call_id"`
				Arguments string `json:"arguments"`
				Output    string `json:"output"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		p := record.Payload
		switch {
		case record.Type == "turn_context" || record.Type == "event_msg" && p.Type == "task_started":
			if next := targets[p.TurnID]; turn != next {
				turn = next
				clear(pending)
			}
		case turn == nil || record.Type != "response_item" || p.CallID == "":
			continue
		case p.Type == "function_call" && p.Name == "update_plan":
			var list agent.TaskList
			if len(pending) < 100 && len(p.Arguments) <= agent.MaxToolOutputBytes && json.Unmarshal([]byte(p.Arguments), &list) == nil && list.Steps != nil {
				list.Steps = list.Steps[:min(len(list.Steps), agent.MaxTaskSteps)]
				pending[p.CallID] = list
			}
		case p.Type == "function_call_output" && p.Output == "Plan updated":
			if list, ok := pending[p.CallID]; ok {
				turn.TaskList = &list
				delete(pending, p.CallID)
			}
		}
	}
}

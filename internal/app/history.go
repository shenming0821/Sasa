package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/attachment"
)

// Project persisted native turns without reviving old transport requests.
// The caller decides whether any in-progress turn belongs to a live connection.
func History(cwd, threadID string, turns []agent.HistoryTurn) (State, bool, error) {
	return projectHistory(cwd, threadID, turns, true)
}

// HistoryPage projects a native page for paging. The consumer selects a
// bounded range so even a long turn can be browsed without dropping its start.
func HistoryPage(cwd, threadID string, turns []agent.HistoryTurn) ([]*Message, error) {
	state, _, err := projectHistory(cwd, threadID, turns, false)
	return state.Messages, err
}

func projectHistory(cwd, threadID string, turns []agent.HistoryTurn, limit bool) (State, bool, error) {
	s := New(cwd)
	s.ThreadID = threadID
	unfinished := false
	for _, turn := range turns {
		if turn.ID == "" || (turn.ItemsView != "" && turn.ItemsView != "full") {
			return s, false, fmt.Errorf("历史任务标识或完整度无法确认")
		}
		s.TurnID = turn.ID
		s.Error = ""
		hasUser := false
		for _, raw := range turn.Items {
			var item struct {
				ID      string `json:"id"`
				Type    string `json:"type"`
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
					Path string `json:"path"`
					URL  string `json:"url"`
				} `json:"content"`
				Timestamp time.Time `json:"timestamp"`
			}
			if err := json.Unmarshal(raw, &item); err != nil || item.ID == "" {
				return s, false, fmt.Errorf("历史条目无法读取：%v", err)
			}
			if item.Type == "userMessage" {
				var texts []string
				var images []attachment.Image
				for _, input := range item.Content {
					if input.Type == "text" {
						texts = append(texts, input.Text)
					} else if input.Type == "localImage" || input.Type == "image" {
						images = append(images, attachment.Image{Path: input.Path, URL: input.URL})
					} else {
						texts = append(texts, "[非文本输入："+input.Type+"]")
					}
				}
				sentAt := item.Timestamp
				if sentAt.IsZero() && turn.StartedAt != nil {
					sentAt = time.Unix(*turn.StartedAt, 0)
				}
				delivery := "sent"
				if hasUser {
					delivery = "appended"
				}
				hasUser = true
				s.Messages = append(s.Messages, &Message{ID: item.ID, NativeID: item.ID, SentAt: sentAt, Role: "user", Images: images, Text: bounded(strings.Join(texts, "\n")), TurnID: turn.ID, Done: true, Delivery: delivery})
				continue
			}
			params, _ := json.Marshal(map[string]any{"threadId": threadID, "turnId": turn.ID, "item": raw})
			s.apply((agent.Event{Method: "item/completed", Params: params}).ForDisplay(), nil)
			if turn.Status == "inProgress" || turn.Status == "interrupted" {
				for _, m := range s.Messages {
					if m.ID == item.ID && m.Tool != nil && m.Tool.Status == "inProgress" {
						m.Done = false
						m.Tool.AwaitingFinal = true
					}
				}
			}
		}
		if turn.TaskList != nil {
			s.updateTaskList(turn.ID, *turn.TaskList)
		}
		if turn.Status == "inProgress" {
			unfinished = true
			s.Phase = "旧任务待核验"
		} else {
			if turn.Status != "completed" && turn.Status != "failed" && turn.Status != "interrupted" {
				return s, false, fmt.Errorf("未知历史终态：%s", turn.Status)
			}
			params, _ := json.Marshal(map[string]any{"threadId": threadID, "turn": map[string]any{
				"id": turn.ID, "status": turn.Status, "error": turn.Error,
			}})
			s.apply(agent.Event{Method: "turn/completed", Params: params}, nil)
		}
		if limit {
			s.limitDisplay()
		}
	}
	s.Sequence = len(turns)
	return s, unfinished, nil
}

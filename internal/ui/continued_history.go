package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/shenming0821/Sasa/internal/agent"
)

// Current native turns come first. Older pages keep their native items and
// cursors under their original thread IDs.
type continuedHistory struct {
	historyBackend
	sources []string // oldest first
}

func (h continuedHistory) ListTurns(ctx context.Context, id string, cursor *string) (agent.TurnsPage, error) {
	if len(h.sources) == 0 {
		return h.historyBackend.ListTurns(ctx, id, cursor)
	}
	position := struct {
		Source int
		Cursor *string
	}{Source: len(h.sources)}
	if cursor != nil {
		if err := json.Unmarshal([]byte(*cursor), &position); err != nil || position.Source < 0 || position.Source > len(h.sources) {
			return agent.TurnsPage{}, fmt.Errorf("历史会话分页位置无效")
		}
	}
	var result agent.TurnsPage
	for {
		source := id
		older := position.Source < len(h.sources)
		if older {
			source = h.sources[position.Source]
		}
		page, err := h.historyBackend.ListTurns(ctx, source, position.Cursor)
		if err != nil {
			return agent.TurnsPage{}, err
		}
		if older {
			page.Data = slices.Clone(page.Data)
			for i := range page.Data {
				if page.Data[i].Status == "inProgress" {
					page.Data[i].Status = "interrupted"
				}
			}
		} else {
			result.ReadOnly = page.ReadOnly
		}
		result.Data = append(result.Data, page.Data...)
		position.Cursor = page.NextCursor
		if position.Cursor == nil {
			position.Source--
			if position.Source < 0 {
				return result, nil
			}
		}
		if position.Cursor != nil || len(result.Data) >= recentHistoryTurns {
			encoded, err := json.Marshal(position)
			if err != nil {
				return agent.TurnsPage{}, err
			}
			next := string(encoded)
			result.NextCursor = &next
			return result, nil
		}
	}
}

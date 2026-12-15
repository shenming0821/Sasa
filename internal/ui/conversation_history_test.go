package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/codex"
)

func TestHistoryPagingKeepsGroupedToolTailVisible(t *testing.T) {
	for _, width := range []int{1000, 2560} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			items := []json.RawMessage{json.RawMessage(`{"id":"question","type":"userMessage","content":[{"type":"text","text":"Review the local backend."}]}`)}
			for index := range 210 {
				if index%30 == 0 {
					items = append(items, fmt.Appendf(nil, `{"id":"progress-%d","type":"agentMessage","text":"Checking backend configuration %d."}`, index, index))
				}
				items = append(items, fmt.Appendf(nil, `{"id":"command-%d","type":"commandExecution","status":"completed","command":"pwd","cwd":"/first"}`, index))
			}
			tail, _ := json.Marshal(map[string]any{"id": "final", "type": "agentMessage", "text": strings.Repeat("Backend is ready for local testing.\n\n", 50)})
			items = append(items, tail)
			turns := []codex.HistoryTurn{{ID: "turn", Status: "completed", Items: items}}
			b := recoveredBackend("completed")
			b.pages[0].Data = turns
			a := New(b, "test", "/first", nil)
			state, _, err := app.History("/first", "native", turns)
			if err != nil {
				t.Fatal(err)
			}
			a.State = state
			a.State.Draft = "keep this draft"
			queue := make(chan func(), 4)
			a.dispatch = func(fn func()) { queue <- fn }
			tt := native.NewTester(a.view, width, 1410)
			list := a.list.Handle.Bounds(a.readingContext)
			tt.Scroll(list.X+list.W/2, list.Y+list.H/2, 0, -100000)
			if !a.historyLoading {
				t.Fatal("scrolling to the trimmed head did not load history")
			}
			pumpUpdate(t, queue)
			tt.Frame()
			if historyIndex(a.conversationMessages(), "final") < 0 || !tt.HasText("Backend is ready for local testing.") {
				t.Fatal("loading the head removed the final reply from the visible window")
			}
			if !a.history.olderEnd || len(a.conversationMessages()) != len(items) || a.scroll.MaxY <= 0 {
				t.Fatalf("history was truncated despite fitting its row and byte budgets: count=%d scroll=%+v", len(a.conversationMessages()), a.scroll)
			}
			for _, delta := range []float32{600, -300, 100000, -100000, 100000} {
				tt.Scroll(list.X+list.W/2, list.Y+list.H/2, 0, delta)
				if a.historyLoading {
					pumpUpdate(t, queue)
					tt.Frame()
				}
				if historyIndex(a.conversationMessages(), "final") < 0 || a.State.Draft != "keep this draft" {
					t.Fatal("scrolling the complete window lost its tail or changed the draft")
				}
			}
		})
	}
}

func TestHistoryWindowBoundsGroupedToolBytes(t *testing.T) {
	var records []historyRecord
	for index := range 250 {
		records = append(records, historyRecord{message: &app.Message{
			ID: fmt.Sprint(index), Role: "tool", TurnID: "turn",
			Tool: &app.Tool{Kind: "commandExecution", Status: "completed", Output: strings.Repeat("x", 16*1024)},
		}})
	}
	rows := (&session{}).historyWindowRows(records)
	for _, older := range []bool{false, true} {
		incoming, anchor := len(records)-1, records[0].message.ID
		if older {
			incoming, anchor = 0, records[len(records)-1].message.ID
		}
		kept, _, _ := limitHistoryWindow(records, rows, anchor, incoming, older)
		size := 0
		for _, record := range kept {
			size += record.message.DisplayBytes()
		}
		if len(kept) == 0 || len(kept) == len(records) || size > app.MaxDisplayBytes {
			t.Fatalf("grouped window bypassed the byte budget: older=%v count=%d bytes=%d", older, len(kept), size)
		}
	}
}

func TestHistoryWindowCountsPartiallyRetainedToolGroups(t *testing.T) {
	var records []historyRecord
	for index := range 3 {
		records = append(records, historyRecord{message: &app.Message{
			ID: fmt.Sprintf("command-%d", index), Role: "tool",
			Tool: &app.Tool{Kind: "commandExecution", Status: "completed"},
		}})
	}
	for index := range app.MaxMessages {
		records = append(records, historyRecord{message: &app.Message{ID: fmt.Sprintf("reply-%d", index), Role: "assistant", Text: "reply"}})
	}
	rows := (&session{}).historyWindowRows(records)
	kept, droppedOlder, _ := limitHistoryWindow(records, rows, "reply-0", len(records)-1, false)
	if !droppedOlder || len(kept) != app.MaxMessages || kept[0].message.ID != "reply-0" {
		t.Fatal("removing only a group's first record incorrectly freed a display row")
	}
}

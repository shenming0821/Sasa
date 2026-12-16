package ui

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/codex"
)

func TestHistoryPrependPreservesWheelGlide(t *testing.T) {
	a := New(stubBackend{}, "test", "/first", nil)
	a.State.Messages = []*app.Message{{ID: "reply", Role: "assistant", Done: true, Text: strings.Repeat("Reading the existing response.\n\n", 100)}}
	tt := native.NewTester(a.view, 1000, 760)
	list := a.list.Handle.Bounds(a.readingContext)
	x, y := list.X+list.W/2, list.Y+list.H/2
	tt.Scroll(x, y, 0, -300)
	tt.Wheel(x, y, 0, -100)
	tt.Advance(time.Second / 60)
	before := a.rows["reply"].Bounds(a.readingContext)
	a.installHistoryBatch([]historyRecord{{message: &app.Message{ID: "older", Role: "assistant", Done: true, Text: "Earlier history."}}}, true, true)
	tt.Frame()
	anchored := a.rows["reply"].Bounds(a.readingContext)
	if math.Abs(float64(anchored.Y+conversationSpacing(a.projectedRows, 1)-before.Y)) > .5 {
		t.Fatalf("page moved the response during a wheel glide: before=%+v after=%+v", before, anchored)
	}
	tt.Advance(time.Second / 60)
	after := a.rows["reply"].Bounds(a.readingContext)
	if after.Y <= anchored.Y || after.Y-anchored.Y > 100 {
		t.Fatalf("page stopped or jumped the wheel glide: anchored=%+v after=%+v", anchored, after)
	}
}

func TestHistoryPrependKeepsReadingPositionAcrossGroupMerge(t *testing.T) {
	for _, inset := range []float32{0, 15.5} {
		for _, wheel := range []float32{0, -7.25} {
			t.Run(fmt.Sprintf("inset=%g/wheel=%g", inset, wheel), func(t *testing.T) {
				a := New(stubBackend{}, "test", "/first", nil)
				command := func(id string) *app.Message {
					return &app.Message{ID: id, Role: "tool", TurnID: "turn", Done: true,
						Tool: &app.Tool{Kind: "commandExecution", Status: "completed", Command: "pwd"}}
				}
				for index := range app.MaxMessages - 1 {
					a.State.Messages = append(a.State.Messages, command(fmt.Sprintf("command-%d", index)))
				}
				a.State.Messages = append(a.State.Messages, &app.Message{ID: "final", Role: "assistant", TurnID: "turn", Done: true,
					Text: strings.Repeat("Backend is ready for local testing.\n\n", 70)})
				tt := native.NewTester(a.view, 1000, 760)
				a.list.ScrollTo(0, native.Start)
				tt.Frame()
				list := a.list.Handle.Bounds(a.readingContext)
				tt.Scroll(list.X+list.W/2, list.Y+list.H/2, 0, inset)
				before := a.rows["final"].Bounds(a.readingContext)
				expectedWheel := max(-a.scroll.Y, wheel)
				records := []historyRecord{
					{message: &app.Message{ID: "question", Role: "user", TurnID: "turn", Done: true, Text: "Review the backend."}},
					{message: &app.Message{ID: "progress", Role: "assistant", TurnID: "turn", Done: true, Text: "Checking the configuration."}},
					{message: command("older-command")},
				}
				a.installHistoryBatch(records, true, true)
				if wheel == 0 {
					tt.Frame()
				} else {
					// Input may arrive after the async page callback and before
					// its layout. Anchoring must include that movement too.
					tt.Scroll(list.X+list.W/2, list.Y+list.H/2, 0, wheel)
				}
				for frame := range 3 {
					after := a.rows["final"].Bounds(a.readingContext)
					if math.Abs(float64(after.Y-(before.Y-expectedWheel))) > .5 {
						t.Fatalf("page shifted the reading position at frame %d: before=%+v after=%+v wheel=%g", frame, before, after, wheel)
					}
					tt.Frame()
				}
			})
		}
	}
}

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
			if state.DisplayTrimmed || len(state.Messages) != len(items) {
				t.Fatal("the live window counted grouped commands as separate rows")
			}
			// Simulate a partial window after an earlier byte-limit eviction.
			state.Messages = state.Messages[len(state.Messages)-app.MaxMessages:]
			state.DisplayTrimmed = true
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

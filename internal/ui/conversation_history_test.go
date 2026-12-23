package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/codex"
)

func TestOlderHistoryBoundaryMissingKeepsCurrentWindow(t *testing.T) {
	b := recoveredBackend("completed")
	cursor := "older"
	b.pages[0].NextCursor = &cursor
	b.pages = append(b.pages, codex.TurnsPage{Data: []codex.HistoryTurn{{
		ID: "earlier", Status: "completed",
		Items: []json.RawMessage{json.RawMessage(`{"id":"older-reply","type":"agentMessage","text":"earlier result"}`)},
	}}})
	a := New(b, "test", "/first", nil)
	a.State.ThreadID = "native"
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	a.State.DisplayTrimmed = true
	a.State.Draft = "keep draft"
	// A native compaction dropped the messages that anchored the live window.
	b.pages[0] = codex.TurnsPage{Data: []codex.HistoryTurn{{
		ID: "compact", Status: "completed",
		Items: []json.RawMessage{
			json.RawMessage(`{"id":"summary","type":"userMessage","content":[{"type":"text","text":"summary"}]}`),
			json.RawMessage(`{"id":"recent","type":"agentMessage","text":"recent result"}`),
		},
	}}}
	a.loadOlder()
	if !a.historyLoading {
		t.Fatal("expected an older history request")
	}
	pumpUpdate(t, queue)
	if a.State.Error != "" || a.State.Draft != "keep draft" || a.hasOlderHistory() || !a.history.olderEnd {
		t.Fatalf("missing native boundary broke the live window: error=%q draft=%q older=%v end=%v",
			a.State.Error, a.State.Draft, a.hasOlderHistory(), a.history.olderEnd)
	}
	if messages := a.conversationMessages(); len(messages) != 3 || messages[0].ID != "u" || messages[2].ID != "reply" {
		t.Fatalf("existing messages changed after the boundary ended older paging: %+v", messages)
	}
	a.loadOlder()
	if a.historyLoading {
		t.Fatal("an exhausted native boundary restarted older paging")
	}
}

func TestJumpMissingHistoryTargetKeepsCurrentWindow(t *testing.T) {
	b := recoveredBackend("completed")
	a := New(b, "test", "/first", nil)
	a.State.ThreadID = "native"
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	a.recoverSession(a.session)
	pumpUpdate(t, queue)
	a.jumpToMessage("missing", nil, native.Start)
	if !a.historyLoading {
		t.Fatal("expected a history jump request")
	}
	pumpUpdate(t, queue)
	if a.State.Error != "" || a.State.Notice != "该消息已不在当前原生历史中，保留当前阅读位置" || a.historyLoading || a.history.jumping {
		t.Fatalf("missing jump target interrupted the current view: error=%q notice=%q loading=%v jumping=%v",
			a.State.Error, a.State.Notice, a.historyLoading, a.history.jumping)
	}
	if messages := a.conversationMessages(); len(messages) != 3 || messages[0].ID != "u" || messages[2].ID != "reply" {
		t.Fatalf("missing jump target replaced the current messages: %+v", messages)
	}
}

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

func TestHistoryBatchCountsDisplayedRows(t *testing.T) {
	question := &app.Message{ID: "question", Role: "user", TurnID: "turn", Timing: &app.TurnTiming{Finished: time.Now()}}
	process := []*app.Message{question}
	var commands []*app.Message
	for i := range historyBatchRows + 10 {
		process = append(process, &app.Message{ID: fmt.Sprintf("reply-%d", i), Role: "assistant", TurnID: "turn", Text: "progress"})
		commands = append(commands, &app.Message{ID: fmt.Sprintf("command-%d", i), Role: "tool", TurnID: "turn", Tool: &app.Tool{Kind: "commandExecution"}})
	}
	for _, older := range []bool{false, true} {
		for _, messages := range [][]*app.Message{process, commands} {
			if got := historyBatch(messages, nil, older, nil); len(got) != len(messages) {
				t.Fatalf("split a folded process or command group: older=%v got=%d", older, len(got))
			}
		}
		expanded := map[string]bool{"question": true}
		got := historyBatch(process, nil, older, expanded)
		if len(got) != historyBatchRows || older && got[len(got)-1].message != process[len(process)-1] || !older && got[0].message != question {
			t.Fatalf("expanded page has wrong size or edge: older=%v got=%d", older, len(got))
		}
		other := &app.Message{ID: "other", Role: "user", TurnID: "other"}
		messages := append([]*app.Message{other}, process...)
		if older {
			messages = append(process, other)
		}
		if got := historyBatch(messages, nil, older, expanded); len(got) != 1 || got[0].message != other {
			t.Fatalf("split a second turn across pages: older=%v got=%d", older, len(got))
		}
	}
	question.Text = strings.Repeat("x", historyBatchBytes)
	if got := historyBatch(process, nil, true, nil); len(got) != historyBatchRows {
		t.Fatalf("removing the question exposed %d progress rows", len(got))
	}
}

type countingHistoryBackend struct {
	*recoveryBackend
	reads atomic.Int32
}

func (b *countingHistoryBackend) ListTurns(ctx context.Context, thread string, cursor *string) (codex.TurnsPage, error) {
	b.reads.Add(1)
	return b.recoveryBackend.ListTurns(ctx, thread, cursor)
}

func TestHistoryReusesPageAboveLiveTail(t *testing.T) {
	b := &countingHistoryBackend{recoveryBackend: recoveredBackend("completed")}
	a := New(b, "test", "/first", nil)
	a.State.ThreadID = "native"
	a.State.DisplayTrimmed = true
	a.index.ready = true
	live := &app.Message{ID: "reply", Role: "assistant", Text: strings.Repeat("Latest answer.\n\n", 25), Done: true}
	a.State.Messages = []*app.Message{live}
	queue := make(chan func(), 4)
	a.dispatch = func(fn func()) { queue <- fn }
	tt := native.NewTester(a.view, 1000, 760)
	list := a.list.Handle.Bounds(a.readingContext)
	x, y := list.X+list.W/2, list.Y+list.H/2
	for pass := range 2 {
		tt.Scroll(x, y, 0, -40)
		if !a.historyLoading || a.scroll.MaxY-a.scroll.Y < 39 {
			t.Fatalf("pass %d lost input before prepend: %+v", pass, a.scroll)
		}
		before := a.readingPosition()
		pumpUpdate(t, queue)
		tt.Frame()
		after := a.readingPosition()
		// Compare the text position, excluding the row's leading gap.
		shift := (after.inset - after.gap) - (before.inset - before.gap)
		if len(a.conversationMessages()) != 3 || before.id != after.id || math.Abs(float64(shift)) > 0.5 {
			t.Fatalf("pass %d moved the anchor: %+v -> %+v", pass, before, after)
		}
		tt.Scroll(x, y, 0, 10000)
		tt.Frame()
		if a.history.messages != nil || !a.list.AtEnd() {
			t.Fatalf("pass %d failed to return to live tail", pass)
		}
	}
	if reads := b.reads.Load(); reads != 1 {
		t.Fatalf("read the same history page %d times", reads)
	}
	replacement := *live
	a.State.Messages[0] = &replacement
	a.loadOlder()
	pumpUpdate(t, queue)
	if b.reads.Load() != 2 {
		t.Fatal("reused history across a replaced live boundary")
	}
	a.resetConversationIndex()
	if a.recentPage.edge != nil {
		t.Fatal("history cache survived a conversation reset")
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

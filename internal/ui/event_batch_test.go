package ui

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
)

func deliveryEvent(method, thread, turn, delta string) agent.Event {
	params, _ := json.Marshal(map[string]any{"threadId": thread, "turnId": turn, "delta": delta})
	return agent.Event{Method: method, Params: params}
}

func TestStreamBatchScopeAndControlFlush(t *testing.T) {
	a := New(nil, "test", "/tmp", nil)
	a.State.ThreadID = "one"
	batch := []agent.Event{
		deliveryEvent("item/agentMessage/delta", "two", "turn", "text"),
		deliveryEvent("item/commandExecution/outputDelta", "two", "turn", "output"),
	}
	if !scopeStreamBatch(batch) || a.applyBatch(batch) || a.session.accepts(batch[0]) {
		t.Fatal("unrelated stream reached the selected session")
	}
	a.State.ThreadID = "two"
	if !a.session.accepts(batch[0]) || !a.session.accepts(batch[1]) {
		t.Fatal("missing stream owner")
	}
	for _, control := range []agent.Event{
		{Method: "turn/completed"}, {Method: "sasa/disconnected"},
		{Method: "item/commandExecution/requestApproval", ID: json.RawMessage("1")},
		{Method: "item/agentMessage/delta", Params: json.RawMessage("{}")},
	} {
		if scopeStreamBatch(append(batch, control)) {
			t.Fatal("control or unscoped event deferred", control.Method)
		}
	}
}

func TestBackgroundStreamRefreshCoalescesAndFlushes(t *testing.T) {
	var refresh streamRefresh
	defer refresh.reset()
	frames := make(chan struct{}, 4)
	draw := func() { frames <- struct{}{} }
	now := time.Now()
	refresh.request(now, false, draw)
	timer := refresh.timer
	for i := range 100 {
		refresh.request(now.Add(time.Duration(i)*time.Millisecond), false, draw)
	}
	if timer == nil || timer != refresh.timer {
		t.Fatal("background stream rescheduled its frame")
	}
	select {
	case <-frames:
	case <-time.After(2 * time.Second):
		t.Fatal("missing trailing frame")
	}
	refresh.request(time.Now(), false, draw)
	refresh.request(time.Now(), true, draw)
	if refresh.timer != nil || len(frames) != 1 {
		t.Fatal("foreground update did not flush immediately")
	}
}

func TestFirstContentAndInteractionsFlushWithoutTimer(t *testing.T) {
	for _, event := range []agent.Event{
		deliveryEvent("item/agentMessage/delta", "one", "turn", "first"),
		{Method: "item/started", Params: json.RawMessage(`{"threadId":"one","turnId":"turn","item":{"type":"commandExecution"}}`)},
		{Method: "item/tool/requestUserInput", ID: json.RawMessage(`"request"`)},
		{Method: "item/commandExecution/requestApproval", ID: json.RawMessage(`"request"`)},
		{Method: "turn/completed"},
		{Method: "sasa/disconnected"},
	} {
		t.Run(event.Method, func(t *testing.T) {
			delivery := eventDelivery{}
			done := make(chan []agent.Event, 1)
			shutdown := make(chan struct{})
			defer close(shutdown)
			go func() { done <- delivery.collect(event, make(chan agent.Event), make(chan time.Time), shutdown) }()
			select {
			case batch := <-done:
				if len(batch) != 1 || batch[0].Method != event.Method {
					t.Fatal("immediate event changed", batch)
				}
			case <-time.After(time.Second):
				t.Fatal("event waited for a timer that never fired")
			}
		})
	}
}

func TestLaterDeltasCoalesceAndApprovalFlushesInOrder(t *testing.T) {
	delivery := eventDelivery{}
	first := deliveryEvent("item/agentMessage/delta", "one", "turn", "first")
	if !delivery.immediate(first) || delivery.immediate(first) {
		t.Fatal("only the first content should bypass batching")
	}
	if !delivery.immediate(deliveryEvent("item/agentMessage/delta", "two", "turn", "other session")) ||
		!delivery.immediate(deliveryEvent("item/agentMessage/delta", "one", "next", "next turn")) {
		t.Fatal("first-output state crossed session or turn")
	}
	events := make(chan agent.Event, 3)
	events <- deliveryEvent("item/agentMessage/delta", "one", "turn", "third")
	events <- agent.Event{Method: "approval", ID: json.RawMessage(`1`)}
	batch := delivery.collect(deliveryEvent("item/agentMessage/delta", "one", "turn", "second"), events, make(chan time.Time), make(chan struct{}))
	if len(batch) != 3 || batch[0].Method != "item/agentMessage/delta" || batch[2].Method != "approval" {
		t.Fatal("approval reordered or delayed buffered text", batch)
	}
	tick := make(chan time.Time, 1)
	tick <- time.Time{}
	if batch := delivery.collect(first, make(chan agent.Event), tick, make(chan struct{})); len(batch) != 1 {
		t.Fatal("later text did not flush on timer")
	}
}

func TestWhitespaceDoesNotConsumeFirstVisibleOutput(t *testing.T) {
	delivery := eventDelivery{}
	if delivery.immediate(deliveryEvent("item/agentMessage/delta", "one", "turn", " \n")) ||
		delivery.immediate(agent.Event{Method: "item/started", Params: json.RawMessage(`{"item":{"type":"agentMessage","text":""}}`)}) {
		t.Fatal("empty content consumed first output")
	}
	if !delivery.immediate(deliveryEvent("item/agentMessage/delta", "one", "turn", "visible")) {
		t.Fatal("first visible output was delayed")
	}
}

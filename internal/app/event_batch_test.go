package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/shenming0821/Sasa/internal/agent"
)

func TestEventBatchMatchesIndividualEventsAcrossTrimming(t *testing.T) {
	initial := func() State {
		s := New("/tmp")
		s.ThreadID, s.TurnID, s.Busy = "thread", "turn", true
		for i := range MaxMessages - 1 {
			s.Messages = append(s.Messages, &Message{ID: fmt.Sprint(i), Role: "assistant", Done: true, Text: "older reply"})
		}
		return s
	}
	plain, batched := initial(), initial()
	updates := batched.EventBatch()
	delta := func(method, item, text string) agent.Event {
		params, _ := json.Marshal(map[string]string{"threadId": "thread", "turnId": "turn", "itemId": item, "delta": text})
		return agent.Event{Method: method, Params: params}
	}
	events := []agent.Event{
		delta("item/agentMessage/delta", "reply", "first"),
		delta("item/commandExecution/outputDelta", "tool", strings.Repeat("x", MaxToolBytes+1)),
		delta("item/agentMessage/delta", "reply", " second"),
		delta("item/commandExecution/outputDelta", "tool", "truncated tail"),
		{Method: "item/completed", Params: json.RawMessage(`{"threadId":"thread","turnId":"turn","item":{"id":"reply","type":"agentMessage","text":"final"}}`)},
		delta("item/plan/delta", "plan", "next"),
	}
	for _, event := range events {
		plain.Apply(event)
		updates.Apply(event)
		want, _ := json.Marshal(plain.Messages)
		got, _ := json.Marshal(batched.Messages)
		if !bytes.Equal(want, got) || plain.DisplayTrimmed != batched.DisplayTrimmed {
			t.Fatalf("batched state differs after %s", event.Method)
		}
	}
}

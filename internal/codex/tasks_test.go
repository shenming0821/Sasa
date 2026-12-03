package codex

import (
	"context"
	"strings"
	"testing"
)

func TestReadTaskListsRestoresOnlyAcceptedUpdatesForRequestedTurns(t *testing.T) {
	rollout := strings.NewReader(`
{"type":"turn_context","payload":{"turn_id":"older"}}
{"type":"response_item","payload":{"type":"function_call","name":"update_plan","call_id":"first","arguments":"{\"plan\":[{\"step\":\"older\",\"status\":\"completed\"}]}"}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"first","output":"Plan updated"}}
{"type":"event_msg","payload":{"type":"task_started","turn_id":"current"}}
{"type":"response_item","payload":{"type":"function_call","name":"update_plan","call_id":"second","arguments":"{\"plan\":[{\"step\":\"current\",\"status\":\"inProgress\"}]}"}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"second","output":"Plan updated"}}
{"type":"response_item","payload":{"type":"function_call","name":"update_plan","call_id":"third","arguments":"{\"plan\":[{\"step\":\"unconfirmed\",\"status\":\"completed\"}]}"}}
{"type":"turn_context","payload":{"turn_id":"later"}}
{"type":"response_item","payload":{"type":"function_call_output","call_id":"third","output":"Plan updated"}}
`)
	turns := []HistoryTurn{{ID: "current"}, {ID: "later"}}
	readTaskLists(context.Background(), rollout, turns)
	if list := turns[0].TaskList; list == nil || len(list.Steps) != 1 || list.Steps[0].Text != "current" || turns[1].TaskList != nil {
		t.Fatalf("incorrect recovered progress: %+v", list)
	}
}

package app

import "testing"

func TestTurnPlanProgressReplacesOnlyCurrentTaskList(t *testing.T) {
	s := New("/project")
	s.ThreadID = "thread"
	s.Begin("task")
	apply(&s, "turn/started", `{"threadId":"thread","turn":{"id":"turn"}}`)
	apply(&s, "turn/plan/updated", `{"threadId":"thread","turnId":"turn","plan":[{"step":"检查","status":"inProgress"},{"step":"验证","status":"pending"}]}`)
	card := s.Messages[1]
	apply(&s, "item/plan/delta", `{"threadId":"thread","turnId":"turn","itemId":"proposal","delta":"方案"}`)
	apply(&s, "turn/plan/updated", `{"threadId":"thread","turnId":"turn","plan":[{"step":"检查","status":"completed"}]}`)
	apply(&s, "turn/plan/updated", `{"threadId":"other","turnId":"turn","plan":[]}`)
	apply(&s, "turn/plan/updated", `{"threadId":"thread","turnId":"other","plan":[]}`)
	apply(&s, "turn/completed", `{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`)
	apply(&s, "turn/plan/updated", `{"threadId":"thread","turnId":"turn","plan":[]}`)
	if len(s.Messages) != 3 || s.Messages[1] != card || card.Plan ||
		len(card.TaskList.Steps) != 1 || card.TaskList.Steps[0].Status != "completed" || !s.Messages[2].Plan {
		t.Fatalf("incorrect progress or proposed plan: %+v", card.TaskList)
	}
}

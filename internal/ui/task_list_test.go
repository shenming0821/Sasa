package ui

import (
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

func TestTaskListDisclosureKeepsChoiceAcrossProgressUpdates(t *testing.T) {
	a := New(nil, "test", "/tmp", nil)
	m := &app.Message{ID: "task-list:turn", Role: "taskList", TaskList: &agent.TaskList{Steps: []agent.TaskStep{
		{Text: "检查", Status: "completed"}, {Text: "验证", Status: "inProgress"}, {Text: "整理", Status: "pending"},
	}}}
	tt := native.NewTester(func(c *native.Context) { a.taskList(c, m) }, 500, 300)
	if !tt.HasText("任务 1/3 · 验证") || tt.HasText("整理") {
		t.Fatal("incorrect collapsed task list")
	}
	if err := tt.Click("任务列表"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if _, ok := tt.Find("待办 整理"); !ok {
		t.Fatal("pending step is missing after expansion")
	}
	m.TaskList.Steps[1].Status = "completed"
	tt.Frame()
	if !tt.HasText("任务 2/3 · 整理") {
		t.Fatal("progress did not update")
	}
	if _, ok := tt.Find("已完成 验证"); !ok {
		t.Fatal("completed step is missing after update")
	}
}

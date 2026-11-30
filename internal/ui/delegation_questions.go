package ui

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/delegation"
)

const delegationQuestionPrefix = "Sasa delegated question "

func delegationQuestionID(task delegation.Task, request agent.Interaction) string {
	digest := sha256.Sum256([]byte(task.ID + "\x00" + request.TurnID + "\x00" + string(request.ID)))
	return fmt.Sprintf("%x", digest[:16])
}

func relayableQuestion(request *app.Interaction) bool {
	if request.Status != "待处理" || request.Request.Method != "item/tool/requestUserInput" || len(request.Request.Questions) == 0 {
		return false
	}
	for _, question := range request.Request.Questions {
		if question.IsSecret {
			return false
		}
	}
	return true
}

func delegationQuestionNotice(taskID, questionID string) string {
	return delegationQuestionPrefix + taskID + " " + questionID +
		". Use task_question with these taskId and questionId values."
}

func (a *App) delegationQuestionLabel(text string) string {
	rest, ok := strings.CutPrefix(text, delegationQuestionPrefix)
	if !ok || a.application().delegation == nil {
		return ""
	}
	taskID, tail, ok := strings.Cut(rest, " ")
	questionID, _, found := strings.Cut(tail, ".")
	if !ok || !found || len(questionID) != 32 || text != delegationQuestionNotice(taskID, questionID) {
		return ""
	}
	if task, err := a.application().ownedDelegation(a.id, taskID); err == nil {
		return "子任务「" + task.Title + "」有待回答的问题"
	}
	return ""
}

func (a *App) progressDelegationQuestions() {
	state := a.delegation
	var active map[string]bool
	for _, task := range state.tasks {
		if task.Status != delegation.Waiting || task.CancelRequested {
			continue
		}
		child, parent := a.findDelegationSession(task.Child), a.findDelegationSession(task.Parent)
		if child == nil || parent == nil || child.State.ThreadID != task.ChildThread || parent.State.ThreadID != task.ParentThread ||
			child.State.TurnID != task.ChildTurn || !child.State.Busy || child.State.Disconnected || child.State.Stopping() {
			continue
		}
		if !parent.loaded {
			a.recoverDelegationSession(parent)
			continue
		}
		bound := a.forSession(parent)
		if branch, ok := bound.activeDelegation(); ok && branch.CancelRequested {
			continue
		}
		parent.delegationDispatch = true
		for _, request := range child.State.PendingInteractions() {
			if !relayableQuestion(request) || request.Request.TurnID != task.ChildTurn {
				continue
			}
			id := delegationQuestionID(task, request.Request)
			sent := state.questions[id]
			if !sent && len(parent.pendingInputs) == 0 && bound.canSubmitTask() {
				bound.sendInputForMessage(delegationQuestionNotice(task.ID, id), nil, false, "delegation-question-"+id, bound.delegationContinuationOptions())
				sent = true
			}
			if sent {
				if active == nil {
					active = make(map[string]bool)
				}
				active[id] = true
			}
		}
		parent.delegationDispatch = false
	}
	state.questions = active
}

func (a *App) callDelegationQuestion(ctx context.Context, owner int, args json.RawMessage) (any, error) {
	var input struct {
		TaskID     string              `json:"taskId"`
		QuestionID string              `json:"questionId"`
		Action     string              `json:"action"`
		Answers    map[string][]string `json:"answers"`
	}
	if err := delegation.DecodeArguments(args, &input); err != nil {
		return nil, err
	}
	return delegationOnUI(ctx, a, func() (any, error) {
		task, err := a.ownedDelegation(owner, input.TaskID)
		if err != nil {
			return nil, err
		}
		parent, child := a.findDelegationSession(owner), a.findDelegationSession(task.Child)
		if !parent.State.Busy || parent.State.TurnID == "" || parent.State.Stopping() || parent.State.Disconnected ||
			task.Status != delegation.Waiting || task.CancelRequested || child == nil || !child.State.Busy ||
			child.State.Disconnected || child.State.Stopping() || child.State.ThreadID != task.ChildThread || child.State.TurnID != task.ChildTurn {
			return nil, fmt.Errorf("子任务问题已失效")
		}
		for _, request := range child.State.PendingInteractions() {
			if request.Request.TurnID != task.ChildTurn || !relayableQuestion(request) || delegationQuestionID(task, request.Request) != input.QuestionID {
				continue
			}
			switch input.Action {
			case "read":
				return map[string]any{"questions": request.Request.Questions}, nil
			case "respond":
				response, err := delegatedQuestionResponse(request, input.Answers)
				if err != nil {
					return nil, err
				}
				a.forSession(child).answer(request, response)
				if request.Status != "提交中" {
					return nil, fmt.Errorf("原生问题响应未提交")
				}
				return map[string]string{"status": "submitting"}, nil
			default:
				return nil, fmt.Errorf("未知的问题操作")
			}
		}
		return nil, fmt.Errorf("问题已处理，或需要用户在子会话中回答")
	})
}

func delegatedQuestionResponse(request *app.Interaction, answers map[string][]string) (any, error) {
	snapshot := app.Interaction{Request: request.Request, Status: "待处理", Answers: make([]string, len(request.Request.Questions)),
		Selections: make(map[string][]string)}
	if len(answers) != len(request.Request.Questions) {
		return nil, fmt.Errorf("请提供每个问题的答案")
	}
	for index, question := range request.Request.Questions {
		values := answers[question.ID]
		if len(values) == 0 || !question.MultiSelect && len(values) != 1 {
			return nil, fmt.Errorf("问题 %q 的答案数量无效", question.ID)
		}
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				return nil, fmt.Errorf("问题 %q 的答案为空", question.ID)
			}
		}
		if question.MultiSelect {
			snapshot.Selections[question.ID] = values
		} else {
			snapshot.Answers[index] = values[0]
		}
	}
	return snapshot.Submit(nil)
}

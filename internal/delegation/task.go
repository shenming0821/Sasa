package delegation

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/shenming0821/Sasa/internal/agent"
)

const Instructions = `Use native subagents for ordinary same-runtime parallel work. Use the Sasa orchestration tools to delegate to another runtime, run a background task, or use a separate checkout. Call orchestrator_capabilities before the first delegate_task. Give each child a self-contained task without credentials. The default is async. When a running task will wake this conversation, continue other work or end your turn. On the completion message, call task_status with the supplied taskId. Use task_cancel to stop an unwanted task.`

const QuestionInstructions = `On a question notice, use task_question to read the child's question. Answer only when the task or the user's instructions provide the answer. Otherwise ask the user, then relay their answer.`

type Target struct {
	Runtime          agent.AgentKind   `json:"runtime"`
	Model            string            `json:"model"`
	Effort           string            `json:"effort"`
	ProviderInstance string            `json:"providerInstanceId,omitempty"`
	Options          map[string]string `json:"options,omitempty"`
}

type Request struct {
	Task            string `json:"task"`
	Title           string `json:"title"`
	Target          Target `json:"target"`
	Isolation       string `json:"isolation"`
	Mode            string `json:"mode"`
	TimeoutMS       int    `json:"timeoutMs"`
	ClientRequestID string `json:"clientRequestId"`
	Role            string `json:"role,omitempty"`
	RuntimeMode     string `json:"runtimeMode,omitempty"`
	InteractionMode string `json:"interactionMode,omitempty"`
}

func (request *Request) Validate() error {
	request.Task = strings.TrimSpace(request.Task)
	request.Title, _, _ = strings.Cut(strings.TrimSpace(request.Title), "\n")
	if request.Task == "" || len(request.Task) > 64<<10 || utf8.RuneCountInString(request.Title) > 100 || len(request.ClientRequestID) > 128 {
		return fmt.Errorf("任务正文或标题无效")
	}
	if request.Target.Runtime != "" && request.Target.Runtime != agent.Codex && request.Target.Runtime != agent.Claude {
		return fmt.Errorf("目标 Runtime 无效")
	}
	if request.Isolation == "" {
		request.Isolation = "shared"
	}
	if request.Isolation != "shared" && request.Isolation != "worktree" {
		return fmt.Errorf("隔离模式须为 shared 或 worktree")
	}
	if request.Mode == "" {
		request.Mode = "async"
	}
	if request.Mode != "async" && request.Mode != "wait" {
		return fmt.Errorf("执行模式须为 async 或 wait")
	}
	if request.TimeoutMS < 0 {
		return fmt.Errorf("等待时间不能为负数")
	}
	switch request.Role {
	case "", "implementation", "research", "review", "design", "test", "general":
	default:
		return fmt.Errorf("任务角色无效")
	}
	switch request.RuntimeMode {
	case "", "inherit", "read-only", "approval-required":
	default:
		return fmt.Errorf("子会话权限模式无效")
	}
	switch request.InteractionMode {
	case "", "inherit", "plan", "default":
	default:
		return fmt.Errorf("子会话交互模式无效")
	}
	for key, value := range request.Target.Options {
		if strings.TrimSpace(value) == "" || (key != "reasoningEffort" && key != "serviceTier") {
			return fmt.Errorf("不支持的模型选项 %q", key)
		}
		if key == "reasoningEffort" && request.Target.Effort != "" && value != request.Target.Effort {
			return fmt.Errorf("推理强度选项冲突")
		}
	}
	return nil
}

const (
	Preparing   = "preparing"
	Running     = "running"
	Waiting     = "waiting"
	Cancelling  = "cancelling"
	Completed   = "completed"
	Failed      = "failed"
	Interrupted = "interrupted"
	Unknown     = "unknown"
)

type Task struct {
	ID                string
	Parent            int
	ParentThread      string
	ParentTurn        string
	Child             int
	ChildThread       string
	ChildTurn         string
	Runtime           agent.AgentKind
	RuntimeKey        string
	Model             string
	Title             string
	Cwd               string
	Isolation         string
	RequestKey        string
	RequestDigest     string
	Status            string
	CleanupTurnStatus string `json:",omitempty"`
	Summary           string
	StartedAt         time.Time `json:",omitzero"`
	FinishedAt        time.Time `json:",omitzero"`
	ReadOnly          bool
	TurnOptions       agent.TurnOptions `json:",omitzero"`
	Role              string            `json:",omitempty"`
	BranchStatus      string            `json:",omitempty"`
	CancelRequested   bool              `json:",omitempty"`
	Wake              bool
	Delivery          string
}

func (task Task) Terminal() bool {
	return task.Status == Completed || task.Status == Failed || task.Status == Interrupted
}

func (task Task) Notice() string {
	return fmt.Sprintf("Sasa delegated task %s reached a terminal state. Use task_status with taskId %s to read the result.", task.ID, task.ID)
}

type Result struct {
	TaskID       string          `json:"taskId"`
	ChildSession int             `json:"childSessionId,omitempty"`
	Runtime      agent.AgentKind `json:"runtime"`
	Model        string          `json:"model,omitempty"`
	Status       string          `json:"status"`
	WorkState    string          `json:"workState"`
	Cwd          string          `json:"cwd"`
	Summary      string          `json:"summary,omitempty"`
	Role         string          `json:"role,omitempty"`
	WaitTimedOut bool            `json:"waitTimedOut,omitempty"`
	Next         string          `json:"next,omitempty"`
}

func (task Task) Result() Result {
	result := Result{
		TaskID: task.ID, ChildSession: task.Child, Runtime: task.Runtime, Model: task.Model,
		Status: task.Status, Cwd: task.Cwd, Summary: task.Summary, WorkState: "working", Role: task.Role,
	}
	switch {
	case task.Terminal():
		result.WorkState = "result_available"
	case task.Status == Unknown:
		result.WorkState = "verification_required"
	case task.Wake:
		result.Next = "Completion wakes this session. Continue other work or end your turn."
	}
	return result
}

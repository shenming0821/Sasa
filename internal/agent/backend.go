package agent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/shenming0821/Sasa/internal/attachment"
)

type BackgroundTerminal struct {
	ItemID    string `json:"itemId"`
	ProcessID string `json:"processId"`
	Command   string `json:"command"`
	Cwd       string `json:"cwd"`
}

type BackgroundTerminalBackend interface {
	ListBackgroundTerminals(context.Context, string) ([]BackgroundTerminal, error)
	TerminateBackgroundTerminal(context.Context, string, string) error
}

var ErrUnsupported = errors.New("当前 Agent 不支持此能力")

var ErrHistoryBoundaryUnavailable = errors.New("此会话已压缩，暂时无法定位编辑边界")

type NotSubmittedError struct {
	Err error
}

func (err *NotSubmittedError) Error() string { return err.Err.Error() }

func (err *NotSubmittedError) Unwrap() error { return err.Err }

// Backend is the minimum task loop. Optional capabilities use interface assertions.
type Backend interface {
	StartThread(context.Context, string) (Thread, error)
	Send(context.Context, string, string) (Turn, error)
	Interrupt(context.Context, string, string) error
	Events() <-chan Event
}

// ThreadPermissions applies only to a fresh thread explicitly copied by the user.
type ThreadPermissions struct {
	Policy, Sandbox string
}

type permissionsKey struct{}

func WithThreadPermissions(ctx context.Context, permissions ThreadPermissions) context.Context {
	return context.WithValue(ctx, permissionsKey{}, permissions)
}

func CopiedPermissions(ctx context.Context) ThreadPermissions {
	value, _ := ctx.Value(permissionsKey{}).(ThreadPermissions)
	return value
}

type ModelCatalog interface {
	ListModels(context.Context) ([]Model, error)
}

type ModelSender interface {
	SendWithModel(context.Context, string, string, []Skill, []attachment.Image, string) (Turn, error)
	DefaultModel(context.Context, string) (string, error)
}

// TurnOptions carries per-send overrides the user picked in the model menu.
// Empty fields inherit the runtime's own defaults.
type TurnOptions struct {
	Model       string
	Effort      string
	ServiceTier string
	Mode        InteractionMode
}

// Empty preserves native configuration; Default explicitly leaves plan mode.
type InteractionMode string

const (
	ModePlan    InteractionMode = "plan"
	ModeDefault InteractionMode = "default"
)

func (mode InteractionMode) Valid() bool {
	return mode == "" || mode == ModePlan || mode == ModeDefault
}

type OptionSender interface {
	SendWithOptions(context.Context, string, string, []Skill, []attachment.Image, TurnOptions) (Turn, error)
}

type TurnSteerer interface {
	Steer(context.Context, string, string, string, string, []Skill, []attachment.Image) error
}

type SkillCatalog interface {
	ListSkills(context.Context, string) ([]SkillsEntry, error)
}

type ApprovalResponder interface {
	Respond(json.RawMessage, any) error
}

type IntentResponder interface {
	RespondApproval(context.Context, ApprovalIntent) error
}

type HistoryBackend interface {
	ResumeThread(context.Context, string) (ResumedThread, error)
	ListTurns(context.Context, string, *string) (TurnsPage, error)
	ListThreads(context.Context, *string) (ThreadsPage, error)
}

// InterruptedTurnConfirmer settles an unconfirmed turn as interrupted after the
// user reviews its incomplete native history. It never replays the input.
type InterruptedTurnConfirmer interface {
	ConfirmInterruptedTurn(context.Context, string, string) (ResumedThread, error)
}

type HistoryResponder interface {
	RespondHistory(context.Context, string) (RecoveryResult, error)
}

type Reconciler interface {
	ReadThread(context.Context, string) (json.RawMessage, error)
}

type ThreadReader interface {
	ReadThreadMeta(context.Context, string) (ThreadMeta, error)
}

// IdleThreadReleaser releases idle runtime resources only after checking
// native activity. True also covers an uncertain release response: the
// caller must resume before using the thread again.
type IdleThreadReleaser interface {
	ReleaseIdleThread(context.Context, string) (bool, error)
}

type Forker interface {
	ForkThread(context.Context, string) (ResumedThread, error)
}

type HistoryEditor interface {
	EditHistory(context.Context, string, string, string) (HistoryEdit, error)
}

type HistoryEdit struct {
	Thread ResumedThread
	Turns  []HistoryTurn
	Skills []Skill
}

type Command struct {
	Name, Description, Source, Cwd string
	Arguments                      []string
	IsSkill                        bool
}

type CommandCatalog interface {
	ListCommands(context.Context, string) ([]Command, error)
}

// History visibility does not imply authority to resume a previous process.
type RecoveryResult struct {
	Thread            ResumedThread
	History           TurnsPage
	CanSend           bool
	TerminalConfirmed bool
	WriterConfirmed   bool
	PendingKnown      bool
	Uncertainty       string
}

type CapabilityProvider interface {
	Capabilities() Capabilities
}

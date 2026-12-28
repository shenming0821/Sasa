package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	native "github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/attachment"
	"github.com/shenming0821/Sasa/internal/peer"
	"github.com/shenming0821/Sasa/internal/power"
	"github.com/shenming0821/Sasa/internal/project"
	"github.com/shenming0821/Sasa/internal/storage"
)

type Backend = agent.Backend

type App struct {
	peerState
	publicUpdateState
	paneState
	taskErrorState
	startupState
	maintenanceState
	completionCatalogState
	settingsState
	auxiliaryState
	terminalState
	worktreeRenameState
	branchCatalogState
	branchPicker   *gitBranchPicker
	worktreeCreate *worktreeCreation
	sessionRenameState
	quickOpen          quickOpenState
	imageCache         map[string]*imagePreview
	imageLoading       bool
	imageClock         uint64
	viewerOpen         bool
	viewerImage        attachment.Image
	viewerZoom         float32
	viewerScroll       native.ScrollState
	readImageClipboard func() (transfer.Data, error)
	*session
	editorState
	backend            Backend
	backends           map[backendKey]Backend
	modelCatalogs      map[agent.CacheKey]*modelCatalogEntry
	agentErrors        map[agent.AgentKind]string
	defaultAgent       agent.AgentKind
	lastModels         map[string]string
	modelEfforts       map[string]string
	modelTiers         map[string]string
	modelDisplayNames  map[string]string
	version            string
	win                *mygo.Window
	md                 markdown.Options
	sessions           []*session
	deletedThreads     []storage.DeletedThread
	sessionDeleteError string
	repositories       []project.Repository
	projectFrame       *projectFrame
	projectOrder       []string
	hiddenProjects     map[string]bool
	projectsLoading    bool
	projectsRevision   uint64
	projectsError      string
	projectErrors      map[string]string
	projectsRefreshed  time.Time
	nextSession        int
	sidebarOpen        bool
	sidebarWidth       float32
	rightPanelWidth    float32
	compactSidebar     bool
	tabsSelected       string
	collapsedProjects  map[string]bool
	historyQuery       string
	historyScope       int
	threadList         threadList
	root               *App
	store              *storage.Store
	historyPreview     *storage.HistoryPreview
	lastSaved          []byte
	savedSessions      map[int]*storage.Session
	storageError       string
	historyOpen        bool
	quitting           bool
	quitDialog         bool
	quitStopping       bool
	restarting         bool
	restartExecutable  string
	restartPathErr     error
	restartBuild       string
	restartCheckedAt   time.Time
	restartLaunch      func() error
	quitDeadline       time.Time
	quitSent           map[string]bool
	quitTargets        map[int]bool
	quitApp            func()
	quitPrompt         func(mygo.MessageOptions) (mygo.MessageResult, error)
	releaseTitle       string
	startupReady       func() error

	// Replaced in component tests so no task or native dialog is started.
	submit   func()
	respond  func(*app.Interaction, any)
	dispatch func(func())
	shutdown chan struct{}
}

func New(backend Backend, version, cwd string, startupErr error) *App {
	a := &App{
		backend: backend, version: strings.TrimSpace(version), shutdown: make(chan struct{}), sidebarOpen: true,
		maintenanceState: maintenanceState{wake: make(chan struct{}, 1)},
		quitApp:          mygo.App.Quit, quitPrompt: mygo.Dialog.Message, sidebarWidth: 240,
	}
	a.preferences = defaultPreferences()
	a.initPeerMaps()
	a.rightTab = "history"
	a.newSession(cwd)
	// MyGo measures proportional digits but renders tabular list markers.
	// Reserve room for common multi-digit markers throughout streaming;
	// the local Markdown patch caps unordered marker columns at 1.4 em.
	a.md.Theme = &markdown.Theme{ListIndent: 3, FontSize: 15, LineHeight: 1.5, Font: textFont, CodeFont: codeFont}
	a.md.Theme.Headings[1].Size = 1.2
	// Message views share the conversation's one selection, which the find
	// bar's selected-text seeding reads through a.selSeed.
	a.md.ShareSelection = true
	if startupErr != nil {
		a.State.Error, a.State.Phase = "连接 Agent 失败，请核对可执行路径和配置后重新启动 Sasa："+startupErr.Error(), "连接失败"
		a.State.Disconnected = true
	}
	a.submit = a.send
	a.respond = a.answer
	return a
}

func (a *App) Run() (runErr error) {
	defer func() {
		if runErr == nil {
			runErr = a.finishRestart()
		}
	}()
	var readyErr error
	stopControl := func() {}
	defer func() { stopControl() }()
	if a.store != nil {
		mygo.App.SetPath(mygo.PathUserData, a.store.Directory())
	}
	a.powerController = power.New()
	defer a.powerController.Close()
	if baseline := a.preferences.KeepAwakeBaseline; baseline != nil {
		a.powerController.RestoreBaseline(power.Baseline{AC: baseline.AC, Battery: baseline.Battery})
	}
	if mode, err := a.powerController.Sync(); err != nil {
		a.settingsError = "读取系统电源配置失败：" + err.Error()
	} else {
		a.preferences.KeepAwake = mode
	}
	defer a.catalogWrites.Wait()
	stopStartup := func() {}
	defer func() { stopStartup() }()
	defer close(a.shutdown)
	if err := a.startPeers(); err != nil {
		return fmt.Errorf("智能体服务启动失败：%w", err)
	}
	if a.endpoint != nil {
		defer a.ledger.Close()
		defer a.endpoint.Close()
	}
	defer a.closeWorkspaceResources()
	a.updateContext, a.cancelUpdate = context.WithCancel(context.Background())
	defer func() {
		a.cancelUpdate()
		a.updateWorkers.Wait()
	}()
	mygo.App.WhenReady(func() {
		a.applySystemTheme()
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title: a.windowTitle(), Width: 1000, Height: 760, MinWidth: 640, MinHeight: 480,
			TitleBarStyle:        mygo.TitleBarHiddenInset,
			TrafficLightPosition: &mygo.Point{X: 12, Y: 16},
			StateKey:             "main",
			Content:              native.View(a.view),
		})
		a.installLifecycle()
		a.installSettingsMenu()
		a.checkPublicUpdate(false)
		a.installNotificationActions()
		a.loadCatalogDiskCaches()
		a.refreshProjects()
		if a.backend != nil {
			go a.receive()
			if a.historyOpen {
				a.openThreadList()
			}
		}
		for key, backend := range a.backends {
			a.configurePromptSuggestions(backend)
			go a.receiveBackend(backend, key)
		}
		a.recoverSelectedSession()
		stopStartup = a.startRuntimeLoading()
		go a.autosave()
		stop, err := a.startReleaseControl()
		if err == nil {
			stopControl = stop
			if a.startupReady != nil {
				err = a.startupReady()
			}
		}
		if err != nil {
			readyErr = err
			a.quitting = true
			mygo.App.Quit()
		}
	})
	if err := mygo.App.Run(); err != nil {
		return err
	}
	return readyErr
}

func (a *App) canSend() bool {
	return a.edit == nil && a.canComposeTask() && len(a.pendingInputs) < 16 && a.hasDraftContent()
}

func (a *App) hasComposerDraft() bool {
	return a.hasDraftContent() || len(a.saved.DraftPeers) > 0
}

func (s *session) hasDraftContent() bool {
	return strings.TrimSpace(s.State.Draft) != "" || len(s.State.DraftImages) > 0 || len(s.saved.DraftComments) > 0 || len(s.saved.DraftReferences) > 0
}

func (a *App) canSubmitTask() bool {
	return !a.State.Busy && a.canComposeTask()
}

func (a *App) canComposeTask() bool {
	if !a.State.Busy && (a.snapshotPending || a.State.NeedsSnapshot) {
		return false
	}
	if (a.State.PendingSubmission() != nil || len(a.pendingInputs) > 0) && (a.snapshotPending || a.State.NeedsSnapshot || a.State.Incomplete) {
		return false
	}
	return a.open && a.sessionBackend() != nil && !a.releasing && !a.editPreparing && !a.application().quitting && !a.application().fileQuitPending && !a.application().quitStopping && !a.State.Stopping() && !a.State.Disconnected && !a.recovering && !a.recoveryBlocked && !a.writerOccupied && !a.forking &&
		!a.imagesImporting && a.State.Cwd != ""
}

func (a *App) chooseDirectory(owner *session, defaultPath string) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: a.win, Title: "选择工作目录", Directory: true,
		DefaultPath: defaultPath, ButtonLabel: "选择此目录",
	})
	a.update(func() {
		if err != nil {
			owner.State.Error = err.Error()
			return
		}
		if len(paths) > 0 {
			cwd := filepath.Clean(paths[0])
			if owner.State.ThreadID == "" && !owner.State.Busy && len(owner.State.Messages) == 0 {
				owner.State.Cwd = cwd
			} else {
				a.newSession(cwd)
			}
		}
	})
}

func (a *App) send() {
	a = a.forSession(a.session)
	if !a.canSend() {
		return
	}
	a.composerFocus = true
	if a.dispatchMention() {
		return
	}
	comments, refs := a.saved.DraftComments, a.saved.DraftReferences
	if len(comments) > 0 || len(refs) > 0 {
		draft := a.State.Draft
		text, err := a.draftPrompt(draft)
		if err != nil {
			a.State.Error = err.Error()
			return
		}
		a.State.Draft, a.saved.DraftComments, a.saved.DraftReferences = text, nil, nil
		if a.State.Busy || len(a.pendingInputs) > 0 {
			a.enqueueInput(text, slices.Clone(a.State.DraftImages))
		} else {
			a.sendInput(text, slices.Clone(a.State.DraftImages), false)
		}
		if a.State.Draft == text {
			a.State.Draft, a.saved.DraftComments, a.saved.DraftReferences = draft, comments, refs
		} else {
			a.expandedCodeComment = 0
			a.peer.previewReference = 0
		}
		return
	}
	text := strings.TrimSpace(a.State.Draft)
	if isCompactCommand(text) && !a.validateCompact(text, a.State.DraftImages) {
		return
	}
	if text == "/plan" && a.runSlashCommand(text) {
		return
	}
	if a.isClearCommand(text) && a.State.Busy {
		a.State.Error = "请在当前任务结束后清空上下文"
		return
	}
	if strings.TrimSpace(text) == "/new" && (a.State.Busy || len(a.pendingInputs) > 0) {
		a.State.Error = "请在当前任务结束后再开始新对话"
		return
	}
	if a.State.Busy || len(a.pendingInputs) > 0 {
		a.enqueueInput(text, slices.Clone(a.State.DraftImages))
		return
	}
	if (len(a.State.DraftImages) == 0 || a.isClearCommand(text)) && a.runSlashCommand(text) {
		return
	}
	a.sendInput(text, slices.Clone(a.State.DraftImages), false)
}

func (a *App) sendInput(text string, images []attachment.Image, edited bool) {
	a.sendInputForMessage(text, images, edited, "", a.selectedTurnOptions())
}

func (a *App) sendInputForMessage(text string, images []attachment.Image, edited bool, messageID string, options agent.TurnOptions) {
	if start := a.prepareInputForMessage(text, images, edited, messageID, options); start != nil {
		start(a.persist())
	}
}

// A prepared turn belongs to its session. Start it only after all ready
// recipients have been checkpointed together on the UI thread.
func (a *App) prepareInputForMessage(text string, images []attachment.Image, edited bool, messageID string, options agent.TurnOptions) func(error) {
	if !a.canSubmitTask() || strings.TrimSpace(text) == "" && len(images) == 0 {
		return nil
	}
	if isCompactCommand(text) {
		if !a.validateCompact(text, images) {
			return nil
		}
		if a.kind.Normalized() == agent.Codex {
			a.clearPromptSuggestion()
			a.sendCompact(text, messageID)
			return nil
		}
	}
	if len(images) > 0 {
		if !supportsImageInput(a.sessionBackend()) {
			a.State.Error = "当前连接不支持图片输入"
			return nil
		}
		for _, image := range images {
			if _, err := attachment.Read(image); err != nil {
				a.State.Error = err.Error()
				return nil
			}
		}
	}
	backend := a.sessionBackend()
	modelBackend, supportsModels := backend.(modelSender)
	if options.Model != "" && !supportsModels {
		a.modelError = "当前连接不支持切换模型"
		return nil
	}
	if options.Mode != "" {
		if _, ok := a.sessionBackend().(optionSender); !ok {
			a.State.Error = "当前连接不支持计划模式"
			return nil
		}
	}
	options = a.supportedTurnOptions(options)
	root := a.application()
	link := root.ensurePeer(a.session)
	automatic := a.peer.sending
	a.peer.callerTurn = ""
	job := a.peer.active
	notes, batch := a.session.peerMessages(true, !automatic)
	if automatic && job == nil {
		_, batch = a.session.peerMessages(false, true)
		notes = ""
	}
	if !automatic && link != nil {
		a.beginHumanBudget()
	}
	skills := a.draftSkills(text)
	var requestedSkills []string
	catalogKey := agent.CacheKey{Agent: a.kind.Normalized(), Runtime: a.runtimeKey, Cwd: a.State.Cwd}
	if automatic {
		skills = nil
		if job != nil {
			requestedSkills = job.skills
		}
	}
	if edited {
		chosen := make(map[string]agent.Skill)
		for _, skill := range skills {
			chosen[skill.Name] = skill
		}
		for _, skill := range a.edit.Skills {
			chosen[skill.Name] = skill
		}
		skills = referencedSkills(text, a.kind, chosen)
	}
	draft, draftImages := a.State.Draft, a.State.DraftImages
	if edited {
		a.removeEditPlaceholder()
	}
	a.State.DraftImages = images
	a.clearPromptSuggestion()
	a.titleConversationChanged(time.Now())
	a.State.BeginMessage(text, messageID)
	if automatic {
		a.State.Messages[len(a.State.Messages)-1].AgentSource = true
		a.State.Draft, a.State.DraftImages = draft, draftImages
	}
	a.idleReleaseAt = time.Time{}
	resume := a.State.ThreadID != "" && a.releasedThread == a.State.ThreadID
	if resume {
		a.State.Phase = "正在恢复 Codex 会话"
	} else if a.kind.Normalized() == agent.Codex && a.State.ThreadID == "" {
		a.State.Phase = "正在启动 Codex"
	}
	a.activeOptions = options
	if edited {
		a.State.Draft, a.State.DraftImages = draft, draftImages
	}
	if edited {
		message := a.State.Messages[len(a.State.Messages)-1]
		message.Edited = true
		a.edit.ID, a.edit.Submitted = message.ID, true
		a.editSending = true
	}

	sequence, cwd, threadID := a.State.Sequence, a.State.Cwd, a.State.ThreadID
	models := a.models
	ctx, cancel := agent.RequestContext()
	ctx = peer.WithConnection(ctx, link)
	if automatic {
		ctx = peer.WithAutomatic(ctx)
	}
	ctx = agent.WithThreadPermissions(ctx, a.peer.permissions)
	if notes != "" {
		ctx = peer.WithNotes(ctx, notes)
	}
	run := func() {
		defer cancel()
		if len(requestedSkills) > 0 {
			var err error
			skills, err = resolvePeerSkills(ctx, backend, catalogKey, requestedSkills)
			if err != nil {
				a.fail(sequence, text, &agent.NotSubmittedError{Err: err}, false)
				return
			}
		}
		if resume {
			if err := a.resumeReleasedThread(ctx, backend, sequence, threadID, cwd, "正在发送"); err != nil {
				a.fail(sequence, text, err, false)
				return
			}
		}
		if supportsModels && options.Model == "" {
			var err error
			options.Model, err = defaultModelFromCatalog(ctx, modelBackend, cwd, models)
			if err != nil {
				a.update(func() {
					if a.State.Sequence == sequence {
						a.submitCancel = nil
						a.submitStop = false
						a.State.Busy = false
						a.pauseInputs()
						a.State.FinishTiming()
						a.State.RejectSubmission()
						a.State.Error, a.State.Phase = "读取默认模型失败，本次未发送："+err.Error(), "未发送"
						if errors.Is(err, context.Canceled) {
							a.State.Error, a.State.Phase = "", "已取消"
						}
						a.editSendFailed()
						if job != nil && job == a.peer.active {
							root.finishPeer(job, "failed", "model_unavailable", "")
						}
						if !automatic && !edited && a.State.Draft == "" && !a.hasComposerDraft() {
							a.State.Draft = text
						}
						a.restoreSubmittedImages(text)
					}
				})
				return
			}
		}
		if err := ctx.Err(); err != nil {
			a.fail(sequence, text, &agent.NotSubmittedError{Err: err}, false)
			return
		}
		if threadID == "" {
			thread, err := backend.StartThread(ctx, cwd)
			if err != nil {
				a.fail(sequence, text, err, false)
				return
			}
			threadID = thread.Thread.ID
			installed := make(chan struct{})
			var checkpointErr error
			a.update(func() {
				defer close(installed)
				if a.State.Sequence != sequence {
					return
				}
				a.State.ThreadID, a.State.Model, a.State.Cwd = threadID, thread.Model, thread.Cwd
				a.State.Policy = string(thread.ApprovalPolicy)
				a.State.Sandbox = string(thread.Sandbox)
				checkpointErr = a.persist()
				if checkpointErr != nil {
					a.abortBeforeTurn(text, checkpointErr)
				}
			})
			// Register the owner before turn/start can emit events for this thread.
			select {
			case <-installed:
			case <-a.shutdown:
				return
			}
			if checkpointErr != nil {
				return
			}
		}
		if err := ctx.Err(); err != nil {
			a.fail(sequence, text, &agent.NotSubmittedError{Err: err}, false)
			return
		}
		var turn agent.Turn
		var err error
		if supportsModels {
			if sender, ok := modelBackend.(optionSender); ok {
				turn, err = sender.SendWithOptions(ctx, threadID, text, skills, images, options)
			} else {
				turn, err = modelBackend.SendWithModel(ctx, threadID, text, skills, images, options.Model)
			}
		} else if sender, ok := backend.(imageSender); ok && len(images) > 0 {
			turn, err = sender.SendWithImages(ctx, threadID, text, skills, images)
		} else if sender, ok := backend.(interface {
			SendWithSkills(context.Context, string, string, []agent.Skill) (agent.Turn, error)
		}); ok && len(skills) > 0 {
			turn, err = sender.SendWithSkills(ctx, threadID, text, skills)
		} else {
			turn, err = backend.Send(ctx, threadID, text)
		}
		if err != nil {
			a.fail(sequence, text, err, true)
			return
		}
		a.update(func() {
			if a.State.Sequence == sequence {
				a.submitCancel = nil
				root.deliveredPeer(a.session, batch)
				if link.Valid() && a.peer.link == link {
					a.peer.callerTurn = turn.ID
				}
				if job != nil && job == a.peer.active {
					root.bindPeerTurn(job, turn.ID)
				}
				if edited && a.edit != nil {
					a.edit.SubmittedTurnID = turn.ID
					if a.kind.Normalized() == agent.Claude {
						a.edit = nil
						a.editSending = false
					}
				}
				a.activeOptions.Model = options.Model
				if (job == nil || job.RequestedEffort == "") && a.rememberedModelEffort(a.kind, a.runtimeKey, options.Model) == "" {
					a.rememberModelEffort(options.Model, options.Effort)
				}
				if (job == nil || job.RequestedModel == "") && (a.selectedModel == "" || a.selectedModel == options.Model) {
					a.rememberModel(options.Model)
				}
				if options.Model != "" && a.kind.Normalized() != agent.Claude {
					a.State.Model = options.Model
				}
				if a.State.Busy {
					stopping := a.State.Stopping()
					a.State.BindTiming(turn.ID)
					a.State.TurnID = turn.ID
					if stopping && a.submitStop {
						a.stop()
					} else if !stopping {
						a.State.Phase = "正在执行"
						if a.State.Compacting() {
							a.State.Phase = "正在压缩上下文"
						}
					}
				}
				root.settlePeer(a.session)
				a.drainInputs()
				root.drainPeer(a.session)
			}
		})
	}
	return func(err error) {
		if err != nil {
			cancel()
			a.abortBeforeTurn(text, err)
			if job != nil && job == a.peer.active {
				root.finishPeer(job, "failed", "storage_error", "")
			}
			return
		}
		if !edited && !automatic {
			a.editScrollHold = 0
			a.list.FollowEnd = true
			a.scrollToLatest()
		}
		a.submitCancel = cancel
		a.submitStop = false
		go run()
	}
}

func (a *App) abortBeforeTurn(text string, err error) {
	a.pauseInputs()
	a.State.FinishTiming()
	a.State.Busy = false
	a.State.RejectSubmission()
	a.State.Error, a.State.Phase = "会话状态未能保存，本次未发送："+err.Error(), "未发送"
	a.editSendFailed()
	if !a.lastAgentSubmission() && !a.lastMessageEdited() && a.State.Draft == "" && !a.hasComposerDraft() {
		a.State.Draft = text
	}
	a.restoreSubmittedImages(text)
}

func (a *App) fail(sequence int, text string, err error, turnSubmitted bool) {
	a.update(func() {
		a.applySubmissionFailure(sequence, text, err, turnSubmitted)
	})
}

func (a *App) applySubmissionFailure(sequence int, text string, err error, turnSubmitted bool) {
	if a.State.Sequence != sequence {
		return
	}
	a.pauseInputs()
	a.State.FinishTiming()
	var rpc *agent.RPCError
	var notSubmitted *agent.NotSubmittedError
	a.submitCancel = nil
	a.submitStop = false
	rejectedStart := !turnSubmitted && errors.As(err, &rpc) && !a.State.Disconnected
	a.State.Busy = false
	if errors.As(err, &notSubmitted) {
		a.State.RejectSubmission()
		a.State.Error, a.State.Phase = "本次未发送："+err.Error(), "未发送"
		if errors.Is(err, context.Canceled) {
			a.State.Error, a.State.Phase = "", "已取消"
		}
	} else if rejectedStart {
		a.State.RejectSubmission()
		// No turn/start was attempted, so retrying cannot duplicate execution.
		a.State.Error, a.State.Phase = "创建会话失败，可稍后重新发送："+err.Error(), "会话创建失败"
	} else {
		a.State.Error, a.State.Phase = "请求结果未确认，请重新启动 Sasa 并核验原生记录："+err.Error(), "请求待核验"
		a.State.Disconnected = true
	}
	a.editSendFailed()
	if a.State.Disconnected {
		a.application().disconnectPeer(a.session, "unproven")
		a.peer.dormant = true
	} else if j := a.peer.active; j != nil {
		a.application().finishPeer(j, "failed", "send_rejected", "")
		a.peer.paused = len(a.peer.queue) > 0
	} else if a.lastAgentSubmission() {
		a.peer.notices = slices.DeleteFunc(a.peer.notices, func(m peer.Message) bool { return m.Kind != "note" })
		a.pinPeer()
	}
	if !a.lastAgentSubmission() && !a.lastMessageEdited() && a.State.Draft == "" && !a.hasComposerDraft() {
		a.State.Draft = text
	}
	a.restoreSubmittedImages(text)
}

func (a *App) stop() {
	a = a.forSession(a.session)
	if !a.State.Busy || a.State.Stopping() && !a.submitStop || a.sessionBackend() == nil || a.State.TurnID == "" && a.submitCancel == nil {
		return
	}
	a.State.BeginStop()
	a.peer.callerTurn = ""
	a.peer.notices = slices.DeleteFunc(a.peer.notices, func(m peer.Message) bool { return m.Kind != "note" })
	for _, job := range a.application().pending {
		if job.from == a.session {
			job.wake("caller_stopped")
		}
	}
	if a.peer.budget != nil {
		a.peer.budget.stopped = true
	}
	if len(a.peer.queue) > 0 {
		a.peer.paused = true
	}
	a.pauseInputs()
	threadID, turnID := a.State.ThreadID, a.State.TurnID
	if turnID == "" && a.submitCancel != nil {
		a.submitStop = true
		a.submitCancel()
		return
	}
	a.submitStop = false
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		err := a.sessionBackend().Interrupt(ctx, threadID, turnID)
		if err != nil {
			a.update(func() {
				if a.State.ThreadID != threadID || a.State.TurnID != turnID || !a.State.Busy {
					return
				}
				a.State.Error = "停止请求未确认：" + err.Error()
				a.State.Phase = "停止待确认"
			})
		}
	}()
}

func (a *App) receive() {
	a.receiveBackend(a.backend, backendKey{kind: agent.Codex})
}

func (a *App) receiveBackend(backend Backend, key backendKey) {
	events := backend.Events()
	delivery := eventDelivery{}
	for {
		var event agent.Event
		select {
		case next, ok := <-events:
			if !ok {
				return
			}
			event = next
		case <-a.shutdown:
			return
		}
		timer := time.NewTimer(40 * time.Millisecond)
		batch := delivery.collect(event, events, timer.C, a.shutdown)
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		if len(batch) == 0 {
			return
		}
		for i := range batch {
			batch[i].Session.Agent = key.kind
			batch[i].Session.Runtime = key.runtime
		}
		stream := scopeStreamBatch(batch)
		applied := make(chan struct{})
		work := func() {
			defer close(applied)
			mainChanged := a.applyBatch(batch)
			a.scheduleSave()
			a.refreshBatch(batch, stream, mainChanged)
		}
		if a.dispatch != nil {
			a.dispatch(work)
		} else {
			mygo.RunOnMain(work)
		}
		// Bound outstanding callbacks even with an asynchronous dispatcher.
		select {
		case <-applied:
		case <-a.shutdown:
			return
		}
	}
}

func (a *App) applyBatch(batch []agent.Event) bool {
	if len(batch) == 0 {
		return false
	}
	scope := batch[0].Session
	var mixed map[agent.SessionKey]bool
	for _, event := range batch[1:] {
		if event.Session != scope {
			if mixed == nil {
				mixed = map[agent.SessionKey]bool{scope: true}
			}
			mixed[event.Session] = true
		}
	}
	mainChanged := false
	for _, s := range a.sessions {
		matches := s.acceptsScope(scope)
		for key := range mixed {
			if s.acceptsScope(key) {
				matches = true
				break
			}
		}
		if matches {
			unread := s.saved.Unread
			a.forSession(s).applySessionBatch(batch)
			if a.peerWindows[s] == nil || s.saved.Unread != unread {
				mainChanged = true
			}
		}
	}
	a.maintainSessionResources(time.Now())
	for _, event := range batch {
		if event.Method == "turn/completed" || event.Method == "sasa/disconnected" {
			a.persist()
			break
		}
	}
	return mainChanged
}

func (a *App) applySessionBatch(batch []agent.Event) {
	previousReplyID, previousReply := a.session.latestReply()
	var leading *app.Message
	if len(a.State.Messages) > 0 {
		leading = a.State.Messages[0]
	}
	updates := a.State.EventBatch()
	useIndexedUpdates := len(batch) >= 8
	follow := false
	for _, e := range batch {
		if a.kind.Normalized() == agent.Claude && e.Session.Agent == agent.Claude && e.Session.Runtime == a.runtimeKey && e.Session.SessionID == a.State.ThreadID && e.Generation > a.generation {
			a.generation = e.Generation
		}
		if !a.session.accepts(e) {
			continue
		}
		if e.Method == "sasa/promptSuggestion" {
			a.receivePromptSuggestion(e)
			continue
		}
		if e.Method == "thread/tokenUsage/updated" {
			a.session.recordPeerTokens(e)
			continue
		}
		if e.Method == "sasa/commands" {
			a.invalidateCompletionCatalogs(e.Session)
			continue
		}
		if e.Method == "sasa/mode" {
			var mode struct {
				ThreadID       string                `json:"threadId"`
				Mode           agent.InteractionMode `json:"mode"`
				PermissionMode string                `json:"permissionMode"`
			}
			if json.Unmarshal(e.Params, &mode) == nil && mode.ThreadID == a.State.ThreadID && mode.Mode.Valid() && mode.Mode != "" {
				a.selectedMode, a.activeOptions.Mode = mode.Mode, mode.Mode
				if mode.PermissionMode != "" {
					raw, _ := json.Marshal(mode.PermissionMode)
					a.State.Policy = string(raw)
				}
			}
			continue
		}
		if a.recovering && e.Method == "sasa/eventGap" {
			a.historyOverflow = true
			continue
		}
		if a.session.bufferRecovery(e) {
			continue
		}
		if (a.writerOccupied || a.historyReadOnly) && e.Method != "sasa/disconnected" {
			continue
		}
		if e.Method == "sasa/disconnected" {
			a.clearPromptSuggestion()
			a.pauseInputs()
			a.cancelHistoryLoad()
			a.resetConversationIndex()
			a.recoveryEpoch++
			a.recovering, a.recoveryBlocked = false, true
			a.recoveryEvents, a.recoveryBytes = nil, 0
		}
		if e.Method == "sasa/eventGap" && a.State.ThreadID == "" {
			continue
		}
		wasBusy, wasCompacting := a.State.Busy, a.State.Compacting()
		if useIndexedUpdates {
			updates.Apply(e)
		} else {
			a.State.Apply(e)
		}
		a.application().peerEvent(a.session, e)
		if e.Method == "turn/started" && a.State.Compacting() {
			a.submitCancel = nil
			if a.submitStop {
				a.stop()
			}
		}
		if e.Method == "turn/completed" && wasCompacting && !a.State.Busy {
			a.submitCancel, a.submitStop = nil, false
		}
		a.finishMessageEdit()
		if e.Method == "turn/completed" && wasBusy && !a.State.Busy && !a.State.Disconnected {
			if a.State.DisplayTrimmed {
				a.index.invalidate()
			}
			if a.State.Phase != "本轮已完成" {
				a.pauseInputs()
			}
			delete(a.application().quitTargets, a.session.id)
			if a.State.Phase == "本轮已完成" && a.peer.active == nil && a.hasTitleExchange() {
				a.titleTurnCompleted(time.Now())
				a.startPromptSuggestion()
			}
			a.notifyCompletion(e)
			a.recordThreadHistory()
		}
		if e.Method == "serverRequest/resolved" {
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(e.Params, &p) == nil && a.followResponses[string(p.RequestID)] {
				delete(a.followResponses, string(p.RequestID))
				follow = true
			}
		}
	}
	if len(a.State.Messages) > 0 && a.State.Messages[0] != leading {
		a.preserveReadingWindow(leading)
	}
	if !a.State.Busy || a.State.Disconnected {
		clear(a.followResponses)
	}
	if replyID, reply := a.session.latestReply(); reply != "" && (replyID != previousReplyID || reply != previousReply) {
		a.saved.Unread = !a.readingSession(a.session)
	}
	// Answering is an explicit request to continue this workflow. Position its
	// next step after the form shrinks; unrelated stream updates keep the anchor.
	if follow {
		a.scrollToLatest()
	}
	a.settleInputs()
	a.reconcileInputDelivery()
	a.reconcileIfNeeded()
	a.drainInputs()
	a.application().drainPeer(a.session)
}

func (a *App) answer(r *app.Interaction, result any) {
	a = a.forSession(a.session)
	if !a.answerAllowed(r) {
		return
	}
	response, err := r.Submit(result)
	if err != nil {
		return
	}
	backend, ok := a.sessionBackend().(interface {
		Respond(json.RawMessage, any) error
	})
	if !ok {
		r.Status, r.Error = "发送失败", "当前连接不支持交互响应，请停止任务。"
		return
	}
	if a.followResponses == nil {
		a.followResponses = make(map[string]bool)
	}
	a.followResponses[string(r.Request.ID)] = true
	go func() {
		err := backend.Respond(r.Request.ID, response)
		a.update(func() {
			if r.Status != "提交中" {
				return
			}
			if err != nil {
				delete(a.followResponses, string(r.Request.ID))
				r.Status, r.Error = "发送待核验", "响应未确认，请停止任务并核验结果："+err.Error()
				a.State.Error = r.Error
			} else {
				r.Status = "已响应"
			}
		})
	}()
}

func (a *App) answerAllowed(r *app.Interaction) bool {
	if a.State.Disconnected || a.State.Stopping() {
		return false
	}
	return a.State.Busy ||
		(r.Request.Method == agent.InteractionMCPElicitation && r.Request.TurnID == "")
}

func (a *App) reconcileIfNeeded() {
	a = a.forSession(a.session)
	if !a.State.NeedsSnapshot || a.State.Busy || a.State.Disconnected || a.snapshotPending || a.writerOccupied {
		return
	}
	backend, ok := a.sessionBackend().(interface {
		ReadThread(context.Context, string) (json.RawMessage, error)
	})
	if !ok {
		a.State.Incomplete = true
		a.State.Notice = "当前连接无法读取原生记录，请核验本轮结果及消息是否送达。"
		return
	}
	threadID, sequence := a.State.ThreadID, a.State.Sequence
	a.snapshotPending = true
	a.State.NeedsSnapshot = false
	go func() {
		ctx, cancel := agent.RequestContext()
		defer cancel()
		raw, err := backend.ReadThread(ctx, threadID)
		a.update(func() {
			a.snapshotPending = false
			if a.State.ThreadID != threadID || a.State.Sequence != sequence {
				return
			}
			if err != nil {
				a.State.Incomplete = true
				a.State.Notice = "原生记录核验失败，结果可能不完整：" + err.Error()
				return
			}
			if err := a.State.Reconcile(raw); err != nil {
				a.State.Incomplete = true
				a.State.Notice = fmt.Sprintf("原生记录无法校准：%v；结果可能不完整。", err)
			} else {
				var snapshot struct {
					Thread agent.ThreadMeta `json:"thread"`
				}
				err := json.Unmarshal(raw, &snapshot)
				if err == nil {
					err = a.settleInputsFromHistory(snapshot.Thread.Turns)
					if err == nil {
					}
				}
				if err != nil {
					a.State.Incomplete = true
					a.State.Notice = "追加消息尚未完成核验：" + err.Error()
				}
			}
			a.finishMessageEdit()
			a.settleInputs()
			a.drainInputs()
		})
	}()
}

func (a *App) update(fn func()) {
	a.updateView(func() {
		fn()
		a.scheduleSave()
	})
}

func (a *App) updateView(fn func()) {
	if a.dispatch != nil {
		a.dispatch(fn)
		return
	}
	a.win.Update(func() {
		fn()
		for _, window := range a.application().peerWindows {
			window.Invalidate()
		}
	})
}

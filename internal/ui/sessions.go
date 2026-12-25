package ui

import (
	"context"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/attachment"
	"github.com/shenming0821/Sasa/internal/peer"
	"github.com/shenming0821/Sasa/internal/storage"
)

// A session owns both its protocol projection and its reading/interaction state.
// Switching the selected session never changes the owner of a pending callback.
type session struct {
	peer                peerSession
	expandedCodeComment int
	titleActivity       time.Time
	titlePending        bool
	titleRevision       uint64
	badgePendingSince   time.Time
	messageEditing
	conversationCache
	conversationNavigation
	index               conversationIndex
	history             conversationHistory
	backgroundTerminals backgroundTerminalDrawer

	kind              agent.AgentKind
	runtimeKey        string
	generation        agent.ProcessGeneration
	models            []agent.Model
	modelsLoading     bool
	modelsError       string
	modelsLoaded      bool
	modelsCwd         string
	modelsRuntime     string
	selectedModel     string
	selectedEffort    string
	selectedTier      string
	selectedMode      agent.InteractionMode
	activeOptions     agent.TurnOptions
	executedPlanID    string
	effortPin         string
	modelResolving    bool
	modelResolvedCwd  string
	modelMenuOpen     bool
	effortPickerOpen  bool
	tierPickerOpen    bool
	modelError        string
	imagesImporting   bool
	importingImages   int
	queuedImages      []attachment.Image
	imageError        string
	id                int
	open              bool
	stopOnClose       bool
	State             app.State
	list              native.ListState
	scroll            native.ScrollState
	rows              map[string]*native.Handle
	commandGroups     map[string]*bool
	expandedProcesses map[string]bool
	processProgress   map[string]float32
	processHeights    map[string]float32
	changeSummaries   map[string]cachedChangeSummary
	streamedMessages  map[string]bool
	completion        inputCompletion
	find              conversationFind
	selSeed           string
	composerFocus     bool
	readingContext    *native.Context
	restoreOffset     bool
	detailsOpen       bool
	copiedID          string
	snapshotPending   bool
	followResponses   map[string]bool
	saved             storage.Session
	startupMessages   []*app.Message
	loaded            bool
	recovering        bool
	recoveryBlocked   bool
	historyLoading    bool
	historyAtTop      bool
	historyCursor     *string
	recentPage        recentHistoryPage
	recoveryEvents    []agent.Event
	recoveryBytes     int
	recoveryEpoch     int
	historyOverflow   bool
	reviewRequired    bool
	writerOccupied    bool
	historyReadOnly   bool
	forking           bool
	forkUncertain     bool
	submitCancel      context.CancelFunc
	submitStop        bool
	pendingInputs     []storage.PendingInput
	followupSending   bool
	releaseAfter      time.Time
	idleReleaseAt     time.Time
	releasedThread    string
	releasing         bool
	wasThinking       bool
}

func (s *session) rowHandle(id string) *native.Handle {
	if s.rows == nil {
		s.rows = make(map[string]*native.Handle)
	}
	if s.rows[id] == nil {
		s.rows[id] = &native.Handle{}
	}
	return s.rows[id]
}

func (a *App) newSession(cwd string) {
	kind := a.defaultAgent.Normalized()
	runtime := ""
	if kind != agent.Codex {
		runtime = a.agentRuntime(kind)
	}
	a.newSessionForAgent(cwd, kind, runtime)
}

func (a *App) newSessionForAgent(cwd string, kind agent.AgentKind, runtime string) {
	a.nextSession++
	s := &session{
		modelsCwd: cwd, id: a.nextSession, State: app.New(cwd), loaded: true,
		kind: kind, runtimeKey: runtime,
	}
	if remembered := a.lastModels[modelPreferenceKey(kind, s.runtimeKey)]; remembered != "" {
		s.selectedModel = remembered
		s.selectedEffort = a.rememberedModelEffort(kind, s.runtimeKey, s.selectedModel)
	}
	if kind.Normalized() != agent.Codex {
		s.State.Agent = kind
		if a.forSession(s).sessionBackend() == nil {
			s.State.Disconnected = true
			s.State.Error = a.agentErrors[kind]
		}
	}
	if s.kind.Normalized() == agent.Codex && a.session != nil && a.kind.Normalized() == agent.Codex && a.runtimeKey == "" && a.State.Disconnected {
		s.State.Disconnected = true
		s.State.Phase, s.State.Error = a.State.Phase, a.State.Error
	}
	a.sessions = append(a.sessions, s)
	a.selectSession(s)
}

func (a *App) selectSession(s *session) {
	a.selectSessionTab(s, true)
}

func (a *App) selectSessionTab(s *session, explicit bool) {
	s.open = true
	s.stopOnClose = false
	a.session = s
	a.bindModelCatalog()
	a.activeTab = sessionTabID(s.id)
	a.selectWorkspace(a.workspaceRoot(s.State.Cwd))
	a.ensureSessionTab(s)
	a.activatePaneTab(a.activeTab, a.activeWorkspace, false)
	a.rememberFolderTab()
	a.compactSidebar = false
	s.detailsOpen = false
	if s.saved.Side {
		a.selectedPeers[a.activeWorkspace] = s.saved.PeerID
		if s.peer.dormant {
			if explicit {
				a.resumeSide(s)
			}
			return
		}
	}
	if !s.loaded && !s.releasing && (a.win != nil || a.dispatch != nil) {
		if s.saved.Side {
			a.connectSide(s)
		} else {
			a.recoverSession(s)
		}
	}
	if a.canAsync() {
		a.forSession(s).drainInputs()
	}
}

func (a *App) clearConversation() {
	if !a.canSend() || !a.canSubmitTask() || len(a.pendingInputs) > 0 {
		return
	}
	if len(a.State.DraftImages) > 0 {
		a.State.Error = "清空上下文前请移除图片附件"
		return
	}
	root, previous := a.application(), a.session
	draft := previous.State.Draft
	previous.State.Draft = ""
	if err := root.persist(); err != nil {
		previous.State.Draft = draft
		previous.State.Error = err.Error()
		return
	}
	root.nextSession++
	fresh := &session{
		id: root.nextSession, kind: previous.kind, runtimeKey: previous.runtimeKey,
		State: app.New(previous.State.Cwd), loaded: true, selectedModel: previous.selectedModel,
		selectedEffort: previous.selectedEffort, selectedTier: previous.selectedTier,
		modelsCwd: previous.State.Cwd,
	}
	fresh.State.Agent = previous.kind
	fresh.completion.focus = true
	root.disconnectPeer(previous, "conversation_replaced")
	if previous.saved.Side {
		fresh.saved.Side, fresh.open = true, true
		fresh.saved.Alias, previous.saved.Alias = previous.saved.Alias, ""
		previous.saved.Side = false
		root.sessions = append(root.sessions, fresh)
		if pane := root.sessionPane(previous); pane != nil {
			root.mountSide(pane, fresh)
		}
		root.selectSession(fresh)
		root.closeSession(previous)
		root.startSide(fresh)
		_ = root.persist()
		return
	}
	root.sessions = append(root.sessions, fresh)
	root.selectSession(fresh)
	root.closeSession(previous)
	_ = root.persist()
}

func (a *App) newConversation() {
	if a.saved.Side {
		a.clearConversation()
		return
	}
	if !a.canSend() || !a.canSubmitTask() || len(a.pendingInputs) > 0 {
		return
	}
	if len(a.State.DraftImages) > 0 {
		a.State.Error = "开始新对话前请移除图片附件"
		return
	}
	root, previous := a.application(), a.session
	draft := previous.State.Draft
	previous.State.Draft = ""
	if err := root.persist(); err != nil {
		previous.State.Draft = draft
		previous.State.Error = err.Error()
		return
	}
	root.newSession(previous.State.Cwd)
	root.session.completion.focus = true
	root.closeSession(previous)
	_ = root.persist()
}

func (a *App) closeSession(s *session) {
	if !s.open {
		return
	}
	a.closeSessionTab(s)
	s.stopOnClose = true
	s.releaseAfter = time.Now()
	a.releaseClosedSessions(s.releaseAfter)
}

func (a *App) closeSessionTab(s *session) {
	if !s.open {
		return
	}
	a.application().disconnectPeer(s, "closed")
	if a.aliasTarget == s {
		a.aliasTarget = nil
	}
	if a.grantTarget == s {
		a.grantTarget = nil
	}
	if s.saved.Side {
		root := a.workspaceRoot(s.State.Cwd)
		if model := s.peerModelID(); model != "" {
			a.closedPeerModels[modelPreferenceKey(s.kind, s.runtimeKey)+"\x00"+root] = model
		}
		s.saved.Side, s.peer.dormant = false, false
		if a.selectedPeers[root] == s.saved.PeerID {
			delete(a.selectedPeers, root)
		}
	}
	id := sessionTabID(s.id)
	a.removeWorkspaceTab(id)
	s.resetConversationIndex()
	s.open = false
	s.completion.focus = false
}

func (a *App) recoverSelectedSession() {
	layout := a.layoutFor(a.activeWorkspace)
	for _, pane := range visiblePaneLeaves(layout.Root) {
		for _, target := range a.sessions {
			if pane.Active == sessionTabID(target.id) && target.open && !target.peer.dormant && !target.loaded && !target.recovering && !target.releasing {
				if target.saved.Side {
					a.connectSide(target)
				} else {
					a.recoverSession(target)
				}
			}
		}
	}
}

// Capture a stable session owner on the UI thread before starting asynchronous
// work. This receiver shares transport/dispatch only, not selection or rendering.
func (a *App) forSession(s *session) *App {
	return &App{
		session: s, backend: a.backend, win: a.win,
		shutdown: a.shutdown, dispatch: a.dispatch, root: a.application(),
	}
}

func (a *App) anyBusy() bool {
	for _, s := range a.sessions {
		if s.State.Busy {
			return true
		}
	}
	return false
}

func (s *session) title() string {
	if s.saved.CustomTitle != "" {
		return s.saved.CustomTitle
	}
	if s.saved.AutoTitle != "" {
		return s.saved.AutoTitle
	}
	// A side session's first input is another agent's request. The routing
	// header, saved by an earlier version or repeated by a runtime's thread
	// preview, is not a title.
	stored := s.saved.Title
	if peer.AgentPrompt(stored) {
		if _, body, ok := peer.SplitPrompt(stored); ok {
			stored = body
		} else {
			stored = ""
		}
	}
	if stored != "" && stored != "新会话" {
		return stored
	}
	for _, m := range s.State.Messages {
		if m.Role == "user" {
			title := strings.Join(strings.Fields(conversationText(m)), " ")
			if title == "" && len(m.Images) > 0 {
				title = "图片提问"
			}
			runes := []rune(title)
			if len(runes) > 28 {
				title = string(runes[:28]) + "…"
			}
			return title
		}
	}
	if stored != "" {
		return stored
	}
	return "新会话"
}

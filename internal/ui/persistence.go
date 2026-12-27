package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/storage"
)

func (a *App) application() *App {
	if a.root != nil {
		return a.root
	}
	return a
}

func isBlankUnboundSession(saved storage.Session) bool {
	return saved.Cwd == "" && saved.ThreadID == "" && saved.Draft == "" && len(saved.DraftImages) == 0 &&
		saved.EditDraft == nil && len(saved.PendingInputs) == 0 && !saved.Active && saved.CustomTitle == ""
}

func (s *session) isBlankUnbound() bool {
	return s.State.Cwd == "" && s.State.ThreadID == "" && s.State.Draft == "" &&
		len(s.State.DraftImages) == 0 && len(s.State.Messages) == 0 &&
		s.edit == nil && !s.State.Busy && !s.saved.Active && s.saved.CustomTitle == ""
}

func (a *App) AttachStore(store *storage.Store) (resultErr error) {
	snapshot, err := store.Load()
	if err != nil {
		return err
	}
	a.store = store
	a.selectedPeers = maps.Clone(snapshot.SelectedPeers)
	a.peerDefaults = maps.Clone(snapshot.PeerDefaults)
	a.closedPeerModels = maps.Clone(snapshot.ClosedPeerModels)
	a.initPeerMaps()
	a.lastSaved, a.savedSessions = nil, nil
	a.historyPreview = snapshot.HistoryPreview
	a.deletedThreads = slices.Clone(snapshot.DeletedThreads)
	a.defaultAgent = snapshot.DefaultAgent.Normalized()
	// Preserve legacy sessions under their original identity while new sessions
	// use one of the runtimes still provided by desktop startup.
	if a.defaultAgent != agent.Codex && a.defaultAgent != agent.Claude {
		a.defaultAgent = agent.Codex
	}
	a.lastModels = map[string]string{}
	for key, model := range snapshot.LastClaudeModels {
		if !strings.ContainsRune(key, '\x00') {
			key = modelPreferenceKey(agent.Claude, key)
		}
		a.lastModels[key] = model
	}
	if len(a.lastModels) == 0 {
		for _, saved := range snapshot.Sessions {
			if saved.Agent.Normalized() == agent.Claude && (saved.ModelAgent == "" || saved.ModelAgent.Normalized() == agent.Claude) && saved.SelectedModel != "" && saved.SelectedModel != "default" {
				a.lastModels[modelPreferenceKey(agent.Claude, saved.Runtime)] = saved.SelectedModel
			}
		}
		for _, saved := range snapshot.Sessions {
			if saved.ID == snapshot.Selected && saved.Agent.Normalized() == agent.Claude && (saved.ModelAgent == "" || saved.ModelAgent.Normalized() == agent.Claude) && saved.SelectedModel != "" && saved.SelectedModel != "default" {
				a.lastModels[modelPreferenceKey(agent.Claude, saved.Runtime)] = saved.SelectedModel
			}
		}
	}
	a.modelEfforts = maps.Clone(snapshot.ModelEfforts)
	a.modelTiers = maps.Clone(snapshot.ModelTiers)
	if a.modelTiers == nil {
		a.modelTiers = map[string]string{}
		for _, saved := range snapshot.Sessions {
			kind := saved.Agent.Normalized()
			if saved.SelectedTier == "" || saved.SelectedModel == "" || saved.SelectedModel == "default" || (saved.ModelAgent != "" && saved.ModelAgent.Normalized() != kind) {
				continue
			}
			key := modelEffortKey(kind, saved.Runtime, saved.SelectedModel)
			if a.modelTiers[key] == "" || saved.ID == snapshot.Selected {
				a.modelTiers[key] = saved.SelectedTier
			}
		}
	}
	a.modelDisplayNames = maps.Clone(snapshot.ModelDisplayNames)
	if a.modelEfforts == nil {
		a.modelEfforts = map[string]string{}
		for _, saved := range snapshot.Sessions {
			kind := saved.Agent.Normalized()
			if (saved.ModelAgent == "" || saved.ModelAgent.Normalized() == kind) && saved.SelectedModel != "" && saved.SelectedModel != "default" && saved.SelectedEffort != "" {
				a.modelEfforts[modelEffortKey(kind, saved.Runtime, saved.SelectedModel)] = saved.SelectedEffort
			}
		}
		for _, saved := range snapshot.Sessions {
			kind := saved.Agent.Normalized()
			if saved.ID == snapshot.Selected && (saved.ModelAgent == "" || saved.ModelAgent.Normalized() == kind) && saved.SelectedModel != "" && saved.SelectedModel != "default" && saved.SelectedEffort != "" {
				a.modelEfforts[modelEffortKey(kind, saved.Runtime, saved.SelectedModel)] = saved.SelectedEffort
			}
		}
	}
	if snapshot.Preferences != nil {
		a.preferences = *snapshot.Preferences
	}
	a.normalizePreferences()
	cwd := a.State.Cwd
	defer func() {
		if resultErr == nil {
			resultErr = a.restoreWorkspaceTabs(snapshot, cwd)
			for _, s := range a.sessions {
				if s.saved.Side {
					if !s.open {
						s.open = true
						a.placeSide(s, nil)
					}
					s.loaded = false
				}
			}
			if resultErr == nil && a.activeTab == sessionTabID(a.session.id) {
				a.restoreHistoryPreview()
			}
		}
	}()
	a.repositories = snapshot.Repositories
	a.projectOrder = slices.Clone(snapshot.ProjectOrder)
	a.hiddenProjects = maps.Clone(snapshot.HiddenProjects)
	a.worktreeNames = maps.Clone(snapshot.WorktreeNames)
	if snapshot.SidebarWidth >= 200 {
		a.sidebarWidth = snapshot.SidebarWidth
	}
	if snapshot.RightPanelWidth >= 240 {
		a.rightPanelWidth = snapshot.RightPanelWidth
	}
	if len(snapshot.Sessions) == 0 {
		if cwd == "" {
			a.closeSessionTab(a.session)
		}
		return a.persist()
	}
	startupError, disconnected := a.State.Error, a.State.Disconnected
	a.sessions = nil
	a.sidebarOpen = snapshot.SidebarOpen
	a.historyOpen, a.collapsedProjects = snapshot.HistoryOpen, snapshot.CollapsedProjects
	for _, saved := range snapshot.Sessions {
		s := &session{
			kind: saved.Agent.Normalized(), runtimeKey: saved.Runtime,
			modelsCwd: saved.Cwd, modelsRuntime: saved.Runtime,
			id: saved.ID, State: app.New(saved.Cwd), saved: saved, loaded: saved.ThreadID == "",
		}
		s.State.Agent = s.kind
		s.open = slices.Contains(snapshot.OpenTabs, saved.ID) && !isBlankUnboundSession(saved)
		s.State.ThreadID, s.State.Draft = saved.ThreadID, saved.Draft
		if saved.SelectedMode.Valid() {
			s.selectedMode = saved.SelectedMode
		}
		s.executedPlanID = saved.ExecutedPlanID
		s.State.DraftImages = slices.Clone(saved.DraftImages)
		s.pendingInputs = slices.Clone(saved.PendingInputs)
		for index := range s.pendingInputs {
			pending := &s.pendingInputs[index]
			if pending.Status == "sending" || pending.Status == "accepted" {
				pending.Status, pending.Error = "uncertain", "发送结果待核验，请先检查会话记录"
			} else if pending.Status == "queued" {
				pending.Status = "paused"
			}
		}
		a.forSession(s).restorePendingMessages()
		if saved.EditDraft != nil {
			draft := *saved.EditDraft
			draft.Images = slices.Clone(draft.Images)
			draft.Skills = slices.Clone(draft.Skills)
			s.edit = &draft
		}
		if saved.ModelAgent == "" || saved.ModelAgent.Normalized() == s.kind {
			s.selectedModel = saved.SelectedModel
			s.selectedEffort, s.selectedTier = saved.SelectedEffort, saved.SelectedTier
			if s.selectedEffort == "" && s.selectedModel != "" {
				s.selectedEffort = a.rememberedModelEffort(s.kind, s.runtimeKey, s.selectedModel)
			}
		}
		s.completion.cwd = saved.Cwd
		s.completion.chosen = make(map[string]agent.Skill)
		for name, path := range saved.DraftSkills {
			s.completion.chosen[name] = agent.Skill{Name: name, Path: path, Enabled: true}
		}
		if saved.ThreadID != "" {
			s.State.Phase, s.recoveryBlocked = "等待恢复", true
		} else if saved.Active {
			s.reviewRequired, s.recoveryBlocked = true, true
			s.State.Phase = "上次发送待核验"
			s.State.Notice = "上次会话创建或发送尚未确认，且没有原生会话 ID。请浏览原生历史核验后确认继续；不会自动重发。"
		}
		if a.forSession(s).sessionBackend() == nil {
			s.State.Error, s.State.Disconnected = "当前 Agent 尚未连接，请核验运行时配置。", true
			if a.startup != nil {
				s.State.Error = ""
			}
		} else if disconnected && s.kind.Normalized() == agent.Codex {
			s.State.Error, s.State.Disconnected = startupError, true
		}
		a.sessions = append(a.sessions, s)
		a.nextSession = max(a.nextSession, saved.ID)
		if saved.ID == snapshot.Selected {
			a.session = s
		}
	}
	// An explicit empty list records the user's choice to close every tab.
	hasOpenSession := slices.ContainsFunc(a.sessions, func(s *session) bool { return s.open })
	if cwd == "" && snapshot.OpenTabs != nil && !hasOpenSession {
		if !slices.Contains(a.sessions, a.session) {
			a.session = a.sessions[len(a.sessions)-1]
		}
		a.session.open = false
		return nil
	}
	found := a.session != nil && slices.Contains(a.sessions, a.session) &&
		(snapshot.OpenTabs == nil && !isBlankUnboundSession(a.session.saved) || a.session.open)
	if cwd != "" && (!found || a.State.Cwd != cwd) {
		found = false
		for i := len(a.sessions) - 1; i >= 0; i-- {
			if !a.sessions[i].saved.Side && a.sessions[i].State.Cwd == cwd {
				a.session, found = a.sessions[i], true
				break
			}
		}
	}
	if !found || (cwd != "" && a.State.Cwd != cwd) {
		if cwd != "" {
			a.newSession(cwd)
		} else {
			a.session = a.sessions[len(a.sessions)-1]
			for i := len(a.sessions) - 1; i >= 0; i-- {
				if a.sessions[i].open {
					a.session = a.sessions[i]
					break
				}
			}
		}
	}
	if cwd != "" || !isBlankUnboundSession(a.session.saved) {
		a.session.open = true
	}
	return nil
}

func (a *App) snapshot() storage.Snapshot {
	return a.buildSnapshot(false)
}

func (a *App) buildSnapshot(changesOnly bool) storage.Snapshot {
	defer a.beginProjectFrame()()
	result := storage.Snapshot{
		SelectedPeers: maps.Clone(a.selectedPeers), PeerDefaults: maps.Clone(a.peerDefaults),
		ClosedPeerModels:  maps.Clone(a.closedPeerModels),
		DeletedThreads:    slices.Clone(a.deletedThreads),
		LastClaudeModels:  maps.Clone(a.lastModels),
		ModelEfforts:      maps.Clone(a.modelEfforts),
		ModelTiers:        maps.Clone(a.modelTiers),
		ModelDisplayNames: maps.Clone(a.modelDisplayNames),
		DefaultAgent:      a.defaultAgent.Normalized(),
		Preferences:       &a.preferences,
		Repositories:      a.repositories,
		ProjectOrder:      slices.Clone(a.projectOrder), HiddenProjects: maps.Clone(a.hiddenProjects),
		WorktreeNames: maps.Clone(a.worktreeNames),
		OpenTabs:      []int{},
		Selected:      a.session.id, SidebarOpen: a.sidebarOpen, SidebarWidth: a.sidebarWidth,
		HistoryOpen: a.historyOpen, CollapsedProjects: maps.Clone(a.collapsedProjects),
		RightPanelWidth: a.rightPanelWidth,
	}
	a.snapshotWorkspaceTabs(&result)
	if !a.open {
		result.Selected = 0
	}
	for _, s := range a.sessions {
		if s.open {
			result.OpenTabs = append(result.OpenTabs, s.id)
		}
		item := s.snapshotFields()
		if changesOnly && matchesCheckpoint(item, a.savedSessions[s.id]) {
			continue
		}
		result.Sessions = append(result.Sessions, cloneSessionRecord(item))
	}
	result.HistoryPreview = a.snapshotHistoryPreview(result.ActiveTabID)
	return result
}

func (s *session) displayMessages() []*app.Message {
	s.conversationRows()
	return s.projectedMessages
}

// Project cheap fields first. The save path only builds history maps and
// hands the store a new record for sessions whose persisted state changed.
func (s *session) snapshotFields() storage.Session {
	item := s.saved
	item.ID, item.ThreadID, item.Cwd = s.id, s.State.ThreadID, s.State.Cwd
	item.Draft, item.Title = s.State.Draft, s.title()
	item.DraftImages, item.PendingInputs, item.EditDraft = s.State.DraftImages, s.pendingInputs, s.edit
	item.SelectedModel = s.selectedModel
	item.SelectedEffort, item.SelectedTier = s.selectedEffort, s.selectedTier
	item.SelectedMode, item.ExecutedPlanID = s.selectedMode, s.executedPlanID
	item.Agent, item.Runtime, item.ModelAgent = s.kind.Normalized(), s.runtimeKey, s.kind.Normalized()
	item.DraftSkills = make(map[string]string)
	for _, skill := range s.draftSkills(s.State.Draft) {
		item.DraftSkills[skill.Name] = skill.Path
	}
	var turnsChanged, timingsChanged, expandedChanged bool
	for _, m := range s.State.Messages {
		if m.TurnID == "" {
			continue
		}
		if m.AgentSource {
			setSnapshotValue(&item.PeerTurns, &turnsChanged, m.TurnID, m.PeerDigest())
		}
		if m.Role == "user" && m.Timing != nil {
			setSnapshotValue(&item.TurnTimings, &timingsChanged, m.TurnID, *m.Timing)
		}
	}
	if !s.loaded || s.recovering {
		return item
	}
	if item.Expanded == nil {
		item.Expanded = make(map[string]bool)
		expandedChanged = true
	}
	for key, open := range s.commandGroups {
		setSnapshotValue(&item.Expanded, &expandedChanged, key, *open)
	}
	for _, messages := range [][]*app.Message{s.State.Messages, s.history.messages} {
		for _, m := range messages {
			if m.Tool != nil {
				setSnapshotValue(&item.Expanded, &expandedChanged, m.ID, m.Tool.Expanded)
			}
		}
	}
	if !s.recoveryBlocked {
		item.TurnID = s.State.TurnID
	}
	if !s.writerOccupied && !s.historyReadOnly {
		item.Active = s.State.Busy || s.recoveryBlocked
		// A Claude history mismatch alone does not start a submission.
		if s.kind == agent.Claude && s.recoveryBlocked && !s.State.Disconnected && s.State.ThreadID != "" {
			item.Active = s.State.Busy || s.saved.Active
		}
	}
	if first, last := s.list.Visible(); last >= first && !s.restoreOffset {
		item.AtEnd, item.ScrollY = s.list.AtEnd() && s.history.messages == nil, s.scroll.Y
		position := s.readingPosition()
		if position.id != "" {
			item.Anchor = position.id
			if position.measured {
				item.AnchorOffset = position.inset
			}
		}
	}
	return item
}

// Compare the large maps directly. The remaining fields include mutable
// draft slices and nested edits, so pointer identity alone is insufficient.
func matchesCheckpoint(item storage.Session, previous *storage.Session) bool {
	if previous == nil || !maps.Equal(item.PeerTurns, previous.PeerTurns) ||
		!maps.Equal(item.TurnTimings, previous.TurnTimings) || !maps.Equal(item.Expanded, previous.Expanded) {
		return false
	}
	old := *previous
	item.TurnTimings, item.PeerTurns, item.Expanded = nil, nil, nil
	old.TurnTimings, old.PeerTurns, old.Expanded = nil, nil, nil
	return reflect.DeepEqual(&item, &old)
}

// A projection starts with the live maps. Copy on the first change so a
// failed write leaves the original session and its checkpoint untouched.
func setSnapshotValue[T comparable](values *map[string]T, copied *bool, key string, value T) {
	if old, ok := (*values)[key]; ok && old == value {
		return
	}
	if !*copied {
		*values = maps.Clone(*values)
		if *values == nil {
			*values = make(map[string]T)
		}
		*copied = true
	}
	(*values)[key] = value
}

func cloneSnapshotSkills(skills []agent.Skill) []agent.Skill {
	result := slices.Clone(skills)
	for i, skill := range result {
		if skill.Interface != nil {
			info := *skill.Interface
			result[i].Interface = &info
		}
	}
	return result
}

func cloneSessionRecord(item storage.Session) storage.Session {
	item.TurnTimings = maps.Clone(item.TurnTimings)
	item.PeerTurns = maps.Clone(item.PeerTurns)
	item.Expanded = maps.Clone(item.Expanded)
	item.ReplacedThreads = slices.Clone(item.ReplacedThreads)
	item.HistorySources = slices.Clone(item.HistorySources)
	item.DraftComments = slices.Clone(item.DraftComments)
	item.DraftPeers = slices.Clone(item.DraftPeers)
	item.DraftReferences = slices.Clone(item.DraftReferences)
	item.DraftImages = slices.Clone(item.DraftImages)
	item.DraftSkills = maps.Clone(item.DraftSkills)
	item.PendingInputs = slices.Clone(item.PendingInputs)
	for i := range item.PendingInputs {
		input := &item.PendingInputs[i]
		input.KnownIDs = slices.Clone(input.KnownIDs)
		input.Images = slices.Clone(input.Images)
		input.Skills = cloneSnapshotSkills(input.Skills)
	}
	if item.EditDraft != nil {
		draft := *item.EditDraft
		draft.Images = slices.Clone(draft.Images)
		draft.Skills = cloneSnapshotSkills(draft.Skills)
		item.EditDraft = &draft
	}
	return item
}

func (a *App) saveChanges(snapshot storage.Snapshot) error {
	sessions := snapshot.Sessions
	snapshot.Sessions = nil
	settings, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	if len(sessions) == 0 && bytes.Equal(settings, a.lastSaved) {
		return nil
	}
	snapshot.Sessions = sessions
	if err := a.store.Save(snapshot); err != nil {
		return err
	}
	a.lastSaved = settings
	if a.savedSessions == nil {
		a.savedSessions = make(map[int]*storage.Session)
	}
	for _, item := range sessions {
		a.savedSessions[item.ID] = &item
	}
	return nil
}

func (a *App) persist() error {
	a = a.application()
	if a.store == nil {
		return nil
	}
	snapshot := a.buildSnapshot(true)
	a.viewSaveOnly = false
	if err := a.saveChanges(snapshot); err != nil {
		a.storageError = fmt.Sprintf("保存会话失败，退出前请重试：%v", err)
		a.savePending = true
		a.saveDue = time.Now().Add(time.Second)
		return err
	}
	a.savePending = false
	a.saveDue = time.Time{}
	a.storageError = ""
	a.historyPreview = snapshot.HistoryPreview
	// Changed records are a subsequence in session order. Keep the committed
	// comparison copy separate from the maps and slices edited by the UI.
	changed := snapshot.Sessions
	for _, s := range a.sessions {
		if len(changed) == 0 {
			break
		}
		if s.id == changed[0].ID {
			s.saved = cloneSessionRecord(changed[0])
			changed = changed[1:]
		}
	}
	return nil
}

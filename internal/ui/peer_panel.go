package ui

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strings"
	"unicode"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/peer"
	"github.com/shenming0821/Sasa/internal/storage"
)

var peersIcon = icon(`<rect x="3" y="7" width="18" height="14" rx="4"/><path d="M12 3v4M8 12v2m8-2v2M9 17h6"/>`)

func (a *App) initPeerMaps() {
	if a.revealSide == nil {
		a.revealSide = map[string]string{}
	}
	if a.selectedPeers == nil {
		a.selectedPeers = map[string]string{}
	}
	if a.peerDefaults == nil {
		a.peerDefaults = map[string]string{}
	}
}

func (a *App) beginHumanBudget() {
	if a.peer.budget != nil {
		a.peer.budget.stopped = true
	}
	budget := &peerBudget{id: rand.Text(), first: a.saved.PeerID, limit: 1}
	if a.peer.nextPartner != "" {
		budget.second = a.peer.nextPartner
		budget.limit = min(3, max(1, a.peer.nextLimit))
		a.peer.nextPartner = ""
	}
	a.peer.budget = budget
	a.peer.paused = false
}

func (a *App) bindPeerTurn(j *peerJob, turn string) {
	if turn == "" || j.Turn != "" && j.Turn != turn {
		a.finishPeer(j, "interrupted", "unproven", "")
		return
	}
	if j.Turn == "" {
		if _, err := a.ledger.Change(j.Request, "running", "", turn, ""); err != nil {
			j.to.State.Error = err.Error()
		}
	}
}

func (a *App) makeSide(root string, kind agent.AgentKind, model string) *session {
	a.nextSession++
	s := &session{id: a.nextSession, kind: kind, runtimeKey: a.agentRuntime(kind), State: app.New(root), selectedModel: model, modelsCwd: root, open: true, loaded: true}
	s.State.Agent = kind
	s.saved.Side = true
	s.saved.PeerID = rand.Text()
	s.saved.Alias = a.defaultAlias(s)
	s.selectedEffort = a.rememberedModelEffort(kind, s.runtimeKey, model)
	return s
}

func (a *App) startSide(s *session) {
	if s.peer.starting || !s.open {
		return
	}
	bound := a.forSession(s)
	backend := bound.sessionBackend()
	link := a.ensurePeer(s)
	if backend == nil || link == nil {
		s.State.Error = "Runtime 尚未连接"
		s.peer.dormant = true
		return
	}
	bound.bindModelCatalog()
	s.peer.starting = true
	s.peer.dormant = false
	s.State.Error = ""
	cwd, id, options := s.State.Cwd, s.State.ThreadID, bound.selectedTurnOptions()
	ctx, cancel := agent.RequestContext()
	s.peer.startCancel = cancel
	go func() {
		defer cancel()
		ctx = peer.WithConnection(ctx, link)
		var thread agent.Thread
		var err error
		if id == "" {
			thread, err = backend.StartThread(ctx, cwd)
			id = thread.Thread.ID
		}
		if err == nil && id == "" {
			err = fmt.Errorf("Runtime 未返回会话标识")
		}
		if warmer, ok := backend.(interface {
			WarmPeer(context.Context, string, agent.TurnOptions) error
		}); ok && err == nil {
			err = warmer.WarmPeer(ctx, id, options)
		}
		if err == nil && !link.Ready.Load() {
			err = fmt.Errorf("原生 MCP 连接尚未就绪")
		}
		a.update(func() {
			s.peer.starting = false
			s.peer.startCancel = nil
			if !s.open || s.peer.link != link {
				if id != "" {
					if releaser, ok := backend.(agent.IdleThreadReleaser); ok {
						go func() {
							ctx, cancel := agent.RequestContext()
							defer cancel()
							_, _ = releaser.ReleaseIdleThread(ctx, id)
						}()
					}
				}
				return
			}
			if err != nil {
				s.State.Error = "连接失败：" + err.Error()
				s.peer.dormant = true
				for len(s.peer.queue) > 0 {
					j := s.peer.queue[0]
					a.finishPeer(j, "failed", "startup_failed", "")
					if !j.Terminal() {
						break
					}
				}
				a.disconnectPeer(s, "startup_failed")
				return
			}
			if thread.Thread.ID != "" {
				s.State.ThreadID = id
				s.State.Model = thread.Model
				s.State.Policy = string(thread.ApprovalPolicy)
				s.State.Sandbox = string(thread.Sandbox)
			}
			s.loaded = true
			s.State.Phase = "就绪"
			if err := a.persist(); err != nil {
				s.State.Error = err.Error()
				a.disconnectPeer(s, "storage_error")
				s.peer.dormant = true
				return
			}
			a.drainPeer(s)
		})
	}()
}
func (a *App) sessionPane(s *session) *storage.PaneNode {
	root := a.workspaceRoot(s.State.Cwd)
	for _, pane := range paneLeaves(a.layouts[root].Root) {
		if slices.Contains(pane.Tabs, sessionTabID(s.id)) {
			return pane
		}
	}
	return nil
}

// Mount an ordinary session tab in the same right pane as a manual horizontal
// split. Leave the focused tab and input alone when the request is automatic.
func (a *App) mountSide(pane *storage.PaneNode, s *session) {
	a.ensureSessionTab(s)
	id := sessionTabID(s.id)
	if a.isEmptyTab(pane.Active) && pane.TabSplits[pane.Active] == nil {
		empty := pane.Active
		pane.Tabs = slices.DeleteFunc(pane.Tabs, func(tab string) bool { return tab == empty })
		a.tabs = slices.DeleteFunc(a.tabs, func(tab storage.Tab) bool { return tab.ID == empty })
		pane.Active = ""
	}
	pane.Tabs = append(pane.Tabs, id)
	if pane.Active == "" {
		pane.Active = id
	}
}

func (a *App) placeSide(s, source *session) {
	root := a.workspaceRoot(s.State.Cwd)
	layout := a.layoutFor(root)
	owner := focusedPane(layout)
	tab := owner.Active
	if source != nil {
		if pane := a.sessionPane(source); pane != nil {
			owner, tab = pane, sessionTabID(source.id)
		}
	}
	if (source != nil && source.saved.Side) || a.paneHasSide(owner) {
		a.mountSide(owner, s)
	} else if tab != "" {
		a.mountSide(a.ensureHorizontalSplit(owner, tab), s)
	} else {
		a.mountSide(owner, s)
	}
}

func (a *App) paneHasSide(pane *storage.PaneNode) bool {
	for _, s := range a.sessions {
		if s.open && s.saved.Side && slices.Contains(pane.Tabs, sessionTabID(s.id)) {
			return true
		}
	}
	return false
}

func (a *App) rightSplitPane(pane *storage.PaneNode) bool {
	for _, owner := range paneLeaves(a.layouts[a.activeWorkspace].Root) {
		for _, split := range owner.TabSplits {
			if slices.Contains(paneLeaves(split.Right), pane) {
				return true
			}
		}
	}
	return false
}

func (a *App) showSide(s *session) {
	if a.sessionPane(s) == nil {
		a.placeSide(s, nil)
	}
	pane := a.sessionPane(s)
	root := a.workspaceRoot(s.State.Cwd)
	layout := a.layouts[root]
	for _, owner := range visiblePaneLeaves(layout.Root) {
		if split := owner.TabSplits[owner.Active]; split != nil && split.Collapsed && slices.Contains(visiblePaneLeaves(split.Right), pane) {
			split.Collapsed = false
		}
	}
	// A hidden split belongs to another tab. Only an explicit tab selection
	// may reveal that owner and replace the user's foreground conversation.
	if !slices.Contains(visiblePaneLeaves(layout.Root), pane) {
		return
	}
	if pane.Active != sessionTabID(s.id) && !a.isEmptyTab(pane.Active) {
		tab := a.tabByID(pane.Active)
		if tab != nil && tab.Kind != "session" {
			return
		}
		for _, current := range a.sessions {
			if sessionTabID(current.id) == pane.Active && !current.saved.Side {
				return
			}
		}
	}
	pane.Active = sessionTabID(s.id)
	a.selectedPeers[root] = s.saved.PeerID
	if a.activeWorkspace == root && layout.Focused == pane.ID {
		a.setPaneSelection(pane)
	}
}

func (a *App) resumeSide(s *session) {
	if s.peer.dormant {
		s.peer.dormant = false
		s.State.Disconnected = a.forSession(s).sessionBackend() == nil
		if s.State.ThreadID == "" {
			a.startSide(s)
		} else if !s.State.Disconnected {
			a.recoverSession(s)
		} else {
			s.peer.dormant = true
		}
	}
}

func (a *App) rightEditing() bool {
	if a.aliasTarget != nil || a.setupKind != "" || a.mailbox != nil || a.grantTarget != nil {
		return true
	}
	for _, pane := range visiblePaneLeaves(a.layouts[a.activeWorkspace].Root) {
		for _, s := range a.sessions {
			if pane.Active == sessionTabID(s.id) && s.saved.Side &&
				(s.peer.focused || s.peer.composing || s.State.Draft != "" || s.edit != nil || len(s.State.DraftImages) > 0) {
				return true
			}
		}
	}
	return false
}
func (a *App) sideSessions() []*session {
	var sides []*session
	for _, s := range a.sessions {
		if s.saved.Side && s.open && a.workspaceRoot(s.State.Cwd) == a.activeWorkspace {
			sides = append(sides, s)
		}
	}
	return sides
}

var statusLabels = map[string]string{"starting": "连接中", "offline": "未运行", "working": "工作中", "idle": "空闲", "unread": "未读", "blocked": "待处理"}

func (a *App) peerBadge(c *native.Context, glyph native.Element) {
	if a.choices[a.activeWorkspace] != nil {
		glyph.TextColor(c.Theme().Warning)
		return
	}
	var priority int
	for _, s := range a.sessions {
		if s.open && a.workspaceRoot(s.State.Cwd) == a.activeWorkspace {
			priority = max(priority, s.attention())
		}
	}
	switch priority {
	case 4:
		glyph.TextColor(c.Theme().Warning)
	case 3:
		glyph.TextColor(c.Theme().Accent)
		native.Box(c).Absolute().Right(3).Top(3).Size(6, 6).Radius(3).Background(c.Theme().Accent)
	case 2:
		glyph.TextColor(c.Theme().Accent)
	}
}

func (a *App) peerTabLabel(c *native.Context, s *session) {
	model := a.forSession(s).selectedModelDisplayName()
	if model == "" {
		model = shortModel(a.address(s, false).Model)
	}
	native.Column(c).Grow(1).MinWidth(0).Children(func() {
		native.Text(c, s.saved.Alias).FontSize(12).SingleLine()
		label := statusLabels[s.peerStatus()] + " · " + modelButtonLabel(model)
		native.Text(c, label).TextColor(c.Theme().TextMuted).FontSize(10).SingleLine()
	})
}

func (a *App) peerSplitButton(c *native.Context, pane *storage.PaneNode) {
	name, glyph := "智能体分屏", peersIcon
	right := a.rightSplitPane(pane)
	if right {
		name, glyph = "新建智能体", addProjectIcon
	}
	b := quietIconButton(c, name).Size(28, 28).Tooltip(name)
	b.Children(func() { a.peerBadge(c, native.Icon(c, glyph).Size(16, 16)) })
	if !b.Clicked() {
		return
	}
	if !right {
		if split := pane.TabSplits[pane.Active]; split != nil {
			for _, leaf := range paneLeaves(split.Right) {
				if a.paneHasSide(leaf) {
					split.Collapsed = !split.Collapsed
					delete(a.revealSide, leaf.ID)
					if split.Collapsed {
						a.focusPane(a.activeWorkspace, pane)
					}
					a.scheduleSave()
					return
				}
			}
		}
	}
	a.beginPeerSetup(pane, agent.Codex)
}

func (a *App) beginPeerSetup(pane *storage.PaneNode, kind agent.AgentKind) {
	if !a.rightSplitPane(pane) {
		if pane.TabSplits[pane.Active] == nil {
			a.splitCurrentTab(a.activeWorkspace, pane)
		}
		split := pane.TabSplits[pane.Active]
		if split == nil {
			return
		}
		split.Collapsed = false
		pane = visiblePaneLeaves(split.Right)[0]
	}
	a.setupPane, a.setupKind = pane.ID, kind
	a.mailbox, a.aliasTarget, a.grantTarget = nil, nil, nil
}

// Only the setup and mailbox screens replace a pane's body. Conversations
// use the normal pane sessionView with its keyboard, scroll and paste bindings.
func (a *App) peerPaneControls(c *native.Context, pane *storage.PaneNode) bool {
	if a.endpoint == nil {
		return false
	}
	if a.setupKind != "" && a.setupPane == pane.ID {
		a.peerSetup(c)
		return true
	}
	s := a.session
	if s == nil || !s.open || pane.Active != sessionTabID(s.id) {
		return false
	}
	if a.aliasTarget == s {
		a.peerRename(c)
		return true
	}
	if a.mailbox == s {
		a.peerMailbox(c)
		return true
	}
	root := a.activeWorkspace
	if selection := a.choices[root]; selection != nil && selection.source == s {
		if selection.create != "" {
			if actionButton(c, "选择 "+selection.create.String()+" 模型后重试").Clicked() {
				delete(a.choices, root)
				a.beginPeerSetup(pane, selection.create)
			}
		} else {
			native.Text(c, "选择接收请求的会话").FontSize(12).Padding(6, 12)
			for _, address := range selection.addresses {
				if actionButton(c, address.Alias+" · "+address.Model).Clicked() {
					selection.selectTarget(address.ID)
				}
			}
		}
		if quietButtonText(c, "取消选择") {
			if selection.selectTarget != nil {
				selection.selectTarget("")
			}
			delete(a.choices, root)
		}
	}
	if !s.saved.Side {
		if len(s.peer.queue) > 0 || s.peer.paused || len(s.peer.notices) > 0 || len(a.sideSessions()) > 0 || s.peer.outstanding > 0 {
			a.peerActions(c, s, "主")
		}
		return false
	}
	a.peerActions(c, s, "右")
	if s.peer.starting || s.recovering {
		native.Text(c, "正在连接 "+s.saved.Alias).FontSize(12).Padding(12)
		return true
	}
	if s.peer.dormant {
		native.Column(c).Grow(1).FillWidth().Center().Gap(12).Children(func() {
			if s.State.Error != "" {
				native.Text(c, s.State.Error).FontSize(12).TextColor(c.Theme().Danger).Padding(12)
			}
			if actionButton(c, "恢复 "+s.saved.Alias).AlignSelf(native.Center).Clicked() {
				a.resumeSide(s)
			}
		})
		return true
	}
	if s.saved.Unread && a.readingSession(s) && s.list.AtEnd() {
		s.saved.Unread = false
		a.scheduleSave()
	}
	return false
}
func quietButtonText(c *native.Context, text string) bool {
	b := quietButton(c, text)
	b.Children(func() { native.Text(c, text).FontSize(11).SingleLine() })
	return b.Clicked()
}

func (a *App) peerActions(c *native.Context, s *session, label string) {
	if s.saved.Alias == "" {
		s.saved.Alias = a.defaultAlias(s)
	}
	native.Row(c).FillWidth().Padding(0, 8).Gap(2).AlignItems(native.Center).Children(func() {
		if quietButtonText(c, label+" · "+s.saved.Alias) {
			a.aliasTarget = s
			a.aliasDraft = s.saved.Alias
			a.peerError = ""
		}
		native.Spacer(c)
		if s.saved.PeerID != "" && a.ledger != nil && quietButtonText(c, "收件箱") {
			a.mailbox = s
			a.detail = nil
			a.mail, _ = a.ledger.List(s.saved.PeerID, "")
		}
		choices := a.addresses(s, false)
		if len(choices) > 1 {
			name := "往返"
			if s.peer.nextPartner != "" {
				name = fmt.Sprintf("已授权 %d 跳", s.peer.nextLimit)
			}
			b := quietButton(c, name)
			b.Children(func() { native.Text(c, name).FontSize(11) })

			if b.Clicked() {
				a.grantTarget = s
			}
		}
	})
	if a.grantTarget == s {
		native.Text(c, "下一轮授权往返（含首次）").FontSize(12).Padding(4, 10)
		for _, addr := range a.addresses(s, false) {
			if addr.Self {
				continue
			}
			native.Row(c.Key(addr.ID)).FillWidth().AlignItems(native.Center).Children(func() {
				native.Text(c, addr.Alias).FontSize(12).SingleLine().Grow(1)
				for _, limit := range []int{2, 3} {
					if quietButtonText(c, fmt.Sprintf("%d 跳", limit)) {
						s.peer.nextPartner, s.peer.nextLimit = addr.ID, limit
						a.grantTarget = nil
					}
				}
			})
		}
		if quietButtonText(c, "取消授权") {
			s.peer.nextPartner = ""
			a.grantTarget = nil
		}
	}
	if s.peer.paused && quietButtonText(c, "继续排队请求") {
		s.peer.paused = false
		a.drainPeer(s)
	}
	if len(s.peer.queue) > 0 && s.peer.queue[0].needsApproval {
		j := s.peer.queue[0]
		native.Text(c, "无法隔离外部工具。授权后将按本会话原有权限执行。").FontSize(12).TextColor(c.Theme().Warning).Padding(4, 10)
		native.Scroll(c).FillWidth().Height(90).Children(func() {
			native.Text(c, j.Input.From+" → "+s.saved.Alias+" · "+j.Input.Body).FontSize(12).Padding(6, 10).Selectable()
		})
		if quietButtonText(c, "仅授权本次修改") {
			j.authorized = true
			j.needsApproval = false
			a.drainPeer(s)
		}
		if quietButtonText(c, "拒绝请求") {
			a.finishPeer(j, "cancelled", "declined", "")
			a.drainPeer(s)
		}
	}
}
func (a *App) peerRename(c *native.Context) {
	s := a.aliasTarget
	native.TextInput(c, &a.aliasDraft).Label("会话别名").FillWidth()
	if a.peerError != "" {
		native.Text(c, a.peerError).FontSize(12).TextColor(c.Theme().Danger)
	}
	if actionButton(c, "保存别名").Clicked() {
		name := strings.TrimSpace(a.aliasDraft)
		if name == "" || strings.ContainsFunc(name, unicode.IsControl) || strings.ContainsAny(name, "【】") || len([]rune(name)) > 32 {
			a.peerError = "请输入 1 到 32 个有效字符"
			return
		}
		if a.aliasTaken(s, name) {
			a.peerError = "当前工作区已使用这个别名"
			return
		}
		s.saved.Alias = name
		a.aliasTarget = nil
		_ = a.persist()
	}
	if quietButtonText(c, "取消") {
		a.aliasTarget = nil
	}
}
func (a *App) peerSetup(c *native.Context) {
	native.Row(c).Padding(8).Gap(6).Children(func() {
		for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
			b := selectableActionButton(c, kind.String(), kind == a.setupKind).Padding(6)
			b.Children(func() { native.Text(c, kind.String()).FontSize(12) })
			if b.Clicked() {
				a.setupKind = kind
			}
		}
		if quietButtonText(c, "取消") {
			a.setupKind = ""
		}
	})
	if a.setupKind == "" {
		return
	}
	kind := a.setupKind
	root := a.activeWorkspace
	defaultKey := modelPreferenceKey(kind, a.agentRuntime(kind))
	key := agent.CacheKey{Agent: kind, Runtime: a.agentRuntime(kind), Cwd: root}
	entry := a.modelCatalogs[key.ModelCatalogKey()]
	if entry == nil || !entry.loaded {
		if entry == nil && a.canAsync() {
			temp := &session{kind: kind, runtimeKey: key.Runtime, State: app.New(root)}
			if a.forSession(temp).sessionBackend() != nil {
				a.forSession(temp).loadModels()
			}
		}
		label := "读取模型…"
		if entry != nil && entry.error != "" {
			label = entry.error
		} else if a.agentErrors[kind] != "" {
			label = a.agentErrors[kind]
		}
		native.Text(c, label).FontSize(12).Padding(12)
		return
	}
	native.Scroll(c).Grow(1).FillWidth().Children(func() {
		native.Column(c).Padding(8).FillWidth().Gap(4).Children(func() {
			for _, model := range entry.models {
				if !availableModel(model) {
					continue
				}
				native.Row(c.Key(model.Model)).FillWidth().AlignItems(native.Center).Children(func() {
					name := model.Model
					if model.DisplayName != "" && model.DisplayName != model.Model {
						name = model.DisplayName + " · " + shortModel(model.Model)
					}
					if quietButtonText(c, name) {
						s := a.makeSide(root, kind, model.Model)
						a.sessions = append(a.sessions, s)
						a.mountSide(a.renderingPane, s)
						a.setupKind = ""
						a.selectSession(s)
						a.startSide(s)
					}
					native.Spacer(c)
					label := "设为默认"
					if a.peerDefaults[defaultKey] == model.Model {
						label = "已默认"
					}
					if quietButtonText(c, label) {
						if label == "已默认" {
							delete(a.peerDefaults, defaultKey)
						} else {
							a.peerDefaults[defaultKey] = model.Model
						}
						_ = a.persist()
					}
				})
			}
		})
	})
}

func (a *App) peerMailbox(c *native.Context) {
	s := a.mailbox
	if quietButtonText(c, "返回会话") {
		a.mailbox = nil
		return
	}
	native.Scroll(c).Grow(1).FillWidth().Children(func() {
		native.Column(c).FillWidth().Padding(10).Gap(8).Children(func() {
			if a.detail != nil {
				if quietButtonText(c, "返回列表") {
					a.detail = nil
					return
				}
				native.Text(c, a.detail.From+" · "+a.detail.Kind).FontSize(12).Bold()
				native.Text(c, a.detail.Body).FontSize(13).Selectable()
				return
			}
			for i, m := range a.mail {
				b := quietButton(c, m.From+" · "+m.ID).FillWidth()
				b.Children(func() { native.Text(c, m.From+" · "+m.Kind+"\n"+m.Body).FontSize(12).MaxLines(3) })
				if b.Clicked() {
					if full, err := a.ledger.Read(s.saved.PeerID, m.ID, false); err == nil {
						a.detail = &full
					}
				}
				if i == 19 && quietButtonText(c, "更早消息") {
					a.mail, _ = a.ledger.List(s.saved.PeerID, m.ID)
				}
			}
		})
	})
}
func (a *App) peerMessage(c *native.Context, text string) {
	header, tail, _ := strings.Cut(text, "\n")
	_, body, _ := strings.Cut(tail, "\n")
	native.Column(c).FillWidth().Gap(6).Padding(10, 12).Background(c.Theme().Accent.Alpha(.08)).Radius(10).Children(func() {
		native.Text(c, strings.Trim(header, "【】")).FontSize(11).TextColor(c.Theme().Accent).SingleLine()
		native.Text(c, body).FontSize(13).Selectable()
	})
}

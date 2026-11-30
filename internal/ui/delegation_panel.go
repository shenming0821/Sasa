package ui

import native "github.com/egoist/mygo/ui"

type delegationPanelState struct {
	parent       *session
	view         *App
	native       *nativeSubagentPanel
	nativeOwner  *session
	nativeMain   bool
	handle       *native.Handle
	focused      bool
	focusPending bool
}

func (a *App) sessionVisibleInPanes(target *session) bool {
	if !target.open {
		return false
	}
	id := sessionTabID(target.id)
	for _, pane := range paneLeaves(a.layouts[a.activeWorkspace].Root) {
		if pane.Active == id {
			return true
		}
	}
	return false
}

func (a *App) openDelegationChild(child *session) {
	root := a.application()
	if root.preferences.DelegationOpenInMain {
		root.selectSession(child)
		return
	}
	if root.sessionVisibleInPanes(child) || root.delegationPanel.view != nil && root.delegationPanel.view.session == child {
		return
	}
	parent := a.session
	if a.sideVisible && root.delegationPanel.parent != nil {
		parent = root.delegationPanel.parent
	}
	root.closeDelegationPanel()
	owner := root.forSession(child)
	owner.submit, owner.respond = owner.send, owner.answer
	owner.version = root.version
	root.delegationPanel = delegationPanelState{parent: parent, view: owner, handle: &native.Handle{}, focusPending: true}
	child.sideVisible, child.stopOnClose = true, false
	if workspace := root.workspaces[root.activeWorkspace]; workspace != nil && !root.gitWorkspaceVisible(workspace) {
		root.cancelGitRefresh(workspace)
	}
	if root.canAsync() {
		if !child.loaded && !child.releasing {
			root.recoverSession(child)
		}
		owner.drainInputs()
	}
}

func (a *App) closeDelegationPanel() {
	root := a.application()
	if view := root.delegationPanel.view; view != nil {
		view.sideVisible = false
	}
	if panel := root.delegationPanel.native; panel != nil && panel.cancel != nil {
		panel.cancel()
	}
	if owner := root.delegationPanel.nativeOwner; owner != nil {
		owner.sideVisible = false
	}
	root.delegationPanel = delegationPanelState{}
}

func (a *App) syncDelegationPanel() {
	panel := a.delegationPanel
	if panel.native != nil && (!a.sessionVisibleInPanes(panel.parent) || a.findDelegationSession(panel.nativeOwner.id) == nil ||
		panel.nativeOwner.State.ThreadID != panel.native.parent) {
		a.closeDelegationPanel()
	}
	if panel.view != nil && (!a.sessionVisibleInPanes(panel.parent) ||
		a.sessionVisibleInPanes(panel.view.session) || a.findDelegationSession(panel.view.id) == nil) {
		a.closeDelegationPanel()
	}
}

func (panel delegationPanelState) focusedWithin(c *native.Context) bool {
	return panel.handle != nil && panel.handle.FocusWithin(c)
}

func (a *App) delegationPanelView(c *native.Context) {
	panel := a.delegationPanel
	child := panel.view
	if child == nil {
		return
	}
	child.md.Theme, child.md.ShareSelection = a.md.Theme, a.md.ShareSelection
	child.markSelectedSessionRead()
	theme := c.Theme()
	box := native.Column(c.Key(child.id)).Label("子会话侧栏").Fill().MinWidth(0).MinHeight(0).Clip().Bind(panel.handle)
	if panel.focusPending {
		box.Focus()
		a.delegationPanel.focusPending = false
	}
	box.Children(func() {
		child.sessionContent(c, true, func() {
			native.Row(c).FillWidth().Height(46).Shrink(0).Padding(0, 10).Gap(6).AlignItems(native.Center).
				Background(theme.Surface).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border).Children(func() {
				agentIcon(c, child.kind, 16).Shrink(0)
				native.Text(c, child.title()).FontSize(13).FontWeight(600).SingleLine().Grow(1).MinWidth(0)
				if actionButton(c, "在主视图打开").Shrink(0).Clicked() {
					a.selectSession(child.session)
					c.Invalidate()
				}
				close := quietIconButton(c, "关闭子会话侧栏").Size(26, 26).Shrink(0)
				close.Children(func() { native.Text(c, "×").FontSize(18) })
				if close.Clicked() {
					a.closeDelegationPanel()
					c.Invalidate()
				}
			})
		})
	})
}

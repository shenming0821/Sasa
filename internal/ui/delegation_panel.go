package ui

import (
	"fmt"
	"slices"

	native "github.com/egoist/mygo/ui"
)

type delegationPane struct {
	parent       *session
	view         *App
	native       *nativeSubagentPanel
	handle       native.Handle
	focusPending bool
	ratio        float32
}

func (a *App) sessionVisibleInPanes(target *session) bool {
	if target == nil || !target.open {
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

func (a *App) delegationParentVisible(parent *session) bool {
	return parent != nil && (parent.sideVisible || a.sessionVisibleInPanes(parent))
}

func (a *App) openDelegationChild(child *session) { a.showDelegationChild(child, true) }

func (a *App) showDelegationChild(child *session, focus bool) {
	root := a.application()
	for _, pane := range root.delegationPanes {
		if pane.view != nil && pane.view.session == child {
			if focus {
				root.focusDelegationPane(pane)
			}
			return
		}
	}
	if root.sessionVisibleInPanes(child) {
		return
	}
	owner := root.forSession(child)
	owner.submit, owner.respond = owner.send, owner.answer
	owner.version = root.version
	root.addDelegationPane(&delegationPane{parent: a.session, view: owner}, focus)
	child.sideVisible, child.stopOnClose = true, false
	if root.canAsync() {
		if !child.loaded && !child.releasing {
			root.recoverSession(child)
		}
		owner.drainInputs()
	}
}

func (a *App) focusDelegationPane(target *delegationPane) {
	for _, pane := range a.delegationPanes {
		pane.focusPending = pane == target
	}
}

func (a *App) addDelegationPane(pane *delegationPane, focus bool) {
	if a.delegationSplit == 0 {
		a.delegationSplit = 50
	}
	a.delegationPanes = append(a.delegationPanes, pane)
	a.balanceDelegationPanes()
	if focus {
		a.focusDelegationPane(pane)
	}
}

func (a *App) balanceDelegationPanes() {
	for i, pane := range a.delegationPanes {
		pane.ratio = 100 / float32(len(a.delegationPanes)-i)
	}
}

func (a *App) closeDelegationPane(pane *delegationPane) {
	i := slices.Index(a.delegationPanes, pane)
	if i < 0 {
		return
	}
	if pane.view != nil {
		pane.view.sideVisible = false
	}
	if pane.native != nil && pane.native.cancel != nil {
		pane.native.cancel()
	}
	if a.focusedDelegationPane == pane {
		a.focusedDelegationPane = nil
	}
	a.delegationPanes = slices.Delete(a.delegationPanes, i, i+1)
	a.balanceDelegationPanes()
}

func (a *App) syncDelegationPanes() {
	// Parents are opened before their descendants. Closing a parent therefore
	// also removes any descendants that have lost their visible owner.
	for i := 0; i < len(a.delegationPanes); {
		pane := a.delegationPanes[i]
		if !a.delegationParentVisible(pane.parent) || pane.native != nil && pane.parent.State.ThreadID != pane.native.parent ||
			pane.view != nil && (a.sessionVisibleInPanes(pane.view.session) || a.findDelegationSession(pane.view.id) == nil) {
			a.closeDelegationPane(pane)
			continue
		}
		i++
	}
}

func (a *App) delegationStack(c *native.Context, panes []*delegationPane) {
	if len(panes) == 0 {
		return
	}
	pane := panes[0]
	render := func() {
		if pane.native != nil {
			a.nativeSubagentView(c, pane)
			return
		}
		a.delegationPaneView(c, pane)
	}
	if len(panes) == 1 {
		render()
		return
	}
	native.SplitVerticalPercent(c.Key(pane), &pane.ratio, render, func() { a.delegationStack(c, panes[1:]) }).Fill().MinHeight(0)
}

func (a *App) delegationPaneView(c *native.Context, pane *delegationPane) {
	child := pane.view
	child.md.Theme, child.md.ShareSelection = a.md.Theme, a.md.ShareSelection
	child.markSelectedSessionRead()
	theme := c.Theme()
	box := native.Column(c.Key(child.id)).Label(fmt.Sprintf("子会话分屏 %d", child.id)).Fill().MinWidth(0).MinHeight(0).Clip().Bind(&pane.handle)
	if pane.focusPending {
		box.Focus()
		pane.focusPending = false
	}
	box.Children(func() {
		child.sessionContent(c, true, func() {
			header := native.Row(c).FillWidth().Height(46).Shrink(0).Padding(0, 10).Gap(6).AlignItems(native.Center).
				Background(theme.Surface).BorderWidth(0, 0, 1, 0).BorderColor(theme.Border)
			if a.delegation != nil {
				for _, task := range a.delegation.tasks {
					if task.Child == child.id && (task.ChildThread == "" || task.ChildThread == child.State.ThreadID) {
						header.ContextMenu(copyAgentIDMenu(c, task.ID))
						break
					}
				}
			}
			header.Children(func() {
				agentIcon(c, child.kind, 16).Shrink(0)
				native.Text(c, child.title()).FontSize(13).FontWeight(600).SingleLine().Grow(1).MinWidth(0)
				close := quietIconButton(c, "关闭子会话分屏").Size(26, 26).Shrink(0)
				close.Children(func() { native.Text(c, "×").FontSize(18) })
				if close.Clicked() {
					a.closeDelegationPane(pane)
					c.Invalidate()
				}
			})
		})
	})
}

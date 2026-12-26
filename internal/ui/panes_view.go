package ui

import (
	"slices"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/storage"
)

var paneMenuIcon = icon(`<circle cx="5" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/>`)
var paneNextIcon = icon(`<path d="m9 6 6 6-6 6"/>`)
var paneDragIcon = icon(`<rect x="3" y="3" width="10" height="7" rx="2"/><path d="M3 14v5a2 2 0 0 0 2 2h7m1-9 7 3-3 1-1 3-3-7Z"/>`)

func (a *App) workspacePanes(c *native.Context, leftShown, rightShown bool) {
	if a.paneHandles == nil {
		a.paneHandles = map[string]*native.Handle{}
		a.paneBounds = map[string]native.Rect{}
		a.paneErrors = map[string]string{}
	}
	a.visibleTerms = map[string]bool{}
	a.paneTabDragging = false
	root := a.activeWorkspace
	layout := a.layoutFor(root)
	var dropped paneTabDrag
	var destination *storage.PaneNode
	var render func(*storage.PaneNode, bool, bool)
	body := func(node *storage.PaneNode) {
		pc := c.Key(node.ID)
		if a.paneHandles[node.ID] == nil {
			a.paneHandles[node.ID] = &native.Handle{}
		}
		box := native.Column(pc).Fill().MinWidth(0).MinHeight(0).Clip().Bind(a.paneHandles[node.ID]).Label("会话面板 " + node.ID)
		if a.paneFocusPending == node.ID {
			box.Focus()
			a.paneFocusPending = ""
		}
		box.ContextMenu(a.paneMenu(root, node))
		drag, over := native.DragOver[paneTabDrag](box)
		over = over && drag.Workspace == root && drag.Pane != node.ID
		if source, ok := native.Drop[paneTabDrag](box); ok {
			dropped, destination = source, node
		}
		clicked := box.Clicked()
		if clicked {
			box.Focus()
		}
		if box.FocusWithin() && a.paneNativeFocus == "" || clicked {
			a.focusPane(root, node)
		}
		a.paneBounds[node.ID] = box.Bounds()
		box.Children(func() {
			a.withPane(root, node, func() {
				if s := a.session; s != nil && node.Active == sessionTabID(s.id) && a.peerWindows[s] != nil {
					native.Column(pc).Fill().Center().Gap(10).Children(func() {
						if actionButton(pc, "前往独立窗口").Clicked() {
							a.jumpPeer(s)
						}
						if quietButtonText(pc, "移回主窗口") {
							a.closePeerWindow(s)
						}
					})
					return
				}
				if a.peerPaneControls(pc.Key("peer-controls"), node) {
					return
				}
				if page := a.currentTerminal(); page != nil {
					a.visibleTerms[page.id] = true
					a.terminalView(pc.Key(page.id), page, leftShown, rightShown)
				} else if document := a.currentFile(); document != nil {
					a.fileView(pc.Key(document.id), document, leftShown, rightShown)
				} else if a.open && node.Active != "" && !a.isEmptyTab(node.Active) {
					a.sessionView(pc.Key(a.session.id))
				} else {
					a.emptyWorkspace(pc.Key("empty-workspace"))
				}
			})
		})
		if over {
			accent := c.Theme().Accent
			box.DrawOver(func(painter *native.Painter, rect native.Rect) {
				color := accent
				thickness := float32(3)
				painter.Fill(native.Rect{X: rect.X, Y: rect.Y, W: rect.W, H: thickness}, color, 0)
				painter.Fill(native.Rect{X: rect.X, Y: rect.Y + rect.H - thickness, W: rect.W, H: thickness}, color, 0)
				painter.Fill(native.Rect{X: rect.X, Y: rect.Y, W: thickness, H: rect.H}, color, 0)
				painter.Fill(native.Rect{X: rect.X + rect.W - thickness, Y: rect.Y, W: thickness, H: rect.H}, color, 0)
			})
		}
	}
	render = func(node *storage.PaneNode, leftShown, rightShown bool) {
		if node.Axis != "" {
			first := func() { render(node.First, leftShown, rightShown) }
			second := func() { render(node.Second, leftShown, rightShown) }
			if node.Axis == "vertical" {
				native.SplitVerticalPercent(c.Key(node.ID), &node.Ratio, first, second).Fill().MinWidth(0).MinHeight(0)
			} else {
				native.SplitPercent(c.Key(node.ID), &node.Ratio, first, second).Fill().MinWidth(0).MinHeight(0)
			}
			return
		}
		native.Column(c.Key(node.ID)).Fill().MinWidth(0).MinHeight(0).Clip().Children(func() {
			a.withPane(root, node, func() { a.sessionTabs(c, leftShown, rightShown) })
			if split := node.TabSplits[node.Active]; split != nil && !split.Collapsed {
				native.SplitPercent(c.Key("tab-split-"+node.Active), &split.Ratio,
					func() { body(node) },
					func() { render(split.Right, true, true) },
				).Grow(1).FillWidth().MinWidth(0).MinHeight(0)
			} else {
				body(node)
			}
		})
	}
	render(layout.Root, leftShown, rightShown)
	if request := a.paneClosePending; request != nil {
		a.paneClosePending = nil
		a.closePane(request.root, request.pane)
		c.AnimationFrame()
	}
	if destination != nil && a.movePaneTab(root, destination, dropped) {
		c.AnimationFrame()
	}
	if request := a.tabReorderPending; request != nil {
		a.tabReorderPending = nil
		if a.movePaneTabAt(root, request.pane, request.source, request.index) {
			c.AnimationFrame()
		}
	}
}

// tabDropZone makes a tab row take dragged tabs: hovering shows a bar at the
// edge it would insert before or after, and a drop is applied once the panes
// finish rendering. active asks the bar to keep the selected underline.
func (a *App) tabDropZone(c *native.Context, row native.Element, tabID string, active bool) {
	pane, root := a.renderingPane, a.activeWorkspace
	if pane == nil {
		return
	}
	index := slices.Index(pane.Tabs, tabID)
	if index < 0 {
		return
	}
	x, _, _ := row.PointerPosition()
	after := x >= row.Bounds().W/2
	if after {
		index++
	}
	if source, ok := native.DragOver[paneTabDrag](row); ok && source.Workspace == root && source.Tab != tabID {
		theme := c.Theme()
		row.DrawOver(func(painter *native.Painter, bounds native.Rect) {
			if active {
				painter.Fill(native.Rect{X: bounds.X, Y: bounds.Y + bounds.H - 2, W: bounds.W, H: 2}, theme.TextMuted, 0)
			}
			edge := bounds.X
			if after {
				edge += bounds.W - 2
			}
			painter.Fill(native.Rect{X: edge, Y: bounds.Y + 4, W: 2, H: bounds.H - 8}, theme.Accent, 0)
		})
	}
	if source, ok := native.Drop[paneTabDrag](row); ok && source.Workspace == root {
		a.tabReorderPending = &paneTabReorder{pane: pane, source: source, index: index}
	}
}

// tabEndDropZone makes the empty area past the last tab an append target.
func (a *App) tabEndDropZone(c *native.Context, blank native.Element, pane *storage.PaneNode) {
	if source, ok := native.DragOver[paneTabDrag](blank); ok && source.Workspace == a.activeWorkspace {
		accent := c.Theme().Accent
		blank.DrawOver(func(painter *native.Painter, bounds native.Rect) {
			painter.Fill(native.Rect{X: bounds.X, Y: bounds.Y + 4, W: 2, H: bounds.H - 8}, accent, 0)
		})
	}
	if source, ok := native.Drop[paneTabDrag](blank); ok && source.Workspace == a.activeWorkspace {
		a.tabReorderPending = &paneTabReorder{pane: pane, source: source, index: len(pane.Tabs)}
	}
}

func (a *App) emptyPane(c *native.Context) {
	pane, root := a.renderingPane, a.activeWorkspace
	if pane == nil {
		return
	}
	theme := c.Theme()
	folder := a.worktreeName(root)
	if root == "" {
		folder = "未选择项目"
	}
	native.Column(c).FillWidth().Grow(1).MinHeight(0).Center().Padding(24).Children(func() {
		native.Column(c).FillWidth().MaxWidth(360).MinWidth(0).Children(func() {
			native.Row(c).FillWidth().Justify(native.Center).Margin(0, 0, 10, 0).Children(func() {
				native.Row(c).MaxWidth(360).MinWidth(0).AlignItems(native.Center).Gap(6).Padding(4, 10).Radius(999).Background(theme.Surface).Border(1, theme.Border).Children(func() {
					native.Icon(c, folderIcon).Size(13, 13).Shrink(0).TextColor(theme.TextMuted)
					native.Text(c, folder).FontSize(12).FontWeight(500).TextColor(theme.TextMuted).SingleLine().Shrink(1).MinWidth(0)
				})
			})
			native.Text(c, "选择面板内容").FillWidth().TextAlign(native.Center).FontSize(22).FontWeight(600).TextColor(theme.Text)
			native.Text(c, "新建会话或终端").FillWidth().TextAlign(native.Center).FontSize(12).TextColor(theme.TextMuted).Margin(8, 0, 24, 0)
			native.Column(c).FillWidth().Radius(12).Border(1, theme.Border).Clip().Children(func() {
				for index, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
					if index > 0 {
						native.Box(c).FillWidth().Height(1).Background(theme.Border).Margin(0, 16, 0, 58)
					}
					label, glyph, color := kind.String(), codexAgentIcon, theme.Text
					switch kind {
					case agent.Claude:
						glyph, color = claudeAgentIcon, native.Hex("#D97757")
					}
					if emptyPaneAction(c.Key(string(kind)), label, glyph, color).Clicked() {
						a.focusPane(root, pane)
						emptyID := a.activeTab
						err := a.newAgentSession(kind)
						if a.activeTab != emptyID && a.isEmptyTab(emptyID) {
							a.removeWorkspaceTab(emptyID)
						}
						if err != nil {
							a.paneErrors[pane.ID] = err.Error()
						} else {
							delete(a.paneErrors, pane.ID)
						}
					}
				}
				native.Box(c).FillWidth().Height(1).Background(theme.Border).Margin(0, 16, 0, 58)
				if emptyPaneAction(c.Key("terminal"), "终端", launchTerminalIcon, theme.TextMuted).Clicked() {
					a.focusPane(root, pane)
					emptyID := a.activeTab
					a.newTerminal()
					if a.isEmptyTab(emptyID) {
						a.removeWorkspaceTab(emptyID)
					}
					delete(a.paneErrors, pane.ID)
				}
			})
			if message := a.paneErrors[pane.ID]; message != "" {
				native.Text(c, message).FillWidth().FontSize(12).TextColor(theme.Danger).Margin(12, 0, 0, 0)
			}
			native.Row(c).FillWidth().AlignItems(native.Center).Justify(native.Center).Gap(6).Margin(20, 0, 0, 0).Children(func() {
				native.Icon(c, paneDragIcon).Size(14, 14).Shrink(0).TextColor(theme.TextMuted)
				native.Text(c, "也可以将其他面板的页签拖到这里").FontSize(11).TextColor(theme.TextMuted).MinWidth(0).Shrink(1)
			})
		})
	})
}

func emptyPaneAction(c *native.Context, label string, glyph *native.SVG, color native.Color) native.Element {
	theme := c.Theme()
	button := native.ButtonBase(c).Label(label).FillWidth().MinWidth(0).Height(56).Padding(0, 14)
	buttonFace(c, button, theme.Background, theme.SurfaceHover, theme.SurfacePressed, 0, 0)
	button.Children(func() {
		native.Row(c).Fill().AlignItems(native.Center).Gap(12).Children(func() {
			native.Box(c).Size(30, 30).Shrink(0).Radius(8).Background(theme.Surface).Center().Children(func() {
				native.Icon(c, glyph).Size(19, 19).TextColor(color)
			})
			native.Text(c, label).FontSize(14).FontWeight(500).TextColor(theme.Text).Grow(1).MinWidth(0).SingleLine()
			native.Icon(c, paneNextIcon).Size(14, 14).Shrink(0).TextColor(theme.TextMuted)
		})
	})
	return button
}

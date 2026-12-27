package ui

import (
	"time"

	"github.com/egoist/mygo"
	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
)

const backgroundFrameInterval = 200 * time.Millisecond

type streamRefresh struct {
	next  time.Time
	timer *time.Timer
}

func (r *streamRefresh) reset() {
	if r.timer != nil {
		r.timer.Stop()
	}
	*r = streamRefresh{}
}

func (r *streamRefresh) attach(window *mygo.Window) {
	restore := func() {
		r.reset()
		window.Invalidate()
	}
	window.OnFocus(restore)
	window.OnShow(restore)
	window.OnRestore(restore)
}

// Only the main thread touches the timer state. The trailing frame uses
// MyGo's goroutine-safe Invalidate, even if the stream pauses here.
func (r *streamRefresh) request(now time.Time, immediate bool, invalidate func()) {
	if immediate {
		r.reset()
		invalidate()
		return
	}
	if r.timer != nil && now.Before(r.next) {
		return
	}
	r.next = now.Add(backgroundFrameInterval)
	r.timer = time.AfterFunc(backgroundFrameInterval, invalidate)
}

func (a *App) refreshPeer(s *session) {
	if window := a.peerWindows[s]; window != nil {
		s.peer.refresh.reset()
		window.Invalidate()
	}
}

func (a *App) refreshBatch(batch []agent.Event, stream, mainChanged bool) {
	if a.win == nil {
		return
	}
	now := time.Now()
	// The main window also owns the tab badges and collaboration panel.
	if !stream || mainChanged {
		a.mainRefresh.request(now, !stream || a.mainWindowFocused(), a.win.Invalidate)
	}
	for s, window := range a.peerWindows {
		if !stream {
			a.refreshPeer(s)
			continue
		}
		for _, event := range batch {
			if s.accepts(event) {
				s.peer.refresh.request(now, window.IsFocused(), window.Invalidate)
				break
			}
		}
	}
}

func (a *App) openPeerWindow(s *session) {
	if a.win == nil || !s.open {
		return
	}
	if a.peerWindows == nil {
		a.peerWindows = map[*session]*mygo.Window{}
	}
	if a.peerWindows[s] != nil {
		a.jumpPeer(s)
		return
	}
	window := mygo.NewWindow(mygo.WindowOptions{
		Title: s.saved.Alias + " · " + s.title(), Width: 760, Height: 760, MinWidth: 420, MinHeight: 440,
		Content: native.View(func(c *native.Context) {
			if !s.open {
				return
			}
			a.withPeerWindow(s, func() {
				a.applyAppearance(c)
				native.Column(c).Fill().Children(func() {
					native.Row(c).FillWidth().Padding(8, 14).AlignItems(native.Center).Children(func() {
						native.Text(c, s.saved.Alias+" · "+s.title()).SingleLine().Grow(1).MinWidth(0).FontSize(13)
						if quietButtonText(c, "移回主窗口") {
							a.closePeerWindow(s)
							a.selectSession(s)
						}
					})
					if !a.peerPaneControls(c.Key("peer-controls"), a.sessionPane(s)) {
						a.sessionView(c.Key(s.id))
					}
				})
				a.imageViewer(c)
				a.scheduleSnapshot(true)
			})
		}),
	})
	a.peerWindows[s] = window
	s.peer.refresh.attach(window)
	window.OnClosed(func() {
		if a.peerWindows[s] == window {
			s.peer.refresh.reset()
			delete(a.peerWindows, s)
		}
		a.win.Invalidate()
	})
	window.Show()
	window.Focus()
	a.win.Invalidate()
}

func (a *App) closePeerWindow(s *session) {
	if window := a.peerWindows[s]; window != nil {
		s.peer.refresh.reset()
		delete(a.peerWindows, s)
		window.Close()
	}
}

// MyGo serializes view builds and callbacks on the main thread. Bind input
// to the detached session even when a different workspace is in front.
func (a *App) withPeerWindow(s *session, fn func()) {
	if !s.open {
		return
	}
	previous, tab, root, pane, detached := a.session, a.activeTab, a.activeWorkspace, a.renderingPane, a.detached
	a.session, a.activeTab, a.activeWorkspace, a.renderingPane, a.detached = s, sessionTabID(s.id), a.workspaceRoot(s.State.Cwd), nil, s
	defer func() {
		a.detached, a.renderingPane = detached, pane
		if previous != nil && previous.open && a.session == s && a.peerWindows[s] != nil {
			a.session, a.activeTab, a.activeWorkspace = previous, tab, root
		}
	}()
	fn()
}

package ui

import "strings"

func (s *session) latestReply() (id, text string) {
	for i := len(s.State.Messages) - 1; i >= 0; i-- {
		message := s.State.Messages[i]
		if message.Role == "assistant" && !message.ContextCompaction && strings.TrimSpace(message.Text) != "" {
			return message.ID, message.Text
		}
	}
	return "", ""
}

func (a *App) readingSession(s *session) bool {
	root := a.application()
	if root.settingsOpen || root.viewerOpen || !s.loaded || s.recovering || s.historyLoading || s.history.messages != nil {
		return false
	}
	if len(s.State.Messages) > 0 && !s.list.AtEnd() {
		return false
	}
	if w := root.peerWindows[s]; w != nil {
		return w.IsFocused()
	}
	if root.layouts[root.activeWorkspace].Root != nil {
		for _, pane := range visiblePaneLeaves(root.layouts[root.activeWorkspace].Root) {
			if pane.Active == sessionTabID(s.id) {
				return root.mainWindowFocused() && root.aliasTarget != s && (root.setupKind == "" || root.setupPane != pane.ID)
			}
		}
		return false
	}
	if root.activeTab != sessionTabID(s.id) || !root.sessionViewActive() {
		return false
	}
	return root.mainWindowFocused()
}

func (a *App) markSelectedSessionRead() {
	if a.session != nil && a.saved.Unread && a.readingSession(a.session) {
		a.saved.Unread = false
	}
}

package ui

import (
	"path/filepath"

	"github.com/shenming0821/Sasa/internal/project"
)

// Share ownership lookups across the sidebar, panes and any nested snapshot.
// Rebuild on the next frame so repository and session changes are visible.
type projectFrame struct {
	paths      map[string]*project.Worktree
	owners     map[string]*project.Worktree
	sessions   map[string][]*session
	tabFolders map[string]bool
}

func (a *App) beginProjectFrame() func() {
	if a.projectFrame != nil {
		return func() {}
	}
	frame := &projectFrame{
		paths:  make(map[string]*project.Worktree),
		owners: make(map[string]*project.Worktree),
	}
	for i := range a.repositories {
		for j := range a.repositories[i].Worktrees {
			w := &a.repositories[i].Worktrees[j]
			path := filepath.Clean(w.Path)
			if frame.paths[path] == nil {
				frame.paths[path] = w
			}
		}
	}
	a.projectFrame = frame
	return func() { a.projectFrame = nil }
}

func (frame *projectFrame) worktreeFor(cwd string) *project.Worktree {
	if owner, ok := frame.owners[cwd]; ok {
		return owner
	}
	var owner *project.Worktree
	if cwd != "" {
		// Discovery/import already canonicalizes worktree paths. Walking parent
		// directories finds the closest owner without testing every worktree.
		for path := filepath.Clean(cwd); ; {
			if owner = frame.paths[path]; owner != nil {
				break
			}
			parent := filepath.Dir(path)
			if parent == path {
				break
			}
			path = parent
		}
	}
	frame.owners[cwd] = owner
	return owner
}

func (a *App) indexedWorktreeSessions(path string) []*session {
	frame := a.projectFrame
	if frame.sessions == nil {
		frame.sessions = make(map[string][]*session)
		for i := len(a.sessions) - 1; i >= 0; i-- {
			s := a.sessions[i]
			if owner := a.worktreeFor(s.State.Cwd); owner != nil {
				frame.sessions[owner.Path] = append(frame.sessions[owner.Path], s)
			}
		}
	}
	return frame.sessions[path]
}

func (a *App) projectFolderHasTabs(path string) bool {
	frame := a.projectFrame
	if frame == nil {
		return len(a.folderTabs(path)) > 0
	}
	if frame.tabFolders == nil {
		frame.tabFolders = make(map[string]bool)
		for _, tab := range a.tabs {
			if folder, valid := a.tabFolder(tab); valid {
				frame.tabFolders[folder] = true
			}
		}
	}
	return frame.tabFolders[path]
}

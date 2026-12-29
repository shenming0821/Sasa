package ui

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/shenming0821/Sasa/internal/workspace"
)

// macOS can report attribute changes when Git reads its index or packed
// refs. Refreshing on those reads starts another read on every watcher tick.
func gitReadNotification(common string, event fsnotify.Event) bool {
	if event.Op != fsnotify.Chmod {
		return false
	}
	dir := filepath.Dir(event.Name)
	switch filepath.Base(event.Name) {
	case "packed-refs":
		return dir == common
	case "index":
		return dir == common || filepath.Dir(dir) == filepath.Join(common, "worktrees")
	}
	return false
}

func workspacePathChanged(paths map[string]bool, path string) bool {
	if paths[""] || paths[path] {
		return true
	}
	for parent := filepath.Dir(path); parent != path; parent = filepath.Dir(path) {
		if paths[parent] {
			return true
		}
		path = parent
	}
	return false
}

func (a *App) applyWorkspaceChanges(w *workspacePage, paths map[string]bool) {
	a.workspaceRevision++
	metadataChanged := a.branchMetadataChanged(w.root, paths)
	if metadataChanged {
		a.invalidateBranchCatalog(w.root)
		if a.worktreeCreate != nil && a.branchCatalogKey(a.worktreeCreate.root) == a.branchCatalogKey(w.root) {
			a.refreshBranchCatalog(w.root)
		}
	}
	directories := make(map[string]bool)
	for path := range paths {
		if path != "" {
			directories[filepath.Dir(path)] = true
		}
		if skillCatalogPathChanged(path) {
			for key, entry := range a.completionCatalogs {
				if workspace.Contains(w.root, key.Cwd) {
					entry.checked = time.Time{}
					entry.generation++
				}
			}
		}
	}
	for path, expanded := range w.expanded {
		if expanded && (paths[""] || directories[path] || workspacePathChanged(paths, path)) {
			a.loadDirectory(w, path)
		}
	}
	for _, document := range a.files {
		if document.root == w.root && document.kind == "file" && workspacePathChanged(paths, document.path) {
			a.checkFile(document)
		}
	}
	if w.query != "" {
		w.searchQuery = ""
		a.searchFiles(w)
	}
	if a.completion.filesCwd == w.root {
		a.completion.filesChecked = time.Time{}
		a.loadCompletionFiles(true)
	}
	q := &a.application().quickOpen
	if q.filesRoot == w.root {
		q.filesChecked = time.Time{}
		if q.open {
			a.loadQuickOpenFiles(true)
		}
	}
	if a.gitWorkspaceVisible(w) {
		w.gitDirty = w.gitDirty || metadataChanged
		if !w.gitDirty {
			for _, entry := range w.git.Entries {
				if workspacePathChanged(paths, filepath.Join(w.root, entry.Path)) {
					w.gitDirty = true
					break
				}
			}
		}
		if w.gitLoading {
			w.gitRefreshPending = true
		} else {
			a.refreshGit(w)
		}
	}
}

func skillCatalogPathChanged(path string) bool {
	if path == "" || filepath.Base(path) == "SKILL.md" {
		return true
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == ".claude" || part == ".codex" || part == ".agents" {
			return true
		}
	}
	return false
}

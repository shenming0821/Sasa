package ui

import (
	"context"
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
	filesChanged := paths[""]
	gitDir := filepath.Join(w.root, ".git")
	for path := range paths {
		if path != "" {
			directories[filepath.Dir(path)] = true
			if workspace.Contains(w.root, path) && !workspace.Contains(gitDir, path) {
				filesChanged = true
			}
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
	if filesChanged {
		a.invalidateWorkspaceFiles(w)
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

func (a *App) invalidateWorkspaceFiles(w *workspacePage) {
	w.filesRevision++
	if strings.TrimSpace(w.query) != "" && a.canAsync() {
		key := w.searchKey()
		a.runContentSearch(w, key, key == w.searchQuery)
	}
	// The main window redraws on update. The file picker has its own window.
	q := &a.application().quickOpen
	if q.open && q.root == w.root && q.window != nil {
		q.window.Invalidate()
	}
}

func watchWorkspaceDirs(ctx context.Context, watcher *fsnotify.Watcher, dirs map[string]bool) {
	for _, dir := range watcher.WatchList() {
		delete(dirs, dir)
	}
	for dir := range dirs {
		if ctx.Err() != nil {
			return
		}
		_ = watcher.Add(dir)
	}
}

func indexWorkspaceFiles(ctx context.Context, root string, watcher *fsnotify.Watcher) (workspace.SearchResult, error) {
	result, err := workspace.Index(ctx, root)
	// kqueue opens each child of every watched directory. Avoid subscribing
	// to an entire large checkout just to populate a picker.
	if err == nil && watcher != nil && len(result.Entries) <= 4096 {
		dirs := make(map[string]bool)
		for _, entry := range result.Entries {
			if entry.Dir {
				dirs[entry.Path] = true
			}
		}
		watchWorkspaceDirs(ctx, watcher, dirs)
	}
	return result, err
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

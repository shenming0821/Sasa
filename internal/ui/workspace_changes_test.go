package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/fsnotify/fsnotify"
	"github.com/shenming0821/Sasa/internal/editor"
	gitview "github.com/shenming0821/Sasa/internal/git"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestGitReadNotificationsExcludeOnlyMetadataAttributeChanges(t *testing.T) {
	common := "/repo/.git"
	for _, path := range []string{"/repo/.git/index", "/repo/.git/worktrees/feature/index", "/repo/.git/packed-refs"} {
		if !gitReadNotification(common, fsnotify.Event{Name: path, Op: fsnotify.Chmod}) {
			t.Fatal("Git read triggered another refresh", path)
		}
		for _, op := range []fsnotify.Op{fsnotify.Write | fsnotify.Chmod, fsnotify.Create, fsnotify.Rename, fsnotify.Remove} {
			if gitReadNotification(common, fsnotify.Event{Name: path, Op: op}) {
				t.Fatal("ignored a real metadata change", path, op)
			}
		}
	}
	for _, path := range []string{"/repo/index", "/repo/packed-refs", "/repo/.git/refs/heads/index", "/repo/.git/worktrees/feature/HEAD"} {
		if gitReadNotification(common, fsnotify.Event{Name: path, Op: fsnotify.Chmod}) {
			t.Fatal("ignored an unrelated attribute change", path)
		}
	}
}

func TestWorkspaceBatchChecksOnlyAffectedFilesAndKeepsFollowup(t *testing.T) {
	application := New(stubBackend{}, "test", t.TempDir(), nil)
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	application.store = store
	jobs := make(chan func(), 8)
	application.dispatch = func(job func()) { jobs <- job }
	t.Cleanup(func() { close(application.shutdown) })
	root := application.State.Cwd
	application.files = make(map[string]*filePage)
	for _, name := range []string{"first.txt", "second.txt"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
			t.Fatal(err)
		}
		file, err := editor.Read(path)
		if err != nil {
			t.Fatal(err)
		}
		application.files[name] = &filePage{id: name, root: root, path: path, kind: "file", loaded: true, buffer: native.NewTextBuffer(file.Text), file: file, savedText: file.Text}
		application.files[name].highlighting = true
		application.files[name].observed = application.files[name].buffer.Snapshot()
	}
	first, second := application.files["first.txt"], application.files["second.txt"]
	if err := os.WriteFile(first.path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	workspace := application.workspace(root)
	workspace.expanded = nil
	application.applyWorkspaceChanges(workspace, map[string]bool{first.path: true})
	if !first.checking || second.checking || !second.checkedAt.IsZero() {
		t.Fatal("file event checked unrelated open documents")
	}
	application.checkFile(first)
	if !first.checkPending {
		t.Fatal("event during in-flight check was discarded")
	}
	for first.checking {
		pumpUpdate(t, jobs)
	}
	if first.buffer.String() != "changed" || first.checking || first.checkPending {
		t.Fatalf("coalesced check: text=%q checking=%v pending=%v conflict=%v modified=%v err=%q jobs=%d", first.buffer.String(), first.checking, first.checkPending, first.conflict, first.modified, first.err, len(jobs))
	}
	application.savePending = false
	application.checkFile(first)
	for first.checking {
		pumpUpdate(t, jobs)
	}
	if application.savePending {
		t.Fatal("unchanged disk check scheduled a save or repaint")
	}
	if !workspacePathChanged(map[string]bool{root: true}, first.path) || workspacePathChanged(map[string]bool{first.path: true}, second.path) {
		t.Fatal("directory change matching is incorrect")
	}
}

func TestWorkspaceBatchRefreshesContentAndPickerIndexes(t *testing.T) {
	application, queue, root := p4App(t)
	path := filepath.Join(root, "internal", "result.txt")
	if err := os.WriteFile(path, []byte("old result\n"), 0600); err != nil {
		t.Fatal(err)
	}
	w := application.workspace(root)
	w.query = "result"
	application.searchFiles(w)
	tt := native.NewTester(application.view, 1100, 760)
	p4Wait(t, tt, queue, func() bool {
		return !w.searchLoading && len(w.contentSearch.Matches) == 1
	})

	application.quickOpen.root = root
	application.loadQuickOpenFiles(false)
	application.loadCompletionFiles(false)
	p4Wait(t, tt, queue, func() bool {
		return !application.quickOpen.filesLoading && !application.completion.filesLoading
	})
	if err := os.WriteFile(path, []byte("\nnew result\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tt, queue, func() bool {
		return !w.searchLoading && len(w.contentSearch.Matches) == 1 &&
			w.contentSearch.Matches[0].Text == "new result" && w.contentSearch.Matches[0].Line == 2
	})
	if err := os.Rename(path, filepath.Join(root, "internal", "moved.txt")); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tt, queue, func() bool {
		return !w.searchLoading && len(w.contentSearch.Matches) == 1 &&
			filepath.Base(w.contentSearch.Matches[0].Path) == "moved.txt"
	})
	application.loadQuickOpenFiles(false)
	application.loadCompletionFiles(false)
	p4Wait(t, tt, queue, func() bool {
		return !application.quickOpen.filesLoading && !application.completion.filesLoading
	})
	for name, want := range map[string]int{"moved.txt": 1, "result.txt": 0} {
		if got := application.quickOpenItems(quickOpenQuery{name: name}).len(); got != want {
			t.Fatalf("quick open %s: got %d, want %d", name, got, want)
		}
		if got := len(application.completionFileItems(completionQuery{query: name})); got != want {
			t.Fatalf("completion %s: got %d, want %d", name, got, want)
		}
	}
}

func TestGitLargeChangesListReusesRowsAndRendersVisibleFiles(t *testing.T) {
	a, _, root := p4App(t)
	w := a.workspace(root)
	w.collapsed["COMMITS"] = true
	for i := range 500 {
		w.git.Entries = append(w.git.Entries, gitview.Entry{Path: fmt.Sprintf("tracked-%03d.go", i), XY: ".M"})
	}
	tester := native.NewTester(func(c *native.Context) { a.gitContent(c, w, false) }, 420, 500)
	if !tester.HasText("tracked-000.go") || tester.HasText("tracked-499.go") {
		t.Fatal("large changes list did not restrict rendering to its viewport")
	}
	first := &w.gitChangesRows[0]
	tester.Frame()
	if &w.gitChangesRows[0] != first {
		t.Fatal("a stable Git list rebuilt its row model")
	}
	list, ok := tester.Find("Git 更改列表")
	if !ok {
		t.Fatal("Git changes list is missing")
	}
	tester.Scroll(list.X+20, list.Y+list.H/2, 0, 100000)
	for range 4 {
		tester.Frame()
	}
	if !tester.HasText("tracked-499.go") {
		t.Fatal("last file was unreachable through the virtual list")
	}
}

func TestWorkspaceBatchQueuesOneGitRefreshAndKeepsCatalogInvalidation(t *testing.T) {
	application, backend, jobs := catalogApp(t)
	application.prewarmCompletionSkills()
	cwd := awaitCatalog(t, backend, false)
	workspace := application.workspace(cwd)
	application.historyOpen, application.rightTab = true, "git"
	workspace.gitLoading = true
	for range 50 {
		application.applyWorkspaceChanges(workspace, map[string]bool{cwd + "/SKILL.md": true})
	}
	if !workspace.gitRefreshPending {
		t.Fatal("events during an in-flight Git read were discarded")
	}
	backend.results <- catalogSkills(cwd, "before-change")
	pumpUpdate(t, jobs)
	entry := application.completionCatalogs[application.completionCacheKey()]
	if !entry.checked.IsZero() || entry.generation != 50 {
		t.Fatal("in-flight catalog completion erased a later invalidation")
	}
	application.cancelGitRefresh(workspace)
	if workspace.gitRefreshPending {
		t.Fatal("cancel retained a queued refresh")
	}
	entry.checked = time.Now()
}

func TestWorkspaceGitRefreshReplaysEventsArrivingAfterSnapshotRead(t *testing.T) {
	application, jobs, root, _ := gitWorkflowApp(t)
	application.branchCatalog(root).loaded = true
	application.branchCatalog(root).checked = time.Now()
	workspace := application.workspace(root)
	workspace.expanded = nil
	application.refreshGit(workspace)
	var installSnapshot func()
	select {
	case installSnapshot = <-jobs:
	case <-time.After(3 * time.Second):
		t.Fatal("initial Git read did not finish")
	}
	path := filepath.Join(root, "late.txt")
	if err := os.WriteFile(path, []byte("late change"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 50 {
		application.applyWorkspaceChanges(workspace, map[string]bool{path: true})
	}
	installSnapshot()
	if !workspace.gitLoading || workspace.gitRefreshPending {
		t.Fatal("queued batch did not start exactly one follow-up read")
	}
	pumpUpdate(t, jobs)
	if workspace.gitLoading || len(workspace.git.Entries) != 1 || workspace.git.Entries[0].Path != "late.txt" || len(jobs) != 0 {
		t.Fatalf("late Git change lost or redundant reads queued: %+v jobs=%d", workspace.git, len(jobs))
	}
}

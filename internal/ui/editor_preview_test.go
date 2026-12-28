package ui

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	gitview "github.com/shenming0821/Sasa/internal/git"
)

func TestGitDiffPreviewSwitchAndKeep(t *testing.T) {
	a, queue, root, git := gitWorkflowApp(t)
	for _, name := range []string{"README.md", "internal/main.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("staged "+name+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "--", "README.md", "internal/main.go")
	readme := filepath.Join(root, "README.md")
	if err := os.WriteFile(readme, []byte("worktree\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.openFileWithPreview(root, readme, true)
	file := a.currentFile()
	w := a.workspace(root)
	tt := native.NewTester(a.view, 1400, 820)
	tt.SetPreferences(native.Preferences{ReduceMotion: true, TextScale: 1})
	p4Wait(t, tt, queue, func() bool { return file.loaded && len(gitEntries(w, "已暂存的更改")) == 2 })
	click := func(row string) {
		t.Helper()
		tt.Advance(time.Second)
		if err := tt.Click("Git " + row); err != nil {
			t.Fatal(err)
		}
	}
	click("已暂存的更改 README.md")
	first := a.currentFile()
	p4Wait(t, tt, queue, func() bool { return first.gitReview != nil })
	pane := focusedPane(a.layoutFor(root))
	tabs := slices.Clone(pane.Tabs)
	click("已暂存的更改 internal/main.go")
	if a.currentFile() != first || first.pendingPreview == nil {
		t.Fatal("replacing the diff blanked the current preview before the read completed")
	}
	click("更改 README.md")
	p4Wait(t, tt, queue, func() bool { return a.currentFile() != first && a.currentFile().gitReview != nil })
	current := a.currentFile()
	if current.id != first.id || !current.preview || current.gitReview.Staged || current.path != readme ||
		!slices.Equal(pane.Tabs, tabs) || a.files[file.id] != file || !file.preview {
		t.Fatal("rapid switching lost the working tree target, tab position or file preview")
	}
	row, ok := tt.Find("Git 已暂存的更改 internal/main.go")
	if !ok {
		t.Fatal("missing staged file")
	}
	tt.Advance(time.Second)
	tt.ClickAt(row.X+10, row.Y+10)
	tt.ClickAt(row.X+10, row.Y+10)
	p4Wait(t, tt, queue, func() bool { return a.currentFile() != current && a.currentFile().loaded })
	kept := a.currentFile()
	if kept.preview || kept.gitReview.Entry.Path != "internal/main.go" || !kept.gitReview.Staged {
		t.Fatal("double click did not keep the staged target")
	}
	click("已暂存的更改 README.md")
	next := a.currentFile()
	if !next.preview || next.id == kept.id || len(pane.Tabs) != len(tabs)+1 {
		t.Fatal("next preview replaced the kept diff")
	}
	click("已暂存的更改 internal/main.go")
	if a.currentFile() != kept || kept.preview || a.files[next.id] != next {
		t.Fatal("reopening a kept diff disturbed the preview")
	}
}

func TestGitDiffPreviewRestoresInOriginalPane(t *testing.T) {
	a := New(stubBackend{}, "test", t.TempDir(), nil)
	store := imageStore(t, a)
	root := a.activeWorkspace
	first := a.openGitDiff(a.workspace(root), gitview.Entry{Path: "first.go"}, true)
	a.splitPane(root, focusedPane(a.layoutFor(root)), "horizontal")
	a.openFileWithPreview(root, filepath.Join(root, "file.go"), true)
	file := a.currentFile()
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	restored := New(stubBackend{}, "test", "", nil)
	if err := restored.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	second := restored.openGitDiff(restored.workspace(root), gitview.Entry{Path: "second.go"}, false)
	panes := paneLeaves(restored.layoutFor(root).Root)
	if first.id != second.id || panes[0].Active != second.id || panes[1].Active != file.id ||
		restored.tabByID(second.id).Path != filepath.Join(root, "second.go") {
		t.Fatal("switching a restored diff moved the tab or replaced the file preview")
	}
}

func TestFilePreviewTreeTabAndEdit(t *testing.T) {
	a, queue, root := p4App(t)
	a.historyOpen, a.rightTab = true, "files"
	first := filepath.Join(root, "README.md")
	second := filepath.Join(root, "second.txt")
	third := filepath.Join(root, "third.txt")
	for _, path := range []string{second, third} {
		if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	tester := native.NewTester(a.view, 1280, 800)
	pane := focusedPane(a.layoutFor(root))
	tree := a.workspace(root)
	p4Wait(t, tester, queue, func() bool { return len(tree.children[root]) == 4 })
	clickTree := func(path string) *filePage {
		t.Helper()
		tester.Advance(time.Second)
		if err := tester.Click("文件树 " + path); err != nil {
			t.Fatal(err)
		}
		p4Wait(t, tester, queue, func() bool {
			d := a.currentFile()
			return d != nil && d.path == path && d.loaded
		})
		return a.currentFile()
	}
	old := clickTree(first)
	if !old.preview {
		t.Fatal("single click created a regular tab")
	}
	index := slices.Index(pane.Tabs, old.id)
	preview := clickTree(second)
	if !preview.preview || index < 0 || slices.Index(pane.Tabs, preview.id) != index || a.files[old.id] != nil || len(a.tabs) != 2 {
		t.Fatalf("preview was not replaced in place: %v", pane.Tabs)
	}
	tab, ok := tester.Find("文件标签 " + second)
	if !ok {
		t.Fatal("preview tab missing from the strip")
	}
	tester.Advance(time.Second)
	tester.ClickAt(tab.X+tab.W/2, tab.Y+tab.H/2)
	tester.ClickAt(tab.X+tab.W/2, tab.Y+tab.H/2)
	tester.Frame()
	if preview.preview {
		t.Fatal("double-clicking the label left it replaceable")
	}
	draft := clickTree(third)
	if err := tester.Click("文件内容 " + third); err != nil {
		t.Fatal(err)
	}
	tester.Type("local")
	tester.Frame()
	if draft.preview || !draft.dirty() {
		t.Fatal("typing in the preview did not keep the edited tab")
	}
	next := clickTree(first)
	if !next.preview || a.files[draft.id] != draft || a.files[preview.id] != preview {
		t.Fatal("next preview did not preserve both regular tabs")
	}
	if selected := clickTree(second); selected != preview || selected.preview || a.files[next.id] != next {
		t.Fatal("reopening an existing regular tab disturbed the preview")
	}
}

func TestFilePreviewReplacementKeepsContentUntilReadCompletes(t *testing.T) {
	a, queue, root := p4App(t)
	tester := native.NewTester(a.view, 1280, 800)
	first := filepath.Join(root, "README.md")
	last := filepath.Join(root, "internal", "main.go")
	a.openFileWithPreview(root, first, true)
	p4Wait(t, tester, queue, func() bool { return a.currentFile().loaded })
	a.openFileWithPreview(root, filepath.Join(root, "missing"), true)
	a.openFileWithPreview(root, last, true)
	tester.Frame()
	if _, ok := tester.Find("文件内容 " + first); !ok || a.currentFile().path != first {
		t.Fatal("replacing a preview removed the current document before the next was ready")
	}
	p4Wait(t, tester, queue, func() bool { return a.currentFile().path == last })
	if _, ok := tester.Find("文件内容 " + last); !ok || !a.currentFile().loaded {
		t.Fatal("replacement tab appeared before its content")
	}
	a.openFileWithPreview(root, filepath.Join(root, "missing"), true)
	p4Wait(t, tester, queue, func() bool { return a.currentFile().err != "" })
	if a.currentFile().path != filepath.Join(root, "missing") {
		t.Fatal("read error appeared on the previous file")
	}
}

func TestFilePreviewIsolatedByPaneAndRestored(t *testing.T) {
	a := New(stubBackend{}, "test", t.TempDir(), nil)
	store := imageStore(t, a)
	root := a.activeWorkspace
	left := focusedPane(a.layoutFor(root))
	a.openFileWithPreview(root, filepath.Join(root, "left.txt"), true)
	first := a.currentFile()
	right := a.splitPane(root, left, "horizontal")
	left = paneLeaves(a.layoutFor(root).Root)[0]
	a.openFileWithPreview(root, filepath.Join(root, "right.txt"), true)
	second := a.currentFile()
	if !first.preview || !second.preview || left.Active != first.id || right.Active != second.id {
		t.Fatal("opening a preview in a split disturbed the other pane")
	}
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	restored := New(stubBackend{}, "test", "", nil)
	if err := restored.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	leaves := paneLeaves(restored.layoutFor(root).Root)
	if len(leaves) != 2 || !restored.files[first.id].preview || !restored.files[second.id].preview {
		t.Fatal("restart lost the per-pane previews")
	}
	restored.openFileWithPreview(root, filepath.Join(root, "replacement.txt"), true)
	if restored.files[second.id] != nil || leaves[0].Active != first.id {
		t.Fatal("replacing the restored preview disturbed the other pane")
	}
	restored.openFileWithPreview(root, first.path, true)
	if restored.currentFile().id != first.id || leaves[0].Active != first.id || slices.Contains(leaves[1].Tabs, first.id) {
		t.Fatal("previewing an existing file moved it out of its pane")
	}
}

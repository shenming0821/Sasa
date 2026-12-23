package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/editor"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestEditorManualLanguageModePreservesDocumentAndRestores(t *testing.T) {
	a, queue, root := p4App(t)
	path := filepath.Join(root, "notes")
	if err := os.WriteFile(path, []byte("package main\n\nfunc hello() string { return \"你好\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.openFile(root, path)
	tester := native.NewTester(a.view, 1280, 800)
	p4Wait(t, tester, queue, func() bool {
		d := a.currentFile()
		return d != nil && d.loaded && !d.highlighting && d.contentWidth > 0
	})
	d := a.currentFile()
	d.caret, d.anchor = 9, 4
	d.resync = true
	tester.Frame()
	caret, anchor, scroll := d.caret, d.anchor, d.scroll
	if err := tester.Click("语言模式 自动"); err != nil {
		t.Fatal(err)
	}
	if err := tester.Click("搜索语言模式"); err != nil {
		t.Fatal(err)
	}
	tester.Type("Go")
	tester.Frame()
	if err := tester.Click("语言模式 Go"); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool {
		return !d.highlighting && d.language == "Go" && len(d.highlights) > 0
	})
	if d.highlights[0].Start != 0 || d.highlights[0].End != len("package") {
		t.Fatalf("manual Go mode highlighted the wrong token: %#v", d.highlights)
	}
	if d.dirty() || d.caret != caret || d.anchor != anchor || d.scroll != scroll {
		t.Fatal("language mode changed document state", d.dirty(), d.caret, d.anchor, d.scroll)
	}
	var snapshot storage.Snapshot
	a.snapshotWorkspaceTabs(&snapshot)
	restored := New(stubBackend{}, "test", root, nil)
	t.Cleanup(restored.closeWorkspaceResources)
	if err := restored.restoreWorkspaceTabs(snapshot, ""); err != nil {
		t.Fatal(err)
	}
	if got := restored.files[d.id]; got == nil || got.language != "Go" {
		t.Fatalf("language mode was not restored: %#v", got)
	}
	if err := tester.Click("语言模式 Go"); err != nil {
		t.Fatal(err)
	}
	if err := tester.Click("语言模式 纯文本"); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool {
		return !d.highlighting && d.language == "plain" && d.highlightLanguage == "plain" && len(d.highlights) == 0
	})
	if err := tester.Click("语言模式 纯文本"); err != nil {
		t.Fatal(err)
	}
	if err := tester.Click("语言模式 自动检测"); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool {
		return !d.highlighting && d.language == "" && d.highlightLanguage == ""
	})
	if d.dirty() {
		t.Fatal("changing syntax mode dirtied the document")
	}
}

func TestEditorManualLanguageSwitchDropsStaleHighlight(t *testing.T) {
	a, queue, root := p4App(t)
	path := filepath.Join(root, "notes")
	if err := os.WriteFile(path, []byte("package main\nconst answer = 42\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.openFile(root, path)
	tester := native.NewTester(a.view, 1280, 800)
	p4Wait(t, tester, queue, func() bool {
		d := a.currentFile()
		return d != nil && d.loaded && !d.highlighting
	})
	d := a.currentFile()
	a.highlightWorkers = make(chan struct{}, 1)
	a.highlightWorkers <- struct{}{}
	a.setEditorLanguage(d, "Go")
	if !d.highlighting {
		t.Fatal("Go highlight did not start")
	}
	a.setEditorLanguage(d, "plain")
	<-a.highlightWorkers
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for d.highlighting {
		select {
		case fn := <-queue:
			fn()
		case <-deadline.C:
			t.Fatal("cancelled Go highlight did not release document state")
		}
	}
	if d.language != "plain" || d.highlightLanguage == "Go" || len(d.highlights) != 0 {
		t.Fatal("stale Go highlight was published", d.language, d.highlightLanguage, d.highlights)
	}
	p4Wait(t, tester, queue, func() bool {
		return !d.highlighting && d.highlightLanguage == "plain" && len(d.highlights) == 0
	})
}

func TestEditorMixedLineEndingsConvertAndBecomeEditable(t *testing.T) {
	a, queue, root := p4App(t)
	path := filepath.Join(root, "mixed.txt")
	if err := os.WriteFile(path, []byte("first\r\nsecond\nthird\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.openFile(root, path)
	tester := native.NewTester(a.view, 1280, 800)
	p4Wait(t, tester, queue, func() bool {
		d := a.currentFile()
		return d != nil && d.loaded && !d.highlighting
	})
	d := a.currentFile()
	if d.file.Reason != editor.MixedLineEndingsReadOnly || !d.file.Mixed {
		t.Fatal("mixed file was not recognized", d.file)
	}
	if err := tester.Click("换行符 混合"); err != nil {
		t.Fatal(err)
	}
	if err := tester.Click("转换为 LF"); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool {
		return !d.convertingEndings && d.file.Reason == "" && !d.file.Mixed && !d.highlighting
	})
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "first\nsecond\nthird\n" {
		t.Fatalf("converted bytes: %q, %v", raw, err)
	}
	if d.dirty() {
		t.Fatal("conversion itself left the document marked dirty")
	}
	d.buffer.Set("edited\nsecond\n")
	d.observe()
	a.saveFile(d, false, false, nil)
	p4Wait(t, tester, queue, func() bool { return !d.saving && !d.dirty() })
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != "edited\nsecond\n" {
		t.Fatalf("edited converted file: %q, %v", raw, err)
	}
}

func TestEditorMixedLineEndingConversionRejectsUnsavedEdits(t *testing.T) {
	a, queue, root := p4App(t)
	path := filepath.Join(root, "mixed.txt")
	before := "first\r\nsecond\n"
	if err := os.WriteFile(path, []byte(before), 0600); err != nil {
		t.Fatal(err)
	}
	a.openFile(root, path)
	tester := native.NewTester(a.view, 1280, 800)
	p4Wait(t, tester, queue, func() bool {
		d := a.currentFile()
		return d != nil && d.loaded && !d.highlighting
	})
	d := a.currentFile()
	d.buffer.Set("local edit\n")
	d.observe()
	a.convertEditorLineEndings(d, false)
	if d.err == "" || d.convertingEndings {
		t.Fatal("conversion accepted an unsaved buffer", d.err, d.convertingEndings)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != before {
		t.Fatalf("rejected conversion changed disk: %q, %v", raw, err)
	}
}

func TestEditorLineEndingConversionRoundTripsPlainLFAndCRLF(t *testing.T) {
	a, queue, root := p4App(t)
	path := filepath.Join(root, "plain.txt")
	if err := os.WriteFile(path, []byte("first\nsecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.openFile(root, path)
	tester := native.NewTester(a.view, 1280, 800)
	p4Wait(t, tester, queue, func() bool {
		d := a.currentFile()
		return d != nil && d.loaded && !d.highlighting
	})
	d := a.currentFile()
	if err := tester.Click("换行符 LF"); err != nil {
		t.Fatal(err)
	}
	if err := tester.Click("转换为 CRLF"); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool {
		return !d.saving && !d.convertingEndings && d.file.CRLF && !d.file.Mixed
	})
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "first\r\nsecond\r\n" {
		t.Fatalf("LF to CRLF bytes: %q, %v", raw, err)
	}
	if err := tester.Click("换行符 CRLF"); err != nil {
		t.Fatal(err)
	}
	if err := tester.Click("转换为 LF"); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool {
		return !d.saving && !d.convertingEndings && !d.file.CRLF && !d.file.Mixed
	})
	raw, err = os.ReadFile(path)
	if err != nil || string(raw) != "first\nsecond\n" {
		t.Fatalf("CRLF to LF bytes: %q, %v", raw, err)
	}
}

func TestEditorLineEndingConversionBlocksConcurrentFileMutations(t *testing.T) {
	a, queue, root := p4App(t)
	path := filepath.Join(root, "mixed.txt")
	if err := os.WriteFile(path, []byte("first\r\nsecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.openFile(root, path)
	tester := native.NewTester(a.view, 1280, 800)
	p4Wait(t, tester, queue, func() bool {
		d := a.currentFile()
		return d != nil && d.loaded && !d.highlighting
	})
	d := a.currentFile()
	entered, release := make(chan struct{}), make(chan struct{})
	a.convertLineEndingsFile = func(ctx context.Context, base editor.File, crlf bool) (editor.File, error) {
		close(entered)
		<-release
		return editor.ConvertLineEndings(ctx, base, crlf)
	}
	a.convertEditorLineEndings(d, false)
	<-entered
	if !d.saving || !d.convertingEndings {
		t.Fatal("conversion did not enter the shared file write state")
	}
	a.reloadFile(d)
	if d.loading || !strings.Contains(d.err, "请等待文件保存或恢复副本写入完成后重新载入") {
		t.Fatal("reload bypassed conversion", d.err)
	}
	if err := a.renameEditorPath(root, path, "renamed.txt"); err == nil || !strings.Contains(err.Error(), "请等待文件读写完成后重试") {
		t.Fatal("rename bypassed conversion", err)
	}
	a.requestFileExit()
	if !a.fileExitRequested || a.quitting {
		t.Fatal("exit bypassed conversion", a.fileExitRequested, a.quitting)
	}
	a.fileExitRequested = false
	a.closeFile(d)
	if !d.closeAfterCheckpoint {
		t.Fatal("close did not wait for conversion")
	}
	close(release)
	p4Wait(t, tester, queue, func() bool { return a.files[d.id] == nil })
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "first\nsecond\n" {
		t.Fatalf("conversion after guarded operations: %q, %v", raw, err)
	}
}

func TestEditorLineEndingConversionMarksWrappedConflict(t *testing.T) {
	a, queue, root := p4App(t)
	path := filepath.Join(root, "mixed.txt")
	if err := os.WriteFile(path, []byte("first\r\nsecond\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.openFile(root, path)
	tester := native.NewTester(a.view, 1280, 800)
	p4Wait(t, tester, queue, func() bool {
		d := a.currentFile()
		return d != nil && d.loaded && !d.highlighting
	})
	d := a.currentFile()
	a.convertLineEndingsFile = func(context.Context, editor.File, bool) (editor.File, error) {
		return d.file, fmt.Errorf("磁盘已变化：%w", editor.ErrConflict)
	}
	a.convertEditorLineEndings(d, false)
	p4Wait(t, tester, queue, func() bool { return !d.convertingEndings && !d.saving })
	if !d.conflict || d.err == "" || !d.file.Mixed {
		t.Fatal("wrapped conflict was not exposed as a recoverable conflict", d.conflict, d.err, d.file)
	}
}

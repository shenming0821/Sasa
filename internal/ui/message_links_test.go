package ui

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/shenming0821/Sasa/internal/app"
)

func TestMessageFileLinkPaths(t *testing.T) {
	root := t.TempDir()
	for _, destination := range []string{"docs/实施 计划.md", "./docs/实施%20计划.md#当前接续点", filepath.Join(root, "docs/实施 计划.md"), (&url.URL{Scheme: "file", Path: filepath.Join(root, "docs/实施 计划.md")}).String()} {
		t.Run(destination, func(t *testing.T) {
			gotRoot, path, _, err := messageFileLink(root, destination)
			if err != nil || gotRoot != root || path != filepath.Join(root, "docs/实施 计划.md") {
				t.Fatalf("root=%q path=%q err=%v", gotRoot, path, err)
			}
		})
	}
	outside := filepath.Join(t.TempDir(), "outside.md")
	gotRoot, path, _, err := messageFileLink(root, outside)
	if err != nil || gotRoot != filepath.Dir(outside) || path != outside {
		t.Fatalf("outside root=%q path=%q err=%v", gotRoot, path, err)
	}
	for _, destination := range []string{"javascript:alert(1)", "command:run", "#heading", ""} {
		_, path, _, err := messageFileLink(root, destination)
		if err != nil || path != "" {
			t.Fatalf("unexpected file for %q: %q %v", destination, path, err)
		}
	}
	for _, destination := range []string{"file://server/path", "//server/path", "file:relative", "bad%zz", "bad%00.md"} {
		if _, _, _, err := messageFileLink(root, destination); err == nil {
			t.Errorf("invalid link accepted: %q", destination)
		}
	}
}

func TestMessageLinkClickOpensEditor(t *testing.T) {
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprint(done), func(t *testing.T) {
			a, queue, root := p4App(t)
			a.md.Reveal = &markdown.Reveal{Unit: markdown.AtOnce}
			message := &app.Message{ID: "linked-file", Role: "assistant", Text: "查看[实施计划](README.md:5011:8)。", Done: done}
			a.State.Messages = []*app.Message{message}
			tt := native.NewTester(a.view, 1000, 760)
			if err := tt.Click("实施计划"); err != nil {
				t.Fatal(err)
			}
			p4Wait(t, tt, queue, func() bool { return a.currentFile() != nil && a.currentFile().loaded })
			if a.currentFile().path != filepath.Join(root, "README.md") || len(tt.OpenedURLs()) != 0 {
				t.Fatal("file link did not open in the workspace editor")
			}
			if len(a.tabs) != 2 {
				t.Fatalf("expected session and file tabs, got %d", len(a.tabs))
			}
		})
	}
}

func TestMessageFileAutolinkOpensExistingEditor(t *testing.T) {
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprint(done), func(t *testing.T) {
			a, queue, root := p4App(t)
			reference := "src/views/main/certificate/components/confirmDialog.vue:9:3"
			path := filepath.Join(root, strings.TrimSuffix(reference, ":9:3"))
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			text := strings.Repeat("sasa\n", 20)
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			a.openFile(root, path)
			a.md.Reveal = &markdown.Reveal{Unit: markdown.AtOnce}
			message := &app.Message{ID: "auto-file", Role: "assistant", Text: "检查 `" + reference + "`。", Done: done}
			a.State.Messages = []*app.Message{message}
			tt := native.NewTester(a.view, 1000, 760)
			p4Wait(t, tt, queue, func() bool { return a.currentFile() != nil && a.currentFile().loaded })
			file := a.currentFile()
			file.buffer.Set(text + "未保存")
			file.observe()
			a.selectSession(a.session)
			tt.Frame()
			if !done {
				_ = tt.Click(reference)
				if a.currentFile() != nil {
					t.Fatal("automatic link opened while the response was still streaming")
				}
				message.Done = true
				tt.Frame()
			}
			if err := tt.Click(reference); err != nil {
				t.Fatal(err)
			}
			p4Wait(t, tt, queue, func() bool { return file.pendingLocation == nil && file.caret == 42 })
			if a.currentFile() != file || len(a.files) != 1 || file.buffer.String() != text+"未保存" || !file.dirty() {
				t.Fatal("the referenced file did not reuse the open editor and its unsaved buffer")
			}
			if a.State.Messages[0].Text != "检查 `"+reference+"`。" || len(tt.OpenedURLs()) != 0 {
				t.Fatal("the autolink changed the conversation source or opened an external URL")
			}
		})
	}
}

func TestMessageFileAutolinkRecognizesExistingFiles(t *testing.T) {
	root := t.TempDir()
	name := "方案 (甲)&copy;.md"
	path := filepath.Join(root, name)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	address := (&url.URL{Scheme: "file", Path: path}).String()
	source := "相对 `" + name + ":8`，绝对 `" + path + "#L9C2`，URL `" + address + ":10`。\n\n" +
		"`missing.go:1` `.../README.md:3` `https://example.com` `" + root + "`\n\n" +
		"[`" + name + "`](https://example.com)\n\n```\n`" + name + "`\n```"
	links := messageFileAutolinks{}
	rendered := links.render(root, source, 0)
	doc := parser.Parse(rendered)
	var destinations []string
	for block := 0; block < doc.Len(); block++ {
		for _, span := range doc.Inlines(block) {
			if span.Kind == parser.Link {
				destinations = append(destinations, span.Dest)
			}
		}
	}
	want := []string{address + "#L8C1", address + "#L9C2", address + "#L10C1", "https://example.com"}
	if !slices.Equal(destinations, want) {
		t.Fatalf("links = %q, want %q", destinations, want)
	}
	if got := links.render(t.TempDir(), "`"+name+"`", 0); got != "`"+name+"`" {
		t.Fatalf("autolink resolved a relative file against another session: %q", got)
	}
}

func TestMessageFileAutolinkKeepsSearchHighlight(t *testing.T) {
	root := t.TempDir()
	name := "方案.md"
	if err := os.WriteFile(filepath.Join(root, name), nil, 0600); err != nil {
		t.Fatal(err)
	}
	source := "打开 `" + name + ":9` 后继续。"
	links := messageFileAutolinks{}
	rendered := links.render(root, source, 0)
	match := links.searchRange(sessionFindRanges(source, "方案")[0])
	marks := sessionFindRangeMarks(rendered, [][2]int{match}, match)
	marked := applyMarkEdits(rendered, marks.edits)
	if !strings.Contains(marked, "[<mark>`方案`</mark>`.md:9`](<file:") || marks.curSrc != marked {
		t.Fatalf("search highlight did not stay inside the file link: %q", marked)
	}
}

func TestMessageFileLinksWithLocations(t *testing.T) {
	root := t.TempDir()
	for _, destination := range []string{
		"src/pages/factoryWestDrug/westDrug.vue:5011",
		"src/pages/factoryWestDrug/westDrug.vue:5011:8",
		filepath.Join(root, "src/pages/factoryWestDrug/westDrug.vue:5011"),
		"file://" + filepath.Join(root, "src/pages/factoryWestDrug/westDrug.vue:5011:8"),
		"src/pages/factoryWestDrug/westDrug.vue:5011#L5011",
		"src/pages/factoryWestDrug/westDrug.vue%3A5011",
	} {
		t.Run(destination, func(t *testing.T) {
			gotRoot, path, _, err := messageFileLink(root, destination)
			if err != nil || gotRoot != root || path != filepath.Join(root, "src/pages/factoryWestDrug/westDrug.vue") {
				t.Fatalf("root=%q path=%q err=%v", gotRoot, path, err)
			}
		})
	}
	for _, destination := range []string{"README.md:12", "README.md:12:3"} {
		_, path, _, err := messageFileLink(root, destination)
		if err != nil || path != filepath.Join(root, "README.md") {
			t.Fatalf("destination=%q path=%q err=%v", destination, path, err)
		}
	}
	for _, destination := range []string{"https://example.com:8080", "command:run:12"} {
		_, path, _, err := messageFileLink(root, destination)
		if err != nil || path != "" {
			t.Fatalf("unexpected file for %q: %q %v", destination, path, err)
		}
	}
}

func TestMessageLinkLocatesLineAndPreservesBuffer(t *testing.T) {
	for _, done := range []bool{true, false} {
		t.Run(fmt.Sprint(done), func(t *testing.T) {
			a, queue, root := p4App(t)
			text := strings.Repeat("你好 Sasa\n", 160)
			path := filepath.Join(root, "README.md")
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			a.md.Reveal = &markdown.Reveal{Unit: markdown.AtOnce}
			a.State.Messages = []*app.Message{{ID: "locations", Role: "assistant", Text: "[深处](README.md:120:3) [开头](README.md#L2) [末尾](README.md:9999:9999)", Done: done}}
			tt := native.NewTester(a.view, 1000, 760)
			if err := tt.Click("深处"); err != nil {
				t.Fatal(err)
			}
			p4Wait(t, tt, queue, func() bool {
				return a.currentFile() != nil && a.currentFile().loaded && a.currentFile().pendingLocation == nil
			})
			file := a.currentFile()
			tt.Frame()
			if file.caret != 119*8+2 || file.anchor != file.caret || file.scroll.Y <= 0 {
				t.Fatalf("line link caret=%d anchor=%d scroll=%v", file.caret, file.anchor, file.scroll.Y)
			}
			bounds, ok := tt.Find("文件内容 " + path)
			initialY := 8 + float32(119)*20 + 10 - file.scroll.Y
			if !ok || initialY < bounds.H/2-1 || initialY > bounds.H/2+1 {
				t.Fatalf("initial link target=%v viewport=%+v scroll=%v", initialY, bounds, file.scroll.Y)
			}
			for _, height := range []int{760, 480, 1000} {
				tt.SetSize(1000, height)
				a.selectSession(a.session)
				tt.Frame()
				if err := tt.Click("深处"); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				tt.Frame()
				bounds, ok := tt.Find("文件内容 " + path)
				targetY := 8 + float32(119)*20 + 10 - file.scroll.Y
				if !ok || targetY < bounds.H/2-1 || targetY > bounds.H/2+1 {
					t.Fatalf("height=%d: target=%v viewport=%+v scroll=%v", height, targetY, bounds, file.scroll.Y)
				}
				file.scroll.Y -= 40
				tt.Frame()
				tt.Frame()
				if after := 8 + float32(119)*20 + 10 - file.scroll.Y; after < targetY+39 || after > targetY+41 {
					t.Fatalf("link centering overrode later scrolling: before=%v after=%v", targetY, after)
				}
			}
			file.buffer.Set(text + "未保存")
			file.observe()
			for _, target := range []struct {
				label string
				caret int
			}{
				{"开头", 8},
				{"末尾", 160*8 + 3},
			} {
				a.selectSession(a.session)
				tt.Frame()
				if err := tt.Click(target.label); err != nil {
					t.Fatal(err)
				}
				tt.Frame()
				tt.Frame()
				if a.currentFile() != file || len(a.files) != 1 || file.caret != target.caret || file.buffer.String() != text+"未保存" || !file.dirty() {
					t.Fatalf("%s: caret=%d expected=%d dirty=%v", target.label, file.caret, target.caret, file.dirty())
				}
				if target.label == "开头" && file.scroll.Y != 0 || target.label == "末尾" && file.scroll.Y != file.scroll.MaxY {
					t.Fatalf("%s: edge scroll=%v max=%v", target.label, file.scroll.Y, file.scroll.MaxY)
				}
			}
		})
	}
}

func TestMessageLinkLocationFormats(t *testing.T) {
	root := t.TempDir()
	for _, test := range []struct {
		link         string
		line, column int
	}{
		{"file:///tmp/code.go:12:3", 12, 3},
		{"/tmp/code.go#L12C3", 12, 3},
		{"code.go#L12-L20", 12, 1},
		{"code.go%3A12%3A3", 12, 3},
		{"code.go:12#L20", 12, 1},
		{"code.go#heading", 0, 0},
		{"code.go:0", 0, 0},
		{"code.go:12:0", 0, 0},
		{"code.go:99999999999999999999999", 0, 0},
	} {
		t.Run(test.link, func(t *testing.T) {
			_, _, position, err := messageFileLink(root, test.link)
			if err != nil {
				t.Fatal(err)
			}
			if test.line == 0 {
				if position != nil {
					t.Fatalf("unexpected position: %+v", position)
				}
			} else if position == nil || position.line != test.line || position.column != test.column {
				t.Fatalf("position=%+v expected=%d:%d", position, test.line, test.column)
			}
		})
	}
}

func TestMessageFileAutolinkKeepsExclamationAndSearchOffsets(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{`!`, `\!`, `\\!`} {
		source := "注意" + marker + "`README.md`已更新"
		links := messageFileAutolinks{}
		rendered := links.render(root, source, 0)
		doc := parser.Parse(rendered)
		inlines := doc.Inlines(1)
		if index := slices.IndexFunc(inlines, func(inline parser.Inline) bool { return inline.Kind == parser.Link }); index < 1 || !strings.HasSuffix(inlines[index-1].Text, "!") {
			t.Fatalf("marker %q did not retain exclamation and link: %q", marker, rendered)
		}
		query := "README.md"
		match := links.searchRange(sessionFindRanges(source, query)[0])
		if got := string([]rune(rendered)[match[0]:match[1]]); got != query {
			t.Fatalf("query %q maps to %q in %q", query, got, rendered)
		}
	}
}

func TestCompletedMessageDoesNotInvalidateWhenFirstMounted(t *testing.T) {
	a, _, _ := p4App(t)
	message := &app.Message{ID: "completed", Role: "assistant", Text: "已完成的旧消息", Done: true}
	frames := 0
	native.NewTester(func(c *native.Context) {
		frames++
		a.messageMarkdown(c, message)
	}, 800, 300)
	if frames != 1 {
		t.Fatalf("first mount of a completed message requested an extra redraw: %d frames", frames)
	}
}

func TestMessageFileAutolinkKeepsStreamingPace(t *testing.T) {
	a, _, _ := p4App(t)
	a.md.Reveal = &markdown.Reveal{Unit: markdown.ByWord, CatchUp: time.Second}
	message := &app.Message{ID: "streamed-file", Text: "检查 `README"}
	tester := native.NewTester(func(c *native.Context) { a.messageMarkdown(c, message) }, 800, 240)
	tester.Advance(time.Second)
	if !tester.HasText("README") {
		t.Fatal("the beginning of the file reference never streamed")
	}
	message.Text += ".md` " + strings.Repeat("更多正文 ", 25) + "回复末尾"
	tester.Frame()
	if tester.HasText("回复末尾") {
		t.Fatal("the rest of the response became visible as soon as the code span closed")
	}
	tester.Advance(2 * time.Second)
	if !tester.HasText("回复末尾") {
		t.Fatal("the remainder of the response did not stream")
	}
}

func TestMessageFileAutolinkRefreshesMountedMessageOnWorkspaceChanges(t *testing.T) {
	a, _, root := p4App(t)
	page := a.workspace(root)
	clear(page.expanded)
	name := "new_file.go"
	path := filepath.Join(root, name)
	message := &app.Message{ID: "referenced-file", Text: "新增 `" + name + "`。", Done: true}
	tester := native.NewTester(func(c *native.Context) { a.messageMarkdown(c, message) }, 600, 140)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	a.applyWorkspaceChanges(page, map[string]bool{path: true})
	tester.Frame()
	if err := tester.Click(name); err != nil || a.currentFile() == nil || a.currentFile().path != path {
		t.Fatalf("newly created file link did not open: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	a.selectSession(a.session)
	a.applyWorkspaceChanges(page, map[string]bool{path: true})
	tester.Frame()
	_ = tester.Click(name)
	if a.currentFile() != nil {
		t.Fatal("removed file still had a clickable link")
	}
}

func TestMessageFileAutolinkWaitsForCompletedReveal(t *testing.T) {
	a, _, _ := p4App(t)
	a.md.Reveal = &markdown.Reveal{Unit: markdown.ByWord, CatchUp: time.Second}
	message := &app.Message{ID: "completed-reveal", Text: "检查 `README.md` "}
	tester := native.NewTester(func(c *native.Context) { a.messageMarkdown(c, message) }, 800, 300)
	tester.Advance(time.Second)
	message.Text += strings.Repeat("继续输出正文 ", 30) + "待渐显末尾"
	tester.Frame()
	message.Done = true
	tester.Frame()
	if tester.HasText("待渐显末尾") {
		t.Fatal("completing the response flushed the pending reveal")
	}
	tester.Advance(3 * time.Second)
	if !tester.HasText("待渐显末尾") {
		t.Fatal("completed response did not finish revealing")
	}
	if err := tester.Click("README.md"); err != nil || a.currentFile() == nil {
		t.Fatalf("finished reveal did not enable the file link: %v", err)
	}
}

func TestMessageFileAutolinkWatchesUnexpandedReferenceDirectory(t *testing.T) {
	a, queue, root := p4App(t)
	parent := filepath.Join(root, "internal", "ui")
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	name := "internal/ui/future.go"
	path := filepath.Join(root, name)
	message := &app.Message{ID: "nested-reference", Role: "assistant", Text: "计划新增 `" + name + "`", Done: true}
	a.State.Messages = []*app.Message{message}
	tester := native.NewTester(a.view, 1000, 760)
	tester.Frame()
	page := a.workspace(root)
	if page.expanded[parent] || page.watcher == nil || !slices.Contains(page.watcher.WatchList(), parent) {
		t.Fatal("unexpanded reference directory was not watched")
	}
	if err := os.WriteFile(path, []byte("package ui\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before := a.workspaceRevision
	p4Wait(t, tester, queue, func() bool { return a.workspaceRevision > before })
	if err := tester.Click(name); err != nil || a.currentFile() == nil || a.currentFile().path != path {
		t.Fatalf("new file was not linked after its filesystem event: %v", err)
	}
	a.selectSession(a.session)
	tester.Frame()
	before = a.workspaceRevision
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool { return a.workspaceRevision > before })
	_ = tester.Click(name)
	if a.currentFile() != nil {
		t.Fatal("removed file retained its link")
	}
}

func TestMessageFileAutolinkPreservesLiteralPathAndLocation(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "C#"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"C#/Program.cs", "backup%3A10", "log:10", "log", "README.md", "report#L4"} {
		if err := os.WriteFile(filepath.Join(root, file), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		reference, path string
		location        *fileLocation
	}{
		{"C#/Program.cs:42", "C#/Program.cs", &fileLocation{42, 1}},
		{"C#/Program.cs#L42C2", "C#/Program.cs", &fileLocation{42, 2}},
		{"backup%3A10", "backup%3A10", nil},
		{"log:10", "log:10", nil},
		{"log:10#L2", "log:10", &fileLocation{2, 1}},
		{"report#L4", "report#L4", nil},
		{"README.md:0", "", nil},
		{"README.md:12:0", "", nil},
		{"README.md#L0", "", nil},
		{"README.md:99999999999999999999999999", "", nil},
	} {
		t.Run(test.reference, func(t *testing.T) {
			destination := existingMessageFile(root, test.reference)
			if test.path == "" {
				if destination != "" {
					t.Fatalf("invalid location produced a link: %q", destination)
				}
				return
			}
			_, path, location, err := messageFileLink(root, destination)
			if err != nil || path != filepath.Join(root, test.path) {
				t.Fatalf("destination %q opened %q: %v", destination, path, err)
			}
			if test.location == nil && location != nil || test.location != nil && (location == nil || *location != *test.location) {
				t.Fatalf("destination %q resolved location %+v, want %+v", destination, location, test.location)
			}
		})
	}
}

func TestMessageFileAutolinkWatchesNewReferenceDirectories(t *testing.T) {
	a, queue, root := p4App(t)
	name := "internal/new/deep/future.go"
	path := filepath.Join(root, name)
	parent := filepath.Dir(path)
	a.State.Messages = []*app.Message{{ID: "future-directory", Role: "assistant", Text: "计划新增 `" + name + "`", Done: true}}
	tester := native.NewTester(a.view, 1000, 760)
	tester.Frame()
	page := a.workspace(root)
	if page.watcher == nil || !slices.Contains(page.watcher.WatchList(), filepath.Join(root, "internal")) {
		t.Fatal("existing ancestor was not watched")
	}
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool { return slices.Contains(page.watcher.WatchList(), parent) })
	before := a.workspaceRevision
	if err := os.WriteFile(path, []byte("package ui\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool { return a.workspaceRevision > before })
	if err := tester.Click(name); err != nil || a.currentFile() == nil || a.currentFile().path != path {
		t.Fatalf("file in new directory did not become clickable: %v", err)
	}
}

func TestMessageFileAutolinkLocatesExternalFile(t *testing.T) {
	a, queue, _ := p4App(t)
	path := filepath.Join(t.TempDir(), "定位 #示例%.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("原生验收内容\n", 40)), 0600); err != nil {
		t.Fatal(err)
	}
	reference := path + ":12:3"
	a.State.Messages = []*app.Message{{ID: "outside-location", Role: "assistant", Text: "外部 `" + reference + "`", Done: true}}
	tester := native.NewTester(a.view, 1000, 760)
	if err := tester.Click(reference); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tester, queue, func() bool {
		return a.currentFile() != nil && a.currentFile().loaded && a.currentFile().pendingLocation == nil
	})
	if file := a.currentFile(); file.path != path || file.caret != 11*7+2 {
		t.Fatalf("external file path=%q caret=%d", file.path, file.caret)
	}
}

func TestMessageFileAutolinkOpensEscapedImages(t *testing.T) {
	a, _, root := p4App(t)
	for _, name := range []string{"shot #1.png", "img%201.png", "question?.png"} {
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		message := &app.Message{ID: name, Text: "图片 `" + name + "`。", Done: true}
		tester := native.NewTester(func(c *native.Context) { a.messageMarkdown(c, message) }, 600, 140)
		if err := tester.Click(name); err != nil || !a.viewerOpen || a.viewerImage.Path != path || a.currentFile() != nil {
			t.Fatalf("image %q opened %q: %v", name, a.viewerImage.Path, err)
		}
	}
}

func TestMessageLinksUseSelectedSessionAndReuseFile(t *testing.T) {
	a, queue, first := p4App(t)
	second := t.TempDir()
	path := filepath.Join(second, "README.md")
	if err := os.WriteFile(path, []byte("second session file"), 0600); err != nil {
		t.Fatal(err)
	}
	a.newSession(second)
	a.State.Messages = []*app.Message{{ID: "second", Role: "assistant", Text: "查看[会话文件](README.md)。", Done: true}}
	tt := native.NewTester(a.view, 1000, 760)
	if err := tt.Click("会话文件"); err != nil {
		t.Fatal(err)
	}
	if file := a.currentFile(); file == nil || file.path != path {
		t.Fatalf("clicked file=%+v cwd=%q error=%q", file, a.State.Cwd, a.State.Error)
	}
	p4Wait(t, tt, queue, func() bool { return a.currentFile() != nil && a.currentFile().loaded })
	if a.currentFile().path != path || a.currentFile().root == first {
		t.Fatal("link resolved against another session")
	}
	document := a.currentFile()
	document.buffer.Set("unsaved edits")
	document.observe()
	a.selectSession(a.session)
	tt.Frame()
	if err := tt.Click("会话文件"); err != nil {
		t.Fatal(err)
	}
	if len(a.files) != 1 || a.currentFile() != document || document.buffer.String() != "unsaved edits" {
		t.Fatal("reopening a file did not preserve its tab and unsaved buffer")
	}
}

func TestMessageExternalAndMissingLinks(t *testing.T) {
	a, queue, _ := p4App(t)
	a.State.Messages = []*app.Message{{ID: "links", Role: "assistant", Text: "[网页](https://example.com) [危险](javascript:alert) [缺失文件](missing.md)", Done: true}}
	tt := native.NewTester(a.view, 1000, 760)
	if err := tt.Click("网页"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("危险"); err != nil {
		t.Fatal(err)
	}
	if len(tt.OpenedURLs()) != 1 || tt.OpenedURLs()[0] != "https://example.com" || len(a.files) != 0 {
		t.Fatal("external link routing changed")
	}
	if err := tt.Click("缺失文件"); err != nil {
		t.Fatal(err)
	}
	p4Wait(t, tt, queue, func() bool { return a.currentFile() != nil && a.currentFile().err != "" })
}

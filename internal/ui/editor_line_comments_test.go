package ui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestEditorLineCommentToComposer(t *testing.T) {
	a, queue, root := p4App(t)
	owner := a.session
	owner.State.Draft = "请举例"
	path := filepath.Join(root, "internal", "main.go")
	tt := native.NewTester(a.view, 1120, 720)
	a.openFile(root, path)
	p4Wait(t, tt, queue, func() bool { return a.currentFile().loaded })
	area, ok := tt.Find("文件内容 " + path)
	if !ok {
		t.Fatal("missing editor")
	}
	x, y := area.X+14, area.Y+8+10
	tt.Press(x, y+60)
	tt.Move(x, y+40)
	tt.Release(x, y+40)
	tt.Frame()
	if !tt.HasText("代码提问") {
		t.Fatal("dragging line numbers did not open the question")
	}
	tt.Type("为什么打印这句话？")
	tt.Key(native.Cmd, native.KeyEnter)
	tt.Frame()
	comments := owner.saved.DraftComments
	if len(comments) != 1 || comments[0].First != 3 || comments[0].Last != 4 || comments[0].Question != "为什么打印这句话？" || comments[0].Code != "func main() {\n\tprintln(\"你好 Sasa\")" {
		t.Fatalf("incorrect reference: %#v", comments)
	}
	if a.activeTab != sessionTabID(owner.id) || owner.State.Draft != "请举例" || len(owner.State.Messages) != 0 || !tt.HasText("main.go L3–L4") {
		t.Fatal("reference did not land in the original draft")
	}
	if err := tt.Click("main.go L3–L4"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("main.go L3–L4") || a.expandedCodeComment != 1 {
		t.Fatal("reference did not expand")
	}
	owner.State.Busy = true
	a.send()
	if len(owner.State.Messages) != 1 || len(owner.pendingInputs) != 1 || len(owner.saved.DraftComments) != 0 {
		t.Fatal("reference was not consumed on send")
	}
	for _, text := range []string{"internal/main.go", "为什么打印这句话？", "你好 Sasa", "请举例"} {
		if !strings.Contains(owner.State.Messages[0].Text, text) {
			t.Fatalf("submitted message missing %q", text)
		}
	}
}

func TestCodeCommentOnlyDraftRestoresAndSends(t *testing.T) {
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(kind.String(), func(t *testing.T) {
			backend := &queuedFollowupBackend{sent: make(chan string, 1)}
			a := New(backend, "test", t.TempDir(), nil)
			store := imageStore(t, a)
			comment := storage.CodeComment{Path: "src/main.go", First: 2, Last: 2, Code: "return 1", Question: "为什么？"}
			a.saved.DraftComments = []storage.CodeComment{comment}
			if err := a.persist(); err != nil {
				t.Fatal(err)
			}
			restored := New(stubBackend{}, "test", a.State.Cwd, nil)
			if err := restored.AttachStore(store); err != nil {
				t.Fatal(err)
			}
			if len(restored.saved.DraftComments) != 1 || restored.saved.DraftComments[0] != comment {
				t.Fatal("restored a different draft")
			}
			if err := restored.RegisterBackend(kind, "fixture", backend); err != nil {
				t.Fatal(err)
			}
			restored.kind, restored.runtimeKey, restored.State.ThreadID = kind, "fixture", "thread"
			updates := make(chan func(), 8)
			restored.dispatch = func(fn func()) { updates <- fn }
			tt := native.NewTester(func(c *native.Context) { restored.composer(c) }, 600, 380)
			if err := tt.Click("任务输入"); err != nil {
				t.Fatal(err)
			}
			tt.Key(0, native.KeyEnter)
			select {
			case text := <-backend.sent:
				if !strings.Contains(text, comment.Path) || !strings.Contains(text, comment.Code) || !strings.Contains(text, comment.Question) {
					t.Fatal(text)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("reference-only draft did not reach the runtime adapter", restored.State.Error)
			}
		})
	}
}

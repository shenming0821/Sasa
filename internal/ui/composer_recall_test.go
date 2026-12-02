package ui

import (
	"testing"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/attachment"
)

func TestComposerUpRecallsLastSentPrompt(t *testing.T) {
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		t.Run(kind.String(), func(t *testing.T) {
			a := New(stubBackend{}, "test", "/tmp/sasa-component", nil)
			a.kind = kind
			tester := native.NewTester(func(c *native.Context) { a.composer(c) }, 640, 320)
			if err := tester.Click("任务输入"); err != nil {
				t.Fatal(err)
			}
			tester.Key(0, native.KeyUp)
			if a.State.Draft != "" {
				t.Fatal("Up filled the draft without conversation history")
			}

			const prompt = "第一行\n  第二行"
			a.State.Messages = []*app.Message{
				{Role: "user", Text: "earlier prompt"},
				{Role: "user", Text: prompt},
				{Role: "assistant", Text: "reply"},
				{Role: "user", Text: "waiting for acknowledgement", Delivery: "pending"},
				{Role: "user", Text: "queued prompt", Delivery: "queued"},
				{Role: "user", Text: "failed prompt", Delivery: "unsent"},
			}
			a.history.messages = []*app.Message{{Role: "user", Text: "older page"}}
			tester.Key(native.Shift, native.KeyUp)
			if a.State.Draft != "" {
				t.Fatal("Shift-Up recalled a prompt")
			}
			tester.Compose("输入法", 3)
			tester.Key(0, native.KeyUp)
			if a.State.Draft != "输入法" {
				t.Fatalf("Up changed IME input to %q", a.State.Draft)
			}
			tester.Key(native.Cmd, native.KeyA)
			tester.Key(0, native.KeyBackspace)

			a.State.DraftImages = []attachment.Image{{Path: "/tmp/draft.png"}}
			tester.Frame()
			if err := tester.Click("任务输入"); err != nil {
				t.Fatal(err)
			}
			tester.Key(0, native.KeyUp)
			if a.State.Draft != "" || len(a.State.DraftImages) != 1 {
				t.Fatal("Up replaced an image draft")
			}
			a.State.DraftImages = nil
			tester.Frame()
			if err := tester.Click("任务输入"); err != nil {
				t.Fatal(err)
			}
			tester.Key(0, native.KeyUp)
			if a.State.Draft != prompt {
				t.Fatalf("recalled draft = %q, want %q", a.State.Draft, prompt)
			}
			tester.Type("，继续")
			tester.Key(0, native.KeyUp)
			if want := prompt + "，继续"; a.State.Draft != want {
				t.Fatalf("edited draft = %q, want %q", a.State.Draft, want)
			}
		})
	}
}

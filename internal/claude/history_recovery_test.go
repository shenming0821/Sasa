package claude

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/shenming0821/Sasa/internal/app"
)

func TestAssistantCompletionRecoveryRequiresNativeEndOfTurn(t *testing.T) {
	const transcript = `{"type":"user","uuid":"input","message":{"content":[{"type":"text","text":"question"}]}}
{"type":"assistant","uuid":"reply","parentUuid":"input","message":{"id":"response","content":[{"type":"text","text":"answer"}],"stop_reason":"end_turn"}}
{"type":"attachment","uuid":"hook-attachment","parentUuid":"reply"}
{"type":"system","subtype":"stop_hook_summary","uuid":"stop-summary","parentUuid":"hook-attachment","preventedContinuation":false,"hookErrors":[],"stopReason":""}
`
	for _, tc := range []struct {
		name      string
		old, new  string
		configure func(*session)
		wantIdle  bool
	}{
		{name: "completed", wantIdle: true},
		{name: "missing stop summary", old: `stop_hook_summary`, new: `other`},
		{name: "blocked by stop hook", old: `"preventedContinuation":false`, new: `"preventedContinuation":true`},
		{name: "failed stop hook", old: `"hookErrors":[]`, new: `"hookErrors":["failed"]`},
		{name: "stop hook from another reply", old: `"parentUuid":"reply"`, new: `"parentUuid":"other"`},
		{name: "tool use response", old: `"stop_reason":"end_turn"`, new: `"stop_reason":"tool_use"`},
		{name: "api error response", old: `"type":"assistant"`, new: `"type":"assistant","isApiErrorMessage":true`},
		{name: "later prompt", old: transcript, new: transcript + `{"type":"user","uuid":"next","parentUuid":"stop-summary","message":{"content":"new prompt"}}` + "\n"},
		{name: "changed history", configure: func(s *session) { s.Digest = "previous-digest" }},
		{name: "different reply", configure: func(s *session) { s.Turns[0].LastUUID = "other" }},
		{name: "different prompt", configure: func(s *session) { s.Turns[0].UserUUID = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, saved, path := localCommandTestSession(t)
			saved.Turns[0] = checkpoint{ID: "turn", UserUUID: "input", Status: "unknown", LastUUID: "reply"}
			raw := []byte(transcript)
			if tc.old != "" {
				raw = []byte(strings.Replace(transcript, tc.old, tc.new, 1))
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			saved.Digest = digest(raw)
			if tc.configure != nil {
				tc.configure(saved)
			}
			ctx := context.Background()
			resumed, err := client.ResumeThread(ctx, saved.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantIdle {
				if resumed.ThreadMeta.Status.Type != "notLoaded" || saved.Turns[0].Status != "unknown" {
					t.Fatalf("unconfirmed turn was unlocked: %+v, %+v", resumed.ThreadMeta, saved.Turns[0])
				}
				return
			}
			if resumed.ThreadMeta.Status.Type != "idle" || saved.Turns[0].Status != "completed" {
				t.Fatalf("confirmed turn still blocked: %+v, %+v", resumed.ThreadMeta, saved.Turns[0])
			}
			reopened, err := New("unused", client.Home(), client.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			page, err := reopened.ListTurns(ctx, saved.ID, nil)
			if err != nil || len(page.Data) != 1 || page.Data[0].Status != "completed" || page.Data[0].ID != "turn" {
				t.Fatalf("verified status not restored from disk: %+v, err=%v", page, err)
			}
		})
	}
}

func TestRecoverInterruptedPromptWithoutReplayingIt(t *testing.T) {
	const notification = `<task-notification><status>completed</status></task-notification>`
	const transcript = `{"type":"user","uuid":"first","message":{"content":"first question"}}
{"type":"assistant","uuid":"reply","parentUuid":"first","message":{"id":"response","content":[{"type":"text","text":"answer"}]}}
{"type":"user","uuid":"notification","parentUuid":"reply","origin":{"kind":"task-notification"},"message":{"content":"` + notification + `"}}
{"type":"user","uuid":"last","parentUuid":"notification","message":{"content":[{"type":"text","text":"second question"}]}}
{"type":"api-request"}
`
	for _, tc := range []struct {
		name      string
		raw       string
		configure func(*session)
		wantIdle  bool
	}{
		{name: "interrupted without reply", raw: transcript, wantIdle: true},
		{name: "partial reply", raw: transcript + `{"type":"assistant","uuid":"new-reply","parentUuid":"last","message":{"id":"partial","content":[{"type":"text","text":"unfinished answer"}]}}` + "\n"},
		{name: "active transport", raw: transcript, configure: func(s *session) { s.run = &execution{} }},
		{name: "changed history", raw: transcript, configure: func(s *session) { s.Digest = "previous-digest" }},
		{name: "different prompt", raw: transcript, configure: func(s *session) { s.Turns[1].UserUUID = "other" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, saved, path := localCommandTestSession(t)
			saved.Turns = []checkpoint{
				{ID: "first-turn", UserUUID: "first", LastUUID: "reply", Status: "completed"},
				{ID: "last-turn", UserUUID: "last", Status: "unknown"},
			}
			raw := []byte(tc.raw)
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			saved.Digest = digest(raw)
			if tc.configure != nil {
				tc.configure(saved)
			}
			t.Cleanup(func() { saved.run = nil })
			ctx := context.Background()
			resumed, err := client.ResumeThread(ctx, saved.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantIdle {
				if resumed.ThreadMeta.Status.Type != "notLoaded" || saved.Turns[1].Status != "unknown" {
					t.Fatalf("unconfirmed turn was unlocked: %+v, %+v", resumed.ThreadMeta, saved.Turns[1])
				}
				return
			}
			if resumed.ThreadMeta.Status.Type != "idle" || saved.Turns[1].Status != "interrupted" {
				t.Fatalf("interrupted turn still blocked: %+v, %+v", resumed.ThreadMeta, saved.Turns[1])
			}
			reopened, err := New("unused", client.Home(), client.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			page, err := reopened.ListTurns(ctx, saved.ID, nil)
			if err != nil || len(page.Data) != 2 || page.Data[0].Status != "interrupted" || page.Data[0].ID != "last-turn" || page.Data[1].Status != "completed" {
				t.Fatalf("unexpected restored turns: %+v, err=%v", page, err)
			}
			state, unfinished, err := app.History(saved.Cwd, saved.ID, page.Data)
			if err != nil || unfinished || len(state.Messages) != 3 || state.Messages[0].Text != "second question" {
				t.Fatalf("prompt disappeared or notification entered history: messages=%+v, unfinished=%t, err=%v", state.Messages, unfinished, err)
			}
		})
	}
}

func TestRecoverInterruptedTurnWithSettledTools(t *testing.T) {
	const transcript = `{"type":"user","uuid":"input","message":{"content":"question"}}
{"type":"assistant","uuid":"tool-use","parentUuid":"input","message":{"id":"response","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tool","name":"Bash","input":{"command":"fixture"}}]}}
{"type":"user","uuid":"tool-result","parentUuid":"tool-use","message":{"content":[{"type":"tool_result","tool_use_id":"tool","content":"done"}]}}
{"type":"api-request"}
`
	for _, tc := range []struct {
		name, raw     string
		lastAssistant string
		wantIdle      bool
	}{
		{name: "settled foreground tool", raw: transcript, lastAssistant: "tool-use", wantIdle: true},
		{name: "foreground tool missing a result", lastAssistant: "tool-use", raw: strings.Replace(transcript, `"command":"fixture"}}]`, `"command":"fixture"}},{"type":"tool_use","id":"unsettled","name":"Bash","input":{}}]`, 1)},
		{name: "background acknowledgement", lastAssistant: "tool-use", raw: strings.Replace(transcript, `"command":"fixture"`, `"command":"fixture","run_in_background":true`, 1)},
		{name: "tail belongs to a different reply", raw: transcript, lastAssistant: "different-tool-use"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, saved, path := localCommandTestSession(t)
			saved.Turns[0] = checkpoint{ID: "turn", UserUUID: "input", Status: "unknown", LastUUID: tc.lastAssistant}
			raw := []byte(tc.raw)
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			saved.Digest = digest(raw)
			ctx := context.Background()
			resumed, err := client.ResumeThread(ctx, saved.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantIdle {
				if resumed.ThreadMeta.Status.Type != "notLoaded" || saved.Turns[0].Status != "unknown" {
					t.Fatalf("unconfirmed tool state was unlocked: %+v, %+v", resumed.ThreadMeta, saved.Turns[0])
				}
				return
			}
			page, err := client.ListTurns(ctx, saved.ID, nil)
			if err != nil || len(page.Data) != 1 || page.Data[0].Status != "interrupted" || len(page.Data[0].Items) != 3 {
				t.Fatalf("interrupted turn or its tool result was lost: %+v, err=%v", page, err)
			}
			if resumed.ThreadMeta.Status.Type != "idle" {
				t.Fatal("interrupted turn still blocks the session")
			}
		})
	}
}

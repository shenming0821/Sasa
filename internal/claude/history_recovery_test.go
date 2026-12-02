package claude

import (
	"context"
	"os"
	"strings"
	"testing"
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

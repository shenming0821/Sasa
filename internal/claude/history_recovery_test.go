package claude

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

func TestTranscriptOver64MiB(t *testing.T) {
	client, saved, path := localCommandTestSession(t)
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	line := []byte(`{"type":"mode"}` + strings.Repeat(" ", 1<<20) + "\n")
	for range 64 {
		if _, err := file.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := file.WriteString(`{"type":"user","uuid":"input","message":{"content":"question"}}` + "\n"); err != nil {
		t.Fatal(err)
	}
	chain, hash, err := client.transcriptChain(saved.ID)
	if err != nil || len(chain) != 1 || chain[0].UUID != "input" {
		t.Fatal(len(chain), err)
	}
	if current, err := client.transcriptDigest(saved.ID); err != nil || current == "" || current != hash {
		t.Fatal("send and history digests differ", err)
	}
}

func TestResumeAfterLostClaudeResult(t *testing.T) {
	const prefix = `{"type":"mode"}` + "\n"
	const prompt = `{"type":"user","sessionId":"SESSION","uuid":"input","promptId":"request","message":{"content":"question"}}
`
	const compact = `{"type":"system","uuid":"boundary","subtype":"compact_boundary"}
{"type":"user","sessionId":"SESSION","uuid":"summary","parentUuid":"boundary","promptId":"request","isCompactSummary":true,"message":{"content":"summary"}}
`
	const reply = `{"type":"assistant","sessionId":"SESSION","uuid":"reply","parentUuid":"PARENT","message":{"id":"response","content":[{"type":"text","text":"answer"}],"stop_reason":"end_turn"}}
`
	const stop = `{"type":"system","uuid":"stop","parentUuid":"reply","subtype":"stop_hook_summary","preventedContinuation":false,"hookErrors":[]}
`
	for _, tc := range []struct {
		name, history, parent, lastUUID string
		verified                        bool
	}{
		{"complete", prompt + reply + stop, "input", "", true},
		{"compacted", prompt + compact + reply + stop, "summary", "", true},
		{"missing stop", prompt + compact + reply, "summary", "", false},
		{"foreign summary", prompt + strings.Replace(compact, "request", "other", 1) + reply + stop, "summary", "", false},
		{"missing prompt", compact + reply + stop, "summary", "", false},
		{"missing digest", prompt + reply + stop, "input", "reply", true},
		{"missing digest after compaction", prompt + compact + reply + stop, "summary", "reply", true},
		{"wrong final UUID", prompt + reply + stop, "input", "other", false},
		{"unconfirmed stop", prompt + reply, "input", "reply", false},
		{"wrong prompt", prompt + strings.Replace(compact, "request", "other", 1) + reply + stop, "summary", "reply", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, saved, path := localCommandTestSession(t)
			saved.Turns[0] = checkpoint{ID: "original", UserUUID: "input", Status: "inProgress"}
			saved.Digest = digest([]byte(prefix))
			if tc.lastUUID != "" {
				saved.Turns[0].Status = "completed"
				saved.Turns[0].LastUUID = tc.lastUUID
				saved.Digest = ""
			}
			before, previous := saved.Turns[0], saved.Digest
			raw := []byte(prefix + strings.NewReplacer("SESSION", saved.ID, "PARENT", tc.parent).Replace(tc.history))
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			result, err := client.ResumeThread(ctx, saved.ID)
			if err != nil || (result.ThreadMeta.Status.Type == "idle") != tc.verified {
				t.Fatal(result.ThreadMeta.Status, err)
			}
			if !tc.verified {
				if saved.Digest != previous || saved.Turns[0] != before {
					t.Fatal("unverified checkpoint changed")
				}
				return
			}
			reopened, err := New("unused", client.home, client.stateDir)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			page, err := reopened.ListTurns(ctx, saved.ID, nil)
			if err != nil || len(page.Data) != 1 || page.Data[0].ID != "original" || page.Data[0].Status != "completed" || saved.Digest != digest(raw) || saved.Turns[0].LastUUID != "reply" {
				t.Fatal("lost original turn after restart", err)
			}
		})
	}
}

func TestTaskNotificationKeepsHistoryAndRecoveryInSeparateTurns(t *testing.T) {
	const input = `{"type":"user","uuid":"input","message":{"content":"question"}}` + "\n"
	const answer = `{"type":"assistant","uuid":"reply","parentUuid":"input","message":{"id":"response","content":[{"type":"text","text":"user answer"}],"stop_reason":"end_turn"}}
{"type":"system","subtype":"stop_hook_summary","uuid":"stop","parentUuid":"reply","preventedContinuation":false,"hookErrors":[],"stopReason":""}
`
	const partial = `{"type":"assistant","uuid":"reply","parentUuid":"input","message":{"id":"response","content":[{"type":"text","text":"user answer"}]}}` + "\n"
	for _, tc := range []struct {
		name, history, parent, lastUUID, savedStatus, userStatus, wakeStop, wakeStatus string
		idle                                                                           bool
	}{
		{name: "interrupted before reply", parent: "input", savedStatus: "unknown", userStatus: "interrupted", wakeStop: `"end_turn"`, wakeStatus: "completed", idle: true},
		{name: "partial answer stays unverified", history: partial, parent: "reply", lastUUID: "reply", savedStatus: "unknown", userStatus: "inProgress", wakeStop: `"end_turn"`, wakeStatus: "completed"},
		{name: "confirmed interruption stays interrupted", history: partial, parent: "reply", lastUUID: "reply", savedStatus: "interrupted", userStatus: "interrupted", wakeStop: `"end_turn"`, wakeStatus: "completed", idle: true},
		{name: "recovers completed answer", history: answer, parent: "stop", lastUUID: "reply", savedStatus: "unknown", userStatus: "completed", wakeStop: `null`, wakeStatus: "interrupted", idle: true},
		{name: "completed answer stays completed", history: answer, parent: "stop", lastUUID: "reply", savedStatus: "completed", userStatus: "completed", wakeStop: `null`, wakeStatus: "interrupted", idle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, saved, path := localCommandTestSession(t)
			saved.Turns[0] = checkpoint{ID: "turn", UserUUID: "input", LastUUID: tc.lastUUID, Status: tc.savedStatus}
			raw := []byte(input + tc.history +
				`{"type":"user","uuid":"wake","parentUuid":"` + tc.parent + `","origin":{"kind":"task-notification"},"message":{"content":"internal notice"}}` + "\n" +
				`{"type":"assistant","uuid":"wake-reply","parentUuid":"wake","message":{"id":"wake-response","content":[{"type":"text","text":"background answer"}],"stop_reason":` + tc.wakeStop + `}}` + "\n")
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			saved.Digest = digest(raw)
			ctx := context.Background()
			resumed, err := client.ResumeThread(ctx, saved.ID)
			if err != nil || (resumed.ThreadMeta.Status.Type == "idle") != tc.idle {
				t.Fatalf("unexpected resume status: %+v, err=%v", resumed.ThreadMeta.Status, err)
			}
			page, err := client.ListTurns(ctx, saved.ID, nil)
			if err != nil || len(page.Data) != 2 {
				t.Fatalf("expected two turns: %+v, err=%v", page, err)
			}
			wake, user := page.Data[0], page.Data[1]
			if user.ID != "turn" || user.Status != tc.userStatus || wake.ID != "task-notification-wake" || wake.Status != tc.wakeStatus {
				t.Fatalf("wrong turn ownership or status: user=%+v, wake=%+v", user, wake)
			}
			if len(wake.Items) != 1 || !bytes.Contains(wake.Items[0], []byte("background answer")) {
				t.Fatalf("expected just the background answer: %s", wake.Items)
			}
			wantItems := 1
			if tc.history != "" {
				wantItems++
			}
			state, unfinished, err := app.History(saved.Cwd, saved.ID, []agent.HistoryTurn{user, wake})
			if err != nil || unfinished == tc.idle || len(user.Items) != wantItems || len(state.Messages) != wantItems+1 ||
				state.Messages[len(state.Messages)-1].TurnID != wake.ID {
				t.Fatalf("unexpected history projection: user=%+v, messages=%+v, unfinished=%t, err=%v", user, state.Messages, unfinished, err)
			}
		})
	}
}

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

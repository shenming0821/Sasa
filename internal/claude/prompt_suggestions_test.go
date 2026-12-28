package claude

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/peer"
)

func suggestionTurn(t *testing.T, ctx context.Context, client *Client, id, prompt string) *execution {
	t.Helper()
	turn, err := client.Send(ctx, id, prompt)
	if err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case event := <-client.Events():
			switch event.Method {
			case "sasa/promptSuggestion":
				t.Fatalf("suggestion before completion: %s", event.Params)
			case "turn/completed":
				var result struct{ Turn agent.Turn }
				if json.Unmarshal(event.Params, &result) != nil || result.Turn.ID != turn.ID || result.Turn.Status != "completed" {
					t.Fatalf("unexpected terminal: %s", event.Params)
				}
				return idleExecution(t, client, id)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

// The fixture emits a late suggestion before acknowledging this probe. A
// marker after the reply lets us check for stray events without a sleep.
func checkSuggestions(t *testing.T, ctx context.Context, run *execution, enabled, paused bool, want string) {
	t.Helper()
	for {
		raw, err := run.control(ctx, map[string]any{"subtype": "fixture_suggestion"})
		var state struct{ Enabled, Paused bool }
		if err != nil || json.Unmarshal(raw, &state) != nil || state.Enabled != enabled {
			t.Fatalf("unexpected predictor state %s, err=%v", raw, err)
		}
		if state.Paused == paused {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("pause state did not converge: %s", raw)
		case <-time.After(10 * time.Millisecond):
		}
	}
	run.emit("test/marker", nil)
	for {
		select {
		case event := <-run.client.Events():
			switch event.Method {
			case "sasa/promptSuggestion":
				var p struct{ ThreadID, TurnID, Text string }
				if want == "" || json.Unmarshal(event.Params, &p) != nil || p.Text != want ||
					p.ThreadID != run.session.ID || p.TurnID != string(run.identity.ID) ||
					event.Session != run.identity.Session || event.Generation != run.identity.Generation {
					t.Fatalf("unexpected suggestion: %+v %s", event, event.Params)
				}
				want = ""
			case "test/marker":
				if want != "" {
					t.Fatalf("missing suggestion %q", want)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func TestPromptSuggestionOwnershipAndSettings(t *testing.T) {
	client, cwd := persistentFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	thread, err := client.StartThread(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	id := thread.Thread.ID
	initial := suggestionTurn(t, ctx, client, id, "suggest")
	checkSuggestions(t, ctx, initial, false, false, "")
	client.SetPromptSuggestionsEnabled(true)
	run := suggestionTurn(t, ctx, client, id, "suggest")
	checkSuggestions(t, ctx, run, true, false, "show the code")
	if initial.process == run.process {
		t.Fatal("reused connection without initialized predictor")
	}
	pending := suggestionTurn(t, ctx, client, id, "pending")
	client.SetPromptSuggestionsEnabled(false)
	checkSuggestions(t, ctx, pending, true, true, "")
	client.SetPromptSuggestionsEnabled(true)
	checkSuggestions(t, ctx, pending, true, false, "")
	automatic := suggestionTurn(t, peer.WithAutomatic(ctx), client, id, "suggest")
	checkSuggestions(t, ctx, automatic, true, true, "")
	next := suggestionTurn(t, ctx, client, id, "suggest")
	checkSuggestions(t, ctx, next, true, false, "show the code")
	if next.process != run.process {
		t.Fatal("pause or resume restarted a capable process")
	}
	compact := suggestionTurn(t, ctx, client, id, "auto-compact")
	checkSuggestions(t, ctx, compact, true, false, "")
	notification := suggestionTurn(t, ctx, client, id, "notification-before-result")
	checkSuggestions(t, ctx, notification, true, false, "")
}

func TestPromptSuggestionFallbackKeepsBackgroundTask(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		client, cwd := persistentFixture(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		thread, err := client.StartThread(ctx, cwd)
		if err != nil {
			t.Fatal(err)
		}
		id := thread.Thread.ID
		if err := os.WriteFile(filepath.Join(cwd, "reject-suggestion-control"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		client.SetPromptSuggestionsEnabled(enabled)
		first := suggestionTurn(t, ctx, client, id, "background-live")
		client.SetPromptSuggestionsEnabled(!enabled)
		second := suggestionTurn(t, ctx, client, id, "finish-background-live")
		if second.process != first.process || second.connection.backgroundRuns.Load() != 0 {
			t.Fatal("setting change interrupted a background task")
		}
		checkSuggestions(t, ctx, second, enabled, false, "")
		third := suggestionTurn(t, ctx, client, id, "pending")
		if third.process == first.process {
			t.Fatal("obsolete predictor configuration survived the next safe restart")
		}
		want := ""
		if !enabled {
			want = "late"
		}
		checkSuggestions(t, ctx, third, !enabled, false, want)
	}
}

func TestPromptSuggestionToggleWhileAwaitingApproval(t *testing.T) {
	client, cwd := persistentFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client.SetPromptSuggestionsEnabled(true)
	thread, err := client.StartThread(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	id := thread.Thread.ID
	first := suggestionTurn(t, ctx, client, id, "pending")
	if _, err := client.Send(ctx, id, "permission"); err != nil {
		t.Fatal(err)
	}
	var request json.RawMessage
	for len(request) == 0 {
		select {
		case event := <-client.Events():
			request = event.ID
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	client.SetPromptSuggestionsEnabled(false)
	checkSuggestions(t, ctx, first, true, true, "")
	client.SetPromptSuggestionsEnabled(true)
	checkSuggestions(t, ctx, first, true, false, "")
	if err := client.Respond(request, map[string]string{"decision": "accept"}); err != nil {
		t.Fatal(err)
	}
	if turn := waitTerminal(t, client, id); turn.Status != "completed" {
		t.Fatalf("approval interrupted: %+v", turn)
	}
	checkSuggestions(t, ctx, idleExecution(t, client, id), true, false, "")
}

func TestPromptSuggestionNeverDisplacesControlEvents(t *testing.T) {
	var queue eventQueue
	if !queue.push(agent.Event{Method: "sasa/promptSuggestion"}) {
		t.Fatal("suggestion rejected")
	}
	for range agent.MaxQueueEvents {
		if !queue.push(agent.Event{Method: "turn/completed"}) {
			t.Fatal("suggestion caused overflow")
		}
	}
	if !queue.push(agent.Event{Method: "sasa/promptSuggestion"}) || queue.gap || queue.overflow {
		t.Fatal("optional suggestions must be dropped silently under pressure")
	}
}

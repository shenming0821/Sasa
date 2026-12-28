package codex

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestSamplePromptSuggestionUsesLoadedThreadAndMatchingTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rt := &Runtime{ctx: ctx, gate: make(chan struct{}, 1)}
	if got, err := rt.SamplePromptSuggestion(ctx, "thread", "turn"); err != nil || got != "" {
		t.Fatalf("parked runtime: %q, %v", got, err)
	}
	rt.current = fixture(t, "prompt-suggestion")
	for turnID, want := range map[string]string{"turn": "继续。", "stale": "", "empty": "", "": ""} {
		got, err := rt.SamplePromptSuggestion(ctx, "thread", turnID)
		if err != nil || got != want {
			t.Fatalf("turn %q: got %q, %v, want %q", turnID, got, err, want)
		}
	}
}

func TestSamplePromptSuggestionCancellationUsesOriginalRequestID(t *testing.T) {
	client := fixture(t, "prompt-suggestion")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sampleCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		_, err := client.SamplePromptSuggestion(sampleCtx, "thread", "pending")
		done <- err
	}()
	next := func(method string) json.RawMessage {
		t.Helper()
		select {
		case event := <-client.Events():
			if event.Method != method {
				t.Fatalf("expected %s, got %s", method, event.Method)
			}
			return event.Params
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return nil
		}
	}
	id := next("samplePending")
	// Advance the connection's request counter while sampling is in flight.
	turn, err := client.Send(ctx, "thread", "继续")
	if err != nil || turn.ID != "main" {
		t.Fatalf("main turn: %+v, %v", turn, err)
	}
	stop()
	var request envelope
	if err := json.Unmarshal(next("sampleCancelled"), &request); err != nil {
		t.Fatal(err)
	}
	if len(request.ID) == 0 || string(request.ID) == string(id) || string(request.Params) != `{"requestId":`+string(id)+`}` {
		t.Fatalf("sample id %s, cancellation id %s params %s", id, request.ID, request.Params)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled sample: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got, err := client.SamplePromptSuggestion(ctx, "thread", "next"); err != nil || got != "继续。" {
		t.Fatalf("sample after late reply: %q, %v", got, err)
	}
}

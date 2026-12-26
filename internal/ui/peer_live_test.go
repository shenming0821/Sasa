package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/claude"
	"github.com/shenming0821/Sasa/internal/codex"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestLivePeerRoundTrip(t *testing.T) {
	if os.Getenv("SASA_LIVE_PEERS") != "1" {
		t.Skip("requires both native runtimes")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	cwd, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	client, err := codex.Start(ctx, "codex", cwd)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	exe, err := claude.ResolveExecutable()
	if err != nil {
		t.Fatal(err)
	}
	cc, err := claude.New(exe, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	a := New(client, "peer live", cwd, nil)
	if err := a.RegisterBackend(agent.Claude, cc.Home(), cc); err != nil {
		t.Fatal(err)
	}
	a.store = store
	if err := a.startPeers(); err != nil {
		t.Fatal(err)
	}
	defer a.ledger.Close()
	defer a.endpoint.Close()
	updates := make(chan func(), 512)
	a.dispatch = func(fn func()) {
		select {
		case updates <- fn:
		case <-a.shutdown:
		}
	}
	defer close(a.shutdown)
	main := a.session
	side := a.makeSide(cwd, agent.Claude, "default")
	a.sessions = append(a.sessions, side)
	a.showSide(side)
	a.startSide(side)
	pump := func(until func() bool) {
		t.Helper()
		for !until() {
			select {
			case update := <-updates:
				update()
			case event := <-client.Events():
				event.Session.Agent = agent.Codex
				a.applyBatch([]agent.Event{event})
			case event := <-cc.Events():
				event.Session.Agent, event.Session.Runtime = agent.Claude, cc.Home()
				a.applyBatch([]agent.Event{event})
			case <-ctx.Done():
				t.Fatal(ctx.Err(), main.State.Phase, side.State.Phase, len(a.pending))
			}
			for _, s := range []*session{main, side} {
				if s.State.Error != "" {
					t.Fatal(s.saved.Alias, s.State.Error)
				}
				if len(s.State.PendingInteractions()) > 0 {
					t.Fatal("unexpected interaction", s.saved.Alias, s.State.Phase)
				}
			}
		}
	}
	pump(func() bool { return side.online() })
	t.Log("Claude ready before the first turn", side.State.ThreadID)
	ask := func(s, d *session, token string) {
		t.Helper()
		prev := d.State.Sequence
		filename := token + ".txt"
		message := "Create " + filename + " in the current working directory containing only " + token + ". Then reply exactly " + token + "."
		prompt := "Use the sasa MCP agent_ask tool exactly once, to the alias " + d.saved.Alias + ", message: '" + message + "', waitMs 45000. Do not write the file yourself. Report the tool response."
		s.State.Draft = prompt
		a.forSession(s).send()
		pump(func() bool {
			return !s.State.Busy && s.submitCancel == nil && !d.State.Busy && d.submitCancel == nil && len(a.pending) == 0
		})
		data, err := os.ReadFile(filepath.Join(cwd, filename))
		if err != nil || strings.TrimSpace(string(data)) != token {
			t.Fatalf("%s did not write %s: %q %v", d.saved.Alias, filename, data, err)
		}
		_, reply := s.latestReply()
		items, err := a.ledger.List(s.saved.PeerID, "")
		if err != nil || len(items) == 0 || items[0].Kind != "reply" || !strings.Contains(items[0].Body, token) || d.State.Sequence != prev+1 {
			t.Fatalf("missing reply %v: %v %.360s", err, items, reply)
		}
		t.Logf("%s -> %s %s %.220s", s.saved.Alias, d.saved.Alias, items[0].Request, reply)
	}
	ask(main, side, "SASA_FIRST")
	ask(main, side, "SASA_SECOND")
	ask(side, main, "SASA_BACK")
	second := a.makeSide(cwd, agent.Codex, main.selectedModel)
	a.sessions = append(a.sessions, second)
	a.placeSide(second, main)
	a.startSide(second)
	pump(func() bool { return second.online() || second.State.Error != "" })
	if second.State.Error != "" {
		t.Fatal(second.State.Error)
	}
	before := main.State.Sequence
	a.forSession(main).addDraftPeer(side)
	a.forSession(main).addDraftPeer(second)
	main.State.Draft = "Reply exactly SASA_PARALLEL_OK. No tools."
	a.forSession(main).send()
	if len(a.pending) != 2 {
		t.Fatal("expected two parallel tasks", main.State.Error, len(a.pending))
	}
	pump(func() bool { return len(a.pending) == 0 && !main.State.Busy && main.submitCancel == nil })
	if main.State.Sequence != before+1 {
		t.Fatal("expected one summary turn", before, main.State.Sequence)
	}
	for _, target := range []*session{side, second} {
		_, reply := target.latestReply()
		if !strings.Contains(reply, "SASA_PARALLEL_OK") {
			t.Fatal(target.saved.Alias, target.State.Error, reply)
		}
		t.Log("parallel reply", target.saved.Alias, "tokens", target.saved.TokenTotal)
		if target.saved.TokenTotal <= 0 {
			t.Fatal("missing token usage", target.saved.Alias)
		}
	}
	// Advance the UI's idle deadline while exercising real native unsubscribe
	// and resume on the original Codex thread.
	original := second.State.ThreadID
	a.maintainSessionResources(time.Now())
	a.maintainSessionResources(time.Now().Add(codexThreadIdleTimeout + time.Second))
	pump(func() bool { return !second.releasing && !main.releasing })
	if second.releasedThread != original || !second.reachable() {
		t.Fatal("idle agent did not park", second.State.Error)
	}
	main.State.Draft = "@" + second.saved.Alias + " Reply exactly SASA_WAKE_OK. No tools."
	a.forSession(main).send()
	if len(a.pending) != 1 {
		t.Fatal("wake task was not queued", main.State.Draft, main.State.Error)
	}
	wake := second.peer.queue[0]
	pump(func() bool {
		return len(a.pending) == 0 && !main.State.Busy && main.submitCancel == nil && !second.State.Busy && second.submitCancel == nil
	})
	_, reply := second.latestReply()
	if wake.Status != "replied" || second.State.ThreadID != original || !strings.Contains(reply, "SASA_WAKE_OK") {
		t.Fatal("wake failed", wake.Status, wake.Reason, second.State.Phase, second.State.Error, reply)
	}
	t.Log("resumed original Codex thread and delivered reply")
}

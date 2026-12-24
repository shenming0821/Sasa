package claude

import (
	"context"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/peer"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRestrictedPeerAllowsBash(t *testing.T) {
	for _, tool := range []string{"Read", "Grep", "Glob", "Bash", "mcp__sasa__agent_ask"} {
		if !peerToolAllowed(tool) {
			t.Fatalf("restricted peer denied %s", tool)
		}
	}
	for _, tool := range []string{"Write", "Edit", "Agent", "mcp__other__tool"} {
		if peerToolAllowed(tool) {
			t.Fatalf("restricted peer allowed %s", tool)
		}
	}
}

func TestPeerWarmSendLatency(t *testing.T) {
	client, cwd := persistentFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	server, err := peer.Listen(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	thread, err := client.StartThread(ctx, cwd)
	if err != nil {
		t.Fatal(err)
	}
	id := thread.Thread.ID
	link := server.Issue(id)
	link.Ready.Store(true)
	link.Pinned.Store(true)
	ctx = peer.WithConnection(ctx, link)
	if err := client.WarmPeer(ctx, id, agent.TurnOptions{}); err != nil {
		t.Fatal(err)
	}
	initial := idleExecution(t, client, id)
	send := func(prompt string, restricted bool) time.Duration {
		t.Helper()
		call := ctx
		if restricted {
			call = peer.ReadOnly(call)
		}
		before := time.Now()
		if _, err := client.Send(call, id, prompt); err != nil {
			t.Fatal(err)
		}
		elapsed := time.Since(before)
		waitTerminal(t, client, id)
		if idleExecution(t, client, id).process != initial.process {
			t.Fatal("unexpected restart")
		}
		return elapsed
	}
	send("restricted-hook", true)
	send("ordinary", false)
	modes, err := os.ReadFile(filepath.Join(cwd, "mode-controls"))
	if err != nil || string(modes) != "plan\ndefault\n" {
		t.Fatalf("modes %q %v", modes, err)
	}
	transcript := filepath.Join(client.home, "projects", "fixture", id+".jsonl")
	for _, group := range []string{"short", "long"} {
		if group == "long" {
			for i := 0; i < 12; i++ {
				send(strings.Repeat("x", 60<<10), true)
			}
		}
		info, err := os.Stat(transcript)
		if err != nil {
			t.Fatal(err)
		}
		var samples []time.Duration
		for i := 0; i < 100; i++ {
			samples = append(samples, send("review", true))
		}
		slices.Sort(samples)
		t.Logf("%s startingBytes=%d n=100 p50=%v p95=%v max=%v pid=%d", group, info.Size(), samples[49], samples[94], samples[99], initial.process.Cmd.Process.Pid)
	}
}

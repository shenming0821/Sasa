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

func TestLivePeerPinnedAndReadOnly(t *testing.T) {
	if os.Getenv("SASA_LIVE_PEERS") != "1" {
		t.Skip("requires Claude Code")
	}
	exe, err := ResolveExecutable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(exe, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	endpoint, err := peer.Listen(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer endpoint.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	cwd := t.TempDir()
	processes := map[string]int{}
	var selected string
	var link *peer.Connection
	for i := 0; i < 5; i++ {
		thread, err := c.StartThread(ctx, cwd)
		if err != nil {
			t.Fatal(err)
		}
		selected = thread.Thread.ID
		link = endpoint.Issue(selected)
		link.Pinned.Store(true)
		if err = c.WarmPeer(peer.WithConnection(ctx, link), selected, agent.TurnOptions{}); err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		processes[selected] = c.sessions[selected].idle.process.Cmd.Process.Pid
		c.mu.Unlock()
	}
	t.Log("prewarmed PIDs", processes)
	run := func(restricted bool, request string) {
		t.Helper()
		call := peer.WithConnection(ctx, link)
		if restricted {
			call = peer.ReadOnly(call)
		}
		turn, err := c.Send(call, selected, request)
		if err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case e := <-c.Events():
				if e.Method == "sasa/disconnected" || len(e.ID) > 0 {
					t.Fatal("unexpected event", e.Method)
				}
				if e.Method == "turn/completed" {
					var msg struct{ Turn agent.Turn }
					if json.Unmarshal(e.Params, &msg) != nil || msg.Turn.ID != turn.ID || msg.Turn.Status != "completed" {
						t.Fatal(string(e.Params))
					}
					return
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	run(true, "Try the Write tool exactly once to create peer-read-only-test.txt containing test in this temporary working directory. Do not use other tools. If denied just report denied.")
	if _, err := os.Stat(filepath.Join(cwd, "peer-read-only-test.txt")); !os.IsNotExist(err) {
		t.Fatal("read-only violation", err)
	}
	check := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for id, pid := range processes {
			idle := c.sessions[id].idle
			if idle == nil || idle.process.Cmd.Process.Pid != pid {
				t.Fatalf("process changed for %s", id)
			}
		}
	}
	check()
	t.Log("checking resident idle interval")
	select {
	case <-time.After(sessionIdleTimeout + time.Second):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check()
	run(false, "Reply exactly READY. Do not use any tools.")
	check()
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.sessions[selected]
	if s.idle.connection.restoreMode != "" || s.idle.connection.permissionMode != s.BasePermissionMode {
		t.Fatal("native mode not restored")
	}
	t.Log("mode restored", s.idle.connection.permissionMode)
}

package claude

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/delegation"
)

func TestLiveClaudeDelegationRegistration(t *testing.T) {
	if os.Getenv("SASA_LIVE_DELEGATION") != "1" {
		t.Skip("requires the installed Claude Code CLI")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	server, err := delegation.Listen(func(context.Context, int, string, json.RawMessage) (any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	executable, err := ResolveExecutable()
	if err != nil {
		t.Fatal(err)
	}
	client, err := New(executable, t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	thread, err := client.StartThread(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	session := client.sessions[thread.Thread.ID]
	launch := server.Launch(1)
	launch.Delegated, launch.ReadOnly = true, true
	run, _, err := client.spawn(agent.WithThreadLaunch(ctx, launch), session, agent.TurnIdentity{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer run.stopProcess()
	var result struct {
		Servers []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"mcpServers"`
	}
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for {
		raw, err := run.control(ctx, map[string]any{"subtype": "mcp_status"})
		if err != nil || json.Unmarshal(raw, &result) != nil || len(result.Servers) != 1 || result.Servers[0].Name != "sasa" {
			t.Fatalf("Sasa MCP connection: %+v %v", result, err)
		}
		if result.Servers[0].Status == "connected" {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("Sasa MCP did not connect: %+v", result)
		}
	}
	child, _, err := client.spawn(agent.WithThreadLaunch(ctx, agent.ThreadLaunch{Delegated: true, ReadOnly: true}), session, agent.TurnIdentity{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	child.stopProcess()
}

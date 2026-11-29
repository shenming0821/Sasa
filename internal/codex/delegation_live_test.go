package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/delegation"
)

func TestLiveCodexDelegatedTerminalsStop(t *testing.T) {
	if os.Getenv("SASA_LIVE_DELEGATION_MODELS") != "1" {
		t.Skip("requires local Codex credentials and a model call")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	dir := t.TempDir()
	client, err := Start(ctx, "codex", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	thread, err := client.StartThread(agent.WithThreadLaunch(ctx, agent.ThreadLaunch{Delegated: true}), dir)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := client.Send(ctx, thread.Thread.ID, "For an interruption test, run exactly `printf '%s' \"$$\" > pid; exec sleep 60` using exec_command with yield_time_ms=1000. Then wait on the running command using write_stdin. Do not start another command. The test will interrupt this turn.")
	if err != nil {
		t.Fatal(err)
	}
	params := map[string]string{"threadId": thread.Thread.ID}
	var pid int
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for pid == 0 {
		var page struct{ Data []json.RawMessage }
		if err := client.Call(ctx, "thread/backgroundTerminals/list", params, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Data) > 0 {
			raw, err := os.ReadFile(filepath.Join(dir, "pid"))
			if err == nil {
				pid, _ = strconv.Atoi(string(raw))
			}
		}
		select {
		case <-client.Events():
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("sleep never appeared in the tool's terminal list", ctx.Err())
		}
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("fixture sleep must be alive before interruption: %v", err)
	}
	observe := func(stage string) {
		t.Helper()
		var page struct {
			Data []struct{ ProcessID string }
		}
		if err := client.Call(ctx, "thread/backgroundTerminals/list", params, &page); err != nil {
			t.Fatal(err)
		}
		status, _ := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "pid=,ppid=,pgid=,stat=,comm=").Output()
		t.Logf("%s: terminals=%+v process=%s", stage, page.Data, status)
	}
	observe("before interruption")
	if err := client.Interrupt(ctx, thread.Thread.ID, turn.ID); err != nil {
		t.Fatal(err)
	}
interrupted:
	for {
		select {
		case event := <-client.Events():
			var completed struct{ Turn agent.Turn }
			if event.Method == "turn/completed" && json.Unmarshal(event.Params, &completed) == nil &&
				completed.Turn.ID == turn.ID && completed.Turn.Status == "interrupted" {
				break interrupted
			}
		case <-ctx.Done():
			t.Fatal("native turn did not report interruption", ctx.Err())
		}
	}
	observe("after interruption")
	if err := client.StopBackgroundTerminals(ctx, thread.Thread.ID); err != nil {
		t.Fatal(err)
	}
	observe("after cleanup")
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("sleep PID %d remains after cleanup: %v", pid, err)
	}
	t.Logf("native interruption confirmed and sleep PID %d exited", pid)
}

func TestLiveCodexDelegationRegistration(t *testing.T) {
	if os.Getenv("SASA_LIVE_DELEGATION") != "1" {
		t.Skip("requires the installed Codex App Server")
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	dir := t.TempDir()
	server, err := delegation.Listen(func(context.Context, int, string, json.RawMessage) (any, error) { return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, err := Start(ctx, "codex", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	launch := server.Launch(1)
	root, err := client.StartThread(agent.WithThreadLaunch(ctx, launch), dir)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Data []struct {
			Name  string                     `json:"name"`
			Tools map[string]json.RawMessage `json:"tools"`
		} `json:"data"`
	}
	err = client.Call(ctx, "mcpServerStatus/list", map[string]any{
		"threadId": root.Thread.ID, "serverName": "sasa", "detail": "toolsAndAuthOnly",
	}, &result)
	if err != nil || len(result.Data) != 1 || result.Data[0].Name != "sasa" || len(result.Data[0].Tools) != 4 {
		t.Fatalf("Sasa tool discovery: %+v %v", result, err)
	}
	for _, readOnly := range []bool{false, true} {
		_, err := client.StartThread(agent.WithThreadLaunch(ctx, agent.ThreadLaunch{Delegated: true, ReadOnly: readOnly}), dir)
		if err != nil {
			t.Fatalf("delegated thread read-only=%t: %v", readOnly, err)
		}
	}
}

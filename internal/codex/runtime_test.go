package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestSharedRuntimeReleasesLastIdleThreadAndContinuesOnNewProcess(t *testing.T) {
	dir := t.TempDir()
	fixture, err := filepath.Abs("testdata/p3_server.py")
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(dir, "codex")
	script := "#!/bin/sh\nexec /usr/bin/python3 " + strconv.Quote(fixture) + " --fixture-dir \"$PWD\" --track-loaded \"$@\"\n"
	if err := os.WriteFile(executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rt, err := StartRuntime(ctx, executable, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	events := rt.Events()
	client, err := rt.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rt.release(false)
	first, err := rt.StartThread(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := rt.StartThread(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first.Thread.ID, second.Thread.ID} {
		if released, err := rt.ReleaseIdleThread(ctx, id); err != nil || !released {
			t.Fatalf("release %s: %v, %v", id, released, err)
		}
		if id == first.Thread.ID {
			rt.gate <- struct{}{}
			rt.idleTimer.Stop()
			generation := rt.generation
			<-rt.gate
			rt.parkIfIdle(generation)
			info, err := rt.ReadThreadMeta(ctx, second.Thread.ID)
			if err != nil || info.Status.Type != "idle" {
				t.Fatalf("second thread was affected: %+v, %v", info, err)
			}
			select {
			case <-client.done:
				t.Fatal("shared process exited while a thread was loaded")
			default:
			}
		}
	}
	select {
	case <-client.done:
	case <-ctx.Done():
		t.Fatal("last thread unloaded but app-server did not exit")
	}
	if rt.Events() != events {
		t.Fatal("idle shutdown replaced the event stream")
	}
	if _, err := rt.ReloadSkills(ctx, dir); err != nil {
		t.Fatal(err)
	}
	rt.gate <- struct{}{}
	parked := rt.current == nil
	<-rt.gate
	if !parked {
		t.Fatal("background skill refresh woke the conversation process")
	}
	id := first.Thread.ID
	if err := os.WriteFile(filepath.Join(dir, id+".closing"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	resumed, err := rt.ResumeThread(ctx, id)
	if err != nil || resumed.ThreadMeta.ID != id || resumed.ThreadMeta.Status.Type != "idle" {
		t.Fatalf("resume after idle exit: %+v, %v", resumed, err)
	}
	turn, err := rt.Send(ctx, id, "continue on the original thread")
	if err != nil || turn.ID == "" {
		t.Fatalf("continue after resume: %+v, %v", turn, err)
	}
	for {
		select {
		case event, ok := <-events:
			if !ok || event.Method == "sasa/disconnected" {
				t.Fatalf("intentional idle exit reached event consumer: %+v", event)
			}
			if event.Method == "turn/started" {
				var owner struct {
					ThreadID string `json:"threadId"`
				}
				if err := json.Unmarshal(event.Params, &owner); err != nil || owner.ThreadID != id {
					t.Fatalf("wrong thread after resume: %+v", event)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal("reopened transport did not deliver turn events")
		}
	}
}

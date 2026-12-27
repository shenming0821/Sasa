package ui

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/storage"
)

func savingApp(t *testing.T) *App {
	t.Helper()
	store, err := storage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	application := New(stubBackend{}, "test", "/tmp", nil)
	application.store = store
	application.dispatch = func(job func()) { job() }
	application.projectsRefreshed = time.Now()
	if err := application.persist(); err != nil {
		t.Fatal(err)
	}
	return application
}

func TestMaintenanceCoalescesUpdatesAndSavesLatestDraft(t *testing.T) {
	application := savingApp(t)
	original := bytes.Clone(application.lastSaved)
	application.update(func() { application.State.Draft = "first" })
	due := application.saveDue
	for range 100 {
		application.update(func() { application.State.Draft = "latest" })
	}
	if !bytes.Equal(original, application.lastSaved) || application.saveDue != due {
		t.Fatal("stream updates saved synchronously or postponed the deadline")
	}
	application.maintain(due.Add(-time.Millisecond))
	if !bytes.Equal(original, application.lastSaved) {
		t.Fatal("save ran before its deadline")
	}
	application.maintain(due)
	snapshot, err := application.store.Load()
	if err != nil || snapshot.Sessions[0].Draft != "latest" || application.savePending {
		t.Fatalf("deferred save did not persist latest input: %+v %v", snapshot, err)
	}
	if delay := application.maintenanceDelay(due); delay != 30*time.Second {
		t.Fatalf("idle maintenance still polls frequently: %s", delay)
	}
}

func TestMaintenanceSavesTerminalImmediatelyAndKeepsFailuresRetryable(t *testing.T) {
	application := savingApp(t)
	application.State.ThreadID = "thread"
	application.State.Begin("task")
	application.State.TurnID = "turn"
	if err := application.persist(); err != nil {
		t.Fatal(err)
	}
	application.State.Draft = "next input"
	application.applyBatch([]agent.Event{{Method: "turn/completed", Params: json.RawMessage(`{"threadId":"thread","turn":{"id":"turn","status":"completed"}}`)}})
	snapshot, err := application.store.Load()
	if err != nil || snapshot.Sessions[0].Active || snapshot.Sessions[0].Draft != "next input" {
		t.Fatalf("terminal state was deferred: %+v %v", snapshot, err)
	}
	application.store.Close()
	application.update(func() { application.State.Draft = "unsaved" })
	application.maintain(application.saveDue)
	if application.storageError == "" || !application.savePending || application.saveDue.IsZero() {
		t.Fatal("save failure lost its error or retry deadline")
	}
}

func TestMaintenanceKeepsExitAndEditorChecksResponsive(t *testing.T) {
	application := New(nil, "test", "/tmp", nil)
	now := time.Now()
	application.fileExitRequested = true
	if delay := application.maintenanceDelay(now); delay != 250*time.Millisecond {
		t.Fatalf("exit delayed: %s", delay)
	}
	application.fileExitRequested = false
	application.savePending, application.saveDue = true, now.Add(200*time.Millisecond)
	if delay := application.maintenanceDelay(now); delay != 200*time.Millisecond {
		t.Fatalf("pending draft save delayed: %s", delay)
	}
}

func TestScrollDefersViewCheckpointButNotAppUpdates(t *testing.T) {
	a := savingApp(t)
	a.scheduleSnapshot(true)
	due := a.saveDue
	a.scrollSaveAfter = due.Add(200 * time.Millisecond)
	if delay := a.maintain(due); delay != 200*time.Millisecond || !a.savePending {
		t.Fatal("view checkpoint interrupted scrolling", delay)
	}
	a.scrollSaveAfter = due.Add(time.Minute)
	if got := a.snapshotDeadline(); got != due.Add(4*time.Second) {
		t.Fatal("scrolling postponed the checkpoint indefinitely", got)
	}
	a.update(func() { a.State.Draft = "draft during scroll" })
	a.maintain(due)
	saved, err := a.store.Load()
	if err != nil || saved.Sessions[0].Draft != "draft during scroll" || a.savePending {
		t.Fatal("app update missed its original deadline", err)
	}
}

func TestSessionDeltaCapturesMessageEditsAndSkipsUnchangedHistory(t *testing.T) {
	a := savingApp(t)
	first := a.session
	message := &app.Message{Role: "user", TurnID: "turn", AgentSource: true, Text: "hello", Timing: &app.TurnTiming{Started: time.Now()}}
	first.State.Messages = []*app.Message{message}
	a.newSession("/second")
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	if len(a.buildSnapshot(true).Sessions) != 0 || len(a.snapshot().Sessions) != 2 {
		t.Fatal("unchanged sessions must only appear in a full snapshot")
	}
	old := a.savedSessions[first.id]
	if old.PeerTurns["turn"] != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Fatal("peer digest changed format")
	}
	message.Text = "edited"
	message.Timing.Finished = time.Now()
	delta := a.buildSnapshot(true).Sessions
	if len(delta) != 1 || delta[0].ID != first.id || delta[0].PeerTurns["turn"] == old.PeerTurns["turn"] ||
		delta[0].TurnTimings["turn"] != *message.Timing || !old.TurnTimings["turn"].Finished.IsZero() {
		t.Fatal("in-place edits leaked into the checkpoint or were skipped")
	}
}

func TestSessionDeltaRetriesAfterFailureAndSeesInPlaceEdits(t *testing.T) {
	a := savingApp(t)
	first := a.session
	first.State.ThreadID = "one"
	a.newSession("/second")
	a.State.ThreadID = "two"
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	original := a.savedSessions[first.id]
	first.saved.Expanded["group"] = true
	a.State.ThreadID = "one"
	if err := a.persist(); err == nil || original != a.savedSessions[first.id] || original.Expanded["group"] {
		t.Fatal("failed transaction advanced the session cache")
	}
	a.State.ThreadID = "two"
	if err := a.persist(); err != nil {
		t.Fatal(err)
	}
	saved, err := a.store.Load()
	if err != nil || len(saved.Sessions) != 2 || !saved.Sessions[0].Expanded["group"] || saved.Sessions[1].ThreadID != "two" {
		t.Fatal("retry lost the edited session or its unchanged neighbor", err)
	}
}

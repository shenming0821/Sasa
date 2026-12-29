package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shenming0821/Sasa/internal/agent"
)

func TestLiveBackgroundOutputReadsOnlyTheMatchingTaskLog(t *testing.T) {
	temp := t.TempDir()
	alias := filepath.Join(t.TempDir(), "temporary")
	if err := os.Symlink(temp, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", alias)
	const sessionID, taskID = "session", "task"
	directory := filepath.Join(alias, fmt.Sprintf("claude-%d", os.Getuid()), "workspace.output.fixture", sessionID, "tasks")
	path := filepath.Join(directory, taskID+".output")
	receipt := "Command running in background with ID: " + taskID + ". Output is being written to: " + path + ". You will be notified when it completes."
	client := &Client{}
	if output, truncated, recognized, ok := client.ReadLiveBackgroundOutput(receipt, sessionID, taskID); output != "" || truncated || !recognized || !ok {
		t.Fatalf("missing log was not recognized as an awaiting task: %q, %v, %v, %v", output, truncated, recognized, ok)
	}
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", agent.MaxToolOutputBytes)+"\nlatest line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, resolved} {
		if output, ok := readBackgroundOutput(name, sessionID, taskID); !ok || !strings.HasPrefix(output, "xxx") {
			t.Fatalf("could not read completed log %s", name)
		}
	}
	if output, truncated, recognized, ok := client.ReadLiveBackgroundOutput(receipt, sessionID, taskID); !recognized || !ok || !truncated || !strings.HasSuffix(output, "\nlatest line\n") ||
		len(output) > agent.MaxToolOutputBytes {
		t.Fatalf("live log did not return bounded recent output: %d bytes, truncated=%v, recognized=%v, ok=%v", len(output), truncated, recognized, ok)
	}
	if output, truncated, recognized, _ := client.ReadLiveBackgroundOutput(receipt, "other-session", taskID); output != "" || truncated || recognized {
		t.Fatal("read a log belonging to another session", output, truncated, recognized)
	}
	if output, _, recognized, _ := client.ReadLiveBackgroundOutput(receipt, sessionID, "other-task"); output != "" || recognized {
		t.Fatal("recognized a receipt belonging to another task")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(directory, "missing-target"), path); err != nil {
		t.Fatal(err)
	}
	if output, truncated, recognized, ok := client.ReadLiveBackgroundOutput(receipt, sessionID, taskID); output != "" || truncated || recognized || ok {
		t.Fatal("unreadable live log was treated as empty output", output, truncated, recognized, ok)
	}
}

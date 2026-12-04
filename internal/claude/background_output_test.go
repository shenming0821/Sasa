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
	temp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", temp)
	const sessionID, taskID = "session", "task"
	directory := filepath.Join(temp, fmt.Sprintf("claude-%d", os.Getuid()), "workspace.output.fixture", sessionID, "tasks")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, taskID+".output")
	receipt := "Command running in background with ID: " + taskID + ". Output is being written to: " + path + ". You will be notified when it completes."
	client := &Client{}
	if output, recognized := client.ReadLiveBackgroundOutput(receipt, sessionID, taskID); output != "" || !recognized {
		t.Fatalf("missing log was not recognized as an awaiting task: %q, %v", output, recognized)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("x", agent.MaxToolOutputBytes)+"\nlatest line\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if output, recognized := client.ReadLiveBackgroundOutput(receipt, sessionID, taskID); !recognized || !strings.HasSuffix(output, "\nlatest line\n") ||
		len(output) > agent.MaxToolOutputBytes {
		t.Fatalf("live log did not return bounded recent output: %d bytes, recognized=%v", len(output), recognized)
	}
	if output, _ := client.ReadLiveBackgroundOutput(receipt, "other-session", taskID); output != "" {
		t.Fatal("read a log belonging to another session")
	}
	if output, recognized := client.ReadLiveBackgroundOutput(receipt, sessionID, "other-task"); output != "" || recognized {
		t.Fatal("recognized a receipt belonging to another task")
	}
}

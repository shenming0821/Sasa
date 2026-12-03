package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCrashLog(t *testing.T) {
	const panicMessage = "crash log test panic"
	if mode := os.Getenv("SASA_TEST_CRASH_MODE"); mode != "" {
		_ = runWithCrashLog(os.Getenv("SASA_TEST_CRASH_DIR"), "test-build-id", func() error {
			switch mode {
			case "main":
				panic(panicMessage)
			case "worker":
				go func() { panic(panicMessage) }()
				select {}
			}
			return nil
		})
		return
	}
	for _, mode := range []string{"clean", "main", "worker"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrashLog$")
			cmd.Env = append(os.Environ(), "SASA_TEST_CRASH_MODE="+mode, "SASA_TEST_CRASH_DIR="+dir, "GOTRACEBACK=single")
			output, err := cmd.CombinedOutput()
			logs, readErr := os.ReadDir(filepath.Join(dir, "crashes"))
			if readErr != nil {
				t.Fatalf("read crash directory: %v\n%s", readErr, output)
			}
			if mode == "clean" {
				if err != nil || len(logs) != 0 {
					t.Fatalf("clean exit: err=%v, logs=%v\n%s", err, logs, output)
				}
				return
			}
			if err == nil || len(logs) != 1 || !strings.Contains(string(output), panicMessage) {
				t.Fatalf("crash exit: err=%v, logs=%v\n%s", err, logs, output)
			}
			path := filepath.Join(dir, "crashes", logs[0].Name())
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, expected := range []string{"Sasa build test-build-id", "panic: " + panicMessage, "crash_test.go:"} {
				if !strings.Contains(string(data), expected) {
					t.Fatalf("missing %q in crash log:\n%s", expected, data)
				}
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0600 {
				t.Fatalf("crash log mode = %o, want 600", info.Mode().Perm())
			}
		})
	}
}

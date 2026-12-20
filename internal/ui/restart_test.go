package ui

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/release"
	"github.com/shenming0821/Sasa/internal/storage"
)

func TestRestartButtonTargetsInstalledBuildAfterBundleReplacement(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Launch Services is macOS only")
	}
	root := t.TempDir()
	bundle := filepath.Join(root, "Sasa.app")
	executable := filepath.Join(bundle, "Contents", "MacOS", "Sasa")
	writeBundle := func(build, channel string) {
		t.Helper()
		resources := filepath.Join(bundle, "Contents", "Resources")
		for _, dir := range []string{resources, filepath.Dir(executable)} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		body, err := json.Marshal(release.Info{BuildID: build, Channel: channel})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(resources, "release.json"), body, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(executable, []byte(build), 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeBundle("running-build", "stable")
	a := New(stubBackend{}, "test", root, nil)
	a.SetRelease(release.Info{Channel: "stable", BuildID: "running-build"}, nil)
	a.restartExecutable = executable
	now := time.Now()
	a.checkRestartBuild(now)
	tester := native.NewTester(a.view, 1000, 760)
	if _, ok := tester.Find("重启 Sasa"); !ok {
		t.Fatal("regular restart button missing")
	}
	backup := filepath.Join(root, "previous.app")
	if err := os.Rename(bundle, backup); err != nil {
		t.Fatal(err)
	}
	if _, err := a.replacementCommand(); err == nil {
		t.Fatal("restart accepted while the app was absent")
	}
	writeBundle("installed-build", "stable")
	a.checkRestartBuild(now.Add(installedBuildCheckInterval))
	tester.Frame()
	if _, ok := tester.Find("重启到新版本"); !ok || a.restartBuild != "installed-build" {
		t.Fatal("sidebar did not detect the installed build")
	}
	command, err := a.replacementCommand()
	if err != nil {
		t.Fatal(err)
	}
	if script := command.Args[2]; !strings.Contains(script, "'-a' "+shellQuote(bundle)) || strings.Contains(script, backup) {
		t.Fatalf("restart targeted the wrong bundle: %q", script)
	}
	a.installedRelease.BuildID = "installed-build"
	a.checkRestartBuild(now.Add(2 * installedBuildCheckInterval))
	tester.Frame()
	if _, ok := tester.Find("重启 Sasa"); !ok || a.restartBuild != "" {
		t.Fatal("restart still indicated a different build after startup")
	}
	writeBundle("preview-build", "preview")
	if _, err := a.replacementCommand(); err == nil {
		t.Fatal("stable restart accepted a Preview bundle")
	}
}

func TestRestartUsesLaunchServicesAndPreservesChannelEnvironment(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("Launch Services is macOS only")
	}
	t.Setenv("PATH", "/usr/bin:/custom/bin")
	t.Setenv("CODEX_HOME", "/data/Sasa Preview/codex")
	t.Setenv("CLAUDE_CONFIG_DIR", "/data/Sasa Preview/claude")
	store, err := storage.Open(filepath.Join(t.TempDir(), "Sasa Preview"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	app := New(nil, "test", "/project with spaces", nil)
	if err := app.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	app.closeSession(app.session)
	for _, application := range []string{"/Applications/Sasa.app", "/build/Sasa Preview.app"} {
		actual, err := app.replacementArguments(filepath.Join(application, "Contents/MacOS/Sasa"))
		expected := []string{"/usr/bin/open", "-n", "-a", application,
			"--env", "PATH=/usr/bin:/custom/bin", "--env", "CODEX_HOME=/data/Sasa Preview/codex",
			"--env", "CLAUDE_CONFIG_DIR=/data/Sasa Preview/claude", "--args"}
		expected = append(expected, "-data-dir", store.Directory())
		if err != nil || !reflect.DeepEqual(actual, expected) {
			t.Fatalf("launch=%q err=%v", actual, err)
		}
	}
	if _, err := app.replacementArguments("/tmp/Sasa"); err == nil {
		t.Fatal("non-bundle executable bypassed Launch Services")
	}
}

func TestRestartWaitsForOldProcessExitAndKeepsArgumentsLiteral(t *testing.T) {
	parent := exec.Command("/bin/sh", "-c", "read request")
	input, err := parent.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { input.Close(); parent.Process.Kill(); parent.Wait() })
	output := filepath.Join(t.TempDir(), "launch result")
	values := []string{"/data/space and 中文", "literal $(exit 7); *"}
	launch := []string{"/bin/sh", "-c", `output=$1; shift; printf '%s\n' "$@" > "$output"`, "launcher", output}
	command := waitForExitCommand(parent.Process.Pid, append(launch, values...))
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { command.Process.Kill(); command.Wait() })
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("replacement launched while the old process still held its data lock")
	}
	input.Close()
	parent.Wait()
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacement did not launch after parent exit")
	}
	actual, err := os.ReadFile(output)
	if err != nil || string(actual) != strings.Join(values, "\n")+"\n" {
		t.Fatalf("arguments changed: %q, %v", actual, err)
	}
}

func TestRestartLaunchesOnlyAfterConfirmedQuit(t *testing.T) {
	application := New(stubBackend{}, "test", "/workspace", nil)
	quitRequested, launches := false, 0
	application.quitApp = func() { quitRequested = true }
	failure := errors.New("launch failed")
	application.requestRestart(func() error { launches++; return failure })
	if !quitRequested || !application.restarting || launches != 0 {
		t.Fatal("restart bypassed the normal quit path")
	}
	if err := application.finishRestart(); err != nil || launches != 0 {
		t.Fatal("unconfirmed quit launched replacement")
	}
	application.quitting = true
	if err := application.finishRestart(); !errors.Is(err, failure) || launches != 1 {
		t.Fatal("launch failure was lost", err, launches)
	}
	if err := application.finishRestart(); err != nil || launches != 1 {
		t.Fatal("replacement launched twice")
	}
}

func TestRestartReportsStartupExecutableError(t *testing.T) {
	application := New(stubBackend{}, "test", "/workspace", nil)
	failure := errors.New("executable unavailable")
	application.restartPathErr = failure
	if _, err := application.replacementCommand(); err == nil || !strings.Contains(err.Error(), failure.Error()) {
		t.Fatalf("startup executable error was lost: %v", err)
	}
}

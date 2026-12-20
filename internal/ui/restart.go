package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"github.com/shenming0821/Sasa/internal/release"
)

const installedBuildCheckInterval = 5 * time.Second

func (a *App) restartApp() {
	if a.restarting || a.quitting || a.quitDialog || a.quitStopping {
		return
	}
	command, err := a.replacementCommand()
	if err != nil {
		a.quitDialog = true
		go func() {
			_, _ = a.quitPrompt(mygo.MessageOptions{Parent: a.win, Type: mygo.MessageWarning,
				Title: "无法重启 Sasa", Message: err.Error(), Buttons: []string{"好"}})
			a.update(func() { a.quitDialog = false })
		}()
		return
	}
	a.requestRestart(func() error {
		if err := command.Start(); err != nil {
			return err
		}
		return command.Process.Release()
	})
}

func (a *App) checkRestartBuild(now time.Time) {
	if a.installedRelease.Channel != "stable" || runtime.GOOS != "darwin" ||
		now.Sub(a.restartCheckedAt) < installedBuildCheckInterval {
		return
	}
	a.restartCheckedAt = now
	info, err := a.restartBundleInfo()
	if err != nil {
		return
	}
	build := info.BuildID
	if build == a.installedRelease.BuildID {
		build = ""
	}
	if build != a.restartBuild {
		a.restartBuild = build
		if a.win != nil {
			a.win.Invalidate()
		}
	}
}

func (a *App) restartBundleInfo() (release.Info, error) {
	bundle := filepath.Dir(filepath.Dir(filepath.Dir(a.restartExecutable)))
	info, err := release.ReadBundleInfo(bundle)
	if err != nil {
		return release.Info{}, err
	}
	if info.Channel != a.installedRelease.Channel || info.BuildID == "" {
		return release.Info{}, fmt.Errorf("已安装的应用渠道或构建 ID 无效")
	}
	return info, nil
}

func (a *App) requestRestart(launch func() error) {
	a.restarting, a.restartLaunch = true, launch
	a.quitApp()
}

func (a *App) cancelRestart() {
	a.restarting, a.restartLaunch = false, nil
}

func (a *App) finishRestart() error {
	if !a.restarting || !a.quitting || a.restartLaunch == nil {
		return nil
	}
	launch := a.restartLaunch
	a.cancelRestart()
	return launch()
}

func launchExecutable() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	return executable, nil
}

func (a *App) replacementCommand() (*exec.Cmd, error) {
	// An install can move the running bundle to a backup. The launch path
	// from startup still points to the installed copy for this channel.
	executable := a.restartExecutable
	if executable == "" {
		if a.restartPathErr != nil {
			return nil, fmt.Errorf("启动时获取应用路径失败：%w", a.restartPathErr)
		}
		return nil, fmt.Errorf("未取得启动时的应用路径")
	}
	if _, err := os.Stat(executable); err != nil {
		return nil, fmt.Errorf("无法读取已安装的应用：%w", err)
	}
	launch, err := a.replacementArguments(executable)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS == "darwin" {
		if _, err := a.restartBundleInfo(); err != nil {
			return nil, fmt.Errorf("无法确认已安装的版本：%w", err)
		}
	}
	command := waitForExitCommand(os.Getpid(), launch)
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	return command, nil
}

func (a *App) replacementArguments(executable string) ([]string, error) {
	var arguments []string
	if a.store != nil {
		arguments = append(arguments, "-data-dir", a.store.Directory())
	}
	if runtime.GOOS != "darwin" {
		return append([]string{executable}, arguments...), nil
	}
	contents := filepath.Dir(filepath.Dir(executable))
	application := filepath.Dir(contents)
	if filepath.Base(filepath.Dir(executable)) != "MacOS" || filepath.Base(contents) != "Contents" || filepath.Ext(application) != ".app" {
		return nil, fmt.Errorf("请从 Sasa 应用包启动后重启")
	}
	launch := []string{"/usr/bin/open", "-n", "-a", application}
	for _, name := range []string{"PATH", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		if value, exists := os.LookupEnv(name); exists {
			launch = append(launch, "--env", name+"="+value)
		}
	}
	return append(append(launch, "--args"), arguments...), nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}

func waitForExitCommand(parentPID int, launch []string) *exec.Cmd {
	quoted := make([]string, len(launch))
	for i, arg := range launch {
		quoted[i] = shellQuote(arg)
	}
	script := `parent_pid=` + strconv.Itoa(parentPID) + `
attempts=0
while /bin/kill -0 "$parent_pid" 2>/dev/null; do
    attempts=$((attempts + 1))
    if [ "$attempts" -ge 300 ]; then exit 1; fi
    /bin/sleep 0.1
done
exec ` + strings.Join(quoted, " ")
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

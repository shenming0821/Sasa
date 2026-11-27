package ui

import (
	"context"
	"runtime"
	"sync"
	"time"

	"github.com/egoist/mygo"
	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/release"
)

type publicUpdateState struct {
	installedRelease release.Info
	updateContext    context.Context
	cancelUpdate     context.CancelFunc
	updateWorkers    sync.WaitGroup
	nextUpdateCheck  time.Time
	publicVersion    *release.PublicUpdate
	updateBusy       bool
	updateReady      bool
	updateMessage    string
}

func (a *App) publicUpdatesEnabled() bool {
	return runtime.GOOS == "darwin" && a.installedRelease.Channel == "stable" && a.installedRelease.UpdateFeed != ""
}

func (a *App) checkPublicUpdate(manual bool) {
	if !a.publicUpdatesEnabled() {
		return
	}
	if manual {
		if a.updateReady {
			a.updateMessage = "新版已就绪，下次启动生效"
		} else if !a.updateBusy || a.updateMessage == "" {
			a.updateMessage = "正在检查更新…"
		}
		a.win.Invalidate()
	}
	if a.updateBusy || a.updateReady {
		return
	}
	a.nextUpdateCheck = time.Now().Add(24 * time.Hour)
	a.updateBusy = true
	a.updateWorkers.Go(func() {
		version, err := release.CheckPublicUpdate(a.updateContext, a.installedRelease)
		mygo.RunOnMain(func() {
			if a.updateContext.Err() != nil {
				return
			}
			a.updateBusy = false
			report := manual || a.updateMessage == "正在检查更新…"
			a.publicVersion = version
			switch {
			case err != nil:
				a.nextUpdateCheck = time.Now().Add(time.Hour)
				if report {
					a.updateMessage = "检查更新失败：" + err.Error()
				} else {
					a.updateMessage = ""
				}
			case version != nil:
				a.updateMessage = "有新版本 " + version.BuildID
			case report:
				a.updateMessage = "当前已是最新公开版本或更新的本地构建"
			default:
				a.updateMessage = ""
			}
			a.win.Invalidate()
		})
	})
}

func (a *App) downloadPublicUpdate() {
	update := *a.publicVersion
	a.updateBusy = true
	a.updateMessage = "正在下载并校验更新…"
	a.updateWorkers.Go(func() {
		err := release.InstallPublicUpdate(a.updateContext, a.installedRelease, update)
		mygo.RunOnMain(func() {
			if a.updateContext.Err() != nil {
				return
			}
			a.updateBusy = false
			if err != nil {
				a.updateMessage = "更新失败：" + err.Error()
			} else {
				a.updateReady = true
				a.publicVersion = nil
				a.updateMessage = "新版已就绪，下次启动生效"
			}
			a.win.Invalidate()
		})
	})
}

func (a *App) publicUpdateNotice(c *native.Context) {
	if a.updateMessage == "" {
		return
	}
	native.Row(c.Key("public-update")).Absolute().Bottom(20).Left(20).Right(20).Gap(8).Padding(12).
		Background(c.Theme().Surface).Border(1, c.Theme().Border).Radius(8).Children(func() {
		native.Text(c, a.updateMessage).FontSize(12).Grow(1).MinWidth(0)
		if a.updateBusy {
			return
		}
		if a.updateReady && actionButton(c, "现在重启").Clicked() {
			a.restartApp()
		}
		if a.publicVersion != nil && actionButton(c, "下载更新").Clicked() {
			a.downloadPublicUpdate()
		}
		if quietButton(c, "关闭更新提示").Clicked() {
			a.updateMessage = ""
		}
	})
}

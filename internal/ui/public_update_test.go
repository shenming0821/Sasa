package ui

import (
	"runtime"
	"testing"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/release"
)

func TestPublicUpdateMenuVisibility(t *testing.T) {
	const feed = "https://github.com/shenming0821/Sasa/releases/latest/download"
	for _, test := range []struct {
		info   release.Info
		hidden bool
	}{
		{release.Info{Channel: "preview", UpdateFeed: feed}, true},
		{release.Info{Channel: "stable"}, true},
		{release.Info{Channel: "stable", UpdateFeed: feed}, runtime.GOOS != "darwin"},
	} {
		app := &App{}
		app.SetRelease(test.info, nil)
		found := false
		for _, item := range app.applicationMenu().Items()[0].Submenu {
			if item.Label != "检查更新…" {
				continue
			}
			found = true
			if item.Hidden != test.hidden {
				t.Fatalf("channel %q, feed %q: update menu hidden = %v", test.info.Channel, test.info.UpdateFeed, item.Hidden)
			}
			break
		}
		if !found {
			t.Fatal("update menu item missing")
		}
	}
}

func TestPublicUpdateNoticeAllowsDeferringRestart(t *testing.T) {
	app := &App{}
	app.updateReady = true
	app.updateMessage = "新版已就绪，下次启动生效"
	tester := native.NewTester(app.publicUpdateNotice, 1000, 760)
	if _, found := tester.Find("现在重启"); !found {
		t.Fatal("restart button missing")
	}
	if err := tester.Click("关闭更新提示"); err != nil {
		t.Fatal(err)
	}
	if !app.updateReady || app.updateMessage != "" || app.restarting {
		t.Fatal("dismissing the notice must preserve the installed update without restarting")
	}
}

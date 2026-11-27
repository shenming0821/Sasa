package release

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func InstallPublicUpdate(ctx context.Context, installed Info, update PublicUpdate) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	app := filepath.Dir(filepath.Dir(filepath.Dir(executable)))
	if filepath.Base(app) != "Sasa.app" || installed.Channel != "stable" {
		return errors.New("请从已安装的 Sasa.app 更新")
	}
	return downloadAndInstall(ctx, app, installed, update)
}

func downloadAndInstall(ctx context.Context, app string, installed Info, update PublicUpdate) error {
	work, err := os.MkdirTemp(filepath.Dir(app), ".sasa-update-")
	if err != nil {
		return fmt.Errorf("需要对应用所在目录有写权限：%w", err)
	}
	defer os.RemoveAll(work)
	name := "Sasa-" + architecture() + "-" + update.BuildID + ".dmg"
	image := filepath.Join(work, "update.dmg")
	file, err := os.Create(image)
	if err != nil {
		return err
	}
	hash := sha256.New()
	err = fetchUpdate(ctx, publicUpdateDownloadBase(installed.UpdateFeed, update.BuildID)+"/"+name, io.MultiWriter(file, hash), 512<<20)
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", hash.Sum(nil)) != update.SHA256 {
		return errors.New("更新包摘要校验失败")
	}
	return installImage(ctx, app, work, image, installed, update)
}

func installImage(ctx context.Context, app, work, image string, installed Info, update PublicUpdate) error {
	run := func(tool string, args ...string) error {
		output, err := exec.CommandContext(ctx, tool, args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%s: %w %s", filepath.Base(tool), err, strings.TrimSpace(string(output)))
		}
		return nil
	}
	releases := filepath.Join(filepath.Dir(app), ".Sasa-releases")
	if err := os.MkdirAll(releases, 0700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(releases, "release.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.New("另一个安装正在进行")
	}
	read := func(bundle string) (Info, error) {
		var info Info
		body, err := os.ReadFile(filepath.Join(bundle, "Contents/Resources/release.json"))
		if err == nil {
			err = json.Unmarshal(body, &info)
		}
		return info, err
	}
	current, err := read(app)
	if err != nil || current != installed {
		return errors.New("磁盘上的版本已改变，请重新启动 Sasa")
	}
	prefix := filepath.Join(work, "cert")
	if err := run("/usr/bin/codesign", "-d", "--extract-certificates="+prefix, app); err != nil {
		return err
	}
	certificate, err := os.ReadFile(prefix + "0")
	if err != nil {
		return errors.New("当前应用缺少更新签名证书")
	}
	signer := fmt.Sprintf(`certificate leaf = H"%x"`, sha1.Sum(certificate))
	if err := run("/usr/bin/codesign", "--verify", "-R", "="+signer, image); err != nil {
		return err
	}
	mount := filepath.Join(work, "volume")
	if err := run("/usr/bin/hdiutil", "attach", "-readonly", "-nobrowse", "-noautoopen", "-mountpoint", mount, image); err != nil {
		return err
	}
	defer exec.Command("/usr/bin/hdiutil", "detach", "-force", mount).Run()
	stage := filepath.Join(work, "Sasa.app")
	if err := run("/usr/bin/ditto", filepath.Join(mount, "Sasa.app"), stage); err != nil {
		return err
	}
	if err := run("/usr/bin/codesign", "--verify", "--deep", "--strict", "-R", `=identifier "com.shenming.sasa" and `+signer, stage); err != nil {
		return err
	}
	next, err := read(stage)
	if err != nil || next.Channel != "stable" || next.BuildID != update.BuildID || next.UpdateFeed != installed.UpdateFeed {
		return errors.New("更新包与公开版本不一致")
	}
	if err := run("/usr/bin/lipo", "-verify_arch", architecture(), filepath.Join(stage, "Contents/MacOS/Sasa")); err != nil {
		return err
	}
	return unix.RenamexNp(stage, app, unix.RENAME_SWAP)
}

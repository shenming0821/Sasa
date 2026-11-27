package release

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type PublicUpdate struct {
	BuildID string `json:"buildID"`
	SHA256  string `json:"sha256"`
}

var buildPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[a-f0-9]{10}-[a-f0-9]{6}$`)

const githubReleases = "https://github.com/shenming0821/Sasa/releases"
const githubUpdateFeed = githubReleases + "/latest/download"

var errUpdateNotFound = errors.New("更新文件不存在")

func publicUpdateDownloadBase(feed, buildID string) string {
	if feed == githubUpdateFeed {
		return githubReleases + "/download/sasa-" + buildID
	}
	return feed
}

func architecture() string {
	if runtime.GOARCH == "amd64" {
		return "x86_64"
	}
	return runtime.GOARCH
}

func fetchUpdate(ctx context.Context, address string, dst io.Writer, limit int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) >= 10 {
			return errors.New("更新源重定向无效")
		}
		return nil
	}}
	if req.URL.Scheme != "https" {
		return errors.New("更新源需要 HTTPS")
	}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return errUpdateNotFound
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("更新源返回 %s", response.Status)
	}
	size, err := io.Copy(dst, io.LimitReader(response.Body, limit+1))
	if size > limit {
		return errors.New("更新文件超出大小限制")
	}
	return err
}

func CheckPublicUpdate(ctx context.Context, installed Info) (*PublicUpdate, error) {
	var body strings.Builder
	address := installed.UpdateFeed + "/latest-" + architecture() + ".json"
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := fetchUpdate(ctx, address, &body, 4096); err != nil {
		if installed.UpdateFeed == githubUpdateFeed && errors.Is(err, errUpdateNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var update PublicUpdate
	if err := json.Unmarshal([]byte(body.String()), &update); err != nil {
		return nil, err
	}
	checksum, err := hex.DecodeString(update.SHA256)
	if err != nil || len(checksum) != sha256.Size || !buildPattern.MatchString(update.BuildID) || !buildPattern.MatchString(installed.BuildID) {
		return nil, errors.New("版本清单无效")
	}
	if update.BuildID[:16] <= installed.BuildID[:16] {
		return nil, nil
	}
	return &update, nil
}

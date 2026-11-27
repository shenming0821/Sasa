package release

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type updateTransport func(*http.Request) (*http.Response, error)

func (transport updateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestPublishedUpdate(t *testing.T) {
	signer := os.Getenv("SASA_TEST_UPDATE_SIGNER")
	if signer == "" {
		t.Skip("set SASA_TEST_UPDATE_SIGNER to exercise signed macOS publication and installation")
	}
	root := t.TempDir()
	site := filepath.Join(root, "site")
	const newBuild = "20260103T000000Z-bbbbbbbbbb-000003"
	latestPath := "/shenming0821/Sasa/releases/latest/download/latest-" + architecture() + ".json"
	updatePath := "/shenming0821/Sasa/releases/download/sasa-"
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if req.URL.Path == latestPath {
			http.ServeFile(writer, req, filepath.Join(site, "latest-"+architecture()+".json"))
			return
		}
		_, name := filepath.Split(req.URL.Path)
		build := strings.TrimSuffix(strings.TrimPrefix(name, "Sasa-"+architecture()+"-"), ".dmg")
		if req.URL.Path == updatePath+build+"/"+name && buildPattern.MatchString(build) {
			http.ServeFile(writer, req, filepath.Join(site, name))
			return
		}
		http.NotFound(writer, req)
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport
	http.DefaultTransport = updateTransport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "github.com" {
			return nil, fmt.Errorf("unexpected update host: %s", req.URL.Host)
		}
		local := req.Clone(req.Context())
		local.URL.Host = target.Host
		return server.Client().Transport.RoundTrip(local)
	})
	defer func() { http.DefaultTransport = transport }()

	clientBuild := "20260101T000000Z-aaaaaaaaaa-000001"
	if update, err := CheckPublicUpdate(context.Background(), Info{BuildID: clientBuild, UpdateFeed: githubUpdateFeed}); err != nil || update != nil {
		t.Fatalf("first public release missing: %v, %v", update, err)
	}

	fixture := `
import os, plistlib, shutil, sys
from pathlib import Path
sys.path.insert(0, '../../scripts')
from release import IDENTITY, EXECUTABLE, inventory, run, write_json
from publish_update import publish
root, feed, signer = Path(sys.argv[1]), sys.argv[2], sys.argv[3]
for name, build in zip(('client', 'author'), sys.argv[4:6]):
    app = root / name / 'Sasa.app'
    binary = app / EXECUTABLE
    binary.parent.mkdir(parents=True)
    run('cc', '-x', 'c', '-', '-o', binary, input=b'int main(void){return 0;}')
    (app / 'Contents/Info.plist').write_bytes(plistlib.dumps({'CFBundleExecutable':'Sasa', 'CFBundleIdentifier':'com.shenming.sasa', 'CFBundlePackageType':'APPL'}))
    identity = {'channel':'stable', 'buildID':build, 'updateFeed':feed}
    (app / IDENTITY).parent.mkdir()
    write_json(app / IDENTITY, identity)
    run('codesign', '--force', '--sign', signer, app)
    if name == 'author':
        releases = app.parent / '.Sasa-releases'
        (releases / 'transaction').mkdir(parents=True)
        write_json(releases / 'latest.json', {'transaction':'transaction'})
        write_json(releases / 'transaction/receipt.json', {'state':'installed', 'identity':identity, 'installedFiles':inventory(app)})
        publish(build, root / 'site', app)
`
	command := exec.Command("python3", "-B", "-c", fixture, root, githubUpdateFeed, signer, clientBuild, newBuild)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("publish fixture: %v\n%s", err, output)
	}
	app := filepath.Join(root, "client/Sasa.app")
	read := func() Info {
		body, err := os.ReadFile(filepath.Join(app, "Contents/Resources/release.json"))
		if err != nil {
			t.Fatal(err)
		}
		var info Info
		if err := json.Unmarshal(body, &info); err != nil {
			t.Fatal(err)
		}
		return info
	}
	installed := read()
	update, err := CheckPublicUpdate(context.Background(), installed)
	if err != nil || update == nil {
		t.Fatalf("check: %v, %v", update, err)
	}
	bad := *update
	bad.SHA256 = ""
	if err := downloadAndInstall(context.Background(), app, installed, bad); err == nil || read() != installed {
		t.Fatal("invalid digest must preserve installed application")
	}
	bad.BuildID = "20260104T000000Z-cccccccccc-000004"
	counterfeit := []byte("unsigned image")
	bad.SHA256 = fmt.Sprintf("%x", sha256.Sum256(counterfeit))
	if err := os.WriteFile(filepath.Join(site, "Sasa-"+architecture()+"-"+bad.BuildID+".dmg"), counterfeit, 0600); err != nil {
		t.Fatal(err)
	}
	if err := downloadAndInstall(context.Background(), app, installed, bad); err == nil || read() != installed {
		t.Fatal("unsigned image with matching digest must preserve installed application")
	}
	if err := downloadAndInstall(context.Background(), app, installed, *update); err != nil {
		t.Fatal(err)
	}
	if read().BuildID != update.BuildID {
		t.Fatal("published build was not installed")
	}
	if again, err := CheckPublicUpdate(context.Background(), read()); again != nil || err != nil {
		t.Fatalf("unexpected repeat update: %v, %v", again, err)
	}
	local := read()
	local.BuildID = "20260104T000000Z-cccccccccc-000004"
	if older, err := CheckPublicUpdate(context.Background(), local); older != nil || err != nil {
		t.Fatalf("offered downgrade to a newer local build: %v, %v", older, err)
	}
}

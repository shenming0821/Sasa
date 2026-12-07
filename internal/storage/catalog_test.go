package storage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
)

func TestModelCatalogFileSharedAcrossCodexFolders(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	for _, kind := range []agent.AgentKind{agent.Codex, agent.Claude} {
		for index, cwd := range []string{"/first", "/second"} {
			err := store.SaveModelCatalog(Catalog{
				Key: agent.CacheKey{Agent: kind, Cwd: cwd}, Models: []agent.Model{{Model: cwd}},
				Checked: now.Add(time.Duration(index) * time.Minute),
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	records := store.LoadModelCatalogs()
	counts := map[agent.AgentKind]int{}
	for _, record := range records {
		counts[record.Key.Agent]++
		if record.Key.Agent == agent.Codex && record.Models[0].Model != "/second" {
			t.Fatal("stale Codex catalog on disk", record)
		}
	}
	if counts[agent.Codex] != 1 || counts[agent.Claude] != 2 {
		t.Fatal("unexpected model catalog count", counts)
	}
}

func TestCatalogCachePersistsMetadataWithBoundsAndIgnoresDamage(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for index := range catalogDiskLimit + 3 {
		record := Catalog{
			Key:      agent.CacheKey{Agent: agent.Claude, Runtime: "/runtime", Cwd: fmt.Sprintf("/project/%d", index)},
			Commands: []agent.Command{{Name: "skill", IsSkill: true}},
			Checked:  time.Now(),
		}
		if err := store.SaveCatalog(record); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	records := reopened.LoadCatalogs()
	if len(records) != catalogDiskLimit || records[0].Key.Cwd != "/project/34" || records[0].Commands[0].Name != "skill" {
		t.Fatal("metadata was not bounded or restored", len(records))
	}
	cacheDir := filepath.Join(dir, "catalog-cache")
	if err := os.WriteFile(filepath.Join(cacheDir, "broken.json"), []byte("{broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if len(reopened.LoadCatalogs()) != catalogDiskLimit {
		t.Fatal("corrupt cache prevented valid metadata restoration")
	}
	records[0].Skills = []agent.Skill{{Name: string(make([]byte, catalogDiskBytes))}}
	if err := reopened.SaveCatalog(records[0]); err == nil {
		t.Fatal("oversized catalog accepted")
	}
	if len(reopened.LoadCatalogs()) != catalogDiskLimit {
		t.Fatal("failed cache replacement removed previous metadata")
	}
}

func TestCatalogWriteFailurePreservesCompleteEntry(t *testing.T) {
	for _, stage := range []string{"write-full", "short-write", "sync-file", "close", "rename", "sync-directory"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			store, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			record := Catalog{
				Key:      agent.CacheKey{Agent: agent.Codex, Cwd: "/project"},
				Commands: []agent.Command{{Name: "complete"}},
				Checked:  time.Now(),
			}
			if err := store.SaveCatalog(record); err != nil {
				t.Fatal(err)
			}
			ops := diskCatalogWriteOperations()
			switch stage {
			case "write-full", "short-write":
				ops.write = func(file *os.File, raw []byte) (int, error) {
					n, err := file.Write(raw[:3])
					if err != nil {
						return n, err
					}
					if stage == "write-full" {
						return n, syscall.ENOSPC
					}
					return n, nil
				}
			case "sync-file":
				ops.sync = func(*os.File) error { return syscall.EIO }
			case "close":
				ops.close = func(*os.File) error { return syscall.EIO }
			case "rename":
				ops.rename = func(string, string) error { return syscall.EACCES }
			case "sync-directory":
				ops.syncDir = func(string) error { return syscall.EIO }
			}
			record.Commands = []agent.Command{{Name: "replacement"}}
			err = store.saveCatalogWith("catalog-cache", record, ops)
			if err == nil || stage == "short-write" && !errors.Is(err, io.ErrShortWrite) {
				t.Fatalf("%s failure was not reported: %v", stage, err)
			}
			records := store.LoadCatalogs()
			want := "complete"
			if stage == "sync-directory" {
				// Directory sync happens after replacement. Reporting that failure
				// must not roll back or corrupt the complete replacement.
				want = "replacement"
			}
			if len(records) != 1 || records[0].Commands[0].Name != want {
				t.Fatalf("last complete catalog lost after %s: %#v", stage, records)
			}
			leftovers, err := filepath.Glob(filepath.Join(dir, "catalog-cache", ".catalog-*"))
			if err != nil || len(leftovers) != 0 {
				t.Fatalf("failed %s left temporary files: %v %v", stage, leftovers, err)
			}
		})
	}
}

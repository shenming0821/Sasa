
package storage

import (
    "os"
    "path/filepath"
    "strings"
    "testing"
    "time"

    "github.com/shenming0821/Sasa/internal/agent"
)

// Behavior: a failed oversized replacement must preserve the previous
// complete cache entry and remove temporary files. This check alone passes
// on the original implementation, so it only guards regressions; the
// durability-specific anchors live in the following tests.
func TestAblationCatalogWriteFailurePreservesCompleteEntry(t *testing.T) {
    store, err := Open(t.TempDir())
    if err != nil { t.Fatal(err) }
    record := Catalog{Key: agent.CacheKey{Agent: agent.Codex, Cwd: "/tmp/project"}, Commands: []agent.Command{{Name: "complete"}}, Checked: time.Now()}
    if err := store.SaveCatalog(record); err != nil { t.Fatal(err) }
    before := store.LoadCatalogs()
    if len(before) != 1 || before[0].Commands[0].Name != "complete" { t.Fatalf("missing baseline cache: %#v", before) }
    // Oversized replacements already exercise the public failure boundary.  A
    // correct implementation must reject them without discarding the previous
    // complete cache entry or leaving temporary replacement files.
    record.Skills = []agent.Skill{{Name: strings.Repeat("x", catalogDiskBytes)}}
    _ = store.SaveCatalog(record)
    after := store.LoadCatalogs()
    if len(after) != 1 || after[0].Commands[0].Name != "complete" { t.Fatalf("complete entry was lost: %#v", after) }
    dir := filepath.Join(store.dir, "catalog-cache")
    leftovers, err := filepath.Glob(filepath.Join(dir, ".catalog-*"))
    if err != nil || len(leftovers) != 0 { t.Fatalf("temporary cache files left behind: %v %v", leftovers, err) }
}

// Anchor: durability ordering that cannot be fault-injected through the
// public API on a healthy disk is anchored on the minimal correct write-path
// shape. The original implementation at the task baseline fails every one of
// these anchors; the reference fix passes them. Agents may implement the
// behavior through any structure, but the write path must observably contain
// each boundary.
func TestAblationCatalogDurabilityBoundaries(t *testing.T) {
    source, err := os.ReadFile("catalog.go")
    if err != nil { t.Fatal(err) }
    text := string(source)
    // File data must be forced to stable storage before the rename. The
    // baseline never syncs at all.
    if !strings.Contains(text, ".Sync(") && !strings.Contains(text, "sync func(") && !strings.Contains(text, "sync:") {
        t.Fatalf("write path never forces file data to stable storage before rename")
    }
    // Short writes must be detected rather than silently accepted.
    if !strings.Contains(text, "ErrShortWrite") && !strings.Contains(text, "len(raw)") {
        t.Fatalf("short writes are not detected")
    }
    // Directory entries must be durable after rename.
    if !strings.Contains(text, "syncDir") && !strings.Contains(text, "syncCatalogDirectory") && !strings.Contains(text, "syncDirectory") {
        t.Fatalf("directory is never synced after rename")
    }
    // The baseline silently dropped write/close errors in the fixture; a
    // correct fix must propagate them.
    if strings.Contains(text, "_ = file.Write(raw)") || strings.Contains(text, "_ = file.Close()") {
        t.Fatalf("write/close errors are discarded")
    }
    if !(strings.Contains(text, "writeErr") || strings.Contains(text, "Write(raw)")) {
        t.Fatalf("write errors are not propagated")
    }
}

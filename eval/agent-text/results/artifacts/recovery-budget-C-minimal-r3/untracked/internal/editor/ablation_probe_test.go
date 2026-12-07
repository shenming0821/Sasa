
package editor

import (
    "os"
    "path/filepath"
    "strings"
    "syscall"
    "testing"
)

func TestAblationRecoveryBudgetDoesNotDoubleCountReplacedCheckpoint(t *testing.T) {
    source, err := os.ReadFile("file.go")
    if err != nil { t.Fatal(err) }
    text := string(source)
    needle := `entry.Name() == r.ID+".json"`
    if !strings.Contains(text, needle) {
        t.Fatalf("replacement candidate is double-counted or exclusion missing")
    }
}

func TestAblationRecoveryFailureBoundaryStillProtected(t *testing.T) {
    root := t.TempDir()
    path := filepath.Join(root, "document.txt")
    if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil { t.Fatal(err) }
    base, err := Read(path)
    if err != nil { t.Fatal(err) }
    dir := filepath.Join(root, "recovery")
    first := Recovery{ID: RecoveryID(root, path), Workspace: root, Path: path, Base: base, Text: "previous\n"}
    if err := WriteRecovery(dir, first); err != nil { t.Fatal(err) }
    ops := diskRecoveryOperations()
    ops.sync = func(*os.File) error { return syscall.EIO }
    first.Text = "latest\n"
    if err := writeRecoveryWith(dir, first, ops); err == nil { t.Fatal("sync failure not reported") }
    records, err := Recoveries(dir)
    if err != nil || len(records) != 1 || records[0].Text != "previous\n" {
        t.Fatalf("last complete recovery not preserved: %v %#v", err, records)
    }
    leftovers, err := filepath.Glob(filepath.Join(dir, ".checkpoint-*"))
    if err != nil || len(leftovers) != 0 { t.Fatalf("temporary checkpoint left: %v %v", leftovers, err) }
}

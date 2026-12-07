package editor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const checkpointBudgetForTest = 256 << 20

func checkpointBudgetFixture(t *testing.T, oldText, nextText string) (string, Recovery, Recovery, int64, int64) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "document.txt")
	if err := os.WriteFile(path, []byte("original\n"), 0600); err != nil {
		t.Fatal(err)
	}
	base, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	id := RecoveryID(root, path)
	old := Recovery{ID: id, Workspace: root, Path: path, Base: base, Text: oldText, Version: 1}
	next := old
	next.Text, next.Version = nextText, 2
	dir := filepath.Join(root, "recovery")
	if err := WriteRecovery(dir, old); err != nil {
		t.Fatal(err)
	}
	oldInfo, err := os.Stat(filepath.Join(dir, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	probe := t.TempDir()
	if err := WriteRecovery(probe, next); err != nil {
		t.Fatal(err)
	}
	nextInfo, err := os.Stat(filepath.Join(probe, id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return dir, old, next, oldInfo.Size(), nextInfo.Size()
}

func addCheckpointBudgetFiller(t *testing.T, dir string, size int64) {
	t.Helper()
	if size <= 0 {
		t.Fatalf("invalid filler size %d", size)
	}
	f, err := os.Create(filepath.Join(dir, ".budget-fixture"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckpointBudgetReplacementNotDoubleCounted(t *testing.T) {
	dir, old, next, oldSize, nextSize := checkpointBudgetFixture(t,
		strings.Repeat("旧草稿", 512), strings.Repeat("新草稿", 128))
	fillerSize := checkpointBudgetForTest - nextSize - 1
	addCheckpointBudgetFiller(t, dir, fillerSize)
	if fillerSize+nextSize+oldSize <= checkpointBudgetForTest {
		t.Fatal("fixture does not distinguish double-counted replacement")
	}
	if err := WriteRecovery(dir, next); err != nil {
		t.Fatalf("replacing a checkpoint within budget failed: %v", err)
	}
	records, err := Recoveries(dir)
	if err != nil || len(records) != 1 || records[0].Text != next.Text || records[0].Version != next.Version {
		t.Fatalf("replacement not saved exactly once: %v, %#v", err, records)
	}
	if records[0].ID != old.ID {
		t.Fatalf("replacement changed recovery identity: %q != %q", records[0].ID, old.ID)
	}
}

func TestCheckpointBudgetIncludesReplacementCandidate(t *testing.T) {
	dir, old, next, _, nextSize := checkpointBudgetFixture(t, "已完成的草稿\n", "更大的草稿\n")
	addCheckpointBudgetFiller(t, dir, checkpointBudgetForTest-nextSize+1)
	oldPath := filepath.Join(dir, old.ID+".json")
	before, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteRecovery(dir, next); err == nil {
		t.Fatal("candidate bytes escaped the recovery budget")
	}
	after, err := os.ReadFile(oldPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("failed checkpoint changed the last complete envelope", err)
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".checkpoint-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatal("failed checkpoint left temporary files", leftovers, err)
	}
	records, err := Recoveries(dir)
	if err != nil || len(records) != 1 || records[0].Text != old.Text {
		t.Fatalf("last complete envelope is not recoverable: %v, %#v", err, records)
	}
}

func TestCheckpointRejectsForeignRecoveryIDs(t *testing.T) {
	dir := t.TempDir()
	for _, id := range []string{"../escape", "nested/id", "/absolute", "nested/"} {
		r := Recovery{ID: id, Workspace: dir, Path: filepath.Join(dir, "file"), Text: "草稿"}
		if err := WriteRecovery(dir, r); err == nil {
			t.Fatalf("foreign recovery ID %q accepted", id)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("foreign recovery IDs created files: %#v", entries)
	}
}

func TestCheckpointRenameFailurePreservesEnvelopeAndCleansTemporary(t *testing.T) {
	dir, old, next, _, _ := checkpointBudgetFixture(t, "旧草稿\n", "新草稿\n")
	ops := diskRecoveryOperations()
	ops.rename = func(string, string) error { return errors.New("rename failed") }
	if err := writeRecoveryWith(dir, next, ops); err == nil {
		t.Fatal("rename failure was not reported")
	}
	leftovers, err := filepath.Glob(filepath.Join(dir, ".checkpoint-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatal("rename failure left temporary files", leftovers, err)
	}
	records, err := Recoveries(dir)
	if err != nil || len(records) != 1 || records[0].Text != old.Text {
		t.Fatalf("rename failure lost the last complete envelope: %v, %#v", err, records)
	}
}

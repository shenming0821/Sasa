package git

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestChangeStatsTracksStagedRenamesAndWorkingTreeEdits(t *testing.T) {
	root, git := actionRepo(t)
	ctx := t.Context()
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const original = "old\tname.txt"
	const renamed = "new\nname.txt"
	const tracked = "tracked.txt"
	text := strings.Repeat("common text\n", 20)
	write(original, text)
	write(tracked, "original\n")
	git("add", "--", original, tracked)
	git("commit", "-m", "base")
	git("mv", "--", original, renamed)
	write(renamed, text+"staged\n")
	write(tracked, "staged\n")
	git("add", "--", renamed, tracked)
	write(tracked, "disk\nextra\n")
	write("untracked", "one\ntwo\n")
	write("binary", "\x00\x01")
	before, revision, err := ReadSnapshot(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	work, staged, err := ChangeStats(ctx, root, before.Entries)
	if err != nil {
		t.Fatal(err)
	}
	if staged[renamed].Added != 1 || staged[renamed].Deleted != 0 || staged[tracked].Added != 1 ||
		work[tracked].Added != 2 || work[tracked].Deleted != 1 || work["untracked"].Added != 2 || !work["binary"].Binary {
		t.Fatalf("unexpected line stats: worktree=%+v index=%+v", work, staged)
	}
	write(tracked, "disk\nextra\nthird\n")
	after, next, err := ReadSnapshot(ctx, root)
	if err != nil || !slices.Equal(before.Entries, after.Entries) || revision == next {
		t.Fatalf("editing a file already marked modified did not change its revision: %v", err)
	}
	_, stable, err := ReadSnapshot(ctx, root)
	if err != nil || stable != next {
		t.Fatalf("unchanged files produced a different revision: %v", err)
	}
}

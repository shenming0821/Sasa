package git

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// ChangeStats reads the counts for tracked changes in batches. Untracked
// files need a separate comparison against /dev/null.
func ChangeStats(ctx context.Context, root string, entries []Entry) (worktree, index map[string]Review, err error) {
	var unstaged, staged bool
	for _, entry := range entries {
		unstaged = unstaged || entry.Unstaged() && entry.XY != "??" && !entry.Submodule
		staged = staged || entry.Staged() && !entry.Submodule
	}
	read := func(cached bool) (map[string]Review, error) {
		args := []string{"--no-pager", "diff", "--numstat", "-z", "--no-ext-diff", "--no-textconv", "--no-relative", "--find-renames"}
		if cached {
			args = append(args, "--cached")
		}
		out, err := run(ctx, root, append(args, "--")...)
		if err != nil {
			return nil, err
		}
		return parseNumstat(string(out))
	}
	if unstaged {
		worktree, err = read(false)
		if err != nil {
			return nil, nil, err
		}
	} else {
		worktree = make(map[string]Review)
	}
	if staged {
		index, err = read(true)
		if err != nil {
			return nil, nil, err
		}
	}
	remaining := 100
	for _, entry := range entries {
		if remaining == 0 || ctx.Err() != nil {
			break
		}
		if entry.XY != "??" || entry.Submodule || validPaths([]string{entry.Path}) != nil {
			continue
		}
		remaining--
		raw, err := noIndex(ctx, root, "/dev/null", entry.Path, "--numstat", "-z")
		if err == nil {
			stats, err := parseNumstat(raw)
			if stat, ok := stats[entry.Path]; err == nil && ok {
				worktree[entry.Path] = stat
			}
		}
	}
	return worktree, index, ctx.Err()
}

func parseNumstat(raw string) (map[string]Review, error) {
	stats := make(map[string]Review)
	for raw != "" {
		record, rest, ok := strings.Cut(raw, "\x00")
		add, fields, addOK := strings.Cut(record, "\t")
		del, path, delOK := strings.Cut(fields, "\t")
		if !ok || !addOK || !delOK {
			return nil, errors.New("无法解析 Git 增删统计")
		}
		raw = rest
		if path == "" {
			// With -z, a rename has an empty path field, then old and new paths.
			old, rest, oldOK := strings.Cut(raw, "\x00")
			path, raw, ok = strings.Cut(rest, "\x00")
			if !oldOK || !ok || old == "" || path == "" {
				return nil, errors.New("无法解析 Git 重命名统计")
			}
		}
		if add == "-" && del == "-" {
			stats[path] = Review{Binary: true}
			continue
		}
		added, addErr := strconv.Atoi(add)
		deleted, delErr := strconv.Atoi(del)
		if addErr != nil || delErr != nil || added < 0 || deleted < 0 {
			return nil, errors.New("无效的 Git 增删统计")
		}
		stats[path] = Review{Added: added, Deleted: deleted}
	}
	return stats, nil
}

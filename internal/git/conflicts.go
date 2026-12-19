package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type ConflictBlock struct {
	Start, End              int
	Base, Current, Incoming string
}

func conflictMarkerSize(ctx context.Context, root, path string) (int, error) {
	out, err := run(ctx, root, "check-attr", "-z", "conflict-marker-size", "--", path)
	if err != nil {
		return 0, err
	}
	fields := strings.Split(string(out), "\x00")
	if len(fields) != 4 {
		return 0, errors.New("无法读取冲突标记长度")
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil || size <= 0 {
		return 7, nil
	}
	return size, nil
}

func conflictMarker(line string, size int) (byte, int) {
	line = strings.TrimRight(line, "\r\n")
	if line == "" || !strings.ContainsRune("<|=>", rune(line[0])) {
		return 0, 0
	}
	width := 1
	for width < len(line) && line[width] == line[0] {
		width++
	}
	if (size > 0 && width != size) || (size == 0 && width < 3) {
		return 0, 0
	}
	if width < len(line) && (line[0] == '=' || line[width] != ' ') {
		return 0, 0
	}
	return line[0], width
}

// ParseConflicts uses the file's Git marker size, or infers it for standalone
// text when markerSize is zero. It reports incomplete markers even
// when a malformed block cannot be safely offered for one-click resolution.
func ParseConflicts(text string, markerSize int) (blocks []ConflictBlock, marked bool) {
	var block ConflictBlock
	var offset, width, body, base, incoming int
	for line := range strings.SplitAfterSeq(text, "\n") {
		start := offset
		offset += len(line)
		kind, size := conflictMarker(line, markerSize)
		if kind == 0 {
			continue
		}
		marked = true
		if kind == '<' {
			block = ConflictBlock{Start: start}
			width, body, base, incoming = size, offset, 0, 0
			continue
		}
		if width != size {
			continue
		}
		switch {
		case kind == '|' && base == 0 && incoming == 0:
			block.Current = text[body:start]
			base = offset
		case kind == '=' && incoming == 0:
			if base != 0 {
				block.Base = text[base:start]
			} else {
				block.Current = text[body:start]
			}
			incoming = offset
		case kind == '>' && incoming != 0:
			block.Incoming = text[incoming:start]
			block.End = offset
			blocks = append(blocks, block)
			width = 0
		default:
			width = 0
		}
	}
	return blocks, marked
}

func ConflictBlocks(text string) []ConflictBlock {
	blocks, _ := ParseConflicts(text, 0)
	return blocks
}

func MarkResolved(ctx context.Context, root, path string) error {
	if err := validPaths([]string{path}); err != nil {
		return err
	}
	info, err := os.Lstat(filepath.Join(root, path))
	if err == nil {
		if !info.Mode().IsRegular() || info.Size() > OutputLimit {
			return errors.New("请在外部处理此类型的冲突文件")
		}
		data, readErr := os.ReadFile(filepath.Join(root, path))
		if readErr != nil {
			return readErr
		}
		size, err := conflictMarkerSize(ctx, root, path)
		if err != nil {
			return err
		}
		if _, marked := ParseConflicts(string(data), size); marked {
			return errors.New("文件仍包含冲突标记，请先解决并保存")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	return Stage(ctx, root, []string{path})
}

// Incomplete markers also block resolution after manual editing.
func HasConflictMarkers(text string) bool {
	_, marked := ParseConflicts(text, 0)
	return marked
}

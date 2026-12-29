package claude

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/shenming0821/Sasa/internal/agent"
)

type backgroundOutputStatus uint8

const (
	backgroundOutputInvalid backgroundOutputStatus = iota
	backgroundOutputMissing
	backgroundOutputSuccess
	backgroundOutputFailed
)

func (c *Client) ReadLiveBackgroundOutput(receipt, sessionID, taskID string) (output string, truncated, recognized, ok bool) {
	prefix := "Command running in background with ID: " + taskID + ". Output is being written to: "
	path, found := strings.CutPrefix(strings.TrimSpace(receipt), prefix)
	if !found {
		return "", false, false, true
	}
	end := strings.LastIndex(path, ".output.")
	if end < 0 {
		return "", false, false, true
	}
	output, truncated, status := readBackgroundOutputFile(path[:end+len(".output")], sessionID, taskID, true)
	switch status {
	case backgroundOutputSuccess:
		return output, truncated, true, true
	case backgroundOutputMissing:
		return "", false, true, true
	case backgroundOutputFailed:
		return "", false, false, false
	default:
		return "", false, false, true
	}
}

// Only read the native task's own output file, inside Claude's private
// temporary directory for this user and session.
func readBackgroundOutput(path, sessionID, taskID string) (string, bool) {
	output, _, status := readBackgroundOutputFile(path, sessionID, taskID, false)
	return output, status == backgroundOutputSuccess
}

func readBackgroundOutputFile(path, sessionID, taskID string, tail bool) (string, bool, backgroundOutputStatus) {
	if sessionID == "" || taskID == "" || !filepath.IsAbs(path) || filepath.Base(taskID) != taskID {
		return "", false, backgroundOutputInvalid
	}
	path = filepath.Clean(path)
	userDir := fmt.Sprintf("claude-%d", os.Getuid())
	for _, temp := range []string{"/tmp", os.TempDir()} {
		base, err := filepath.EvalSymlinks(temp)
		if err != nil {
			continue
		}
		directory := filepath.Join(base, userDir)
		resolvedParent, resolveErr := filepath.EvalSymlinks(filepath.Dir(path))
		if resolveErr == nil {
			path = filepath.Join(resolvedParent, filepath.Base(path))
		}
		// Claude may report the symlinked spelling of the temporary directory
		// on macOS. Resolve the existing parent before checking the trusted
		// relative path, while keeping the final file opened with nofollow.
		relative, err := filepath.Rel(directory, path)
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		parts := strings.Split(relative, string(filepath.Separator))
		if len(parts) != 4 || parts[1] != sessionID || parts[2] != "tasks" || parts[3] != taskID+".output" {
			continue
		}
		info, err := os.Lstat(directory)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", false, backgroundOutputMissing
			}
			return "", false, backgroundOutputFailed
		}
		if !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			return "", false, backgroundOutputInvalid
		}
		root, err := os.OpenRoot(directory)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", false, backgroundOutputMissing
			}
			return "", false, backgroundOutputFailed
		}
		defer root.Close()
		file, err := root.OpenFile(relative, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", false, backgroundOutputMissing
			}
			return "", false, backgroundOutputFailed
		}
		defer file.Close()
		info, err = file.Stat()
		if err != nil {
			return "", false, backgroundOutputFailed
		}
		if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			return "", false, backgroundOutputInvalid
		}
		truncated := false
		limit := int64(agent.MaxToolOutputBytes + 4)
		if tail {
			limit = agent.MaxToolOutputBytes
			if info.Size() > agent.MaxToolOutputBytes {
				truncated = true
				if _, err := file.Seek(info.Size()-agent.MaxToolOutputBytes, io.SeekStart); err != nil {
					return "", false, backgroundOutputFailed
				}
			}
		}
		output, err := io.ReadAll(io.LimitReader(file, limit))
		if err != nil {
			return "", false, backgroundOutputFailed
		}
		return string(output), truncated, backgroundOutputSuccess
	}
	return "", false, backgroundOutputInvalid
}

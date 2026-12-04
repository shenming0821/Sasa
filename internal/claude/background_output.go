package claude

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/shenming0821/Sasa/internal/agent"
)

func (c *Client) ReadLiveBackgroundOutput(receipt, sessionID, taskID string) (string, bool) {
	prefix := "Command running in background with ID: " + taskID + ". Output is being written to: "
	path, found := strings.CutPrefix(strings.TrimSpace(receipt), prefix)
	if !found {
		return "", false
	}
	end := strings.LastIndex(path, ".output.")
	if end < 0 {
		return "", false
	}
	output, _ := readBackgroundOutputFile(path[:end+len(".output")], sessionID, taskID, true)
	return output, true
}

// Only read the native task's own output file, inside Claude's private
// temporary directory for this user and session.
func readBackgroundOutput(path, sessionID, taskID string) (string, bool) {
	return readBackgroundOutputFile(path, sessionID, taskID, false)
}

func readBackgroundOutputFile(path, sessionID, taskID string, tail bool) (string, bool) {
	if sessionID == "" || taskID == "" || !filepath.IsAbs(path) || filepath.Base(taskID) != taskID {
		return "", false
	}
	for _, temp := range []string{"/tmp", os.TempDir()} {
		base, err := filepath.EvalSymlinks(temp)
		if err != nil {
			continue
		}
		directory := filepath.Join(base, fmt.Sprintf("claude-%d", os.Getuid()))
		relative, err := filepath.Rel(directory, filepath.Clean(path))
		if err != nil || !filepath.IsLocal(relative) {
			continue
		}
		parts := strings.Split(relative, string(filepath.Separator))
		if len(parts) != 4 || parts[1] != sessionID || parts[2] != "tasks" || parts[3] != taskID+".output" {
			continue
		}
		info, err := os.Lstat(directory)
		if err != nil || !info.IsDir() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			continue
		}
		root, err := os.OpenRoot(directory)
		if err != nil {
			continue
		}
		defer root.Close()
		file, err := root.OpenFile(relative, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if err != nil {
			continue
		}
		defer file.Close()
		info, err = file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) {
			continue
		}
		if tail && info.Size() > agent.MaxToolOutputBytes {
			if _, err := file.Seek(info.Size()-agent.MaxToolOutputBytes, io.SeekStart); err != nil {
				continue
			}
		}
		output, err := io.ReadAll(io.LimitReader(file, agent.MaxToolOutputBytes+4))
		return string(output), err == nil
	}
	return "", false
}

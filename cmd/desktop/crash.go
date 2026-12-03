package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"
)

func runWithCrashLog(dataDir, buildID string, run func() error) error {
	finish, err := startCrashLog(dataDir, buildID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "初始化崩溃日志：%v\n", err)
		return run()
	}
	err = run()
	// A panic on this goroutine must leave crash output enabled during unwinding.
	finish()
	return err
}

func startCrashLog(dataDir, buildID string) (func(), error) {
	dir := filepath.Join(dataDir, "crashes")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(dir, "sasa-"+time.Now().UTC().Format("20060102T150405Z")+"-*.log")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	path := file.Name()
	if _, err := fmt.Fprintf(file, "Sasa build %s (PID %d)\n", buildID, os.Getpid()); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	if err := debug.SetCrashOutput(file, debug.CrashOptions{}); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return func() {
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		_ = os.Remove(path)
	}, nil
}

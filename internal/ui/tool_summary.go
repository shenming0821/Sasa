package ui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/shenming0821/Sasa/internal/app"
)

type toolSummary struct {
	reads, edits                      map[string]struct{}
	readCalls, editCalls              int
	searches, listings, web, fetches  int
	commands, calls, failed, declined int
}

func addActivityPath(paths *map[string]struct{}, path, cwd string) {
	if *paths == nil {
		*paths = make(map[string]struct{})
	}
	if !filepath.IsAbs(path) && cwd != "" {
		path = filepath.Join(cwd, path)
	}
	(*paths)[filepath.Clean(path)] = struct{}{}
}

func (summary *toolSummary) read(path, cwd string) {
	if path == "" {
		summary.readCalls++
		return
	}
	addActivityPath(&summary.reads, path, cwd)
}

func (summary *toolSummary) edit(path, cwd string) {
	if path == "" {
		summary.editCalls++
		return
	}
	addActivityPath(&summary.edits, path, cwd)
}

func (summary *toolSummary) add(tool *app.Tool) {
	switch {
	case tool.Status == "declined":
		summary.declined++
		return
	case tool.AwaitingFinal || tool.Status == "inProgress":
		return
	case commandFailed(tool):
		summary.failed++
		return
	case tool.Status != "completed":
		return
	}
	switch tool.Kind {
	case "commandExecution":
		generic := len(tool.CommandActions) == 0
		for _, action := range tool.CommandActions {
			switch action.Type {
			case "read":
				summary.read(action.Path, tool.Cwd)
			case "search":
				summary.searches++
			case "listFiles":
				summary.listings++
			default:
				generic = true
			}
		}
		if generic {
			summary.commands++
		}
	case "fileChange":
		for _, file := range tool.Changes {
			summary.edit(file.Path, tool.Cwd)
		}
	case "webSearch":
		summary.web++
	case "dynamicToolCall", "mcpToolCall":
		switch strings.ToLower(tool.Name) {
		case "read":
			_ = toolCaption(tool)
			summary.read(tool.DisplayCache.OperationPath, tool.Cwd)
		case "edit", "write":
			_ = toolCaption(tool)
			summary.edit(tool.DisplayCache.OperationPath, tool.Cwd)
		case "grep", "glob":
			summary.searches++
		case "websearch":
			summary.web++
		case "webfetch":
			summary.fetches++
		default:
			summary.calls++
		}
	default:
		summary.calls++
	}
}

func (summary toolSummary) text() string {
	var parts []string
	for _, item := range []struct {
		count int
		label string
	}{
		{summary.failed, "%d 项失败"},
		{summary.declined, "%d 项已拒绝"},
		{len(summary.reads), "读取 %d 个文件"},
		{summary.readCalls, "读取 %d 次"},
		{summary.searches, "搜索代码 %d 次"},
		{summary.listings, "列出文件 %d 次"},
		{summary.web, "搜索网页 %d 次"},
		{summary.fetches, "读取网页 %d 次"},
		{len(summary.edits), "修改 %d 个文件"},
		{summary.editCalls, "修改 %d 次"},
		{summary.commands, "执行 %d 条命令"},
		{summary.calls, "调用 %d 次工具"},
	} {
		if item.count > 0 {
			parts = append(parts, fmt.Sprintf(item.label, item.count))
		}
	}
	return strings.Join(parts, " · ")
}

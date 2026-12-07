# Agent 工作指南

Sasa 使用 Go + MyGo Native UI，macOS 优先，接入 Codex 与 Claude Code 原生 Runtime。当前行为以源码、配置和运行结果核验。

## 硬边界

- 独立任务先在主目录执行 `./scripts/task-worktree create <任务名>`，代码修改和测试都在任务 worktree 完成；修改默认留在工作区，不自动暂存或提交。
- 用 `apply_patch` 编辑文件；`./scripts/go fmt` 只传本次改过的 Go 文件。
- 构建、测试和 vet 使用 `./scripts/go`；真实 Runtime、live 测试和原生 UI 结果分别报告，不把夹具或内存渲染结果当作原生验收。
- 用户说「验证」或「验收」时，在主目录执行 `./scripts/preview-task <任务名>` 并使用公共 Preview；用户说「更新本地」或「发布」时才进入对应交付流程。
- 输出系统参数时同时给出当前实际值；未取得的值标为未核验。

仓库级文本、链接和回归约束由 `python3 scripts/ci/repo_text_check.py --check` 持续执行。

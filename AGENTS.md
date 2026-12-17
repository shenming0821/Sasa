# Agent 工作指南

Sasa 使用 Go + MyGo Native UI，macOS 优先，接入 Codex 与 Claude Code 原生 Runtime。当前行为以源码、配置和运行结果核验。

## 硬边界

- 独立任务先在主目录执行 `./scripts/task-worktree create <任务名>`，代码修改和测试都在任务 worktree 完成。
- 用 `apply_patch` 编辑文件；`./scripts/go fmt` 只传本次改过的 Go 文件。
- 构建、测试和 vet 使用 `./scripts/go`；真实 Runtime、live 测试和原生 UI 结果分别报告，不把夹具或内存渲染结果当作原生验收。
- 输出系统参数时同时给出当前实际值；未取得的值标为未核验。

仓库级文本、链接和回归约束由 `python3 scripts/ci/repo_text_check.py --check` 持续执行。

## 默认交付流程

- 用户提出开发需求且无需澄清时，默认授权连续执行到更新本地。用户明确限定范围或停止阶段时，以该指令为准。需要开发者决定时，说明具体问题，确认后继续。
- 开发和测试通过后，按[并行开发](docs/parallel-development.md)在主目录执行 `./scripts/preview-task <任务名>` 排队，等到取得交付凭据再操作公共 Preview。验收、集成和本地安装共用该凭据，结束或需要返工时立即释放，修复后重新排队。
- 验收通过后提交本任务改动、线性合入 main、登记集成、安装并核验本机正式版。仅在用户明确要求发布时进入公开发布流程。

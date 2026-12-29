# Agent 工作指南

Sasa 使用 Go + MyGo Native UI，macOS 优先，接入 Codex 与 Claude Code 原生 Runtime。当前行为以源码、配置和运行结果核验。

## 硬边界

- 独立任务先在主目录执行 `./scripts/task-worktree create <任务名>`，代码修改和测试都在任务 worktree 完成。
- 用 `apply_patch` 编辑文件；`./scripts/go fmt` 只传本次改过的 Go 文件。
- 构建、测试和 vet 使用 `./scripts/go`；真实 Runtime、live 测试和原生 UI 结果分别报告，不把夹具或内存渲染结果当作原生验收。
- 输出系统参数时同时给出当前实际值；未取得的值标为未核验。

仓库级文本、链接和回归约束由 `python3 scripts/ci/repo_text_check.py --check` 持续执行。

## 默认交付流程

- 用户提出 Sasa 开发需求，即明确授权按以下流程自动交付到本机，包括暂存和提交本任务改动。用户指定范围或停止阶段时，以该指令为准。
- 仅在需要用户作业务决策、提供凭据或遇到无法自动恢复的阻塞时暂停询问。常规实现选择、排队等待和可恢复的失败由代理自行处理，完成后汇报结果。
- 开发和测试通过后，按[并行开发](docs/parallel-development.md)在主目录执行 `./scripts/preview-task <任务名>` 排队。取得交付凭据后，在公共 Preview 进行原生验收。验收、集成和本地安装共用该凭据。
- 验收通过后，自动暂存并提交已核对的本任务改动，线性合入 `main`，推送到 `origin/main`，登记集成，安装并核验本机正式版。
- 交付结束或需要返工时，立即关闭本任务的公共 Sasa Preview 并释放队列，保留用户的其他 Sasa 窗口。返工完成后重新排队。
- 仅在用户明确要求发布时进入公开发布流程。

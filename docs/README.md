# Sasa 文档入口

当前行为以源码、配置、测试和运行结果核验。

| 文档 | 用途 |
|---|---|
| [Agent 工作指南](../AGENTS.md) | Agent 的少量硬边界 |
| [贡献指南](../CONTRIBUTING.md) | 审核说明与 Git 交付约定 |
| [开发指南](development.md) | 环境、构建和验证入口 |
| [并行开发](parallel-development.md) | task-worktree 与公共 Preview 的操作边界 |
| [双渠道与发布](subsystems/releases.md) | Preview、正式版晋升、回退和公开更新 |

源码职责直接进入 `internal/` 对应包阅读；可执行回归约束由 `python3 scripts/ci/repo_text_check.py --check` 和测试套件维护。

# 子系统索引

源码是职责与边界的权威来源；本索引只保留入口定位，不复述实现细节。

| 区域 | 源码入口 |
|---|---|
| 应用入口与崩溃日志 | `cmd/desktop/` |
| Agent 抽象、身份、能力与事件 | `internal/agent/` |
| Codex 客户端与协议投影 | `internal/codex/` |
| Claude 客户端与协议投影 | `internal/claude/` |
| 应用状态与 turn/提交协调 | `internal/app/` |
| 原生 UI | `internal/ui/` |
| [右侧智能体与双向寻址](peer-agents.md) | `internal/ui/peer_panel.go`、`internal/ui/peer.go`、`internal/peer/` |
| 文件编辑器与恢复副本 | `internal/editor/` |
| Git 状态、操作和 worktree | `internal/git/` |
| 工作区文件树与搜索 | `internal/workspace/` |
| 存储、索引与缓存 | `internal/storage/` |
| 图片附件 | `internal/attachment/` |
| 运行时进程发现与启停 | `internal/runtime/` |
| 原生终端 | `internal/terminal/` |
| Preview、正式版和更新 | `internal/release/`、`scripts/release.py` |

行为契约由对应 `*_test.go`、协议夹具和真实验收证据验证。

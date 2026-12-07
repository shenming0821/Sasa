# 开发指南

## 环境与工具

需要 macOS、Command Line Tools、Python 3、Go `1.27.3`，以及要验证的 Codex CLI 或 Claude Code CLI 配置。`go.mod` 使用 Go `1.27.1` 语法基线并指定 `go1.27.3` 工具链。

统一通过 `./scripts/go` 运行 build、test、vet 和 fmt。包装脚本会准备锁定 MyGo 的本地补丁副本；版本或目标源码不匹配时会失败，升级 MyGo 时必须同步更新补丁。

```sh
./scripts/go version
./scripts/build preview
./scripts/run-preview <构建ID>
```

`scripts/build` 只能在主目录运行；候选产物、源码摘要和签名校验由 `scripts/release.py` 执行。日常构建不覆盖正式版。

## 验证入口

| 改动 | 验证 |
|---|---|
| 文档、规范或模板 | `python3 scripts/ci/repo_text_check.py --check`、最终差异 |
| Go 逻辑 | `./scripts/go fmt <改动文件>`、相关包测试；按需完整 test/vet/race |
| 协议与状态 | 请求/通知夹具、错误/断线/失效分支、真实版本兼容检查 |
| goroutine / 取消 / 进程 | 并发与 race 检查、退出及清理验证 |
| 原生 UI | 组件测试加真实窗口操作，覆盖输入法、焦点、滚动和缩放 |
| Codex/Claude 任务链路 | 临时目录真实调用、文件结果、原生终态和自有进程核验 |

基础命令：

```sh
./scripts/go test ./...
./scripts/go vet ./...
./scripts/go test -race ./...
python3 -B -m unittest discover -s scripts -p 'test_*.py'
python3 scripts/ci/repo_text_check.py --check
```

真实模型调用会访问本机登录和模型服务，必须显式启用并与普通夹具结果分开报告：

```sh
SASA_LIVE=1 ./scripts/go test ./internal/codex -run '^TestLiveCodexLoop$' -v -count=1
SASA_LIVE_CLAUDE=1 ./scripts/go test ./internal/claude -run '^TestLiveClaude' -v -count=1
SASA_LIVE_AGENTS=1 ./scripts/go test ./internal/ui -run '^TestLiveAgentsRunIndependently$' -v -count=1
```

自动化测试使用临时目录、受控子进程和协议夹具，不读取真实凭据。真实服务不可用时记录实际错误；合成夹具或内存渲染结果不能当作原生窗口验收。

## 排障与交接

Sasa 间歇性无法收到模型回复时，在重启或切换网络前执行：

```sh
python3 scripts/diagnose-network.py
```

脚本默认保存最近 15 分钟、网关端口 3425 的网络与进程快照到 `~/Library/Logs/Sasa/network/`；不会发送测试请求、重启应用或改变网络配置。交接未完成任务时记录复现方法、自有进程、临时目录、已知问题和下一动作。

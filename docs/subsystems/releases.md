# 双渠道与发布

## 渠道边界

| 项目 | 正式版 | Preview |
|---|---|---|
| 应用 | `/Applications/Sasa.app`；入口 `bin/Sasa.app` | `bin/Sasa Preview.app` |
| Bundle ID | `com.shenming.sasa` | `com.shenming.sasa.preview` |
| 默认数据目录 | `~/Library/Application Support/Sasa` | `~/Library/Application Support/Sasa Preview` |
| Codex 原生目录 | `CODEX_HOME`，未设置时 `~/.codex` | `<Preview 数据目录>/runtimes/codex` |
| Claude 原生目录 | `CLAUDE_CONFIG_DIR`，未设置时 `~/.claude` | `<Preview 数据目录>/runtimes/claude` |

渠道、身份和文件清单由 `internal/release` 与 `scripts/release.py` 核验。直接 `go run` 的开发程序默认使用 Preview；`-version` 输出包内身份后退出。

## 构建与验收

```sh
./scripts/build preview
./scripts/run-preview <构建ID>
"bin/Sasa Preview.app/Contents/MacOS/Sasa" -version
```

构建只在主目录运行，候选保存在 `bin/candidates/<构建ID>/`；候选身份、源码摘要、产物 SHA-256、权限和签名由脚本校验。公共 Preview 是唯一集成验收入口。

## 晋升正式版

```sh
./scripts/promote <构建ID> --check
./scripts/promote <构建ID>
```

预检只输出候选身份、安装位置和数据目录。正式晋升复制已验收候选、切换渠道身份、重新签名并交换应用目录；不重新编译功能代码。安装回执和应用/数据备份保存在安装目录旁的 `.Sasa-releases/`。成功安装后按登记核验并回收已交付任务 worktree。

## 对外发布

以本机 `/Applications/Sasa.app` 已安装构建为准：

```sh
python3 -B scripts/publish_update.py <已安装的构建ID>
```

公开发布需要具备 `shenming0821/Sasa`  Release 权限的 `gh` 登录，并且构建对应源码提交已在 GitHub 上。命令核对本机晋升回执、应用清单和签名，上传 DMG 与版本清单并标记 Latest。源码在任务合入 `main` 时由集成流程自动推送。

## 回退

```sh
./scripts/rollback
./scripts/rollback --restore-data
```

默认回退应用；数据格式不兼容时才明确恢复发布前数据。外部 Agent 历史和项目文件不属于应用数据备份，应用回退不撤销这些外部效果。

## 验证入口

```sh
python3 -B -m unittest discover -s scripts -p 'test_release.py'
./scripts/go test ./internal/release ./internal/ui
./scripts/go test -race ./internal/release ./internal/ui
./scripts/go vet ./...
```

受控发布测试使用临时 `.app`、临时 SQLite 和替代进程控制器；它们不等同于 macOS 原生窗口验收。

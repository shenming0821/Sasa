# 并行开发与任务目录回收

开发任务使用独立 Git worktree；主目录串行完成集成、公共 Preview 验收和本机正式版安装。

## 创建与开发

```sh
./scripts/task-worktree create <任务名>
./scripts/task-worktree list
```

任务目录位于主目录同级的 `Sasa.worktrees/<任务名>`，分支为 `task/<任务名>`。同一需求的反馈继续在原任务目录处理；独立需求新建目录。交付范围遵循 [Agent 工作指南](../AGENTS.md)。

`scripts/build`、`scripts/run-preview` 和 `scripts/promote` 检查调用目录；开发 worktree 不能替换公共应用。

## 集成验收

开发测试通过后自动启动验收。用户单独要求「验证」或「验收」时，完成本节后停止。在主目录运行：

```sh
./scripts/preview-task <任务名>
```

任务按入队顺序等待，输出当前任务和等待位置，可用 `./scripts/task-worktree queue` 查看。轮到本任务后，脚本基于最新 main 叠加任务改动并启动唯一的公共 `bin/Sasa Preview.app`。核对窗口构建 ID，实际操作本次功能，报告结果和未验证项。

保存启动成功时输出的 `SASA_DELIVERY_TOKEN`，仅为本次交付后续各条命令传入该环境变量。交付命令运行期间持续持锁，命令间空闲 15 分钟后凭据失效。长时间验收时每 5 分钟执行 `./scripts/task-worktree renew <任务名>`。若凭据失效，停止操作该窗口，重新排队验收。

仅验收结束、需要返工或等待用户决定、安装核验完成时，立即带凭据执行 `./scripts/task-worktree finish <任务名>`。该命令会先关闭本任务使用的公共 `bin/Sasa Preview.app`，再释放交付队列，让下一任务接手。交付命令执行失败自动释放，修复后重新排队。

## 更新本地与发布

默认流程在验收通过后自动更新本地。在任务目录提交本任务改动，回到主目录，带凭据执行以下命令。第一条负责变基、快进合入、推送 `origin/main` 和登记：

```sh
./scripts/task-worktree integrate <任务名>
./scripts/build preview
./scripts/run-preview <构建ID>
```

核对候选版本的提交与 main 一致。若源码摘要与验收版本不同，先在新候选上重新验收。通过后执行 `./scripts/promote <构建ID>`，核对安装回执、源码身份、文件清单和签名。安装流程结束时会自动关闭仍在运行的公共 `bin/Sasa Preview.app`。

用户说「发布」时，以 `/Applications/Sasa.app` 已安装构建为准公开发布。源码在合入 `main` 后已自动推送，发布阶段继续完成构建物和版本清单的公开发布。

## 回收与废弃

`promote` 成功后会按登记、源码摘要、提交关系和安装回执自动核验并回收已交付任务。手动重试：

```sh
./scripts/task-worktree cleanup
```

方向被取代或不再需要的任务必须显式废弃：

```sh
./scripts/task-worktree abandon <任务名>
./scripts/task-worktree abandon <任务名> --force
```

脚本行为的权威回归是 `scripts/test_delivery.py`、`scripts/test_task_worktree.py` 与 `scripts/test_preview_task.py`。

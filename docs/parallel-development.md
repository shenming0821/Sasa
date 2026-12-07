# 并行开发与任务目录回收

开发任务使用独立 Git worktree；主目录串行完成集成、公共 Preview 验收和本机正式版安装。

## 创建与开发

```sh
./scripts/task-worktree create <任务名>
./scripts/task-worktree list
```

任务目录位于主目录同级的 `Sasa.worktrees/<任务名>`，分支为 `task/<任务名>`。同一需求的反馈继续在原任务目录处理；独立需求新建目录。普通开发保留工作区修改，不自动暂存或提交。

`scripts/build`、`scripts/run-preview` 和 `scripts/promote` 检查调用目录；开发 worktree 不能替换公共应用。

## 集成验收

用户说「验证」或「验收」时，在主目录运行：

```sh
./scripts/preview-task <任务名>
```

唯一的公共验收入口是主目录的 `bin/Sasa Preview.app`。实际操作本次功能，报告构建 ID、结果和未验证项。

## 更新本地与发布

用户说「更新本地」时，在授权范围内提交并线性合入任务分支，再登记、验证和安装：

```sh
./scripts/task-worktree integrated <任务名>
./scripts/build preview
./scripts/run-preview <构建ID>
./scripts/promote <构建ID>
```

用户说「发布」时，以 `/Applications/Sasa.app` 已安装构建为准公开发布；`git push` 只在这一步进行。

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

脚本行为的权威回归是 `scripts/test_task_worktree.py` 与 `scripts/test_preview_task.py`。

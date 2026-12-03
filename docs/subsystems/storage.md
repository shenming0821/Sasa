# 存储与恢复

## 数据与归属

主窗口通过 MyGo 的 `WindowOptions.StateKey = "main"` 保存窗口状态。状态单独写入应用数据目录的 `window-state.json`，随 `-data-dir` 隔离；正常退出时保存，下次创建窗口时恢复。首次启动或无可读记录时采用 1000×760 DIP，最小尺寸为 640×480 DIP。MyGo 同时记录位置、最大化与全屏状态，并提供显示器可见范围处理；当前原生验收确认尺寸恢复。隐藏窗口继续保留当前原生窗口。此记录不进入 SQLite，也不改变数据库版本。

`internal/storage/store.go` 使用 `modernc.org/sqlite v1.60.1` 保存应用索引。macOS 正式版默认路径为 `~/Library/Application Support/Sasa/sasa.db`，Preview 为 `~/Library/Application Support/Sasa Preview/sasa.db`，可通过 `-data-dir` 指定独立目录。入口在打开数据库前校验 `release-channel` 渠道标记；Preview 拒绝使用正式版默认目录、正式版标记或未标记的既有数据库，正式版拒绝 Preview 标记。首次打开后在数据锁内记录渠道。Preview 的原生历史根与配置复制边界见[双渠道与发布](releases.md)。

数据库保存会话 ID、原生 thread ID、cwd、标题、草稿、选中会话、已打开标签、侧栏开关与宽度、项目折叠、历史面板开关、阅读锚点和条目内偏移、工具展开状态，以及未确认任务标记。完整消息和工具正文由原生历史提供。凭据、待处理协议请求和秘密表单答案不写入应用数据库。用户主动输入的草稿属于本地持久数据。

`sasa.lock` 通过非阻塞独占 flock 防止两个进程同时使用同一数据目录；进程退出后操作系统释放锁。新目录权限 0700，数据库权限 0600。按 Agent 分别绑定规范化后的历史根目录；Codex 保留 `CODEX_HOME`（默认 `~/.codex`）校验，同一 Agent 切换原生历史目录时要求独立应用数据目录。Claude 配置根的实际接线待会话入口与存储集成时核验。

## Schema 与事务

`Preferences.Terminal` 在 settings JSON 中保存原生终端默认实现，目前支持 `ghostty`。旧记录缺失、网页原型的 `xterm` 或无效值由 UI 归一为 `ghostty`，无须迁移数据库。`WorkspaceTabs` 中 `Kind=terminal` 的记录保存 ID、Workspace 及 `TerminalEngine`，重启恢复标签并提示用户新建 shell；原生 surface、PTY 进程及输出不写入索引。Ghostty 自身的配置从本机文件读取，不复制到 Sasa 索引。

删除会话使用 `Store.DeleteSession(snapshot, id)` 在同一 SQLite 事务内删除指定 `sessions` 行并保存剩余会话及设置；验证或写入失败时整个事务回滚。设置 payload 的 `DeletedThreads` 保存 `Agent`、`Runtime`、`ThreadID`，由 UI 在原生历史呈现时过滤。旧设置缺少此字段等同于空列表，无需变更 schema 版本。原生历史和共享图片不在此事务中删除。行为见[会话管理](sessions.md#删除会话)。

通过 `PRAGMA user_version` 管理版本：

| 版本 | 内容 |
|---|---|
| 1 | sessions、cwd 索引、settings；原生非空 thread ID 唯一 |
| 2 | runtime_identity，绑定 Codex 历史目录 |
| 3 | 有类型的 WorkspaceTabs、ActiveTabID、文件位置和工作区面板状态 |
| 4 | sessions.agent、`(agent, thread_id)` 联合唯一约束，runtime_identity 按 Agent 保存 home |
| 5 | sessions 与 runtime_identity 的 agent CHECK 放宽到 codex/claude/devin，表结构其余不变 |
| 6 | 删除 Devin 会话、Runtime 身份、模型偏好与对应页签，Agent CHECK 恢复为 codex/claude |
| 10 | 清理已退役的本机调度表、设置和待发送消息，保留会话索引与原生历史 |

拒绝高于当前支持版本 10 的数据库。v1/v2 升级至 v3 前先读取并校验旧 JSON；已有数据库以 `VACUUM INTO` 创建一致性备份，权限 0600，并校验备份版本 2 与 `quick_check`。同名备份损坏或不是普通文件时保留原数据库并报错；已有有效备份时保留旧备份，另建唯一名称的新快照，避免把过时备份当作本次迁移来源。版本提升在事务内完成。

v4 迁移先校验现有 JSON，再通过 `VACUUM INTO` 创建本次唯一命名的 `sasa-before-v4-*.db` 一致性备份，校验版本 3 与 `quick_check`、权限 0600；在同一事务重建会话和 Runtime 身份表并提升版本，失败回滚。旧列归属填为 codex，空原生 ID 转为 NULL，不占唯一约束；旧 home 和 payload 字节保持不变。会话 payload 新增 `Agent`（空值经 `Normalized()` 默认为 Codex）、`Runtime` 与 `ModelAgent`；模型归属不匹配或未知 Agent 的保存被拒绝。相同原生 ID 可分别属于 Codex 和 Claude，同一 Agent 内仍唯一。Linux 编写，Mac 待验证，新增回归见 `internal/storage/agent_test.go`。

v5 以同样方式重建两张表把 agent CHECK 放宽为 codex/claude/devin，备份 `sasa-before-v5-*.db` 校验版本 4；不触及 payload 与其他列，Devin 会话和 Runtime 绑定自该版本起可持久化。

v6 备份 `sasa-before-v6-*.db` 并校验版本 5，在同一事务中重建会话与 Runtime 身份表，只保留 codex/claude。设置中的旧默认 Agent、已删除会话的打开标签、分屏页签、选中项、模型偏好和删除记录一并清理；提交后删除应用数据目录下的旧 `devin/` 检查点。迁移不删除项目文件或外部客户端自己的原生历史。

版本提升保留旧 settings JSON，UI 兼容读取旧 `OpenTabs` / `Selected` 后，在首次成功保存时将有序混合标签与会话索引一同写入事务。`WorkspaceTabs` 是新记录的打开标签来源，明确空数组保持空白；旧记录缺少 `OpenTabs` 时仅打开选中会话，已有数组保留顺序并去重。文件正文按需读取，不因恢复标签批量加载。

`Repositories` 保存 common dir、主路径、名称与 worktree 元数据缓存；旧记录缺省为空，启动后台扫描现有会话目录以发现仓库。项目展开与收起由 `CollapsedProjects` 保存；窗口自动收起侧栏时保留用户的展开偏好。

`Snapshot.SidebarWidth` 和 `Snapshot.RightPanelWidth` 在 settings JSON 中分别保存左右侧栏拖拽后的宽度，重启时恢复。左侧宽度缺失或低于 200 DIP 时使用 240 DIP，右侧宽度缺失或低于 240 DIP 时使用 320 DIP。窗口变窄时按可用空间显示，并保留保存的宽度偏好。文件、会话历史和 Git 共用右侧宽度。

会话 JSON 中的 `DraftSkills` 保存草稿里已选择技能的名称与原生路径；仅保留仍被正文引用的项，与草稿一起恢复，不保存技能正文或整个候选缓存。文件未保存正文使用独立、自包含且带摘要校验的恢复副本，提交顺序、容量和清理失败保护见[编辑器子系统](editor.md)。

`Snapshot.GitDrafts` 在现有 settings JSON 中按工作区根路径保存提交信息草稿，缺省为空，沿用 schema 3 的事务而无需迁移。暂存状态、当前分支、远程和进行中的 Git 操作始终从实际仓库重新读取；列表选择和确认卡仅在当前进程有效，恢复不重复执行 Git 命令。

数据库单连接，`busy_timeout=250` 毫秒，WAL，`synchronous=FULL`。保存将全部会话元数据与设置置于同一事务，失败回滚。当前没有删除会话功能，保存采用 upsert。

## 保存时机与恢复门控

`Snapshot.WorkspaceLayouts` 在 settings JSON 中按目录保存分屏树、分隔比例、稳定面板 ID、面板页签顺序与选中页签，以及聚焦面板 ID。新建的横向分屏按所属页签保存，切换标签时隐藏的分屏也随快照保存。数据库 schema 保持不变，既有的工作区级横向布局继续按原结构恢复。旧快照缺失 `WorkspaceLayouts` 时生成单面板并保留原选择。恢复时核对方向、树深度、节点 ID、比例和页签归属，清理重复与失效页签。损坏的布局回退为包含原页签的单面板。空面板也保留，同一目录的 `/tmp`、`/private/tmp` 等真实路径别名复用已登记的目录身份，防止 Runtime 规范化 cwd 后切换成另一套布局。

重启恢复布局、页签、焦点与比例，包括拖拽后的页签归属与空面板；当前目录每个可见会话分别核验原生历史，非可见页签仍延迟加载。终端恢复面板与目录，继续由用户显式启动新 shell，不恢复原 PTY 进程。跨面板拖拽只改变页签归属，关闭页签继续执行对应资源的关闭流程。

settings JSON 的 `FolderSelectedTabs` 按文件夹绝对路径保存上次选中页签 ID，未绑定目录的分组使用空路径；`ActiveWorkspace` 和 `ActiveTabID` 保存当前文件夹及当前页签。关闭同组最后一页时允许保留非空 `ActiveWorkspace` 与空 `ActiveTabID`，其他文件夹的页签继续保存在 `WorkspaceTabs` 中。此扩展保持数据库 schema 4。读取旧设置时从各组有效页签建立默认选择；保存和恢复均排除已关闭、归属不符或不存在的选择，当前有效页签优先。文件重命名同步迁移选择 ID。

分组恢复只恢复导航信息，后台文件夹的会话历史继续延迟加载；当前文件夹为空时不请求后台会话历史，也不自动跳到其他文件夹。终端恢复继续要求用户显式启动新 shell。分组行为见[项目管理](projects.md#按文件夹展示页签)。

`internal/ui/persistence.go` 生成快照，比较上次成功保存内容后写入。普通界面与异步更新合并为首次变化后 1 秒保存，持续变化期间不延后截止点；发送前、安装原生会话 ID 后、任务终态、断线、项目目录元数据变化、关闭窗口和退出前立即保存。空闲维护不主动生成快照，文件检查无变化时不安排保存。数据库失败显示具体错误，保持重试；发送前的关键状态无法保存时停止提交。调度与缓存边界见[使用性能与后台维护](performance.md)。

应用重启后恢复已打开标签和选中会话，请求当前目录各可见会话的原生历史；其余已打开标签在首次切换时加载，未打开的索引在点击时打开。未加载记录的 Active、TurnID、阅读与折叠数据在保存时原样保留。关闭标签从下次恢复列表中移除该项，保留数据库中的会话记录。原生历史核验前禁止发送。正常完成的原生任务允许同 thread 新 turn；未结束 turn、原生失联或未知提交继续保留 Active/TurnID。即使多次异常重开，也不能用空闲 UI 覆盖原有不确定标记。没有原生 thread/turn ID 的提交需要显式确认，不能自动重发。

选中的历史会话页签冷启动时可先显示上次保存的消息，后台核验完成后用原生历史更新正文和阅读位置。没有消息缓存时显示「正在恢复会话」。`Snapshot.HistoryPreview` 只保存选中会话对应的最多 24 条用户或助手消息，大小上限 96 KiB，图片只保存本地路径。缓存与 Agent、Runtime、原生会话 ID 和目录绑定，随会话索引保存和删除，无需迁移数据库。

跨进程恢复流程和事件边界详见[会话管理](sessions.md)。数据库只负责应用自身数据，不能据索引内容宣称原生任务成功或原进程已重新接入。

## 验证

`internal/storage/store_test.go` 覆盖重开、唯一归属、事务回滚、损坏保留、高版本拒绝、v1/v2 升级、备份完整性与新鲜度、旧 JSON 预检和 Codex 历史目录不匹配。

## 图片资源

会话 JSON 的 `DraftImages` 保存附件路径、名称及可选 URL，与文字草稿同一快照恢复，无须新增数据库版本。应用导入副本存于数据目录的 `attachments/`，目录权限 0700，文件权限 0600，按内容摘要命名、临时文件原子替换及去重。图片正文不存于 SQLite。移除草稿附件只移除引用，副本继续保留，避免破坏其他草稿和原生历史的共享引用；本轮未提供自动垃圾回收。详见[图片附件](attachments.md)。

会话 JSON 的 `SelectedModel` 保存具体的模型选择；空字符串表示尚未初始化。旧记录缺少字段时，从当前目录的有效配置解析初始模型并保存，无需数据库迁移。选择与原生上次使用的模型分开，后者由 Runtime 恢复确认。

应用级设置通过可选的 `Snapshot.Preferences` 随 settings JSON 保存；缺少字段的旧记录使用默认主题、字体和通知偏好，详见[设置与完成通知](settings.md)。

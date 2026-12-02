# 本机多智能体委派

## 目标

父会话中的 Codex 或 Claude 可以把一项任务交给本机任一可用 Runtime。子会话从任务文本开始，可使用父会话目录或从父 checkout 的已提交版本创建独立 worktree。发起委派的消息下方显示任务卡，用户可以查看状态、打开子会话和停止任务。后台任务结束后，父会话能继续执行并按任务 ID 读取结果。

同一轮有多个委派时，默认显示任务数量和各状态的汇总，展开后逐项查看。父会话输入框上方区分子任务待审批与待回答。审批可原地展开并提交给发起请求的子会话，提问入口定位到子会话原表单。响应失败或回执待核验时显示原因和子会话入口。上翻历史时，「返回最新消息」同时显示子任务待办数量。后台完成通知以系统文字显示，会话内查找匹配这段可见文字，问题刻度只记录用户输入。

可见的父会话启动子智能体时，父会话留在左侧，子智能体自动显示在右侧。多个子智能体在右侧按打开顺序上下排列，分隔线可拖动。点击任务卡可重新打开或聚焦对应分屏。关闭子智能体分屏后，运行中的任务继续执行。

在「设置 → 智能体」中可启用或停用本机委派，并为 Codex 和 Claude 分别选择委派模型。默认启用委派，两个模型默认为自动选择。停用委派后，已创建的任务仍可查看和停止。智能体分类图标使用 Lucide 的 `workflow`。

交付范围为本机 Codex 和 Claude。原生子代理继续由各 Runtime 调度。跨机器连接、远端执行和工作流编排留到后续。

Codex 和 Claude 原生子代理在发起轮次下显示任务卡，右分屏显示只读时间线。Codex 通过原生线程读取历史，Claude 优先显示当前会话接收到的子代理消息与调用，可根据原生记录关联读取子代理历史。

## 工具与执行

- 指定子 Agent、后台执行或独立工作树时，模型可通过 `load_delegation_skill` 按需读取随 Sasa 打包的 [`sasa` Skill](../../internal/delegation/skills/sasa/SKILL.md)。Codex 和 Claude 使用同一份规则。
- `orchestrator_capabilities` 返回本机可用 Runtime 及各自的模型。
- 单次 `delegate_task` 可选择 Provider 实例、模型、推理强度、Codex 服务档位、任务角色和交互模式。权限模式支持继承、只读及审批约束，并核验父会话允许的上限。
- 委派优先使用单次任务指定的模型，其次使用目标 Runtime 的默认委派模型。自动选择时，同 Runtime 继承父会话模型，跨 Runtime 使用目标 Runtime 在 Sasa 中的最近模型或原生目录默认值。辅助模型服务于自动生成标题，委派使用独立的偏好字段。Claude 的显式 `provider/model` 也可以由原生 CLI 直接解析，调用失败时保留原生错误。
- `delegate_task` 接收目标、任务、隔离模式和可选请求 ID。同一父线程重试已受理的相同请求时，直接返回已有任务的当前状态。复用请求 ID 但改变内容时返回冲突。`async` 返回任务 ID 和已分配的子会话 ID，`wait` 监听状态变化，遇到用户提问、审批或超时后返回当前状态，让结果走异步投递。
- `task_status` 读取当前父会话拥有的任务及最终结果。`task_cancel` 停止该任务拥有的子会话，保留已提交的代码和已完成的结果。
- 同一委派树内可以给主 Agent、子 Agent 或同级 Agent 发消息。`task_agents` 列出可寻址的 Agent，`task_send` 的 `to` 接受 Agent ID、`parent`、`coordinator`、`@all`、`@idle`、`@codex` 或 `@claude`。`taskId` 也接受子 Agent ID。在任务卡或子会话标题右键选择「复制Agent ID」可取得地址。
- 可用 `@worktree:<cwd>` 向 `task_agents` 所列指定工作目录的 Agent 发消息。消息保存后返回接收回执，收件人可用 `task_messages` 查看或确认收件箱消息。Codex 优先在当前轮接收，Claude 在空闲时处理。`interrupt: true` 先保存消息，再请求中断指定收件人的当前轮。已接受的补充消息处理完后，子任务才结算。用相同的 `clientRequestId` 重试会返回原回执。
- Sasa 委派最多支持四层。上级任务等下级终止后汇总结果，停止上级会递归取消活动的下级。子会话只获得按会话绑定的 Sasa 工具权限。
- 普通子任务提问会在父会话空闲时通知父智能体。`task_question` 可读取本轮所属的原生问题并校验答案，通过已有响应流程投递。用户仍可在子会话回答。秘密问题和权限审批在原有界面处理。
- MCP 服务只监听回环地址。调用凭据按会话签发。启动或恢复 Codex 时写入会话配置，Claude 按进程传入 MCP 配置。任务、认证头和原生登录信息分开处理。
- `shared` 使用父目录。`worktree` 在服务端解析父目录的 `HEAD`，随后通过现有 Git 入口创建。准备失败时不发出子模型请求。子会话按 Sasa 现有原生审批与提问流程交互。
- 完全访问的父会话可以启动受原生审批约束的可写子会话。其他已确认的父会话使用只读子会话，Codex 核验子沙箱和 MCP 工具列表，Claude 的原生工具限定为 `Read`、`Glob`、`Grep` 和 `AskUserQuestion`。计划模式支持共享目录的只读委派。权限不明或目标 Runtime 无法落实限制时，委派失败并保留原因。

## 状态和恢复

任务记录包含父会话和原生轮次、子会话和原生轮次、目标 Runtime、工作目录、状态及投递标记。取消正在执行的任务要等待原生终态。Codex 子轮次到达终态后，Sasa 通过 Runtime 查询并停止该子会话的后台命令，确认清单为空后结算。清理结果无法确认时保留待核验状态，任务卡支持重试清理。

通知按父会话排在活动轮次之后，模型收到任务 ID 后自行读取摘要。通知持久化与提交之间保留稳定的消息 ID。恢复时先核对原生历史。已确认未发送的通知支持手动重试，提交结果未知时保留待核验状态。父会话停止时取消所属的活动子任务。关闭窗口后继续运行，退出应用沿用现有 Runtime 清理流程。

SQLite v7 的 `delegated_tasks` 表由 `internal/storage/delegation.go` 管理。工具入口在 `internal/delegation/mcp.go`，会话提交与结束监听在 `internal/ui/delegation.go`。子代理通知与模型输入通过同一发送路径提交。

## 验收

自动化使用隔离数据和受控 Runtime，覆盖父会话先结束后被唤醒、取消、工作区隔离和重启后的任务核验。`SASA_LIVE_DELEGATION=1 ./scripts/go test ./internal/{codex,claude} -run 'TestLive.*DelegationRegistration'` 使用本机 Runtime 与临时配置验证工具注册和子会话策略。

`SASA_LIVE_DELEGATION_MODELS=1 ./scripts/go test ./internal/ui -run '^TestLiveLocalDelegation$' -count=1 -v` 使用本机登录配置，核对两个方向的子会话执行和父会话结果读取。需要指定 Claude 模型时，在命令前设置 `SASA_TEST_CLAUDE_MODEL` 为当前可用的模型。任务卡、子会话打开与停止操作在公共 Preview 的原生窗口验收。

附加 `SASA_TEST_DELEGATION_ADVANCED=1` 可验证真实的 Codex → Claude → Claude 结果汇总和提问回传。`TestLiveCodexNativeSubagentTimeline` 核对 Codex 原生子代理的只读记录，`TestLiveClaudeTaskProjection` 核对 Claude 原生子代理的事件关联。

附加 `SASA_TEST_DELEGATION_READONLY_CODEX=1` 可验证 Codex → Claude → 只读 Codex。测试核对最内层线程的原生沙箱，要求它读取临时文件中的随机回执，并逐层核对 Claude 和最外层 Codex 收到的结果。

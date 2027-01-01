# Lody 与 Agent Lite「一起做」源码对照

> 本文保留改版前的源码对照与断线实验。第 4 节的三组改动已在 `feat/collab-session` 实施，最新行为、限制和验证步骤见[协作会话落地方案](task-session.md)。原来转交后自动分享回复预览的设计已经取消。

小林让 AI 审合同，准备把复核交给小周。**让小周看到历史、把任务归给小周、让小周能指挥 AI，是三次不同的决定。** Lody 的普通团队会话把可执行权限与机器和项目联系起来。Agent Lite 允许小林只把当前任务临时交出去。建议保留这个范围，补上能追踪到每一轮的记录和执行回执。

对照基线为 [LodyAI/Lody 的 bf017e2](https://github.com/LodyAI/Lody/commit/bf017e29197aa4a1419d66e7fe8e16ae04ed635c) 和 Agent Lite 的 `feat/collab-session` 工作区（基于 `74e43d2`，包括未提交的协作代码）。下文限定在普通团队工作区、个人机器上的本地项目。特殊私密会话、导入会话和云机器另有分支。本文检查了公开客户端、Electron 和 TypeScript CLI。Lody 的[访问设计草案](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/specs/session-access.zh.md#L36-L41)注明普通工作区会话授权的云端实现位于私有仓库，只能核对[公开调用](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/src/providers/cloud-session-access.ts#L92-L126)。不能据此断言线上服务的全部行为。

## 1. 小周实际能做什么

| 小林的意图 | Lody 的公开实现 | Agent Lite 改版前实现 |
|---|---|---|
| 只让小周看 | 可把单条会话按人或按团队授予只读。读者看到同步的会话历史，能引用到自己的对话 | 先限制会话，再把小周设为只读。他看到协作记录和动态，没有原私人线程的浏览入口 |
| 请小周提意见 | 只读视图没有原会话输入框。要在原会话发指令需要编辑权限 | 「允许参与」可留言。普通留言即使带 `@agent` 也不会自动执行 |
| 让小周负责 | 转移会话负责人会更新归属。先检查接收人已有的机器和项目权限 | 没有独立的长期负责人字段。发起人、执行者、临时控制人分别记录 |
| 让小周继续指挥 AI | 满足资源权限的同事可以在原会话续聊。转移负责人本身不排除其他已有编辑权限的成员 | 原执行设备可授权一名可参与者，默认 30 分钟，可收回、交还或停止。设备需在线，指令在原任务里执行 |
| 回来复核 AI 做过什么 | 编辑视图能按轮次查看历史、文件改动和关联分支 | 最近 120 条协作消息、40 条动态，另有回复预览。缺少指令与对应回复、改动文件之间的稳定关联 |

**隐私提醒**　Lody 的普通单会话只读授权不能把已有机器与项目编辑权限的人降成只读。Agent Lite 可以按成员收窄协作记录，但默认继承项目可见范围。原讨论、原任务描述、项目文件不会随会话一起收窄。转交后，AI 能使用原任务上下文，远程回复预览会发给所有获准查看该会话的人。预览脱敏不能保证消除上下文中所有敏感文字。

## 2. 权限与转交分别落在哪段代码

### 只读权限

- Lody 的 [SessionAccessPort.set](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/platform/src/session-access.ts#L26-L43) 接收团队或个人受众，操作为授予只读或撤销。[useSessionSharing](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/src/hooks/use-session-sharing.ts#L89-L125) 将已有资源编辑权排在只读授权之前。[普通项目可编辑条件](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/shared/src/session-visibility.ts#L127-L152)同时检查机器和本地项目。已验证为开放全部本地项目的共享云机器有例外。
- [SessionHistoryAccessBoundary](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/src/components/sessions/session-history-access-boundary.tsx#L228-L264) 区分编辑页、只读页和不可访问状态。[Electron 原生读写入口](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/apps/electron/src/main/services/native-session-read.ts#L162-L184)也分别检查可编辑性与可见性。[同一机器上符合包含条件的直接子标签和侧聊](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/shared/src/session-visibility.ts#L276-L303)可继承根会话只读授权。不要据此推断所有旁聊都私密，或所有对话都会被共享。
- Agent Lite 的 [effective 和 sessionFor](../../app/internal/project/session_access.go) 在服务端检查项目成员身份和会话授权。[协作消息](../../app/internal/project/task_session.go)与个人执行线程分开存储。[私下问我的 AI](../../app/internal/shell/task_session.go)复制已有协作信息到新旁聊草稿，默认不发送。建议保留这条独立路径。

### 负责人和实际执行者

- Lody 的 [transferSessionOwner](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/src/hooks/use-session-actions.ts#L904-L931) 先检查当前用户能否管理，再通过 [getSessionOwnerAccessReason](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/src/lib/session-visibility.ts#L149-L171) 检查候选人，最后更新 `SessionMeta.userId`。该字段影响「我的任务」、负责人头像等。普通机器未共享时，不能靠改负责人让同事使用它。相关[上游测试](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/tests/session-visibility.test.ts#L202-L238)直接验证了这一点。
- Lody 的 [CLI 派发检查](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/apps/cli/src/session/session-dispatch-watcher.ts#L1744-L1797)另外处理请求人身份和资源权限，普通工作区还存在[本地已确认授权缓存](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/apps/cli/src/session/session-access-policy.ts#L36-L90)。该缓存与某个人独占控制一段时间是两件事。所查转交路径没有发现与本项目 30 分钟独占授权等价的逻辑。
- Agent Lite 的 [grant、reclaim、send、stop](../../app/internal/project/session_access.go) 校验执行设备、当前控制人、授权版本与指令序号。[执行端](../../app/internal/shell/task_live.go)在授权有效时约每秒领取指令，检查任务绑定后送进原线程。收回会丢弃尚未领取的指令，已领取的工作可能继续运行。若需要中止，应另行停止。

### 实时观看与事后复核

- Lody 的[只读视图](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/src/components/sessions/session-history-reader.tsx#L596-L656)显示同步历史和引用入口。[会话轮次](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/shared/src/session-data/domain.ts#L19-L64)关联用户、输入、状态、时间和文件变更。支持的代码协作路径会在[轮次结束后保存差异](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/apps/cli/src/session/session-execution-service.ts#L5782-L5796)，[详情页按轮次定位文件](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/src/components/sessions/session-detail.tsx#L4510-L4533)。只读授权不等于获得完整工作目录或终端权限。
- Agent Lite 的 [record 和 scheduleProgress](../../app/internal/shell/task_live.go) 在本机把事件精简成阶段、工具类别、字数，约 350 毫秒合并一次。原始思考内容、工具参数和结果不直接进入事件。普通轮次可手动开启预览，远程轮次自动开启，最多 1,600 字。界面通过项目变更通知重新读取协作会话。动态是滚动记录，无法长期回答「小周的第二条指令改了哪份文件」。

## 3. 断线实验发现了什么

**小周看到一条已发出的指令，不能由此判断 AI 已开始执行。** 两个实验分别切在不同的交接点，用来检查系统还保留什么证据。

| 检查点 | 实验与结果 |
|---|---|
| Lody 客户端写入后丢失确认 | 调用实际的 [createAcceptedSessionInputs](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/src/lib/session-accepted-inputs.ts#L252-L345)，通过模拟存储和接收端让首次写入已被接受，但响应丢失。客户端保留 `unknown`。重新创建处理器后，记录为一次写入、一次原 ID 查询、一次交付，没有再次写入。上游也有[丢失确认的测试](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/tests/session-accepted-inputs.test.ts#L1250-L1291)。这里的接收确认不代表模型已完成执行 |
| Agent Lite 执行端领取后丢失响应 | 用 Go 临时测试调用真实的 [send → take](../../app/internal/project/session_access.go)，故意丢弃第一次领取结果。二次领取为空，同序号重发被拒，观察者看到 1 条指令、0 条动态、`Pending=false`。服务端领出即清空待执行项，缺少后续的逐条接收回执 |
| 两者的可比范围 | 都关注交接中断后的可恢复性。前者测客户端写入确认，后者测设备领取响应。没有在相同网络故障下运行两款完整产品，也没有验证模型或工具恰好执行一次 |

## 4. 对照后提出的改动

| 顺序 | 改动 | 验收场景 |
|---|---|---|
| 1 | 给每条指令一个稳定 ID。执行端记录收到、开始、结束或失败，断线时显示「执行结果待确认」。原设备重连后先核对记录，禁止盲目重放有副作用的指令 | 领取响应丢失、AI 启动后断网、撤权后重连三种情况下都能判断下一步。无法确认时保留显式核查入口 |
| 2 | 增加按轮次的协作记录。每条记录关联发起人、指令、经允许的回复摘要、变更文件或交付物。打开文件时沿用项目权限 | 一周后小林能定位小周发出的某一轮、对应的合同版本和改动。私人草稿、原始工具输出不进入协作记录 |
| 3 | 分开「指派负责人」与「临时控制」。发起时先选可见成员，在确认转交时列出能看预览的人，并允许只共享步骤 | 指派后任务进入小周的「我的任务」，仍需原设备授权才能直接执行。控制到期后负责人保留，其他项目成员看不到受限轮次 |

## 验证记录

- 在临时目录使用 Node 24.22.1、Vitest 5.0.2、jsdom 26.1.0 运行 Lody 原仓库的 [session-visibility](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/tests/session-visibility.test.ts)、[session-sharing](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/tests/session-sharing.test.ts)、[machine-access](https://github.com/LodyAI/Lody/blob/bf017e29197aa4a1419d66e7fe8e16ae04ed635c/packages/components/tests/machine-access.test.ts)，分别通过 28、23、27 个用例。使用临时配置把共享库导入指向同一提交的源文件。未启动 Lody 云服务。
- Agent Lite 的 8 个 `TestTaskSession` 用例全部通过，覆盖项目权限、并发、HTTP、双客户端和隐私过滤。桌面用例使用模拟 AI。两项断线实验独立于以上测试计数，均无真实模型调用。
- Agent Lite 复核命令在 `app/` 下执行 `CGO_ENABLED=0 go test ./internal/project ./internal/serve ./internal/shell -run '^TestTaskSession' -count=1`。对照原有[协作会话说明](task-session.md)查看现状。这里的测试数量和故障现象对应改版前的版本。

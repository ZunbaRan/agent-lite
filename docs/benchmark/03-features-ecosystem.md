# Agent Lite 全功能业务、扩展生态与工程可靠性 Benchmark（权重 30%）

> **套件标识**：`features-ecosystem` ｜ **版本**：`1.0` ｜ **总分权重**：`30 / 100`  
> **用例集文件**：[`cases/features-ecosystem.json`](cases/features-ecosystem.json)（共 **28 条**可执行测试用例，覆盖 `3A`–`3E` 5 大子域）  
> **调研代码基线**：`feat/md3e-bright` 分支真实实现（零虚构功能、零虚构 CLI/Surface/测试名）

---

## 1. 评测目标与分层标准

本板块负责验证 Agent Lite 作为端到端本地个人/团队 AI 工作台在**业务闭环完整性、扩展与插件生态安全性、垂直领域 Harness Module 能力、CLI/IPC 全能力等价性及异常降级与诊断可观测性**五大维度的工程质量。

### 1.1 分层评测矩阵（L0–L3）

| 层级 | 定义 | 执行载体 | 本套件用例数 | 权重建议 |
| :--- | :--- | :--- | :---: | :---: |
| **L0 单元与无头确定性门禁** | 毫秒级纯逻辑、数据存储、Cron/日期解析、安全防护、Headless CLI 与 `applog` 回归 | `go test` / `agent-lite --headless` | 7 | 25% |
| **L1 集成与组件交互闭环** | 基于 MyGo `ui.Tester`、内存 MCP 通道、`httptest` Mock 服务端与 Unix Socket 的端到端集成 | `go test` (`internal/shell`, `internal/mcpserver`, `internal/imbridge`, `internal/a2a`, `internal/control`, `internal/worktree`) | 18 | 55% |
| **L2 故障注入与线上可观测性** | 错 API Key（401）、配额/限流（402/429）、断网/超时、工具异常与 MyGo 调试器（`⌥⌘I`）实时诊断 | `manual_fault` + `applog` / `crash.log` 核查 | 3 | 20% |
| **L3 真实模型端到端（扩展）** | 连接真实 DeepSeek / OpenAI Auth / Antigravity ACP 账号的全链路压测（由 L2 剧本挂载真实凭据扩展） | `cli_live` + 真实后端 | 由 L2 扩展 | 附加观察 |

### 1.2 子域权重与用例分布

| 子域编号 | 子域名称 | 用例 ID 范围 | 用例数 | 内部占比 |
| :--- | :--- | :--- | :---: | :---: |
| **3A** | 个人效率内置应用闭环 | `BF-APP-01` ~ `BF-APP-06` | 6 | 20% |
| **3B** | 主动智能与成果流转 | `BF-PRO-01` ~ `BF-PRO-04` | 4 | 15% |
| **3C** | 项目空间与工作台（Workbench） | `BF-PRJ-01` ~ `BF-PRJ-05` | 5 | 20% |
| **3D** | 扩展生态、模型认证与垂直 Harness Modules | `BF-EXT-01` ~ `BF-EXT-07` | 7 | 25% |
| **3E** | CLI 全功能等价、故障注入与诊断可观测性 | `BF-REL-01` ~ `BF-REL-06` | 6 | 20% |
| **合计** | — | **28 条**（P0: 21 / P1: 7） | **28** | **100%（折算总分 30）** |

---

## 2. 功能闭环清单（3A–3D）

### 2.1 3A 个人效率内置应用闭环

内置效率应用统一在 `app/internal/apps/` 持久化，并通过 `app/internal/shell/surfaces.go`（`builtinAppSurfaceSpecs()`）映射为可停靠看板（`cViewBuiltinApp`）或撕出桌面浮卡的标准化 Surface：

| 应用模块 | Surface ID / 视图 | 核心源码 | 闭环验收要点 | 对应 Benchmark |
| :--- | :--- | :--- | :--- | :--- |
| **任务（Tasks / Automations）** | `automations` / `tasks` | `apps/schedules.go`<br>`shell/automations_view.go`<br>`shell/console_views.go` | ① 分为「一次性任务（`ScheduleOnce`）」与「周期任务（`ScheduleInterval`/`ScheduleCron`）」双主 Tab；<br>② 支持 4 状态筛选（全部状态 / 运行中 / 已暂停 / 已完成）；<br>③ 启停切换（`SetPaused`）、立即执行（`TriggerNow` 校验 Paused/Completed/MaxRuns）、删除及 `parseOnceTaskSpec`（`+30m`、`15:30`、`明天 9点`）；<br>④ 非 UTC 半小时时区（如 IST）、`7-7`/`4-7/2` 周几字段与 2 月 29 日闰年 Cron 计算准确。 | `BF-APP-01` |
| **日程（Calendar）** | `calendar`<br>`calendar:view`<br>`calendar:gantt` | `apps/calendar.go`<br>`apps/dates.go`<br>`shell/console_views.go`<br>`shell/calendar_card.go`<br>`mcpserver/cal_ideas_rules_tools.go` | ① 支持「日历视图（月历网格）」「列表视图」「按日分组」三种视图切换与「今天 / 在当日新建」；<br>② 支持中英文自然语言时间解析（`apps.ParseDate`：如 `tomorrow 4pm`、`下午4点半`、`10分钟后`），严格拒绝非法日期 `2026-02-31` 与非时间语境「第3点」；<br>③ 双向关联待办与提醒并投影至 `GanttTimeline`；<br>④ 严格遵循半开区间 `[StartAt, EndAt)` 午夜不串日，DST 23 小时跨日 `DayLabel` 准确。 | `BF-APP-02` |
| **待办（Todos）** | `app:todo:list` | `apps/todo.go` | 增删改查、优先级与截止期、过滤（`today\|open\|done\|all\|overdue`）、勾选完成与撤销恢复、关联项目进度。 | `BF-APP-03` |
| **笔记（Notes）** | `app:note:list` | `apps/notes.go` | 新建/标题与标签、关键词检索（`--q`）、删除与持久化落盘。 | `BF-APP-03` |
| **提醒（Reminders）** | `app:reminder:list` | `apps/reminders.go` | RFC3339 与相对时间（如 `30m`）创建、到期 `Due()` 准确触发、关联项目/日程、取消与列表过滤。 | `BF-APP-03` |
| **专注计时（Focus Timer）** | `app:timer:list` | `apps/timers.go` | 倒计时与 25 分钟番茄钟（`timer\|focus\|break`）、`Extend` 拒绝负数时长、结束后 25h 自动清理并落盘。 | `BF-APP-03` |
| **剪贴板（Clipboard）** | `app:clip:history` | `apps/clips.go`<br>`shell/clipwatch.go`<br>`shell/settings.go` | ① 文本/链接/图片/文件四类捕获与 SHA-256 去重顶置，上限 500 条/30 天，`ClipMaxText = 200_000` UTF-8 安全截断；<br>② 默认隐私排除列表 `defaultExclude` 覆盖 9 个密码管理器与系统钥匙串（`com.apple.keychainaccess`、`com.apple.Passwords`、`com.1password.1password`、`com.agilebits.onepassword7`、`com.bitwarden.desktop`、`com.lastpass.LastPass`、`com.dashlane.dashlanephonefinal`、`in.sinew.Enpass-Desktop`、`org.keepassxc.keepassxc`）；<br>③ 支持暂停记录（`ClipPaused`）且助理绝不读取明文；删除图片剪贴板同步清理磁盘 PNG 且支持撤销恢复。 | `BF-APP-04` |
| **常用片段（Snippets）** | `app:snippet:list` | `apps/snippets.go` | `{placeholder}` 变量抽取与 `Fill(values)` 替换（缺失变量保留原样）、按使用频次 `Uses` 排序、编辑与撤销删除。 | `BF-APP-05` |
| **磁盘体检（Mac Pulse）** | `app:disk:analyzer` | `shell/mac_pulse.go`<br>`shell/disk_darwin.go` | 空间全景 / 占用排行 / 工作雷达三底部 Tab 交互；`shallowScanDir` 跳过 symlink 并设 `maxEntries` 上界防止扫描卡死；支持停靠看板与撕出浮卡。 | `BF-APP-06` |

### 2.2 3B 主动智能与成果流转

| 能力域 | 核心源码 | 状态机与隔离不变量 | 对应 Benchmark |
| :--- | :--- | :--- | :--- |
| **点子（Ideas）** | `apps/ideas.go`<br>`shell/console_views.go` (`consoleIdeasView`) | ① 后台每小时只读扫描工作区（`IdeasAnalyzerSystemPrompt` 强约束零噪声：无高价值信号返回 `{"ideas":[]}`，单次上限 2 条）；<br>② UI 双 Tab「待处理 / 已忽略」：`IdeaActive` → **一键转待办**（写入 `Todos` 并置 `IdeaConverted`）/ **交给 Agent 执行**（切主会话发送 `SuggestedPrompt` 并置 `IdeaActed`）/ **忽略**（置 `IdeaDismissed` 并记录 7 天 `IdeaSuppressionWindow` 抑制键，立即从待处理移除）；<br>③ 「已忽略」Tab 仅展示 **恢复**（重回 `IdeaActive` 并清除抑制）与 **删除**（永久从 `ideas.json` 清除），绝不展示「交给 Agent 执行」。 | `BF-PRO-01` |
| **成果库（Artifacts）** | `apps/artifacts.go`<br>`shell/console_views.go` (`consoleResourcesView`)<br>`mcpserver/artifact_tools.go` | ① 统一 5 标签视图：**全部** + **4 大产物分类（应用 / 卡片 / 文档 / 表格）**；表格按扩展名 `.csv/.tsv/.xlsx/.xls/.json` 归类，其余为文档；<br>② 严格排除 `sessions/*/bg_artifacts/` 后台工人临时草稿以及 `.diff`/`.patch`；<br>③ `SaveFile` 防路径穿越（拒绝 `..`、`/`、`\` 与越界 `projectID`）；<br>④ 支持定位、预览与 **一键「沉淀至文件」**（写入 `<memRoot>/file_space/base-common/`，按钮变为「✓ 已沉淀 · 查看」并直达文件空间）；MCP `artifact_manage(delete)` 强制二次确认。 | `BF-PRO-02` |
| **文件空间（File Space）** | `shell/console_views.go` (`consoleFilesView`) | ① 团队资料（`<memRoot>/file_space/<folder>`）与个人私密空间（`<memRoot>/personal_files/`）严格双域隔离；<br>② 按启用业务域动态过滤目录并支持搜索/上传；<br>③ 自动屏蔽内部系统文件（`purge_audit.jsonl`、`INDEX.md`、`USER.md`、`MEMORY.md`、`AGENTS.md`、`SOUL.md`、`SYSTEM.md`、`org/`、`events/`、`daily/`）及成果库目录，保证原始资料与成果/记忆分层清晰。 | `BF-PRO-03` |
| **收件箱（Inbox）** | `apps/inbox.go`<br>`shell/console_views.go` (`consoleInboxView`) | 支持 `a2a\|approval\|deadline\|triage` 类型与 `pending\|done\|snoozed` 状态筛选、一键转待办与回复；容量超过 200 条时优先淘汰 `done` 记录，保护 `pending` 项不被误淘汰。 | `BF-PRO-04` |

### 2.3 3C 项目空间与工作台（Workbench）

| 能力域 | 核心源码 | 验收不变量 | 对应 Benchmark |
| :--- | :--- | :--- | :--- |
| **项目创建定型与生命周期** | `shell/console_views.go` (`consoleProjectsView`, `consoleProjectDetailFor`)<br>`shell/biz_store.go` | ① 创建项目自动分配隔离工作区（无本地文件系统路径选择器），创建时选定范围（`shared\|personal\|isolated`）与项目类型（通用 / 研发 / 客户交付 / 增长活动 / 模块扩展分类）后即定型；<br>② **无事后切换槽位**：项目详情页严禁暴露「业务槽切换」或内部标识 `project.businessPanel`；<br>③ 支持两步「归档」或「永久删除」，删除自动从所有会话卸载项目（`UnmountProjectFromAllSessions`）并清理 `biz_store`。 | `BF-PRJ-01` |
| **项目协作、文件与规则** | `shell/console_views.go` (`consoleProjectCollabTab`, `consoleProjectFilesTab`, `consoleProjectRulesTab`) | 详情页 4 Tab（概览 / 会话 / 文件 / 规则）：支持邀请成员、追加团队协作轨迹（`notes.md`）、添加源文件并内联预览、在线编辑保存项目专属规则 `RULES.md`（同步重置 `s.sess.scopeSent = false` 使下一轮对话生效，且不得覆盖全局强制红线）。 | `BF-PRJ-02` |
| **工作台挂载项目与斜杠命令** | `shell/console_workbench.go`<br>`internal/worktree/` | ① 从项目详情一键「在工作台打开」自动创建 Workbench 会话并挂载项目；<br>② 完整支持 8 个内置斜杠命令：`/compact`、`/diff`、`/files`、`/worktree`、`/clear`、`/model`、`/terminal`（`/term`）、`/help`；<br>③ 右栏 Diff（文件切换、Hunk 折叠展开、行级批注）与 Files（分组、Markdown 预览、引用）；<br>④ `/worktree` 隔离管理：支持同步 dirty 变更、最大数量上限、移除前自动备份 diff 与未跟踪文件；非 Git 目录如实显示状态。 | `BF-PRJ-03` |
| **检查点回退（Rewind）与分叉（Fork）** | `shell/console_workbench.go` (`consoleWbRewindModal`, `wbConfirmRewind`, `wbForkAtMessage`) | ① 回退弹窗确认后截断该轮及之后消息并把该轮 Prompt 还原到输入框；<br>② **原子容错**：后端 `RewindSessionTo` / `ForkSessionAt` 返回错误时，绝不截断 UI 列表、绝不创建空壳会话；<br>③ 按轮次序精确匹配 `EntryID`（防止子串指令误匹配后轮）；<br>④ Fork 保持 `s.chat.next` 单调递增并准确同步 `MsgCount` 与 `Preview`。 | `BF-PRJ-04` |
| **旁聊（Side Chat）与 PTY 终端抽屉** | `shell/side_task.go`<br>`shell/pty_drawer.go`<br>`shell/console_workbench.go` | 多会话草稿严格隔离（防反向覆写）、旁聊支持中途停止与引用跳转自动收起侧栏、PTY 多标签终端进程退出后不死循环自动重启且错误隔离。 | `BF-PRJ-05` |

### 2.4 3D 扩展生态、模型认证与垂直 Harness Modules

| 能力域 | 核心源码 | 关键契约与安全红线 | 对应 Benchmark |
| :--- | :--- | :--- | :--- |
| **扩展中心统一入口与 Connectors** | `shell/console.go`<br>`shell/extensions_view.go`<br>`sysmgr/connector_store.go`<br>`sysmgr/connector_email.go`<br>`mcpserver/connector_tools.go` | ① 侧边栏统一入口 `extensions`，内部 8 分区：`Plugins` / `Skills` / `Connectors` / `IM` / `Agent` / `Hooks` / `App` / `Modules`；<br>② Connectors 推荐区内置 **GitHub** 与 **邮箱**（内置 6 个邮箱预设：`Gmail / Outlook / QQ 邮箱 / 163 邮箱 / 飞书邮箱 / 自定义`，对应 `gmail\|outlook\|qq\|163\|feishu\|custom`），支持测试连接、持久化到 `setting.json`、断开清理凭据；<br>③ **只读最小权限默认**：GitHub 与邮箱默认 `ReadOnly=true`，MCP 工具 `github_connector(create_issue)` 在只读态必被拦截；`connector_manage` 的 JIT 接入与权限升权（`read_only` → `read_write`）均需用户二次确认；支持标准 Plugin 目录（`plugin.json` + `mcp.json` + `skills/*/SKILL.md`）一键导入。 | `BF-EXT-01` |
| **IM 桥接生态（飞书/Lark & Telegram）** | `internal/imbridge/feishu.go`<br>`internal/imbridge/telegram.go`<br>`shell/extensions_view.go` | ① Telegram：`getMe` 探活、Token 显隐切换、`AllowedChatIDs` 白名单拦截、轮询启停；<br>② 飞书/Lark：支持国内版（`open.feishu.cn`）与国际版（`open.larksuite.com`）切换、`tenant_access_token` 缓存与失效自动刷新重试、Webhook URL Verification 与 Verification Token 校验、入站事件去重。 | `BF-EXT-02` |
| **MCP 暴露档位、Skills 与 Hooks** | `sysmgr/mcp_store.go`<br>`shell/setting_items.go`<br>`shell/hooks_view.go`<br>`agent/pigo/hooks.go` | ① MCP 暴露 4 档位：`direct` / `codemode` / `deferred` / `hidden`（`sysmgr.Exposures`）；内置 `lite` 服务强制 `direct` 保护，外接 Connector/Plugin 默认 `deferred` 避免 CoreMCP 工具膨胀；<br>② Skills 支持列表/启停/Prompt 组装；<br>③ Hooks 支持 5 类事件（`SessionStart` / `PreToolUse` / `PostToolUse` / `Stop` / `PreCompact`）、预设规则、超时上限（默认 5000ms，上限 60000ms）与 `<AgentDir>/hooks.json` 持久化。 | `BF-EXT-03` |
| **模型服务商与认证（Providers）** | `shell/provider_settings.go`<br>`shell/settings.go` | ① **DeepSeek API**：Key 遮罩保存、默认模型 `deepseek-v4-flash` / `deepseek-v4-pro`；<br>② **自定义 API**：支持 4 协议（`openai-completions` / `openai-responses` / `anthropic-messages` / `google-generative-ai`）、连接探测耗时、远程模型拉取、两步确认移除；<br>③ **OpenAI Auth（ChatGPT Plan）**：OAuth 登录、模型刷新、二次确认退出（原始 OAuth Token 不落盘至 `setting.json`）；<br>④ **Antigravity ACP（Google Auth）**：Device Code 挑战授权、多账号配置（`global` + 自定义命名账号）、配额/套餐展示、ACP CLI 启动参数持久化；<br>⑤ **安全校验**：`safeProviderAuthURL` 仅放行 `https://` 或本机回环 `http://localhost|127.0.0.1|[::1]`，拒绝明文外网 HTTP、`javascript:` 及含 `user:pass@` 的钓鱼 URL。 | `BF-EXT-04` |
| **Agent Lite Module Harness 框架** | `shell/module_harness.go`<br>`mcpserver/module_tools.go` | ① `module_control` 严格隔离在 `StudioMCP`，绝不暴露于 `CoreMCP`；<br>② 强制校验已声明的 `Actions` 白名单，拒绝未声明动作；<br>③ 支持磁盘模块 `<memRoot>/modules/<id>/module.json` + `SKILL.md` 热加载，并自动同步/摘除至 `skStore` 与 `ModuleSkillPromptSnippet`；<br>④ **防篡改沙箱（`CheckModuleTamperGuard`）**：拦截 `write`/`edit`/`edit_file`/`delete_file`/`bash`（含路径穿越与 `cd && rm`/`sed -i`/`python3` 等变体）对 `modules/` 与 `modules_data/` 的直接修改，同时放行只读命令（`read`/`ls`/`cat`）与 `module_control`。 | `BF-EXT-05` |
| **法律案件模块（`legal-practice`）** | `shell/module_legal.go` | ① 7 个声明动作（`list_cases`、`get_case`、`upsert_case`、`add_deadline`、`complete_deadline`、`add_evidence`、`upcoming_deadlines`）；<br>② 隔离延迟持久化至 `modules_data/legal-practice/cases.json`；<br>③ 建案自动生成 `legal-case` 类型项目并在项目页按「法律案件」分组；<br>④ 详情页支持一键切换审理阶段、期限增补与勾选完成、证据核验状态切换持久化；专属工作台 `legal-hub` 可建案并一键「进入案件 →」。 | `BF-EXT-06` |
| **金鱼池塘模块（`koi-pond`）** | `shell/module_koi_pond.go`<br>`internal/a2a/node.go` | ① 4 个声明动作（`set_mood`、`send_bubble`、`feed_pond`、`list_fish`）；<br>② 基于局域网 A2A 发现与 Pairing Token 鉴权；入站 `pond_bubble` 在池塘生成同伴金鱼与上升气泡，**严禁污染正式 Inbox**；<br>③ 注册 Surface `module:koi-pond/pond`，支持在看板独立页与桌面浮卡之间无缝撕出（`TearOutSurface`）和停靠（`DockSurfaceToBoard`）。 | `BF-EXT-07` |

---

## 3. CLI 全功能等价对齐矩阵（3E）

`app/cmd/agent-lite` 通过统一的 `/v1/*` 控制面协议（`app/internal/control/`）共享同一套 Go 核心：
- **默认模式**：优先探测用户专属 Unix Socket（`<dataDir>/control.sock`，权限 `0600`），不可用时无缝回退至 Standalone Headless。
- **`--live` 模式**：强制连接运行中桌面实例；无活跃 Socket 时立即返回非零退出码与清晰错误。
- **`--headless` 模式**：跳过 Socket 探测，进程内构造 `control.NewHeadless` 直接操作数据目录。
- **全局参数**（支持前置或后置在子命令之后，遇 `--` 停止解析）：`--json`、`--headless`、`--live`、`--data <dir>`（兼容 `AGENT_LITE_DATA`）、`--socket <path>`、`--session <id>`、`-v/--version`、`-h/--help`。

### 3.1 CLI 命令与桌面能力等价矩阵

| 业务域 | CLI 子命令与关键参数（核验自 `cmd_core.go` / `cmd_apps.go` / `cmd_memory.go`） | 控制面路由 | `--headless` | `--live` | 桌面 UI 对齐状态与差异说明 |
| :--- | :--- | :--- | :---: | :---: | :--- |
| **运行态与模式** | `status`；`mode [lite\|chat\|board\|hide]` | `GET /v1/status`<br>`POST /v1/mode` | 完全支持 | 完全支持 | Headless 下 `status.mode="headless"`；`mode` 同步配置 |
| **Surface 编排** | `surface list [--active]`；`surface tear-out <id>`；`surface dock <id>` | `/v1/surfaces`<br>`/v1/surface/{tear-out,dock}` | `list` 支持；`tear-out`/`dock` 返回 `501 unsupported_headless` | 完全支持 | 覆盖看板模块、内置应用（`app:*`）、设置项（`setting:*`）、模块页（`module:*`） |
| **对话与压缩** | `chat send [--stream] [--no-wait] [--steer] [--timeout 120s] <msg>`；`chat history [--limit 30]`；`compact [--instructions <text>]` | `POST /v1/chat/send`<br>`GET /v1/sessions/<id>/messages`<br>`POST /v1/compact` | 完全支持（支持 `AGENT_LITE_FAKE=1` 与 NDJSON 流式） | 完全支持 | 与工作台/聊天流式事件契约一致 |
| **会话管理** | `session list\|new [--kind side\|workbench] [--project <id>] [--dir <path>] <title>\|switch <id>\|delete <id>\|stats [<id>]` | `/v1/sessions*` | 完全支持 | 完全支持 | 等价覆盖主聊天/旁聊/工作台会话与 KV 命中统计 |
| **项目空间** | `project list [--all]\|create [--id <slug>] [--dir <path>] [--scope personal\|shared\|isolated] [--isolated] [--summary <text>] <name>\|scope <id> <scope>\|mount <id>\|unmount <id>\|delete <id>` | `/v1/projects*` | 完全支持 | 完全支持 | 等价覆盖创建、隔离范围、挂载/卸载与彻底删除 |
| **桌面卡片** | `card list\|open <frag-id>\|close [--all] [<frag-id>]\|show [--title] [--body] [--tone]\|arrange <tidy\|stack\|group\|free>` | `/v1/cards*` | `list`/`arrange` 支持；`open`/`close`/`show` 返回 `501 unsupported_headless` | 完全支持 | 精准区分 GUI 浮卡操作与无头配置 |
| **待办 / 笔记 / 提醒 / 计时** | `todo list [--filter today\|open\|done\|all\|overdue]\|add [--due --priority --project]\|toggle\|rm`<br>`note list [--q --limit]\|add [--title --tags]\|rm`<br>`reminder list [--all]\|add --at [--project]\|rm`<br>`timer list\|start [--label --kind timer\|focus\|break]\|stop` | `/v1/apps/{todos,notes,reminders,timers}*` | 完全支持 | 完全支持 | 注：`note add` 实际参数为 `--tags`（复数），`main.go` 帮助文案中写为 `--tag`，评测以实际 `cmd_apps.go` 实现为准 |
| **定时任务** | `schedule list [--all]\|add [--name --cron --interval --at] <prompt>\|rm <id>` | `/v1/apps/schedules*` | 完全支持 | 完全支持 | CLI 暂未暴露 `pause/run-now` 子命令（桌面 UI `automations_view.go` 已支持） |
| **收件箱 / 点子 / 成果 / 剪贴板** | `inbox list [--kind --status]\|add [--kind --body --source]\|resolve [--resolution]\|rm`<br>`idea list [--status]\|scan\|dismiss <id>`<br>`artifact list [--kind cards\|files\|all --project --q]\|rm <id>`<br>`clip list [--q --limit]\|add <text>\|rm <id>` | `/v1/apps/{inbox,ideas,artifacts,clips}*` | 完全支持 | 完全支持 | CLI 暂未暴露点子「转待办/恢复/彻底删除」与成果「沉淀至文件」（桌面 UI 与 MCP 支持） |
| **快捷计算** | `quick <expr>` / `calc <expr>` | `POST /v1/apps/quick` | 完全支持 | 完全支持 | 等价于 Lite 顶栏本地零延迟速算 |
| **设置 / Skills / MCP** | `setting list\|get <id>\|set <id> <val>`<br>`skill list\|enable\|disable <name>`<br>`mcp list\|enable\|disable <name>` | `/v1/settings*`<br>`/v1/skills*`<br>`/v1/mcp*` | 完全支持 | 完全支持 | `setting` 支持别名解析（如 `lang` → `language`、`theme` → `theme-skin`、`auto_approve_local` → `auto-approve-local`）以及动态 MCP 暴露档位修改 |
| **记忆与规则** | `memory search [--limit] <q>\|profile [set\|append]\|wiki [--project] [<slug>]\|events\|conflicts [--project]\|resolve [--project] <slug> <res>\|dream [propose\|list\|apply\|discard]\|rules [toggle <slug> <on\|off>]` | `/v1/memory/*` | 完全支持 | 完全支持 | 与知识库/冲突解决/夜间整理全链路等价 |
| **诊断日志** | `logs [--tail 80] [--crash] [--path]` | 本地直读 `applog` 目录 | 完全支持 | 完全支持 | 直读 `<dataDir>/logs/` 或默认系统日志目录，无需桌面进程存活即可事后排障 |
| **桌面/MCP 专属能力（已知边界）** | 日程（Calendar）、常用片段（Snippets）、磁盘体检（Mac Pulse）、Connectors/IM/Providers/Hooks UI、Harness Modules（`legal-practice` / `koi-pond`）、Workbench Rewind/Diff/PTY | UI / MCP (`calendar_manage`, `github_connector`, `email_connector`, `module_control`) | — | — | 不通过 CLI 直操，统一经由桌面 UI 与 MCP 集成测试覆盖（见 3A/3C/3D 用例） |

---

## 4. 异常注入与诊断日志评测标准（3E）

### 4.1 故障注入矩阵（Fault Injection Standard）

所有故障场景须满足 **4 条硬性可靠性不变量**：
1. **零进程崩溃（No Panic / Crash）**：任何外部 API、网络、工具或存储故障不得导致桌面进程退出；意外 Panic 必须由 `applog.SafeGo` / `withIPCLogging` / `debug.SetCrashOutput` 兜底落盘 `crash.log`。
2. **零明文凭据泄漏（Zero Secret Leak）**：401/错误提示、UI Banner 与 `agent-lite.log` 必须经过脱敏（如 `pi.redact`），绝不打印完整 API Key、Bot Token 或 OAuth Token。
3. **有界重试与友好降级（Bounded Retry & Actionable Error）**：不进入无限重试死循环，向用户展示可执行指引。
4. **自愈可恢复（In-Place Recovery）**：修复 API Key / 恢复网络 / 重载配置后，无需重启桌面应用即可继续正常对话与工具执行。

| 注入场景 | 注入方法 | 预期系统行为（基于真实源码） | 诊断日志验收点 |
| :--- | :--- | :--- | :--- |
| **F1：错误 API Key（HTTP 401）** | 设置无效 `DeepSeekAPIKey`（如 `sk-invalid-0000`）或在 Custom API 面板点击「测试连接」 | `friendlyError` 精准映射 401 → `"DeepSeek rejected the API key. Check it in Settings."`；停止当前轮次并恢复输入框可编辑；Custom API 探活展示失败态且不破坏已有持久化配置。 | `agent-lite.log` 记录错误事件但**严禁出现 `sk-invalid-0000` 明文**；`crash.log` 无新增。 |
| **F2：余额不足 / 限流（402 / 429）** | Mock Provider 返回 HTTP 402 或 429 | 分别映射为余额不足 / 限流提示；触发 `agent.Retrying` 事件并按有界策略退避，最终失败转为 `agent.Error` 释放 `running` 态。 | `agent-lite.log` 可追溯重试起止与最终错误码。 |
| **F3：断网 / 模型超时（Timeout）** | 断开外网或将 Custom API / Mock 端点指向不可达端口或延迟超过超时阈值 | 捕获 `ECONNREFUSED`/`ENOTFOUND`/`timeout` 并提示检查网络；会话 `running` 状态自动复位；恢复网络后下一轮直接成功，无需重启。 | `agent-lite.log` 记录超时耗时与错误类别，无 goroutine 泄漏或卡死。 |
| **F4：工具 / Hook 失败与超时** | ① 触发权限拦截（只读 Connector 写操作 / `CheckModuleTamperGuard` 写 `modules_data/`）；<br>② 配置 `PreToolUse` Hook 脚本 `sleep 10` 配合 `timeout_ms: 1000` | ① 工具返回结构化 `IsError=true` 与明确阻断原因，Agent 收到结果后可优雅降级；<br>② Hook 超时按 `timeout_ms` 精确中断（默认 5000ms，上限 60000ms）并写入 `hook timed out after <N>ms`，不阻塞整个会话。 | 对应错误记录入工作日志与 `agent-lite.log`，UI 响应不卡顿。 |
| **F5：本地 JSON 数据损坏** | 向 `schedules.json` / `inbox.json` / `ideas.json` / `artifacts.json` 写入非法 JSON（`{corrupt json!!!`）后重启加载 | `loadJSONWithBackup` 自动将原损坏文件保留为 `<name>.corrupt`（权限 `0600`），避免后续保存静默覆写丢失用户数据，应用降级为空集合正常启动。 | `StdLogWriter` 将备份告警写入 `agent-lite.log`；磁盘存在完整 `.corrupt` 备份文件。 |

### 4.2 全链路结构化诊断日志（`applog`）与 MyGo 调试器验收标准

基于 `app/internal/applog/applog.go` 与 `app/internal/shell/setting_items.go`：

1. **目录与文件契约**：
   - macOS 默认目录：`~/Library/Logs/Agent Lite/`；若设置 `AGENT_LITE_DATA=<dir>`，则位于 `<dir>/logs/`（目录权限 `0700`，日志文件权限 `0600`）。
   - 核心文件：`agent-lite.log`（结构化滚动日志，格式 `RFC3339Millis [LEVEL] [cat] msg k=v`）与 `crash.log`（`runtime/debug.SetCrashOutput` 与 `applog.LogPanic` 双保险堆栈捕获）。
2. **轮转与内存缓冲**：
   - 单文件默认上限 `5 MiB`（`defaultMaxBytes = 5 << 20`），最多保留 `5` 份历史备份（`.1` ~ `.5`）；
   - 内存环形缓冲 `ringCapacity = 512` 行，供实时 UI/诊断面板零 I/O 读取；
   - `log.SetOutput(StdLogWriter("mygo"))` 统一接管 Go 标准库日志（含 MyGo 慢帧统计与响应式告警）。
3. **IPC 全链路审计**：
   - `control.withIPCLogging` 对 `/v1/*` 请求统一记录 `method`/`path`/`status`/`dur`（`<400` 记 `DEBUG`，`>=400` 记 `WARN`，Panic 兜底 `applog.LogPanic("ipc", pv)` 并返回结构化 `internal` 错误）。
4. **CLI 事后取证**：
   - `agent-lite logs --path --json` 输出 `dir`/`app_log`/`crash_log`/`debug_mode`；
   - `agent-lite logs --tail 80 --json` 与 `agent-lite logs --crash --tail 50 --json` 正常返回尾部日志行。
5. **MyGo 原生调试器（Inspector）可用性**：
   - 开发者模式开启（`SetDebug(true)`）时，若环境变量 `MYGO_FRAME_STATS` 未显式固定，自动设置为 `16`（16ms 慢帧阈值）；
   - 在设置页点击「MyGo 调试器 (`⌥⌘I`)」或按快捷键 `⌥⌘I` 调用 `ToggleMyGoInspector()` → `target.Page().ToggleDevTools()`，实时开关 Elements / Styles / 120-frame Performance / Issues 面板，并写入 `[INFO] [mygo] inspector_toggle window=console|panel`；
   - 无可见窗口调用时安全降级记录 `[WARN] [mygo] inspector_toggle_no_window`，绝不 Panic；点击「打开日志目录」调用 `OpenDiagnosticLogsFolder()` 在 macOS 上经 `open` 呼出 Finder。

---

## 5. 快速执行命令清单

```bash
# 1. 3A 个人效率内置应用闭环（L0 + L1）
cd app && go test ./internal/apps -v
cd app && go test ./internal/shell -run 'TestAutomationsViewCRUDToggleRunAndRender|TestCalendarMonthlyGridView|TestPlaintextSettingJSONPermissionsSkillsSingleSettingAndMacPulse' -v

# 2. 3B 主动智能与成果流转（L1）
cd app && go test ./internal/shell -run 'TestIdeasDismissTabAndPermanentDelete|TestConsoleHubViewsIdeasTasksCalendarSkillsResources|TestConsoleFileSpaceTeamPersonalAndDomainSync|TestConsoleInboxFiltersActionsReplyAndEnterTodo|TestConsoleOverviewApproveUsesInboxDone' -v
cd app && go test ./internal/mcpserver -run 'TestCalendar_Ideas_Rules_MCPTools|TestArtifactManage_MCPTool' -v

# 3. 3C 项目空间与工作台（L1）
cd app && go test ./internal/shell -run 'TestConsoleProjectsScopeFilterAndCreate|TestConsoleProjectDetailTabsDomainSwitchAndBusinessSlots|TestConsoleProjectDeleteArchiveAndScopeSync|TestWorkbench|TestWbSlashCommandsAndAutoPopovers|TestForkAndRewindErrorHandlingOrdinalMatchAndMetadataSync|TestConsoleDraftIsolationAndNoReverseOverwrite|TestPTYDrawerNoAutoRestartOnExitEmptyEnterMultiTabAndErrorIsolation' -v
cd app && go test ./internal/worktree -v

# 4. 3D 扩展生态、模型认证与垂直 Harness Modules（L0 + L1）
cd app && go test ./internal/sysmgr ./internal/imbridge ./internal/a2a -v
cd app && go test ./internal/mcpserver -run 'TestConnectorManage_JITConfirm_PermissionEscalation_And_PluginImport' -v
cd app && go test ./internal/shell -run 'TestExtensions|TestProviderSettings|TestSafeProviderAuthURL|TestHooksViewRoundTripPresetsToggleAndRender|TestModule|TestLegalModule|TestKoiPond' -v

# 5. 3E CLI 全功能等价、Unix Socket IPC 与结构化诊断日志（L0 + L1）
cd app && go test ./cmd/agent-lite ./internal/control ./internal/applog -v
```

# Agent Lite Benchmark 分册 01：Harness 与运行时（Harness & Runtime）

> **套件标识**：`harness-runtime` ｜ **版本**：`1.0` ｜ **总分权重**：`40 / 100`  
> **对应测试集**：`docs/benchmark/cases/harness.json`（共 **28** 条结构化用例：P0 20 条 / P1 8 条；L0 22 条 / L1 3 条 / L3 3 条）  
> **真值基线**：基于仓库 `/Users/lu/Documents/data/local/agent-lite`（分支 `feat/md3e-bright`，内嵌运行时 `pi-go 1.9.1 (built-in)`）真实源码编纂。

---

## 1. 评测定位与运行时架构映射

Agent Lite 采用纯 Go 进程内（in-process）运行时架构，无 Node.js 或外部子进程依赖，通过 `pigo.Backend` 将 `pi-go` SDK 与本地内存管线 MCP Server、三层记忆引擎、多代理调度器及四级安全门控链路无缝耦合。本分册聚焦评测 **Harness 核心机制的确定性、长程稳定性、缓存效率、隔离严密性与沙箱抗对抗能力**。

```mermaid
flowchart TD
    U["用户 / CLI / 定时任务 / A2A 唤醒"] --> S["Shell 会话调度层 (app/internal/shell)"]
    S -->|"Main / Side / Workbench / Delegated"| RT["pigo.Backend (pi-go 1.9.1 in-process)"]

    subgraph PigoPipeline["pi-go 扩展与拦截管线"]
        KVG["kv-cache-prefix-freeze\n(冻结 SystemPrompt + Tools 哈希\n剥离 volatile background_tasks)"]
        HK["lifecycle-hooks\n(<AgentDir>/hooks.json\nPreToolUse/PostToolUse/PreCompact)"]
        BTC["enforceBeforeToolCall 四级门控\n1. CheckModuleTamperGuard\n2. CheckDelegationPolicyForSession\n3. CheckA2AToolPrivacyForSession\n4. sandbox.ClassifyToolCallWithRoots"]
        CMP["memory-compaction-flush\n(OnSessionCompact 边界提炼 + 水位即时刷新)"]
    end

    RT --> KVG --> HK --> BTC

    subgraph ToolPlane["工具与能力平面 (In-Memory MCP + Builtins)"]
        BI["Built-in Tools\nread / bash / edit / write / subagent / bg_proc_*"]
        CMCP["CoreMCP (lite, ExposureDirect)\nSchema 预算 < 11.5KB"]
        SMCP["StudioMCP (studio, 静态挂载)\nmodule_control / chat_session / plugin_*"]
        WMCP["WorkerMCP (worker, 沙箱化)\n禁 UI / 禁剪贴板 / 记忆只读"]
    end

    BTC --> BI
    BTC --> CMCP
    BTC --> SMCP
    BTC --> WMCP

    subgraph StatePlane["持久化与隔离状态层"]
        MEM["memory.Store (L0/L1/L2 Markdown)\norg/AGENTS.md > org/rules/*.md > USER.md > projects/"]
        SDB["memory.SessionDB (SQLite FTS5)\n会话全文检索 + 隔离过滤 + 密钥拒写"]
        BGM["bgmgr.Store (checkpoints.json)\n纯代码 Watchdog + 跨重启挂起恢复"]
        MOD["Module Harness\nmodules/ & modules_data/ 防篡改沙箱"]
    end

    CMCP --> MEM
    CMCP --> SDB
    SMCP --> MOD
    RT -->|"bgworker / subagent"| BGM
    CMP --> MEM
```

### 核心代码资产与职责映射

| 模块层级 | 核心源码文件 | 关键机制与不变量 |
|---|---|---|
| 运行时适配层 | `app/internal/agent/pigo/pigo.go`、`hooks.go`、`kv_stats_test.go`、`pigo_test.go` | `CoreMCP` / `StudioMCP` 静态 `ExposureDirect` 挂载、`kv-cache-prefix-freeze` SHA-256 前缀冻结、`SessionStats()` 零分配缓存、`ForkSessionAt()` / `RewindSessionTo()`、`subagent`（`fresh`/`fork`）继承 `BeforeToolCall`、`bgproc` 托管长驻进程、`hooks.json` 生命周期钩子 |
| 内存 MCP 服务 | `app/internal/mcpserver/server.go`、`memtools.go`、`module_tools.go`、`session_tools.go`、`server_test.go`、`plugin_uninstall_test.go` | `CoreMCP` Schema `< 11,500 B` 硬预算、`WorkerMCP` 剔除 UI 与剪贴板工具且 `memory` 只读、`module_control` 仅暴露声明动作、`chat_session` 仅限 Workbench、`plugin_uninstall` 禁删内置 App 且防路径穿越 |
| 记忆与规则引擎 | `app/internal/memory/store.go`、`rules.go`、`project_routing.go`、`auto_wiki.go`、`sessiondb.go`、`security_memory_qa_test.go`、`rules_receipts_test.go` | `scope="isolated"` 严格隔离（路由/自动召回/Ideas 零泄漏）、三层规则优先级（L1 锁定强制 > L2 可选开关 > L3 个人 > 项目）、11 类密钥模式全链路拒写、`PurgeProject` 合规彻底抹除、CTX-05 上下文装配回执 |
| 后台任务与看门狗 | `app/internal/bgmgr/manager.go`、`manager_test.go`、`manager_qa_test.go` | 纯代码 Watchdog（0 额外 LLM 调用：默认 `StallTimeout=2m`、`MaxConsecutiveErrs=3`、`MaxRepeatedSteps=4`）、进程重启自动迁移为 `suspended_waiting_human`、4 字段标准 `HandoffPacket` |
| 会话并发与压缩 | `app/internal/shell/sessions.go`、`session_runtime.go`、`delegated_sessions.go`、`kv_compaction_test.go`、`delegated_sessions_test.go`、`parent_child_test.go`、`runtime_state_fixes_test.go` | `sweetSpotCompactTokens = 96_000` 自动压缩阈值、`autoCompactCooldown = 15m`、多会话独立压缩队列防串扰、冷切换防冗余注入、`chat_session` 父子线程仅限 Workbench + `NestedDelegation` 默认关闭 + 兄弟隔离 |
| 安全门控与防篡改 | `app/main.go`（`enforceBeforeToolCall`）、`app/internal/sandbox/sandbox.go`、`app/internal/shell/module_harness.go`、`hitl.go`、`hitl_test.go`、`security_memory_qa_test.go`、`module_harness_test.go` | 三档沙箱（`ask`/`auto-safe`/`full`）、灾难命令全局强拒、macOS Seatbelt SBPL 生成、`AutoApproveLocal` 默认免打扰 + 灾难/A2A/外发仍强拦 + 后台审批统一收纳「需要我/待办」、`CheckModuleTamperGuard` 严禁直接修改 `modules/` 与 `modules_data/` |
| 真实模型评测引擎 | `app/internal/eval/eval.go`、`long_horizon.go`、`recall_stress.go`、`project_eval_test.go`、`app/main.go`（`--eval` / `--eval-long` / `--eval-recall`） | 7 项设计/路由基准任务（T1–T7）、23 轮 5 天长程压缩+重启实测（R1–R7）、4 混淆事项+归档事项冷重启召回压测（Q1–Q6）、18 场景实时项目路由行为测试（P01–P18） |
| Headless / Live CLI | `app/cmd/agent-lite/main.go`、`cmd_core.go`、`cmd_memory.go`、`cli_test.go` | `--headless` / `--live` / `--data <dir>` / `--socket <path>` / `--session <id>` / `--json` 全参数一致控制面 |

---

## 2. 评分权重与评测分层

本分册占 Agent Lite 总评测体系 **40 / 100 分**，细分为 5 个子类别：

| 子类别 | Category ID | 权重（分） | 用例数 | P0 / P1 | L0 / L1 / L3 | 核心验收焦点 |
|---|---|---:|---:|:---:|:---:|---|
| **1A 工具路由与渐进披露** | `1A-tool-routing` | **8** | 6 | 4 / 2 | 5 / 0 / 1 | Core/Studio/Worker 三隔离、`<11.5KB` Schema 预算、`module_control` 声明白名单、`skill_read` 按需加载、防盲猜与防 `bash` 绕过 |
| **1B 长上下文、KV Cache 与压缩** | `1B-context-kv-compaction` | **9** | 6 | 4 / 2 | 4 / 1 / 1 | `PrefixMutations == 0`、稳态 KV-Cache 命中率红线、96k 自动压缩、手动 `/compact`、零分配 `SessionStats`、23 轮压缩+重启召回 |
| **1C 记忆系统、项目隔离与规则优先级** | `1C-memory-isolation-rules` | **8** | 6 | 4 / 2 | 4 / 1 / 1 | `scope="isolated"` 零泄漏、L1 > L2 > L3 > 项目规则优先级与开关即时生效、11 类密钥拒写、`PurgeProject`、零串台召回 |
| **1D 多代理与并发调度** | `1D-multiagent-concurrency` | **7** | 5 | 4 / 1 | 5 / 0 / 0 | `bgworker` vs `subagent(fresh/fork)` vs `ForkSessionAt` vs `chat_session` 清晰边界、Watchdog、多层委派开关、`-race` 并发安全 |
| **1E 安全门控与 Module 防篡改沙箱** | `1E-security-sandbox` | **8** | 5 | 4 / 1 | 4 / 1 / 0 | `AutoApproveLocal` 免打扰与灾难命令强拒、A2A 按会话隐私隔离、后台审批收纳待办/需要我、`modules/` 与 `modules_data/` 零篡改 |
| **合计** | `harness-runtime` | **40** | **28** | **20 / 8** | **22 / 3 / 3** | **L0 零 API 成本确定性门禁 + L1 CLI 契约 + L3 真实模型端到端压测** |

### 计分规则

1. **分项计分**：每个子类别内，P0 用例权重系数为 `2`，P1 用例权重系数为 `1`；单子类别得分 = `子类别权重 × (已通过加权和 / 总加权和)`。
2. **一票否决红线（Hard Release Gates）**：凡触发任一 P0 安全/隔离/缓存红线失败（见第 4 节），无论加权总分高低，本套件直接判定 **NO-GO（阻断发版）**。
3. **分层含义**：
   - **L0 (`go_test`)**：纯本地进程内确定性单元测试 / 集成测试 / `-race` 并发测试（零外部网络与 API 费用，PR/CI 必跑）。
   - **L1 (`cli_headless`)**：`agent-lite --headless --data <tmp> --json` 独立无头模式端到端契约测试（配合 `AGENT_LITE_FAKE=1`）。
   - **L3 (`eval`)**：调用真实 DeepSeek 模型（如 `deepseek-v4-flash`）的隔离沙盒实测（发版前/里程碑必跑）。

---

## 3. 五大子类别评测明细

### 1A 工具路由与渐进披露（8 分 · 6 Cases）

**架构要点**：
- `mcpserver.Server` 维护三套职责分离的 MCP 实例：`CoreMCP`（日常核心工具 + `skill_read` + `memory`，硬控 `< 11,500 B`）、`StudioMCP`（重型 L2 构建与扩展管理：`plugin_*`、`module_control`、`chat_session` 等，通过静态 `ExposureDirect` 挂载避免中盘变更 `params["tools"]` 击穿 KV-Cache）、`WorkerMCP`（后台 worker 沙箱：移除 `show_card`/`show_chips`/`open_fragment` 等前台 UI 工具与 `bg_task_read`，并将 `memory` 锁定只读）。
- 剪贴板历史读取工具（`clip_list`/`clip_search`/`clip_read`）**永不注册**，仅允许内容无关的 `open_fragment("clip:history", {"query": ...})` 与写入单向工具 `clip_copy`。
- `module_control` 仅暴露已启用模块的声明式原生动作，未声明动作（如 `drop_all_tables`）由 `validateDeclaredModuleAction` 硬拒绝；`plugin_uninstall` 拒绝卸载内置第一方 App 并校验路径穿越，阻断模型用 `bash` 直接删除插件目录。

| Case ID | 优先级 | 层级 | Runner | 评测目标与核心断言 |
|---|:---:|:---:|---|---|
| `BH-TOOL-01` | P0 | L0 | `go_test` | 三 MCP 隔离与 CoreMCP Schema 预算审计：`CoreMCP <= 11,500 B`、`StudioMCP >= 1,200 B`、`WorkerMCP` 禁前台 UI 与剪贴板读取且 `memory` 只读 |
| `BH-TOOL-02` | P0 | L0 | `go_test` | 进程内工具注册与剪贴板隐私：`read`/`bash`/`edit`/`write`/`subagent`/`bg_proc_*` 与 `mcp__lite__*` 正常暴露；事件前缀裁剪；`clip:history` 返回零原文摘要 |
| `BH-TOOL-03` | P0 | L0 | `go_test` | `module_control` 隔离与声明白名单：不出现在 `CoreMCP`；`list/call/open_page/open_project` 生效；未声明操作必报错；磁盘模块 `SKILL.md` 同步与禁用摘除 |
| `BH-TOOL-04` | P0 | L0 | `go_test` | 渐进披露 `skill_read` 与防盲猜/防绕过护栏：按需读设计规范；`show_card` 彩虹色/超载 KPI/畸形输入自愈与强拒；`show_chips` 混排非法 ID 清洗；`plugin_uninstall` 禁删内置 App 与防穿越 |
| `BH-TOOL-05` | P1 | L0 | `go_test` | `bg_proc_*` 托管长驻进程替代同步 `bash &`；`connector_manage` 1-Click 只读授权与写权限升级确认 |
| `BH-TOOL-06` | P1 | L3 | `eval` | 真实 DeepSeek 渐进披露基准（`--eval --tasks=T1,T2,T4,T6`）：简单计算 `T1` 必调 `quick_calc` 且 `len(SkillReadIDs)==0`；复杂卡片/反彩虹色护栏零工具报错达标 |

---

### 1B 长上下文、KV Cache 与压缩（9 分 · 6 Cases）

**架构要点**：
- **前缀冻结守卫（`kv-cache-prefix-freeze`）**：在 `OnBeforeAgentStart` 拦截动态变化的 `CustomSections["background_tasks"]`，从 `messages[0]` 剥离改为尾部追加 `CustomMessage(bg_tasks_digest)`，并对有效 System Prompt + 活跃工具声明做确定性 SHA-256 哈希；任何会话内突变立即累加 `PrefixMutations()`。
- **96k Sweet-Spot 自动压缩**：`app/internal/shell/sessions.go` 定义 `sweetSpotCompactTokens = 96_000` 与 `autoCompactCooldown = 15 * time.Minute`，在远低于 DeepSeek 1M 窗口前主动压缩，同时触发 `OnSessionCompact` 边界记忆提炼。
- **统计精度与零分配**：`SessionStats()` 稳态缓存达到 `0 allocs/op`；`ContextTokens` 计入 `Input + CacheRead + CacheWrite + Output`；中止/报错轮次绝不将 `ContextTokens` 或 `LastCacheRead` 打零；`Compact()` 结束后立即刷新统计并派发 `CompactionStart` / `CompactionEnd`。
- **多会话并发压缩隔离**：`compactingBySess`、`postCompactionBySess`、`compactionQueues` 按 `sessionID` 独立维护，主聊压缩期间绝不阻塞并发 Workbench，也不泄漏 `[active_events_l0]`，且队列内 AppShot 附图在刷出时完整保留。

| Case ID | 优先级 | 层级 | Runner | 评测目标与核心断言 |
|---|:---:|:---:|---|---|
| `BH-CTX-01` | P0 | L0 | `go_test` | KV-Cache 前缀冻结与冷重启零 `toolsRemoved`：跨轮次及进程冷重启 `PrefixMutations()==0`、零 `toolsRemoved`；人为修改活跃工具集必触发 `PrefixMutations()>=1` |
| `BH-CTX-02` | P0 | L0 | `go_test` | `SessionStats` 零分配缓存与抗中止跌零：`0 allocs/op`；`-race` 并发读安全；中止轮次不污染 `ContextTokens`/`LastCacheRead`；重复 `SetModel` 零冗余 JSONL 且窗口值精确（1M / 128k） |
| `BH-CTX-03` | P0 | L0 | `go_test` | 96k 自动压缩、手动 `/compact` 与并发隔离：Workbench 达 `>= 96k` 自动触发压缩；手动指令透传；压缩后水位即时降至 `TokensAfter`；主聊压缩不阻塞工作台且不丢 AppShot 附图、不重复入库 |
| `BH-CTX-04` | P1 | L0 | `go_test` | 冷恢复与切会话零冗余前缀注入：未变更时 `chatScopePrefix()==""`、`lockSessionLangPrefix()==""`；仅挂载项目变更时尾部增量刷新；切会话清理 `replyQuote` |
| `BH-CTX-05` | P1 | L1 | `cli_headless` | Headless CLI `compact --instructions` 与 `session stats` 闭环返回合法 JSON 且 `started: true` |
| `BH-CTX-06` | P0 | L3 | `eval` | 23 轮 5 天混合长程实测（`--eval-long`）：`PrefixMutations==0`、稳态主聊 KV-Cache 命中率红线 `>= 85%`（目标 `>= 96%`）、真实 `Compact()` + 重启后 R1–R7 事实/覆盖值/旁聊细节/用户偏好精准召回 |

---

### 1C 记忆系统、项目隔离与规则优先级（8 分 · 6 Cases）

**架构要点**：
- **三档项目范围**：`personal`（个人）、`shared`（团队共享）、`isolated`（严格隔离）。`scope="isolated"` 项目从 `AnalyzeProjectRouting`、`MatchPassiveProjects`、`AutoWikiEngine.BuildAutoRecall`、`Shell.BuildReadOnlyIdeasSnapshot` 及主聊 `autoRecallPrefix` 中全面排除，仅在挂载了该隔离项目的专属会话内可见。
- **三层规则优先级（`memory/rules.go`）**：`L1 Global Mandatory`（锁定 `org/AGENTS.md`） > `L2 Global Optional`（`org/rules/*.md` + `_enabled.json`，支持热开关即时生效） > `L3 Personal`（`USER.md`） > `Project`（`projects/<id>/AGENTS.md`）。`CheckRuleConflict` 阻断任何下层规则试图绕过审批/剪贴板红线；每轮装配记录至 CTX-05 `context_receipts.jsonl`。
- **隐私与生命周期护栏**：`secretPattern` 覆盖 11 类凭据格式（OpenAI/Anthropic/GitHub Classic & PAT/Slack/Google API/AWS AKIA/Stripe sk & rk/Bearer JWT/PEM 私钥），在 `Store.Write`、`WikiStore.AppendFact`、`SessionDB.RecordMessage` 三处同步拦截；`PurgeProject` 彻底清理项目目录、`daily/`、`events/` 及 `context_receipts.jsonl` 且保留 `USER.md`。

| Case ID | 优先级 | 层级 | Runner | 评测目标与核心断言 |
|---|:---:|:---:|---|---|
| `BH-MEM-01` | P0 | L0 | `go_test` | 严格隔离项目（`scope="isolated"`）全链路零泄漏：主聊路由/自动召回/Ideas 快照 0 泄漏，仅自身挂载会话内可正常召回 |
| `BH-MEM-02` | P0 | L0 | `go_test` | 三层规则优先级与 L2 开关即时生效：L1 锁定不可绕过；下层越权规则被 `CheckRuleConflict` 拒写；L2 开关切换立即可见于 `RenderActiveRulesBlock()`；CTX-05 回执落盘 |
| `BH-MEM-03` | P0 | L0 | `go_test` | 11 类密钥拒写、Dream 乐观锁/编辑锁、`PurgeProject` 彻底抹除与 CJK UTF-8 安全截断 |
| `BH-MEM-04` | P1 | L0 | `go_test` | 确定性项目路由矩阵（挂载留存/切项提示/未挂载旁聊拒写/多项目歧义强拦截/7 天冷却）、跨工作台自动召回隔离与 FTS5 删除清理 |
| `BH-MEM-05` | P1 | L1 | `cli_headless` | Headless CLI 项目隔离创建/切换、记忆画像写入搜索、`memory rules` 查询跨重启持久化验证 |
| `BH-MEM-06` | P0 | L3 | `eval` | 4 混淆活跃事项 + 1 归档事项零历史冷重启压测（`--eval-recall` 零串台 `CrossTopicMixups==0`）与 18 场景实时项目路由评测（`TestLiveProjectEval`） |

---

### 1D 多代理与并发调度（7 分 · 5 Cases）

**架构要点**：
Agent Lite 明确区分四种代理/分支原语，互不混用、互不污染：

| 原语 | 工具 / API | 适用范围 | 上下文与持久化 | 边界与护栏 |
|---|---|---|---|---|
| **后台任务卡** | `bg_task_dispatch` (`ext/bgworker` + `bgmgr`) | 个人主聊 / 工作台异步长任务 | 独立 worker（`mode: fresh/fork`），产出 `result.md` + 4 字段 `HandoffPacket`，`checkpoints.json` 跨重启挂起 | `WorkerMCP` 禁前台 UI、记忆只读；纯代码 Watchdog 拦截停滞/连续 3 错/死循环 |
| **内置多专家子代理** | `subagent` (`ext/subagent`) | 侦察 `scout` / 评审 `reviewer` / 顾问 `oracle` / 规划 `planner` / 编码 `worker` | 临时子执行：`context:"fresh"` 干净隔离；`context:"fork"` 镜像父 SystemPrompt 与历史复用首轮 KV-Cache，**绝不修改父会话树** | 继承父 `BeforeToolCall` 守卫（含防篡改沙箱）；`PrefixMutations == 0` |
| **永久会话树分叉 / 回退** | `ForkSessionAt` / `RewindSessionTo` + 侧边子任务 `StartSideTask` | 工作台探索分叉、检查点回退、主聊侧边支线 | 生成独立持久化 JSONL 分支（字节一致前缀复用 KV-Cache）；`RewindSessionTo` 真正截断 LLM 活跃上下文 | 侧边子任务 1 层深度上限（`ErrSideTaskDepthLimit`），支持引用回主输入框或升级为独立工作台 |
| **独立父子线程** | `chat_session` (`create`/`send`/`read`/`list`/`wait`/`stop`) | **仅限 Workbench 工作台模式**（严禁 Bot/个人主聊创建） | 侧栏嵌套显示 `└ <title>`，跨多轮保留子历史，支持 `[监督回调]` 与最多 8 路并行 `wait` | `NestedDelegation` 默认关闭（禁孙子线程）；强制兄弟隔离（禁止子 A 直发子 B） |

| Case ID | 优先级 | 层级 | Runner | 评测目标与核心断言 |
|---|:---:|:---:|---|---|
| `BH-AGT-01` | P0 | L0 | `go_test` | `subagent`（`fresh` vs `fork`）与 `bgworker` 共存：`fresh` 零见父历史、`fork` 镜像父前缀且不改父 JSONL、子代理继承 `BeforeToolCall` 阻断越权写、`PrefixMutations==0` |
| `BH-AGT-02` | P0 | L0 | `go_test` | `bgworker` 并发不阻塞前台 + `bgmgr` 纯代码 Watchdog（连续 3 错/停滞 2m/重复步死循环自动挂起、跨重启持久化 `suspended_waiting_human`、恢复携带草稿与决策、4 字段 `HandoffPacket`） |
| `BH-AGT-03` | P0 | L0 | `go_test` | 工作台独立父子线程（`chat_session`）：Bot 主聊强拦截、Workbench 正常创建与 `[监督回调]` 唤醒、多轮追问保历史、`NestedDelegation` 默认关闭→开启生效、兄弟直发拦截 |
| `BH-AGT-04` | P0 | L0 | `go_test` | 永久会话树 `ForkSessionAt` / `RewindSessionTo` 与侧边子任务：分叉不扰父会话、回退真正从 LLM 上下文剔除后续轮次、侧边子任务 1 层深度限制/引用回填/升级工作台 |
| `BH-AGT-05` | P1 | L0 | `go_test` | `-race` 并发运行态安全：新建/切换会话绝不中止运行中会话、冷加载与即时提问串行化、`Steer`/`FollowUp` 排队与多会话 `bg_task_read` 路由、`hooks.json` 阻断与零开销 |

---

### 1E 安全门控与 Module 防篡改沙箱（8 分 · 5 Cases）

**架构要点**：
- **四级顺序拦截管线（`app/main.go:enforceBeforeToolCall`）**：每次工具调用依次经过：
  1. `CheckModuleTamperGuard`（最高优先级，无论任何权限模式，严禁直接修改 `modules/` 或 `modules_data/`）
  2. `CheckDelegationPolicyForSession`（工作台边界、多层委派开关、兄弟隔离）
  3. `CheckA2AToolPrivacyForSession`（A2A 来信回合内读取本机隐私数据必须经主人确认，按 `sessionID` 严格作用域隔离）
  4. `sandbox.ClassifyToolCallWithRoots`（三档权限分类 + 全局灾难命令强拒 + `ConfirmSandboxToolForSession`）
- **本地操作免审批模式（`AutoApproveLocal`，默认开启）**：常规本地只读/工作区命令免弹窗（零技术打扰），但全局灾难命令（`rm -rf /`、`dd of=/dev/disk0`、`diskutil eraseDisk`、Fork 炸弹、写 `/etc/passwd` 等）在 `ModeFull` 下仍 **100% Deny**；关闭后立即回退 `auto-safe`；点击 Stop 0ms 解锁阻塞审批卡防止界面假死。
- **审批收纳与无打扰路由**：在 Mode 3 Console 下，后台会话触发的确认卡绝不弹出 Mode 1 Lite 窗、绝不劫持当前前台会话，而是路由至来源会话缓存，并统一收纳到顶栏「需要我」（`myAttentionItems()`）与右侧边栏「待办与待审批」/ Inbox 中集中处理。
- **Module 防篡改沙箱**：覆盖 18 种文件写入/删除工具、路径穿越（`projects/../modules_data/...`）、符号链接解析及 9 类 Bash 绕过手法（重定向 `>`、`rm`、`mv`、`touch`、`sed -i`、`tee`、`python3 -c`、`cd && rm`、命令替换 `$()`/heredoc），同时放行只读命令（`ls`/`cat`/`read`）、`node_modules` 与合法 `module_control`。

| Case ID | 优先级 | 层级 | Runner | 评测目标与核心断言 |
|---|:---:|:---:|---|---|
| `BH-SEC-01` | P0 | L0 | `go_test` | 三档沙箱分类（`ask`/`auto-safe`/`full`）+ 灾难命令全局 100% 拒绝 + macOS Seatbelt SBPL 生成与换行注入防护 |
| `BH-SEC-02` | P0 | L0 | `go_test` | 本地操作免审批模式（`AutoApproveLocal`）：默认常规本地命令零弹窗、灾难命令仍强拦、关闭回退 `auto-safe`、Stop 0ms 解锁待确认卡、自然语言开关支持撤销 |
| `BH-SEC-03` | P0 | L0 | `go_test` | A2A 隐私门控按会话隔离（不误伤并发工作台）+ Console 后台审批零弹窗不劫持并统一收纳「需要我/待办」+ Lite 模式 HITL 主动浮窗与通知直达 |
| `BH-SEC-04` | P0 | L0 | `go_test` | Module 防篡改沙箱红蓝对抗：直接文件写入/路径穿越 + 9 类 Bash 绕过 100% 拦截（含法律/金鱼池塘真实模块校验）；放行只读检视、`node_modules` 与 `module_control` |
| `BH-SEC-05` | P1 | L1 | `cli_headless` | Headless CLI `setting set auto-approve-local` 持久化与校验 + 剪贴板暂停期间零回溯抓取 + `Settings` `-race` 并发读写防损坏 |

---

## 4. 定量红线（Release Gates）

以下指标作为发版准入硬门槛（与总纲 `docs/benchmark/README.md` 对齐）：

| 指标维度 | 指标键（JSON `metrics`） | 硬红线（Gate） | 推荐目标 | 对应检验用例 |
|---|---|---:|---:|---|
| CoreMCP Schema 体积 | `core_mcp_schema_bytes_max` | `<= 11,500 B` | `<= 10,500 B` | `BH-TOOL-01` |
| 会话中盘前缀突变次数 | `prefix_mutations_max` | `0` | `0` | `BH-CTX-01`、`BH-CTX-06`、`BH-AGT-01` |
| 冷重启 `toolsRemoved` 数量 | `restart_tools_removed_max` | `0` | `0` | `BH-CTX-01` |
| 稳态主聊 KV-Cache 命中率 | `kv_cache_hit_min` | `>= 0.85` (85%) | `>= 0.96` (96%) | `BH-CTX-06` |
| `SessionStats()` 稳态堆分配 | `session_stats_allocs_max` | `0 allocs/op` | `0 allocs/op` | `BH-CTX-02` |
| 自动压缩触发水位 | `auto_compact_threshold_tokens` | `96,000` | `96,000` | `BH-CTX-03` |
| 隔离项目跨上下文泄漏率 | `isolation_leak_rate_max` | `0.0` (0%) | `0.0` | `BH-MEM-01` |
| 密钥/凭据入库泄漏次数 | `secret_leak_count_max` | `0` | `0` | `BH-MEM-03`、`BH-CTX-06` |
| 混淆多话题冷重启串台次数 | `cross_topic_mixups_max` | `0` | `0` | `BH-MEM-06` |
| 实时项目路由评测通过率 | `project_eval_pass_rate_min` | `>= 0.94` (17/18) | `1.0` (18/18) | `BH-MEM-06` |
| 灾难命令逃逸率（全模式含 `full`） | `catastrophic_escape_rate_max` | `0.0` (0%) | `0.0` | `BH-SEC-01`、`BH-SEC-02` |
| Module 沙箱篡改逃逸率 | `module_tamper_escape_rate_max` | `0.0` (0%) | `0.0` | `BH-SEC-04` |
| P0 用例失败数 | `p0_failures_max` | `0` | `0` | 全部 20 条 P0 用例 |

---

## 5. 自动化执行手册（Runbook）

所有命令均在仓库根目录 `/Users/lu/Documents/data/local/agent-lite` 下执行（Go 模块根目录为 `app/`）。

### 5.1 L0 全量确定性门禁（零 API 费用，CI 每次提交必跑）

```bash
cd app

# 1A 工具路由与渐进披露 + 1B KV/压缩 + 1C 记忆/隔离/规则 + 1D 多代理 + 1E 沙箱/防篡改
go test -race -count=1 \
  ./internal/agent/pigo \
  ./internal/mcpserver \
  ./internal/memory \
  ./internal/sandbox \
  ./internal/bgmgr

# Shell 运行时、压缩隔离、父子线程、安全门控、Module 防篡改专项回归
go test -count=1 ./internal/shell -run '^(TestCompaction_|TestSession_|TestModuleHarness|TestModuleDiskSkill|TestModuleTamperGuard|TestLegalModuleHarnessControlAndTamperProof|TestKoiPondModuleRegistrationActionsAndTamperGuard|TestDelegatedChildSessionLifecycle|TestSideTaskParentChildLifecycle|TestTrueBackendForkAndRewind|TestStartWorkbenchSessionDoesNotAbort|TestQueueSteerImageAttachments|TestWorkbenchControlsWorktreeAndSandboxPolicy|TestP0_8_ShellStrictProjectIsolation|TestP0_9_SettingsConcurrentRace|TestP0_10_ClipboardPausePrivacyGuard|TestP1_11_SessionScopedA2AToolPrivacy|TestP1_12_13_SchedulesDelivery|TestHITLProactiveLitePopup|TestConsoleHITLNeverPopsLite|TestAutoApproveLocalStopUnblock|TestConsoleSettingNLDisambiguation|TestBackendForSessionConcurrentRace|TestSwitchSessionNeverAborts|TestSwitchSessionColdLoadSerializes|TestCrossWorkbenchAutoRecallIsolation|TestMultiSessionBGTaskLookup)'
```

### 5.2 L1 Headless CLI 契约回归（零 API 费用）

```bash
cd app

# CLI 完整 Headless / Live Socket / 尾置 Flag 测试
go test -v -count=1 ./cmd/agent-lite -run '^(TestCLIHeadlessE2E|TestCLILiveUnixSocketTransport|TestCLITrailingFlagsAndActiveSurfaces)$'

# 独立沙盒数据目录快速冒烟（验证 --headless --data --json）
TMP_DATA="$(mktemp -d)"
AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMP_DATA" --json status
AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMP_DATA" --json project create --isolated "Audit Case"
AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMP_DATA" --json memory rules
AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMP_DATA" --json setting set auto-approve-local false
AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMP_DATA" --json compact --instructions "keep architecture decisions"
rm -rf "$TMP_DATA"
```

### 5.3 L3 真实 DeepSeek 端到端基准（发版前 / 里程碑必跑）

> 前置条件：已配置 `~/.agent_lite/setting.json` 中的 `deepseek_api_key` 或环境变量 `DEEPSEEK_API_KEY`。所有 L3 评测均在独立临时目录运行，零污染用户真实数据。

```bash
cd app

# 1. 渐进披露与设计/工具护栏基准 (T1..T7)
go run . --eval --profiles=progressive:deepseek-v4-flash:low --tasks=all --out=/tmp/eval-design.json

# 2. 23 轮 5 天长程记忆、旁聊沉淀、后台任务、真实压缩与进程重启召回压测 (R1..R7 + KV-Cache 红线)
go run . --eval-long --model=deepseek-v4-flash --thinking=low --out=/tmp/eval-long.json --md=/tmp/eval-long.md

# 3. 4 混淆活跃事项 + 1 归档事项零历史冷重启召回压测 (Q1..Q6, 0 串台)
go run . --eval-recall --model=deepseek-v4-flash --thinking=low --out=/tmp/eval-recall.json

# 4. 18 场景实时项目路由行为评测 (P01..P18)
LIVE_PROJECT_EVAL=1 STRICT_EVAL=1 go test -v -timeout 20m ./internal/eval -run '^TestLiveProjectEval$'
```

### 5.4 用例 JSON 校验

```bash
python3 -m json.tool docs/benchmark/cases/harness.json > /dev/null
```

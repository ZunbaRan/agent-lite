# Agent Lite 核心架构设计图谱（记忆归档 · 主侧协同 · 异步后台）

> 本文档刻意**剥离具体编程语言与界面外观细节**，纯从**架构分层、角色边界、状态流转与判定维度**出发，使用标准 Mermaid 流程图系统梳理三大核心设计：
> 1. **记忆与文件归档的一体化框架**（以及核心问题：到底按什么维度抽成 `Event / Case`？）
> 2. **主 Agent（Main）与侧 Agent / 旁聊（Side）协同架构**
> 3. **主 Agent（Main）与 `background_tasks`（后台异步分身）架构**
>
> 如需在浏览器中缩放、拖拽、复制源码或导出 SVG，请直接打开配套本地画板：[mermaid-board.html](./mermaid-board.html)。

---

## 一、先回答核心问题：记忆和文件整理/归档，是一套框架还是两套？

**结论：它们是同一套架构（「工作区文件系统即记忆 / Workspace-as-Memory」）的上下半场，不是两套割裂的系统。**

- **为什么不做成两套？** 如果用黑盒数据库存“AI 记忆”，再用本地文件夹存“用户归档”，两者很快就会出现真相源撕裂（用户改了文件 AI 不知道，AI 记错了用户看不见）。
- **我们的统一设计**：所有长期记忆直接落盘为人类可读、可手改的本地 Markdown 工作区目录，并由**两个闭环共同操作同一份文件真相源**：
  - **上半场 · 在线记忆闭环（实时）**：对话中通过三跳按需阅读（L0 目录 → L1 总览 → L2 明细）读写记忆，保持上下文轻量化与缓存前缀稳定。
  - **下半场 · 边界整理与归档闭环（低频）**：只在明确的生命周期边界（旁聊沉淀、关闭旁聊、长对话压缩、事项完结）介入，完成分流、融合覆盖、语义去重与目录归档。

### 图 1：记忆、整理与归档一体化架构全景

```mermaid
flowchart TD
    subgraph Online["上半场 · 在线记忆读写闭环（对话中实时发生）"]
        U["用户输入 / 决策 / 变更"]
        R3["渐进式三跳检索\n1. L0 定位事项 -> 2. L1 读总览 -> 3. 按需读 L2 明细"]
        W["实时更新写入\n覆盖 L1 现态 / 追加 L2 过程 / 兜底进 daily"]
        U --> R3 --> W
    end

    subgraph Workspace["唯一真相源 · 本地工作区文件系统（人类与 AI 共享）"]
        USER["USER.md\n跨项目个人画像与长期红线（<=40行）"]
        IDX["INDEX.md（L0 导航目录）\n程序确定性自动重建，禁止模型手改"]
        L1["events/slug/OVERVIEW.md（L1 现态总览）\n最新有效目标/日期/预算/结论（<=60行）"]
        L2["events/slug/notes.md（L2 过程明细）\n只追加的时间线决策、供应商与细节"]
        DAILY["daily/YYYY-MM-DD.md\n零阻力杂事与临时结论兜底池"]
        ARCH["archive/slug/\n已完结历史档案（移出活跃索引，仍可检索）"]
    end

    subgraph Offline["下半场 · 低频边界整理与归档闭环（不阻塞主对话）"]
        B1["边界 1：旁聊手动沉淀\nAllowNewEvent = true"]
        B2["边界 2：关闭未绑定旁聊\nAllowNewEvent = false"]
        B3["边界 3：长对话触发压缩\nAllowNewEvent = false"]
        B4["边界 4：事项确认完结\n执行归档迁移"]
        DIST["轻量边界提炼器（Distiller）\n分类路由 + Read-Modify-Merge + 语义去重"]
        GUARD["确定性硬护栏\n隐私密钥拦截 / 路径拦截 / 行数上限 / 缩水保护 / 编辑锁"]
        B1 & B2 & B3 --> DIST --> GUARD
    end

    W --> USER & L1 & L2 & DAILY
    R3 -. "按需读取" .-> USER & IDX & L1 & L2 & DAILY
    GUARD --> USER & L1 & L2 & DAILY
    L1 & L2 --> IDX
    B4 --> ARCH
    ARCH -. "移出活跃列表" .-> IDX
```

---

## 二、最核心设计：什么维度能抽成一个 `Event / Case`？如何判断与防膨胀？

这是整套记忆架构最容易做烂的地方：**标准太松，一周后文件夹爆满全是垃圾；标准太严，真正重要的长期项目又沉淀不下来。**

我们采用 **「三层判定漏斗 = 隐私噪音初筛 + 四维语义评估 + 确定性规则硬闸门」**，把每一条信息精准分流到 5 个去向之一：`丢弃 (discard)`、`个人画像 (USER)`、`更新已有事项 (update_event)`、`新建事项 (create_event)`、`日常兜底 (daily)`。

### 核心判定四维度（抽成独立 `Event / Case` 的准入标尺）

| 判定维度 | 抽成 `Event / Case`（建独立目录） | 不抽成 Event（走 `daily` / `USER` / `discard`） | 典型对比案例 |
|---|---|---|---|
| **维度 1 · 时间跨度与持续性** | 跨多轮、跨天甚至跨月持续推进的专题 | 几分钟内完结的一次性问答、单次计算、临时查询 | 「12 月发布会筹备」「春节京都 6 天行」 vs 「算一下汇率」「京都到大阪新干线多久」 |
| **维度 2 · 状态演进（可变真相）** | 存在会随时间被覆盖更新的关键状态（日期、地点、预算、负责人、阶段） | 静态事实、固定知识、或永不演进的个人长期习惯 | 发布会预算 8 万变 11.5 万、换场地（需覆盖 L1） vs 「我不坐红眼航班」（进 `USER.md`） |
| **维度 3 · 专属细节密度** | 会衍生出多条从属细节（供应商、过敏禁忌、比价过程、风险清单），需要 L1+L2 分层承载 | 一两句话就能说完的孤立结论或生活备忘 | 京都行下含酒店、餐厅、生虾过敏、航班（需独立目录） vs 「德龙咖啡机每 2 个月用官方除垢剂」（进 `daily`） |
| **维度 4 · 权限与触发闸门** | **主聊显式发起**，或**旁聊手动点沉淀**（`AllowNewEvent = true`）且未命中任何已有活跃事项 | **关旁聊自动提炼 / 压缩边界提炼**（`AllowNewEvent = false`），或**后台 Worker（记忆只读）** | 即使自动提炼模型想新建目录，硬护栏也会强制降级进 `daily/`，杜绝僵尸目录 |

### 图 2：「要不要抽成 Event / Case？」完整决策树

```mermaid
flowchart TD
    IN["输入信息\n（在线对话结论 / 旁聊记录 / 压缩摘要）"] --> G0{"硬护栏 1：隐私红线\n是否含 API Key / 密钥 / 私钥？"}
    G0 -- "是" --> BLK["直接拦截拒绝落盘\n绝不写入任何记忆文件"]
    G0 -- "否" --> Q1{"价值初筛：\n是否纯闲聊 / 一次性算术 / 无持久结论？"}
    Q1 -- "是" --> DISC["Action: discard\n直接丢弃，不留痕迹"]
    Q1 -- "否" --> Q2{"维度判断 A（人的维度）：\n是否跨所有项目、长期不变的个人习惯或红线？"}
    Q2 -- "是（且非旁聊越权）" --> WUSER["写入 USER.md\n去重 + <=40 行上限 + 避开编辑锁"]
    Q2 -- "否" --> Q3{"归属匹配（查 L0 INDEX / 绑定事项）：\n是否明显归属于某个已有活跃 Event？"}

    Q3 -- "是（优先复用，严禁建同义重复目录）" --> UPD["Action: update_event"]
    UPD --> U1{"是否提供了原 L1 OVERVIEW\n且存在状态变更？"}
    U1 -- "是" --> MERGE["Read-Modify-Merge 融合 L1\n保留原主标题与旧章节 + 覆盖过期事实\n硬护栏：若正文缩水超 30% 自动降级为追加"]
    U1 -- "否" --> L2ONLY["仅追加 L2 notes.md\n先比对尾部 + 语义相似度去重"]
    MERGE --> L2CHK["增量细节去重后追加 L2 notes.md"]

    Q3 -- "否（全新主题）" --> Q4{"四维准入评估：\n1. 跨天持续推进？\n2. 有可变状态需维护 L1？\n3. 有高密度专属细节？"}
    Q4 -- "任一不满足（零散/一次性结论）" --> DAILY["Action: daily\n写入 daily/YYYY-MM-DD.md 兜底日志"]
    Q4 -- "三项均满足" --> G2{"硬护栏 2：权限闸门\nAllowNewEvent == true 且来源非后台 Worker？"}
    G2 -- "否（关旁聊自动提炼 / 压缩边界 / 后台任务）" --> DAILY
    G2 -- "是（主聊立项 / 旁聊手动沉淀）" --> G3{"硬护栏 3：命名与体积校验\n非文件路径 / 规范单段 slug / L1 <= 60行？"}
    G3 -- "不合法" --> REJ["返回报错引导修正\n阻止路径污染与超长倾倒"]
    G3 -- "通过" --> CRT["Action: create_event\n创建 events/slug/OVERVIEW.md + notes.md\n程序自动重建 L0 INDEX.md"]
```

### 图 3：一个 `Event / Case` 的完整生命周期状态机

```mermaid
stateDiagram-v2
    [*] --> Candidate: 对话中出现新主题
    Candidate --> Discarded: 纯闲聊/一次性计算
    Candidate --> DailyLog: 有用但不够格建长期事项\n或 AllowNewEvent=false
    Candidate --> Active: 满足四维标准 + 权限闸门通过\n生成 L1 OVERVIEW + L2 notes\n自动注册进 L0 INDEX

    state Active {
        [*] --> Steady: L0 索引可见（1行导航）
        Steady --> MergedL1: 主聊/旁聊状态变更\nRead-Modify-Merge 覆盖最新口径
        Steady --> AppendedL2: 新增明细/压缩边界补录\n语义去重追加 notes.md
        MergedL1 --> Steady: 行数<=60 & 重建 INDEX
        AppendedL2 --> Steady: 避免重复标题与重复事实
    }

    Active --> ConfirmCheck: 用户提出归档请求
    ConfirmCheck --> Active: 发现日程仍在未来/尚未结束\n主动向用户二次确认
    ConfirmCheck --> Archived: 确认事项已完结\n整目录迁入 archive/slug/\n从 L0 INDEX 移出

    Archived --> Active: 用户后续重启该事项\n随时可检索或恢复活跃
```

---

## 三、主 Agent（Main）与侧 Agent / 旁聊（Side）协同架构

**核心设计目标**：既能让用户在独立分支里畅快深挖、比价、试错而不撑爆主聊上下文，又能保证关键结论无缝回流主记忆、顺手复用主聊的缓存前缀。

### 角色与权限边界对比

| 维度 | 主 Agent（Main Chat） | 侧 Agent · 绑定事项旁聊（Bound Side） | 侧 Agent · 自由旁聊（Unbound Side） |
|---|---|---|---|
| **定位** | 长期连续工作主线、全局总控 | 针对某个具体 Event 的专项深挖工作台 | 临时杂题、灵感探索、阅后即焚草稿 |
| **静态前缀** | 冻结基座（`SYSTEM + USER + 核心工具`） | **与主聊 100% 字节共享**（首轮即吃满热缓存） | **与主聊 100% 字节共享**（首轮即吃满热缓存） |
| **会话上下文** | 独立主线历史（高水位自动压缩） | 独立隔离历史，**绝不污染主聊水位** | 独立隔离历史，**绝不污染主聊水位** |
| **对 `USER.md` 权限** | 可更新个人长期偏好 | 默认禁止擅自覆盖（除非显式要求） | 默认禁止擅自覆盖（除非显式要求） |
| **记忆回流机制** | 对话中实时写 + 压缩边界自动提炼 | 实时写绑定的 Event + 手动「沉淀到记忆」（`AllowNewEvent=true`） | 删除关闭时自动触发轻量提炼（`AllowNewEvent=false`，只进 `daily` 或丢弃） |

### 图 4：主 Agent 与侧 Agent 协同拓扑图

```mermaid
flowchart LR
    subgraph Prefix["共享冻结静态前缀底座（跨会话缓存复用 97%+）"]
        BASE["统一 SYSTEM 规则 + 静态 USER.md + 固定核心工具表"]
    end

    subgraph MainLane["主 Agent（Main Chat · 唯一连续主线）"]
        MCTX["[chat_scope: main]\n持续多日主线上下文\n高水位触发 Compaction 压缩"]
        MHOOK["压缩边界自动提炼\nAllowNewEvent = false"]
        MCTX --> MHOOK
    end

    subgraph SideBound["侧 Agent A（绑定事项旁聊）"]
        SBCTX["[chat_scope: side | event:slug]\n独立上下文：算账/比价/方案深挖\n不占用主聊 token 水位"]
        SBPROM["手动「沉淀到记忆」\n携带 ExistingOverview + NotesTail\nAllowNewEvent = true"]
        SBCTX --> SBPROM
    end

    subgraph SideFree["侧 Agent B（未绑定临时旁聊）"]
        SFCTX["[chat_scope: side]\n临时杂事/百科问答\n不污染主聊"]
        SFCLOSE["关闭/删除旁聊自动触发\nAllowNewEvent = false\n绝不创建垃圾事项目录"]
        SFCTX --> SFCLOSE
    end

    subgraph SharedWS["共享工作区记忆（唯一真相源）"]
        WS_E["events/slug/（L1 + L2）"]
        WS_D["daily/YYYY-MM-DD.md"]
        WS_U["USER.md（主聊优先维护）"]
    end

    BASE --> MCTX & SBCTX & SFCTX
    MCTX <--> WS_E & WS_U
    MHOOK --> WS_E & WS_D
    SBCTX -. "只读参考" .-> WS_E
    SBPROM -- "Read-Modify-Merge 融合回流" --> WS_E
    SFCLOSE -- "有价值则兜底 / 无价值丢弃" --> WS_D
```

### 图 5：旁聊「深挖 → 沉淀 → 删除 → 主聊召回」端到端时序

```mermaid
sequenceDiagram
    actor User as 用户
    participant Main as 主 Agent（Main）
    participant Side as 侧 Agent（Side Chat）
    participant Distill as 边界提炼器（Flash）
    participant WS as 共享工作区记忆

    User->>Main: 推进长期事项（如发布会改期、预算上调）
    Main->>WS: 融合更新 events/launch/OVERVIEW.md + notes.md
    Note over User,Side: 需要单独核算伴手礼，不想打乱主聊节奏
    User->>Side: 新建绑定旁聊（共享冻结前缀，首轮即命中缓存）
    User->>Side: 反复比价、算差额、最终敲定保温杯 165 份与供应商
    Side->>WS: 写入过程决策（不污染主聊历史）
    User->>Side: 点击「沉淀到记忆」并删除该旁聊
    Side->>Distill: 传入对话记录 + 原 OVERVIEW + 原 notes 尾部
    Distill->>WS: Read-Modify-Merge 融合 L1 + 去重补录 L2
    Note over Side: 旁聊会话彻底销毁，主聊从未背负其草稿开销
    User->>Main: 次日/重启后在主聊追问伴手礼细节与供应商
    Main->>WS: 经 L0 索引读取 L1/L2
    Main-->>User: 精准报出最终方案、数量、单列预算与供应商
```

---

## 四、主 Agent（Main）与 `background_tasks`（异步后台分身）架构

**核心设计原则**：前台主 Agent 永远扮演**「不卡顿的接待员与总调度官」**，把耗时长、步骤多、产出庞大的重任务异步卸载给**权限隔离的后台分身（Background Worker）**，同时死守两条红线：
1. **记忆隔离红线**：后台分身只能**只读**参考记忆，严禁私自建/改/归档 `events/`（避免把临时交付文件路径写进工作区污染索引）；
2. **缓存冻结红线**：后台任务运行状态的变化（排队 → 运行 → 完成）绝不改写主 Agent 顶部的 System Prompt，改为尾部追加摘要，确保主聊缓存持续保持 **98%–99%**。

### 图 6：主 Agent 与 `background_tasks` 隔离与调度架构

```mermaid
flowchart TB
    subgraph MainAgent["主 Agent（前台总控 · 永远非阻塞）"]
        M_IN["接收用户重任务请求\n（如：整理 14 天倒排风险清单）"]
        M_DISP["dispatch 派发器\n选择模式：fresh（轻装） / fork（带近期快照）"]
        M_FREEZE["KV-Cache 前缀冻结守卫\n拦截后台状态变更，改道为尾部追加摘要\n保住顶部 System Prompt 0 突变"]
        M_WAKE["礼貌唤醒分级决策\n静默 NO_REPLY / 轻提示 AMBIENT / 正式交付"]
        M_READ["bg_task_read 取件器\n按持久化任务账本解析真实交付路径（跨重启有效）"]
    end

    subgraph Controller["后台任务控制器与持久化账本"]
        Q["并发调度队列（限流 + 超时/卡死看门狗）"]
        LEDGER["持久化任务账本（Ledger）\n记录 task_id / status / output_file\n进程重启后自动恢复映射"]
    end

    subgraph Worker["后台异步分身（Background Worker · 沙盒隔离）"]
        W_RUN["独立多步执行循环\n支持中途 steer 纠偏 / cancel 取消"]
        W_TOOL["Worker 专用工具集\n允许：联网 / 计算 / 技能 / 只读记忆\n禁止：写记忆 / 改归档 / 干扰前台"]
        W_OUT["完整长报告落盘\n自定义 deliverables/*.md 或默认 result.md"]
    end

    subgraph WS["共享工作区记忆"]
        WS_RO["USER / INDEX / OVERVIEW / notes"]
    end

    M_IN --> M_DISP --> Q --> W_RUN
    Q <--> LEDGER
    W_RUN --> W_TOOL
    W_TOOL -. "仅允许只读查询（写操作硬拦截）" .-> WS_RO
    W_RUN --> W_OUT
    W_OUT -. "记录最终路径" .-> LEDGER
    Q -. "状态变更事件" .-> M_FREEZE
    Q -- "完成回执通知" --> M_WAKE
    M_READ --> LEDGER
    M_READ --> W_OUT
```

### 图 7：异步派活、前台并发、重启后取件全流程时序

```mermaid
sequenceDiagram
    actor User as 用户
    participant Main as 主 Agent（Main）
    participant Guard as 前缀冻结守卫
    participant Ctrl as 后台控制器 & 账本
    participant Worker as 后台分身（Worker）
    participant Disk as 交付产物文件

    User->>Main: 派一个重任务（整理 14 天发布会风险清单），放后台跑
    Main->>Ctrl: bg_task_dispatch（mode=fresh/fork, title, prompt）
    Ctrl-->>Main: 立即返回 task_id = bg-1（状态：queued）
    Main-->>User: 1 句话确认已放后台，输入框立刻释放！

    par 后台异步深挖
        Ctrl->>Worker: 启动独立沙盒 Worker
        Worker->>Worker: 只读查阅记忆 + 联网/计算 + 生成完整长清单
        Note over Worker: 若尝试写 events/ 记忆 -> 被只读护栏直接拦截并引导正文交付
        Worker->>Disk: 自动将完整报告落盘（如 deliverables/risk.md）
        Worker-->>Ctrl: 任务完成 + 更新持久化账本（status=completed, output_file）
    and 前台丝滑并发
        User->>Main: 趁后台跑着，顺手记条普通笔记
        Ctrl-->>Guard: 提供 bg-1 运行态摘要
        Guard->>Main: 禁止改写 System Prompt，改为尾部追加 [background_tasks]
        Main-->>User: 秒回完成（前缀 0 突变，KV-Cache 保持 99%！）
    end

    Ctrl-->>Main: 发送任务完成自主唤醒回执
    Main->>Main: 分级判断：静默 / 轻提示 / 主动汇报

    Note over User,Disk: 哪怕此时用户重启电脑（全新进程启动）
    Ctrl->>Ctrl: 启动时从会话账本自动恢复 bg-1 -> output_file 映射
    User->>Main: 前天派的风险清单产出了吗？提炼最关键 3 条
    Main->>Ctrl: bg_task_read(bg-1) 查真实交付路径
    Ctrl->>Disk: 一次读取完整报告原文
    Disk-->>Main: 返回完整交付正文
    Main-->>User: 精准提炼 3 条核心预案（1 次工具调用，0 报错）
```

---

## 五、一图汇总：三类执行体 × 记忆与工具权限矩阵

| 能力 / 边界 | 主 Agent（Main） | 侧 Agent（Side） | 后台分身（Background Worker） |
|---|---|---|---|
| **读 `USER / INDEX / L1 / L2`** | 允许（三跳按需） | 允许（三跳按需） | 允许（**只读**） |
| **写 / 更新 `events/`（L1/L2）** | 允许（含 60 行上限与路径拦截） | 允许（绑定事项 / 沉淀合并） | **硬禁止**（防路径与目录污染） |
| **新建独立 `Event / Case`** | 允许（需符合四维准入） | 仅手动沉淀允许；关闭自动提炼**禁止** | **硬禁止** |
| **修改全局 `USER.md`** | 允许（≤40 行 + 密钥拦截） | 默认禁止（防局部探索污染全局） | **硬禁止** |
| **归档事项 (`archive`)** | 允许（日期冲突先二次确认） | 不推荐 | **硬禁止** |
| **改动主聊 System Prompt** | 仅压缩/重启边界刷新 | 不影响主聊 | **硬禁止**（状态由守卫改道尾部追加） |
| **长报告/大文件交付** | 提炼结论，长活派后台 | 沉淀核心结论后可随时销毁 | 自动落盘独立交付文件，跨重启可 `bg_task_read` |

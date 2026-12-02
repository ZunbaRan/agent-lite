# Agent Lite V5 产品与技术 Roadmap

> **状态**：已拍板（2026-12-02）  
> **前置已完成基线**：
> - `agent-lite/app`：Go `1.27.3` + `mygo v0.10.0`（`CGO_ENABLED=0`），完成逐项收放动效、可拖停靠点、`Stack`/`By Group`/`Tidy` 零重绘切换、对话每轮动态建议，以及统一内存优化（常驻 ~163 MB）。
> - `../pi-go`：纯 Go、零 CGO 复刻的 Pi 1.7.0 Harness 已完工，内置 `pkg/sdk`（原生对接 `agent.Backend`）、`InMemoryMCPServers`（零 Socket 进程内直调）、DeepSeek Provider、MCP 三态暴露与 `wazero` QuickJS-WASI Codemode。
> - **视觉与交互原型**：见 [prototype/tags/v5-interactive-board-plugins/index.html](file:///Users/loloru/Documents/data/project/agent-lite/prototype/tags/v5-interactive-board-plugins/index.html)。

---

## 1. 核心产品愿景（继承自 `dsh-openloop`，在原生桌面升维）

从 [ZunbaRan/dsh-openloop](https://github.com/ZunbaRan/dsh-openloop) 沉淀下来的北极星在 Agent Lite 上进化为四个相互咬合的支柱：

1. **情绪价值拉满的 Interactive UI 呈现**：回答不再只是冷冰冰的纯文本。除了极高审美的 Markdown（排版层级、代码高亮、表格）之外，优先用**静态数据驱动的 Interactive UI**（KPI 指标卡、交互式图表、对比矩阵、时间线、滑块模拟器、可勾选清单）配合克制丝滑的弹簧动效与微动效图标呈现，让用户产生“惊艳”的即时满足感；且任意对话内交互卡都能一键“撕出”钉到桌面。
2. **双形态桌面空间交互**：
   - **范式 A（预设计同源大页 ↔ 按需拆出碎片 ↔ 原位拼回大页）**：针对信息过载的 Web 管理后台类应用，**在创建插件/页面之初就明确定义一张完整大页的布局蓝图（Board Blueprint）与各碎片槽位（如 12 列网格中的精确 `col/row` 坐标）**。平时只按需唤出其中 1～2 个碎片（对话内或桌面悬浮卡，顶部带“同源大页小地图”标明它来自大页的哪个位置）；需要全局纵览时，点击任意同源碎片上的 **「拼回大页」**，桌面已有碎片按预设计槽位精确归位、未打开的同源模块自动补全，合体为单个统一 GPU 渲染表面的完整页面（**无关的独立卡片不会被强行乱拼进来**）。大页内任意槽位也可再次单独拆出为悬浮卡。
   - **范式 B（仿手机卡片 + PC 横向联动展开）**：针对 `Todos`、`Notes`、`Reminders`、自建轻记账等日常轻应用，保留手机 App 卡片的高审美、紧凑节奏与直觉动效，但突破手机“点详情覆盖列表”的办公短板——点击列表项时，在卡片右侧（近右边缘则向左）以弹簧动效**横向滑出关联详情卡**，保持高亮锚点联动、切项实时刷新，并支持一键“撕离”为独立卡片。
3. **三套统一主题皮肤**：
   - **Default · Warm Paper（暖纸质 + 高对比语义色块）**：延续当前 `Pieces` 标志性设计语言（`#FBF8F3` 暖纸底 + `#17151C` 浓墨字 + Tomato/Sun/Blue/Mint/Lilac 语义色块）；
   - **Optional · Dark Ink（暗黑墨纸）**：深炭暖黑底（`#141318` / `#1D1B23`）+ 低眩光暖白字 + 保留高对比语义顶栏与微光描边；
   - **Optional · Frosted Glass（轻玻璃拟态）**：半透明磨砂层 + 1px 高光描边 + 柔和景深阴影，融入 macOS / Windows 桌面壁纸。
4. **插件化架构 + 扎实的 L2 自建 App 闭环**：
   - 内置应用（`today`、`todo`、`note`、`reminder`、`timer`、`clip`、`snippet`）全部收拢为第一方插件，与外部自建 App 共享同一套 `manifest.json + skill.md + app:view` 寻址协议；
   - 引入 **PocketBase（按需启停子进程）** 提供真实本地数据库与 REST / Realtime API；
   - 先把 **L2 声明式数据插件**做扎实（零编译、秒级生成、100% 统一审美、天然支持 Board 拼接与横向联动展开），配合内置 **审美设计 Skill**，让用户一句话就能长出可长期使用的原生 App；后续再平滑开放 L3（生成 Go+MyGo 源码编译独立进程）。

---

## 2. 视觉设计系统与三套主题 Token 规范

| Token 角色 | Warm Paper（Default） | Dark Ink（暗黑） | Frosted Glass（玻璃拟态） |
| :--- | :--- | :--- | :--- |
| **主画布 / 卡片底** `Surface` | `#FBF8F3` | `#1A1820` | `rgba(251, 248, 243, 0.72)` + `blur(24px)` |
| **次级表面 / 输入框** `Surface2` | `#F3EEE5` | `#24212C` | `rgba(255, 255, 255, 0.48)` |
| **边框** `Border` | `#E7E0D4` | `rgba(255, 255, 255, 0.10)` | `rgba(255, 255, 255, 0.55)`（内高光） |
| **主文字 / 次文字** `Ink / Ink2` | `#17151C` / `#4A4652` | `#F5F2EB` / `#A7A2B3` | `#17151C` / `#3E3A47` |
| **语义强调色块**（跨主题保持高识别） | Tomato `#FF5A36` · Sun `#FFC531` · Blue `#3D63FF` · Mint `#22D39A` · Lilac `#B9A1FF` · Teal `#14B8A6` | 同步高对比度微调亮度，确保文本可读性 `≥ 4.5:1` | 半透明饱和顶栏 `alpha 0.88` + 高光边缘 |
| **字体** | `Bricolage Grotesque`（标题/数字）+ `Inter` / `PingFang SC`（正文）+ `SF Mono`（代码） | 同左 | 同左 |

---

## 3. MyGo 组件库选型策略（对齐 `mygo v0.10.0`）

坚持**“少而精 + Token 强约束 + 面向 Agent 友好”**原则，避免把千级庞大组件库塞给 LLM 导致审美漂移：

- **必选核心**：
  1. **MyGo 官方 `ui` + 动效引擎 (`v0.10.0`)**：所有窗口壳、布局、弹簧与自定义绘制的基础。
  2. **[oneo-me/onevra](https://github.com/oneo-me/onevra)**（`github.com/oneo-me/onevra/source`，唯一已对齐 `mygo v0.10.0`）：直接引入其 **Markdown 渲染、代码语法高亮、Charts 图表、命令面板与 Lucide 图标**，并用 Agent Lite 三套主题 Token 统一覆写皮肤。
- **精选引入 / 借鉴**：
  3. **[mygo-kubai-icons](https://github.com/yldm-tech/mygo-kubai-icons)**：按需抽取高频动效图标子集并适配 `v0.10.0`（悬停文件夹展开、铃铛晃动、火花闪烁、看板吸附等），避免全量 2871 个图标撑大二进制。
  4. **[lobe-mygo](https://github.com/lobehub/lobe-mygo) & [CrychicUI](https://github.com/ELY-Open-Source/CrychicUI)**：不整包强绑；重点借鉴 `lobe-mygo` 的 Shared-Element 过渡思路，以及 `CrychicUI` 的微动效/可选轻柔合成音效思路。
- **明确不纳入**：`smallnest/uix`（停在 `v0.6.4` 且依赖链过重）、`MujicaUI`（风格不符）、`MintUI`（无开源协议）。

---

## 4. 分阶段实施路线图（Phase 0 → Phase 4）

### Phase 0：接入已完工的 `pi-go` 引擎（零 Node.js、进程内直调）
- **目标**：用同级目录的 `../pi-go`（`pkg/sdk`）替换 Node.js `pi --mode rpc` 子进程。
- **核心任务**：
  1. 新增 `app/internal/agent/pigo`，通过 `sdk.New(sdk.Config{ InMemoryMCPServers: ... })` 直接在进程内挂载本地工具与外部 `mcp.json`，实现 [agent.Backend](file:///Users/loloru/Documents/data/project/agent-lite/app/internal/agent/agent.go#L45-L63)。
  2. 彻底下线 `installPi`、`NodeDirs` 与本地 HTTP MCP 绕路（保留兼容开关方便对比回归）。
  3. 同步开启 `pi-go` 内置的 QuickJS-WASI Codemode 与 DeepSeek Thinking/Cache 指标展示。
- **验收标准**：`agent-lite` 单二进制无 Node 环境直接运行；Agent 引擎额外常驻内存 `< 10 MB`，首响延迟显著下降；`CGO_ENABLED=0` 全平台编译通过。

---

### Phase 1：三套主题底座 + Interactive UI v2 + 审美设计 Skill
- **目标**：把对话内与卡片内的视觉表现力和“情绪价值”拉到惊艳级。
- **核心任务**：
  1. **Theme 2.0**：升级 [theme.go](file:///Users/loloru/Documents/data/project/agent-lite/app/internal/theme/theme.go)，支持运行时无缝切换 `Warm Paper`（默认）/ `Dark Ink` / `Frosted Glass`，并持久化到设置。
  2. **接入 `onevra` + 精选 `kubai-icons`**：在 Chat 面板与卡片中提供高质量 Markdown（排版层级、代码高亮、复制按钮、表格）、SVG/Canvas 交互图表与悬停微动效图标。
  3. **Interactive UI v2（升级 [internal/card](file:///Users/loloru/Documents/data/project/agent-lite/app/internal/card/card.go)）**：
     - 扩展静态数据交互块：`kpi_grid`（带数字动画和趋势标签）、`chart`（柱/折/环/面积图 + 悬停 Tooltip）、`compare`（多方案对比矩阵）、`timeline`（时间线/里程碑）、`tabs`（分页切换）、`checklist`（可勾选步骤）、`simulator`（滑块参数实时演算）；
     - 任意对话内 Interactive UI 卡支持一键 **“Pin to Desktop（撕出成悬浮卡）”**。
  4. **内置 `agent-lite-design` Skill & 可视化路由契约**：注入系统提示词，明确“何时纯文本、何时用静态 Interactive UI、单卡信息密度红线与配色规范”，让模型稳定产出高审美结果。
- **验收标准**：三套主题实时切换无闪烁；对话中可稳定输出带交互图表/KPI/对比表/代码高亮的静态交互卡并支持撕出到桌面。

---

### Phase 2：双形态桌面空间交互（同源蓝图拼回大页 + 仿手机横向联动展开）
- **目标**：落地边界清晰、各司其职的两种核心空间交互范式，兼顾颜值、多栏效率与低内存。
- **核心任务**：
  1. **范式 A · 预设计大页蓝图（Blueprint Board Assembly）**：
     - 在插件/视图协议中定义 `BoardBlueprint`（`boardId`、网格行列、`slots: [{ fragmentId, colStart, colSpan, rowStart, rowSpan, label }]`）；
     - 属于同一 `boardId` 的碎片卡片在顶栏展示**微型位置缩略图（Minimap）**与 **「拼回完整大页」** 按钮；独立卡片（如 `todo:list`）不参与拼页；
     - 触发拼回时，将该 `boardId` 在桌面的悬浮碎片释放独立窗口、按预设计坐标精确嵌入**单个统一大页窗口**，并自动按需拉起同蓝图中尚未打开的其余槽位模块；大页内每个槽位支持「单独拆出为悬浮卡」或整页「拆回碎片态」；
     - **壳层态变规范**：桌面碎片态使用紧凑单行色块把手（~38px，技术 ID 移入悬停提示）；拼回大页后**褪去厚色块顶栏**，退化为 3px 顶部语义色线 + 标题前色点 + 轻分割单行头，`拆出` 按钮弱化至悬停凸显，保证大页通透舒展、窄列不拥挤。
  2. **范式 B · 仿手机卡片 + 横向 Master-Detail 联动展开**：
     - 在卡片框架层内置 `Sidecar / Detail` 联动机制：主卡保持手机级精致比例（`320～360px`），点击列表项在右侧（贴近右屏边自动向左）弹簧滑出关联详情卡，带选中锚点高亮与实时联动切换；支持一键“撕离”变独立卡片，也支持随主卡一起收起/归位。
     - 率先在内置 `Notes`、`Todos` 和 `Reminders` 上落地样板体验。
- **验收标准**：`Free ↔ Stack ↔ By Group ↔ Tidy` 丝滑过渡；同源管理后台碎片可精确拼回预设计大页且不混入无关卡片，`Board` 模式下多碎片合并为单渲染表面降低内存；`Notes` / `Todos` 点击条目可在旁侧流畅展开与切换编辑。

---

### Phase 3：统一插件底座重构 + 共享组件工具包 `pkg/kit`
- **目标**：消灭“内置应用”和“外部插件”的架构鸿沟，为 Phase 4 自建 App 铺平轨道。
- **核心任务**：
  1. 定义统一插件规范：
     - `manifest.json`（ID、名称、语义色调、动效图标、暴露的 `app:view` capabilities、所需数据集合）；
     - `skill.md`（给 Agent 的唤起条件、交互说明与数据操作契约）。
  2. 将现有 [internal/apps](file:///Users/loloru/Documents/data/project/agent-lite/app/internal/apps)（`today`、`todo`、`note`、`reminder`、`timer`、`clip`、`snippet`）全部迁移为静态注册的第一方插件，共用统一生命周期、事件总线、Capability 注册与 Petals/Dock 入口。
  3. 抽离 `pkg/kit`：把三套主题、卡片壳、标准列表/详情展开容器、KPI/图表/表单控件和动效曲线沉淀为标准原语库。
- **验收标准**：所有内置应用经统一插件注册表加载；放置一个测试插件目录即可自动注册并被 Agent 发现与唤起。

---

### Phase 4：PocketBase 底座 + 扎实的 L2 声明式自建 App 闭环（后续演进 L3）
- **目标**：把 **L2（声明式视图 + PocketBase 真实 API）** 打磨到极度稳定、秒级生成、高审美且长期可用。
- **核心任务**：
  1. **PocketBase 按需运行时（`internal/pbhost`）**：
     - 平时不启动（0 内存占用）；打开任一 L2 插件时按需拉起单一本地 PocketBase 子进程（随机回环端口 + 内部 Token + 数据落 `~/.agent-lite/pb_data`）；
     - 支持读取插件的 `schema.pb.json` 自动幂等创建/迁移 Collection，并封装统一 CRUD + Realtime SSE 订阅客户端。
  2. **L2 声明式插件渲染引擎（`internal/plugindsl`）**：
     - 定义清晰、强校验、错误提示面向 Agent 自修复的 `views.json` Schema，原生支持两大范式模板：
       - **范式 B · 仿手机主从列表模板**（搜索/筛选胶囊 + 列表项 + 右侧横向联动详情/编辑抽屉）；
       - **范式 A · 同源可拆拼管理后台模板**（在 `views.json` 中预先声明 `board` 12 列蓝图及各子模块的精确 `slot` 坐标，支持按需只弹 1～2 个碎片，也支持随时一键原位拼回完整大页）；
       - **交互动作绑定**（新增、编辑、勾选状态、删除、触发 Agent 分析提示）。
  3. **内置 `agent-lite-app-builder` Skill + 黄金模板**：
     - 提供 3 个高审美 L2 黄金范例（如：轻记账、习惯打卡、简易 CRM/项目追踪）与校验工具 `validate_plugin`，形成“生成 → 校验 → 建表 → 立即弹出使用 → 用户提修改意见 → Agent 增量更新”的完整闭环。
  4. **（Phase 4.5 后续演进 · L3 原生代码插件）**：
     - 在 L2 跑稳后，再开放针对特殊画布/强定制需求的 L3 独立 Go+MyGo 插件编译运行能力（复用 `pkg/kit` + `PocketBase` + 本地 IPC）。
- **验收标准**：在真实对话中说一句“帮我做一个个人轻记账 / 习惯打卡 App”，Agent 在 30 秒内生成 `manifest.json` + `schema.pb.json` + `views.json` + `skill.md`，自动在 PocketBase 建表并立刻在桌面弹出高审美、可增删改查、支持横向联动展开且可一键拼入 `Board` 的原生卡片 App；重启应用数据与插件完整保留。

---

## 5. 立即验证：V5 交互原型

在进入 Phase 0 / Phase 1 编码前，先通过可交互高保真原型 [v5-interactive-board-plugins/index.html](file:///Users/loloru/Documents/data/project/agent-lite/prototype/tags/v5-interactive-board-plugins/index.html) 直观体验并拍板以下细节：
1. **三套主题实时切换**：`Warm Paper`（默认） / `Dark Ink` / `Frosted Glass`；
2. **对话内 Interactive UI + 精排 Markdown**：KPI 指标、交互图表、对比表、滑块模拟器 + 一键撕出到桌面；
3. **范式 A（打碎 ↔ 一键拼接 Board）**：悬浮碎片在 `Free / Stack / By Group / Tidy / Board` 之间丝滑变形，展示单表面内存节省效果；
4. **范式 B（仿手机卡片 + PC 横向联动展开）**：在 `Notes`、`Todos` 和自建 App 上点击条目，感受弹簧横向展开与联动切换；
5. **L2 自建 App 一键生成演练**：体验 Agent 现场生成 PocketBase 表 + 声明式高审美 App 并立即投入使用的完整动线。

# Agent Lite Benchmark 分册 02：三模式架构、自适应 UI 与交互动效评测规范

> **所属套件**：`modes-ui` ｜ **总分权重**：`30 / 100` ｜ **用例文件**：[modes-ui.json](file:///Users/lu/Documents/data/local/agent-lite/docs/benchmark/cases/modes-ui.json)
>
> **设计基线**：[adaptive-look.md](file:///Users/lu/Documents/data/local/agent-lite/docs/design/adaptive-look.md)、[look.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/theme/look.go)、[surfaces.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/surfaces.go)、[bento_layout.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/bento_layout.go)、[console_stream.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_stream.go)、[anim.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/anim.go)

---

## 一、评测目标与权重分配

本分册面向 Agent Lite 桌面端最核心的交互辨识度与视觉工程质量，围绕 **“一套语法，两种方言（One Grammar, Two Dialects）”** 与 **“三模式无缝流转（Lite ↔ Chat ↔ Board ↔ Card）”** 两大架构支柱，建立可量化、可自动化回归、可录屏抽帧审计的评测体系。

### 1.1 四大子类别与分值权重（总计 30 分）

| 子类别 ID | 评测维度 | 权重分 | 用例数 | 分层分布（L0 / L1 / L2 / L3） | 核心准入门槛（Release Gate） |
|---|---|---:|---:|---|---|
| `2A-mode-parity` | 三模式与撕出卡片打通（Lite ↔ Chat ↔ Board ↔ Card） | **8 分** | 6 | 4 L0 / 1 L1 / 1 L2 | 流式切模式 0 中断；13 模块 + 7 内置应用 + 9 设置分类 + 22+ 设置项 100% 精准回落；自定义插件 0 误入 |
| `2B-adaptive-look-bento` | 自适应 Look 与 Bento 响应式布局 | **8 分** | 6 | 5 L0 / 0 L1 / 1 L2 | 3 皮肤 × 7 Seed 全矩阵 WCAG AA `≥ 4.5:1`；Bento 4 档断点 0 重叠/0 孤儿空隙；单容器嵌套违反 = 0 |
| `2C-stream-motion` | 流式输出、中间消息与 120fps 动效稳定性 | **9 分** | 7 | 6 L0 / 0 L1 / 1 L2 | 流式 `TextDelta` 引发全窗重建 `revSig` 增量 = 0；Keyframe Panic = 0；卡片入场 100% 纯 2D 仿射无尾帧卡顿；中间文本 0 丢失 |
| `2D-ia-discoverability` | 信息架构与零上下文可发现性 | **5 分** | 5 | 3 L0 / 0 L1 / 1 L2 / 1 L3 | 成果库交互卡默认折叠 + 预览/定位闭环；顶部居中导航偏移 `≤ 1px`；零上下文盲测完成率 `≥ 90%` 且步数 `≤ 3` |
| **合计** | **`modes-ui` 全套评测** | **30 分** | **24** | **18 L0 / 1 L1 / 4 L2 / 1 L3** | **全部 P0 用例 100% 通过，WCAG AA 零违规，崩溃日志零 Panic** |

### 1.2 评测分层定义（L0–L3）

- **L0（确定性无头单测，`go_test`）**：基于 Go `testing` 与 MyGo `ui.NewTester` 在无头模式下执行，毫秒级验证状态机、Look 纯函数、WCAG 对比度、Bento 几何解算、单容器深度、信号级零重建与动效曲线不变量。
- **L1（控制面 IPC 联调，`go_test` / Unix Socket）**：拉起真实 `ControlBridge` 与 Unix Domain Socket（`<dataDir>/control.sock`），验证 CLI / 桌面浮卡 / Board 看板三端实时双向同步。
- **L2（真机活体联调与录屏抽帧，`cli_live` / `screen_record`）**：连接运行中的 Agent Lite 桌面应用（`agent-lite --live`），结合 `$AL_SNAP` 视觉基线与 60/120fps 录屏抽帧审计真实像素、几何对齐、动效尾帧与遮挡。
- **L3（零上下文真机盲测，`zero_context_qa`）**：招募未接触过产品文档的测试者在初始状态下完成核心任务，量化可发现性与寻找步数。

---

## 二、评测维度与量化标准详述

### 2A. 三模式与撕出卡片打通（`2A-mode-parity`）

验证 Agent Lite 的三种工作形态——**L1 轻浮窗（Lite，`liteW=400`, `litePad=18`）**、**L2 悬浮对话（Chat / Panel，`panelW=416`, `panelH=660`）**、**L3 全屏工作台（Board / Console，`consoleDefaultW=1220`, `consoleDefaultH=780`）**——以及桌面独立浮卡（**Card，`HostFloatingCard`**）之间的无缝协同。

#### 关键事实基线（源自源码）
- **模式归一化与缩放链**（[unified_state.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/unified_state.go)）：
  - `NormalizeUIMode` 支持 `lite`、`chat`（别名 `panel`）、`board`（别名 `console`）及 `hide`。
  - `ZoomUpMode`（`⌘E`）：`lite → chat → board → chat`；`ZoomDownMode`：`board → chat → lite → hidden`。
- **Canonical Surface Catalog**（[surfaces.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/surfaces.go)）：
  - **13 个 Board 模块**：`chat`、`attention`、`inbox`、`files`、`projects`、`tasks`、`calendar`、`ideas`、`automations`、`extensions`、`hooks`、`skills`、`resources`。
  - **7 个内置工具应用（`SurfaceKindBuiltinApp`）**：`app:todo:list`、`app:note:list`、`app:reminder:list`、`app:timer:list`、`app:clip:history`、`app:snippet:list`、`app:disk:analyzer`。
  - **9 个设置分类（`SurfaceKindSettingsCat`）**：`settings:models`、`settings:appearance`、`settings:shortcuts`、`settings:connectors`、`settings:privacy`、`settings:domains`、`settings:channels`、`settings:team`、`settings:rules`。
  - **22 个静态单项设置 + 动态 MCP 设置项（`SurfaceKindSettingItem`）**：`setting:default-model`、`setting:providers`、`setting:api-key`、`setting:smart-suggest`、`setting:theme-skin`、`setting:language`、`setting:make-room`、`setting:floating-ball`、`setting:update-alerts`、`setting:developer-mode`、`setting:global-hotkeys`、`setting:morning-brief`、`setting:evening-review`、`setting:mcp-list`、`setting:conn-feishu`、`setting:auto-approve-local`、`setting:perm-screen`、`setting:clip-record`、`setting:domain-modules`、`setting:channels-launchd`、`setting:a2a-name`、`setting:rules-optional` 以及动态 `setting:mcp-<name>`。
  - **动态表面**：活跃项目 `project:<id>`、开发者扩展模块页面 `module:<modID>/<pageID>`。
- **自定义应用隔离红线**：`isCustomAppFragment(fragID)` 对 `pinned:*` 与用户自建插件（`!p.Builtin`）返回 `true`，`fragmentDockSurfaceID` 必须返回 `("", false)`，严禁进入 Board 停靠与回落逻辑。

#### 量化验收标准
| 指标 | 合格线 | 测量手段 |
|---|---|---|
| 流式输出中途切模式连续性 | 0 次中断、0 token 丢失、0 会话重置 | `agent-lite --live chat send --no-wait` + 连续切换 `board → chat → lite → board` 后核对 `chat history` |
| 草稿/附件/引用跨模式保真 | 100% 文本、剪贴板附件、回复引用保留且分会话隔离 | `TestUnifiedDraftContinuityAcrossModesAndSessions` |
| 撕出与「放回看板」回落准确率 | 100%（模块、项目 ID、设置 Tab、高亮项 ID、内置应用 ID 精确匹配，且重复 `TearOutSurface` 零重复创建） | `TestSurfaceCatalogAndBoardModulesTearOutAndDock` + `TestDockFragmentToBoardResolvesEveryBuiltinIncludingCatalog` |
| 三端实时数据同步延迟 | 内存信号级同步 `0ms`（下一帧生效），Control IPC 往返 `< 50ms` | `TestSurfaceIndividualSettingItemsLiveSyncAndBoardTearOutButton` + `TestControlBridgeLiveUnixRoundTrip` |
| Custom App 误入率 | `0%`（`!p.Builtin` 与 `pinned:*` 均不可停靠） | `TestBuiltinAppsBidirectionalBoardAndCustomAppExcluded` |
| 工作台切回 Lite 安全保护 | 100% 自动路由至 `main` 会话，工作台草稿保留完整 | `TestUnifiedEnsureLiteSafeSessionAndBadge` |

---

### 2B. 自适应 Look 与 Bento 响应式布局（`2B-adaptive-look-bento`）

验证纯函数 `theme.Resolve(LookCtx{Host, Width, Seed, Skin})` 的两套方言解算、三套皮肤无障碍对比度、One-Container Rule 单容器约束，以及纯 Go Bento 布局引擎在 Board 与浮卡双宿主下的无重叠自适应重排。

#### 关键事实基线（源自源码）
- **表达度 `E ∈ [0, 1]` 与方言切换**（[look.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/theme/look.go)）：
  - 基础值：`HostBoard = 0.00`、`HostBoardSlot = 0.15`、`HostChat = 0.55`、`HostCard = 0.80`、`HostLite = 1.00`。
  - 窄屏加成：当 `Host != HostBoard && 0 < Width < 420` 时，`E = min(1.0, E + 0.15)`；`HostBoard` 即使在窄屏也恒保持 `E = 0.00`。
  - `E < 0.5`（Calm Board）：`Accent` 恒为 `SeedSlate`（`#335CBD`），Paper 画布 `#F7F8FA`、白卡 `#FFFFFF`、`TileBorderW = 1`、`Wash = false`。
  - `E >= 0.5`（Expressive Card / Lite / Chat）：`Accent` 阶跃切换为 `Identity`（严禁跨色相插值防发灰），`TileBorderW = 0`（无边框色卡，Paper 端为 `PureWhite.MixOklab(Identity.Container, 0.35*E)`），`Wash = true`。
  - 圆角公式：`ROuter = round(16 + 6*E)`（16→22）、`RInner = round(10 + 4*E)`（10→14）、`RField = round(10 + 2*E)`（10→12）。
- **4 档密度与 Bento 断点**（[look.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/theme/look.go)、[bento_layout.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/bento_layout.go)）：
  - `< 480 DIP`：`DensityCompact` / `BentoCompact`（1 列，Display 19 / Title 15 / Heading 13.5 / Body 13）
  - `480 .. < 768 DIP`：`DensityMedium` / `BentoMedium`（2 列，Display 22 / Title 15.5 / Heading 14 / Body 13）
  - `768 .. < 1024 DIP`：`DensityExpanded` / `BentoWide`（3 列，Display 24 / Title 16 / Heading 14 / Body 13）
  - `>= 1024 DIP`：`DensityWide` / `BentoUltra`（4 列，Display 24 / Title 16 / Heading 14 / Body 13）
- **KPI 指标降级（`MetricMode`）**：`0 < Width < 340` → `MetricHidden`；`HostCard` / `HostLite` / `DensityCompact` → `MetricPills`；其余 → `MetricStrip`。
- **单容器原则（One-Container Rule）**（[look_ctx.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/look_ctx.go)）：`tileChrome(lk, depth)` 在 `depth == 0` 渲染 Tile Chrome；`depth >= 1` 强制扁平化为 `bg=Transparent, borderW=0, radius=0, padV=12, padH=0, flat=true` 并由外层绘制 `1px lk.Divider`。
- **三套皮肤 × 7 种 Seed 对比度基准**：`Skins = [paper, dark, glass]` × `SeedNames = [slate, moss, iris, terracotta, ochre, teal, rose]`，全部 `OnPrimary/Primary`、`SelFg/SelBg` 及 Paper `Ink3/PureWhite` 必须通过 `theme.ContrastRatio >= 4.5`。

#### 量化验收标准
| 指标 | 合格线 | 测量手段 |
|---|---|---|
| WCAG 2.1 AA 对比度 | 全矩阵（3 皮肤 × 7 Seed × 3 宿主 = 63 组）100% `≥ 4.5:1` | `TestResolveContrastAllSeedsAllSkins` |
| Bento 重叠与越界数 | 4 档宽度（360 / 560 / 820 / 1120px）下 AABB 像素重叠数 = `0`，水平越界 = `0` | `TestSolveBentoLayoutModeANamedAreasAll4Breakpoints` + `TestSolveBentoLayoutModeBGreedyBinPackZeroOverlapsAndOrphanStretch` |
| Mode B 尾行孤儿空隙 | 每行总列跨度 `sum(ColSpan) == res.Cols`（100% 满行无空洞） | `TestSolveBentoLayoutModeBGreedyBinPackZeroOverlapsAndOrphanStretch` |
| 单容器嵌套违规数 | `depth >= 1` 时 `borderW == 0 && radius == 0 && flat == true` | `TestTileChromeOneContainerRule` + `TestLookStackPushPopAndNesting` |
| 动态切肤同步率 | CLI `setting set theme-skin paper\|dark\|glass` 后 Board/Panel/Card 实时更新，0 残留旧色块 | `TestUnifiedThemeModelAndContextPillConsistency` + L2 视觉快照比对 |

---

### 2C. 流式输出、中间消息与 120fps 动效稳定性（`2C-stream-motion`）

验证 Alma 级 120Hz 原生流式渲染引擎与 GPU 合成动效在高压多轮对话、卡片高频弹出收起及复杂工具循环下的流畅度与崩溃免疫能力。

#### 关键事实基线（源自源码）
- **零整窗重建流式引擎**（[console_stream.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_stream.go)）：
  - 实时流式输出绑定每消息独立 `msgStreamSigs{text, done}` 驱动 `markdown.Stream`（桌面活体 `ByWord`, `CatchUp=120ms`, `Fade=220ms`；无头单测 `AtOnce`, `Fade=-1`）。
  - 后续 `TextDelta`、`ThinkDelta`、`busySig` 计时 tick、后台会话事件、以及尾部静默 `show_chips` 工具调用均通过 `onMainNoInv` 局部信号更新，**禁止递增全局 `revSig`**。
- **三大标志性动效参数**（[console_stream.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_stream.go)）：
  1. **发消息单道光晕闪光（User Bubble Shimmer）**：`shimmerDelay=90ms` + `shimmerSweep=780ms` = `870ms`，20° 斜切（`SkewX: -20`），单次执行不循环，经 `sliceTimeline` + `safeKeyframes` 保护，全毫秒（含历史崩溃点 `63ms`）零 Keyframe Panic。
  2. **运行中输入框双层环绕流光（Composer Sheen）**：外层 5px 柔光 Halo + 内层星芒 Core，基于 `ui.ConicGradient` 沿 Oklab 旋转，`2500ms/rev`，相位锚定于单调时钟 `turnGlowStart`，重建不回跳；空闲态完全卸载（0 帧开销）。
  3. **结束弹性果冻缓冲（TurnDone Jelly Bounce）**：`jellyTotal=540ms` 体积守恒 Squash-and-Stretch（`90ms: (1.018, 0.974, +3.0px)` → `215ms: (0.988, 1.020, -2.4px)` → `340ms: (1.007, 0.992, +1.0px)` → `445ms: (0.997, 1.004, -0.4px)` → `540ms: (1.000, 1.000, 0)`）。
- **中间消息可见性保障**：`consoleMessageVisible` 确保工具调用前/间的 `provisional` 中间文本始终作为独立对话气泡流式渲染在 Board IM Chat 与 L2 Panel，绝不被吞进 `roleStep` 折叠步骤或闪灭。
- **纯 2D 卡片动效与零尾帧卡顿**（[anim.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/anim.go)、[cardframe.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/cardframe.go)）：
  - 5 种卡片入场样式（`hinge`、`fold`、`fade`、`pop`、`glide`）耗时 `220–240ms`，使用 `curveVelvet = CubicBezier(0.22, 1, 0.36, 1)`，严格保持 `Transform.Is3D() == false`、单调无超调、`p >= 0.998` 精准吸附至单位矩阵 `Transform{}` 与 `opacity=1`。
  - 打开/关闭浮卡最多触发 `1` 次全局 `revSig`；实时拖拽缩放更新 `f.sizeSig` 触发 `0` 次全局 `revSig`。
- **L2 悬浮 Chat 顶栏零遮挡**（[panel.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/panel.go)）：顶栏第二行 `hdr-status-row` 固定 `Padding(0, 12, 8, 42)` 与 `RenderUnifiedContextPill("cache-hit", false)` 同行互斥渲染模型胶囊/上下文胶囊（`"上下文 XX% · X.Xk/96k"`），避免与第一行标题栏图标按钮重叠或裁切。

#### 量化验收标准
| 指标 | 合格线 | 测量手段 |
|---|---|---|
| 流式期全窗重建次数（`ΔrevSig`） | 持续 `TextDelta` / `show_chips` / `busySig` 期间 `ΔrevSig == 0` | `TestConsoleStreamSendRevealAndNoFullRebuild`、`TestPanelMotion*`、`TestLiteMotion*`、`TestWorkbenchStream*` |
| 静止期空闲帧与残留定时器 | `TurnDone` / `Stop` / 卡片收起结算后 `Timers() == 0` 且 `FrameRequested() == false`（不含焦点输入框光标） | 上述 4 套 Motion 测试 |
| Keyframe 单调性崩溃率 | 0–900ms 全毫秒 + 亚毫秒边界（含 `63ms`、`90ms`）0 Panic | `TestShimmerAndJellyKeyframesNeverPanicAcrossAllElapsed` |
| 中间消息留存率 | 工具调用期间与 `TurnDone` 后 100% 同时保留中间说明文本与最终结论 | `TestMidLoopAgentMessagesRenderVisiblyInIMChatAndPanel` |
| 卡片入场 3D 降级与尾帧抖动 | `Transform.Is3D() == false`，无任何负向缩放/透明度回退，录屏尾帧 3 帧内零回弹/残影 | `TestMotionOptEntranceCurvesPure2DMonotonicAndZeroOvershoot` + L2 录屏抽帧 |
| 连续多轮与 Stop 响应 | 连续 ≥ 5 轮发送无闪退（`crash.log` 为空）；挂起确认态点击「停止」0ms 解除阻塞 | `TestConsoleStreamStopActiveTurnSettlesCleanly` + L2 活体压测 |

---

### 2D. 信息架构与零上下文可发现性（`2D-ia-discoverability`）

验证信息层级是否清爽克制、核心路径是否具备自解释性与低认知负担。

#### 关键事实基线（源自源码）
- **成果库交互卡片闭环**（[console_qa_fixes_test.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_qa_fixes_test.go)）：进入成果库（`cViewResources`）时，交互产物卡片区默认折叠（显示如 `交互产物卡片（N）`）；展开后每张卡片提供「预览」（弹出独立浮卡）与「定位」（精准切回产出该卡片的对话会话）。
- **统一设置 IA 与检索定位**（[console_settings_ia.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_settings_ia.go)）：
  - 跨分类加权搜索：`Title (100) > Synonym (60) > Subtitle (30) > Category (10)`，支持口语同义词（如搜「晚报」首位命中 `evening-review`）。
  - 顶部单行「最近与常用」（`cset-recent-strip`，默认包含 `default-model`、`evening-review`、`conn-feishu`、`clip-record`，每次修改动态前置）支持一键直达定位与「已定位」高亮环 + 智能「← 返回对话」按钮。
  - `⌘K` 全局探索同步索引全部设置项；对话自然语言改设置（`tryHandleConsoleSettingNL`）具备严格动作+实体消歧（不劫持「帮我草拟验收确认邮件」等业务请求），生效后附带一键「撤销」与「前往定位 →」。
- **顶部导航绝对居中防偏移**（[console.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console.go)）：主导航胶囊 `c-center-nav`（对话 / 项目 / 更多模块 ⌄）挂载在 `c-center-overlay`（`Position(Absolute), Left(0), Right(0), Justify(Center), ZIndex(40)`）上，在切换左侧会话栏（`⌘B`，`consoleSubrailW=238`）或右侧抽屉（`372px`）时数学中心纹丝不动。

#### 量化验收标准
| 指标 | 合格线 | 测量手段 |
|---|---|---|
| 成果库交互卡片默认折叠 & 闭环 | 默认隐藏卡片正文；展开后「预览」浮卡数 `+1`、「定位」精准切回源会话 | `TestSideTaskStopButtonForkErrorAndQuickWins` |
| 设置搜索 Top-1 命中率 | 关键词（`mcp`、`剪贴板`）与口语同义词（`晚报`）Top-1 精确命中率 `100%` | `TestConsoleSettingsWeightedSearchPositiveClipboardAndMCP` |
| 顶部居中导航偏移量 | 开/关左侧会话栏与右侧抽屉前后，`|centerX - W/2| ≤ 1px` | L2 截图坐标测量（`BM-IA-04`） |
| 零上下文新用户寻找步数 | 5 项核心任务平均点击/按键步数 `≤ 3 步`，任务完成率 `≥ 90%`，单任务耗时 `≤ 30s` | L3 盲测协议（`BM-IA-05`） |

---

## 三、自动化执行与 60/120fps 录屏抽帧方案

### 3.1 L0 / L1 全量自动化回归命令

所有 Go 单测位于 `app/` 模块下，支持在 CI 与本地一键无头执行（无需图形界面，全量耗时 < 15s）：

```bash
# 1. Theme 自适应 Look 与 WCAG AA 全矩阵对比度（2B）
cd app && go test -v ./internal/theme -run "TestResolve"

# 2. 三模式状态机、草稿连续性与安全路由（2A）
cd app && go test -v ./internal/shell -run "TestUnified|TestSwitchSessionNeverAbortsRunningOrBoundDedicatedBackend"

# 3. 撕出浮卡、放回看板、三端同步与 Custom App 隔离（2A）
cd app && go test -v ./internal/shell -run "TestSurface|TestDockFragmentToBoard|TestBuiltinAppsBidirectionalBoardAndCustomAppExcluded|TestControlBridgeLiveUnixRoundTrip"

# 4. 单容器规则、LookStack 与 Bento 4 档响应式布局（2B）
cd app && go test -v ./internal/shell -run "TestTileChromeOneContainerRule|TestResolveLookBoardVsFloating|TestConsoleViewSeedAndSurfaceCatalogParity|TestLookStackPushPopAndNesting|TestBento|TestParseBentoAreas|TestSolveBentoLayout|TestCurrentSurfaceWidth"

# 5. 四端 120Hz 流式输出、中间消息、动效曲线与零崩溃（2C）
cd app && go test -v ./internal/shell -run "TestConsoleStream|TestMidLoopAgentMessages|TestShimmerAndJellyKeyframes|TestConsoleUserBubbleCopyAndTurnJelly|TestPanelMotion|TestLiteMotion|TestWorkbenchStream|TestWorkbenchWorklog|TestWorkbenchBubble|TestWorkbenchScroll|TestMotionOpt|TestLiteEnterQueuesFollowUpWhileRunning"

# 6. 信息架构、成果库卡片、设置搜索与顶栏交互（2D）
cd app && go test -v ./internal/shell -run "TestConsoleOverviewPortalsAndModelPopover|TestConsoleSettingsWeightedSearchPositiveClipboardAndMCP|TestConsoleChatToSettingDisambiguationAndUndo|TestConsoleSettingNLDisambiguationAndAllBranches|TestSideTaskStopButtonForkErrorAndQuickWins|TestConsoleViewRendersRoleCardInline|TestConsoleTopbarFeedXrayHubAndDrawerToggle|TestConsoleMaximizeRestoreNeverLocks|TestConsoleSubrailSearchUnreadModalAndDeleteSideChat"
```

### 3.2 L2 真机活体联调与 60/120fps 录屏抽帧流水线

当验证肉眼可见的 GPU 合成动效（发消息光晕、输入框流光环、结束果冻回弹、卡片弹出收起尾帧、顶栏居中与胶囊零遮挡）时，采用 **CLI 确定性驱动 + macOS 屏幕录制 + `ffmpeg` 抽帧分析** 的标准化流水线：

```bash
# Step 0: 确认桌面实例存活且 crash.log 为空
agent-lite --live status --json
agent-lite logs --crash --tail 20 --json

# Step 1: 准备抽帧目录并启动 60fps 屏幕录制（macOS 内置 screencapture）
OUT_DIR="/tmp/agent-lite-bench-$(date +%Y%m%d-%H%M%S)"
mkdir -p "$OUT_DIR/frames"
screencapture -v -k -V 12 "$OUT_DIR/capture.mov" &
REC_PID=$!
sleep 0.5

# Step 2: 通过 --live IPC 触发确定性交互序列
agent-lite --live mode board --json
agent-lite --live chat send --no-wait "请简述 Agent Lite 的三模式设计，并在输出后总结 3 条要点。" --json
sleep 1.2
agent-lite --live mode chat --json
sleep 1.2
agent-lite --live surface tear-out automations --json
sleep 0.8
agent-lite --live surface dock automations --json
wait "$REC_PID"

# Step 3: 60fps 无损抽帧（16.67ms/帧）用于逐帧审计动效起止与尾帧稳定性
ffmpeg -y -i "$OUT_DIR/capture.mov" -vf "fps=60" "$OUT_DIR/frames/f_%04d.png"
```

#### 抽帧审计检查清单（逐帧判定）
1. **单道光晕检查（t = +90ms ~ +870ms）**：确认发送气泡内仅出现一道 20° 斜切高光，无双道残影、无超出气泡圆角溢出、无循环重播。
2. **流光环连续性检查（运行期全段）**：相邻帧光点沿输入框轮廓顺时针单调前进（约 `2.4°/帧 @60fps`），首个 `TextDelta` 或 `ToolStart` 抵达时相位无向后跳变；`TurnDone` 后 1 帧内彻底消失。
3. **果冻缓冲检查（`TurnDone` 后 0–540ms）**：在约第 5 帧（~90ms）出现轻微下沉扩宽、第 13 帧（~215ms）轻微回弹、第 33 帧（~540ms）精确静止，之后连续 10 帧像素差为 0。
4. **卡片弹出/收起尾帧检查（0–240ms）**：连续 15 帧内透明度与缩放单调递增至 100%，无 3D 透视锯齿、无最后 2 帧突然跳变或阴影裁切。
5. **顶栏几何审计**：
   - Board 窗口：对比开/关左会话栏（`⌘B`）与右侧抽屉两张截图，检测 `c-center-nav` 胶囊左右边界中点与窗口水平中线 `W/2` 偏差 `≤ 1px`。
   - L2 Panel 窗口（`416×660`）：检查 `hdr-status-row` 中的 `上下文 XX% · X.Xk/96k` 胶囊完整可见，与左侧状态文字及右侧窗口边距保持 `≥ 6px` 间隙、零文字截断、零与上方图标栏重叠。

---

## 四、视觉回归基线方法（Visual Regression Baseline）

为防止重构引入样式退化（如盒中套盒复发、深墨模式对比度跌破 4.5:1、Bento 卡片高度不齐或毛玻璃透明度异常），仓库内置两级视觉基线体系：

### 4.1 无头确定性快照基线（`$AL_SNAP` + `TestSnapshots` / `TestV5Snapshots`）

[snap_test.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/snap_test.go) 支持通过环境变量 `AL_SNAP` 在无头模式下离屏渲染固定种子数据的 PNG 快照，完全消除操作系统窗口阴影、壁纸与系统字体抗锯齿抖动：

```bash
# 生成当前分支基准快照（涵盖 Panel / Lite / 内置卡 / Paper & Dark 双肤）
cd app && AL_SNAP=/tmp/al-snap-current go test -v ./internal/shell -run "TestSnapshots|TestV5Snapshots"
```

### 4.2 三套皮肤 × 双宿主活体截图基线矩阵

针对发版候选包（RC），按以下 **3 × 2 最小视觉矩阵** 采集基线截图并计算感知差异（SSIM / Pixel Diff）：

| 维度 | 采集组合 | 触发命令（`agent-lite --live`） | 关键视觉断言 |
|---|---|---|---|
| **Paper × Calm Board** | Board 任务/项目/成果库页（1220×780） | `setting set theme-skin paper` → `mode board` | 浅灰画布 `#F7F8FA`、白卡 `1px` 描边、Slate 主色、无盒套盒、居中导航气泡 |
| **Paper × Expressive Card** | 撕出 `automations`（Iris）与 `calendar`（Teal）浮卡 | `surface tear-out automations` & `surface tear-out calendar` | 纯白画布 + 无描边种子色淡染卡、顶部 Wash、紧凑 `MetricPills` |
| **Dark × Calm Board** | Board 设置/对话/任务页（1220×780） | `setting set theme-skin dark` → `mode board` | `#15161B` 画布深于 `#1D1F27` 卡片、`White@7%` 细边、文字清晰无糊边 |
| **Dark × Expressive Card** | 撕出 `ideas`（Ochre）与 `inbox`（Terracotta）浮卡 | `surface tear-out ideas` & `surface tear-out inbox` | Oklab `0.18*E` 混色卡片、高对比选中态、无亮白边缘泄露 |
| **Glass × Dual Host** | 浅色/深色桌面壁纸下的 Board 与悬浮 Chat | `setting set theme-skin glass` → `mode chat` | 磨砂半透层次清晰（Canvas 0.72 / Tile 0.88），前景色对比度仍 `≥ 4.5:1` |
| **Ultra-Narrow Card** | 拖拽浮卡至 `< 340px` 宽 | 手动/窗口尺寸调至 `320×520` | KPI 自动进入 `MetricHidden`，无横向滚动条与文字重叠 |

### 4.3 回归差异判定阈值

- **像素级回归（`$AL_SNAP` 离屏对比）**：同字体同平台下，非故意改动的页面 `SSIM ≥ 0.995` 且差异像素占比 `< 0.5%`；若超出阈值必须人工 Review 差异图（Diff PNG）并更新 Golden Baseline。
- **对比度硬门禁**：任何皮肤/Seed 改动必须通过 `TestResolveContrastAllSeedsAllSkins`（WCAG AA `≥ 4.5:1`），一票否决。
- **静默设计合规门禁**：核心 Quiet M3E 视图通过 `TestRound2QuietM3EDesignCompliance` 静态扫描（禁止硬编码 hex、禁止 `FontWeight > 600`、禁止页内静态阴影）。

---

## 五、用例全景索引（24 Cases）

完整可执行用例定义见 [modes-ui.json](file:///Users/lu/Documents/data/local/agent-lite/docs/benchmark/cases/modes-ui.json)：

| Case ID | 子类别 | Tier | Priority | Runner | 核心验证点 |
|---|---|---:|---:|---|---|
| `BM-SYNC-01` | `2A-mode-parity` | L0 | P0 | `go_test` | 三模式切换链（Lite↔Chat↔Board↔Hidden）与草稿/附件/引用连续性 |
| `BM-SYNC-02` | `2A-mode-parity` | L2 | P0 | `cli_live` | 流式回答中途无缝切换 Lite/Chat/Board 不中断、不丢 token |
| `BM-SYNC-03` | `2A-mode-parity` | L0 | P0 | `go_test` | 全量 13 模块、项目、9 设置分类、22+ 设置项撕出与「放回看板」精准回落 |
| `BM-SYNC-04` | `2A-mode-parity` | L1 | P0 | `go_test` | 浮卡、Board 与 Control IPC 三端实时双向数据同步 |
| `BM-SYNC-05` | `2A-mode-parity` | L0 | P1 | `go_test` | 7 个内置工具应用双向打通与 Custom App（`!Builtin`/`pinned:*`）严格隔离 |
| `BM-SYNC-06` | `2A-mode-parity` | L0 | P1 | `go_test` | 工作台会话切回 Lite 安全路由至主聊并保留工作台草稿 |
| `BM-LOOK-01` | `2B-adaptive-look-bento` | L0 | P0 | `go_test` | `theme.Resolve` 表达度单调性、`E=0.5` Slate⇄Identity 阶跃与圆角公式 |
| `BM-LOOK-02` | `2B-adaptive-look-bento` | L0 | P0 | `go_test` | Paper/Dark/Glass × 7 Seeds 全矩阵 WCAG AA `≥ 4.5:1` 与动态切肤 |
| `BM-LOOK-03` | `2B-adaptive-look-bento` | L0 | P0 | `go_test` | One-Container Rule 单容器扁平化、LookStack 嵌套守恒与 Seed 目录一致性 |
| `BM-LOOK-04` | `2B-adaptive-look-bento` | L0 | P0 | `go_test` | Bento 4 档断点（4→3→2→1 列）、Mode A 命名区校验与 Mode B 零重叠/无孤儿空隙 |
| `BM-LOOK-05` | `2B-adaptive-look-bento` | L0 | P1 | `go_test` | 双宿主实时重排、Tile 降级折叠（Demote/Hide）与 KPI `Strip→Pills→Hidden(<340px)` |
| `BM-LOOK-06` | `2B-adaptive-look-bento` | L2 | P1 | `cli_live` | 三套皮肤与双宿主视觉回归基线快照及活体实时切肤无残影 |
| `BM-MOTN-01` | `2C-stream-motion` | L0 | P0 | `go_test` | 四端（Board IM / Workbench / Panel / Lite）原生流式输出零全窗重建（`ΔrevSig=0`） |
| `BM-MOTN-02` | `2C-stream-motion` | L0 | P0 | `go_test` | 发送单道光晕（870ms）、运行中双层流光环（2.5s/rev）、果冻缓冲（540ms）与全毫秒零 Panic |
| `BM-MOTN-03` | `2C-stream-motion` | L0 | P0 | `go_test` | Loop 中间说明文本在 Board IM 与 L2 Panel 正常流式展示不吞进折叠步骤 |
| `BM-MOTN-04` | `2C-stream-motion` | L0 | P0 | `go_test` | 四端滚动容器跨重建零跳顶（免疫 `y=0`）、贴底跟随与上翻让权 |
| `BM-MOTN-05` | `2C-stream-motion` | L0 | P0 | `go_test` | 卡片弹出/滑行/缩放纯 2D 仿射无超调、单次失效合并与缓震折叠零空闲帧 |
| `BM-MOTN-06` | `2C-stream-motion` | L0 | P0 | `go_test` | 连续多轮发送、运行中排队追问与点击「停止」0ms 解除确认阻塞零闪退 |
| `BM-MOTN-07` | `2C-stream-motion` | L2 | P1 | `screen_record` | 真机 60/120fps 录屏抽帧审计动效无尾帧卡顿与 L2 悬浮 Chat 顶栏胶囊零遮挡 |
| `BM-IA-01` | `2D-ia-discoverability` | L0 | P0 | `go_test` | 成果库交互产物卡片默认折叠、展开预览浮卡与「定位」跳回原消息会话 |
| `BM-IA-02` | `2D-ia-discoverability` | L0 | P0 | `go_test` | 设置加权搜索与同义词命中、最近与常用条、`⌘K` 直达定位与自然语言改设置撤销 |
| `BM-IA-03` | `2D-ia-discoverability` | L0 | P1 | `go_test` | 顶部导航与弹层互斥、右侧抽屉场景隔离与窗口最大化/还原防锁死 |
| `BM-IA-04` | `2D-ia-discoverability` | L2 | P1 | `screen_record` | 顶部导航居中气泡不随侧边栏开合偏移（`≤ 1px`）视觉几何审计 |
| `BM-IA-05` | `2D-ia-discoverability` | L3 | P1 | `zero_context_qa` | 零上下文新用户 5 大关键任务盲测（步数上限 `≤ 3 步`，完成率 `≥ 90%`） |

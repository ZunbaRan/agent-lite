# Agent Lite 统一视觉设计系统规范

> 状态：现行主规范 · 适用范围：桌面控制台、撕出浮窗卡片、自研 Artifact Studio 七大编辑器、WebView 扩展模块与局域网实时协同层
> 代码真源：`app/internal/theme/{theme.go,seeds.go,look.go}` · `app/internal/shell/{look_ctx.go,anim.go,console_stream.go,bot_im_motion.go,module_runtime.go}` · `app/internal/modules/oabridge/theme_bridge.go` · `app/internal/lanhub/{collab.go,js_sdk.go}`

---

## 一、核心设计哲学

Agent Lite 原生桌面视图与 WebView 编辑器统一建立在 Quiet Material 3 Expressive 体系之上，所有界面共同遵守五条铁律：

| # | 原则 | 规范约束 |
|---|---|---|
| 1 | **颜色有出处** | 界面上的每个颜色都必须对应 `theme` 包中的 MD3 角色或 HCT 种子色槽位；除系统窗口红绿灯与物理印刷纸面外，业务组件禁止硬编码十六进制色值。 |
| 2 | **填充即层级** | 空间层次靠 6 级 `Surface` 容器的色调与明度阶梯区分；同一元素在色调填充、`1px` 描边、浮层投影中只能取一种手段，禁止叠加。 |
| 3 | **阴影只给浮层** | 面板、卡片、对话气泡、选中胶囊与按钮等静态元素一律零投影；投影仅分配给输入框（`Elev1`）、下拉菜单与浮动工具栏（`Elev2`）、模态对话框与底部提示条（`Elev3`）。 |
| 4 | **单容器原则** | 同一视觉区域只允许存在一层带底色或描边的顶层容器（深度 0）；容器内部的子分组（深度 ≥ 1）、评论线程与核验条目全部退化为透明底扁平行，仅用 `1px` 分隔线切分。 |
| 5 | **一套语法，两种方言** | 全屏工作台、悬浮对话与撕出小卡片共用同一套排版字阶、留白节拍、单容器层次和控件原语；纯函数 `theme.Resolve` 按宿主与容器宽度实时解算表达度 `E ∈ [0, 1]`，在克制的工作台方言与鲜明的卡片方言之间切换。 |

全局禁止项：

- 禁用彩虹色导航栏、粗彩色左边条（`border-left`）与纯黑实心选中胶囊。
- 禁用高饱和紫蓝霓虹渐变（如 `#6D28D9 → #4F46E5 → #2563EB`）与外发光投影。
- 禁用 `700` 及以上字重；全局字重上限锁定为 `600`。
- 禁用盒中套盒的多层描边卡片与四个并排空心 KPI 方框。

---

## 二、四套皮肤 MD3 令牌矩阵

`theme.SetSkin` 在运行时切换四套皮肤：`paper`（默认亮色）、`softdark`（低眩光冷灰蓝柔暗）、`dark`（深墨暗色）与 `glass`（原生半透明磨砂）。暗色皮肤遵循 MD3 暗色阶梯：层级越靠前表面越亮，主内容面板使用最深的 `SurfaceLowest`。

### 2.1 表面、文本、描边与主交互令牌（`theme.go`）

| 令牌角色 | Go 标识符 | `paper` | `softdark` | `dark` | `glass` |
|---|---|---|---|---|---|
| 窗口与外壳底 | `theme.Surface`（`Paper`） | `#F8F9FC` | `#222226` | `#1B1C22` | `rgba(255, 255, 255, 0.78)` |
| 主内容面板 / 输入底 | `theme.SurfaceLowest`（`White` / `Elevated`） | `#FFFFFF` | `#1E1E22` | `#15161B` | `rgba(255, 255, 255, 0.88)` |
| AI 气泡 / 右侧辅助抽屉 / 对话框底 | `theme.SurfaceLow` | `#F3F4F9` | `#242429` | `#1F2027` | `rgba(243, 244, 249, 0.72)` |
| 搜索框 / 分段轨道 / 菜单底 | `theme.SurfaceContainer`（`Paper2`） | `#EDEFF5` | `#2A2A2F` | `#252730` | `rgba(237, 239, 245, 0.72)` |
| 悬停状态层 | `theme.SurfaceHigh`（`Paper3`） | `#E7E9F0` | `#34343A` | `#2E313D` | `rgba(231, 233, 240, 0.84)` |
| 按下态 / 关闭开关轨道 | `theme.SurfaceHighest` | `#E1E3EA` | `#3C3C43` | `#363946` | `rgba(225, 227, 234, 0.86)` |
| 一级正文与标题 | `theme.Ink` | `#1A1C21` | `#E2E2E7` | `#F2F3F7` | `#1A1C21` |
| 二级文本与常规图标 | `theme.Ink2` | `#44474F` | `#B9B9C1` | `#A6ACBC` | `#44474F` |
| 三级文本、时间戳与占位符 | `theme.Ink3` | `#6B6E77` | `#96969F` | `#788092` | `#6B6E77` |
| 控件与描边卡片边框 | `theme.Outline` | `#DDE0E8` | `#3A3A41` | `#3F4350` | `rgba(221, 224, 232, 0.85)` |
| 细分隔线 | `theme.Line` | `#E2E4EA` | `#333339` | `rgba(255, 255, 255, 0.085)` | `rgba(255, 255, 255, 0.76)` |
| 选中胶囊 / Tonal 按钮底 | `theme.SecContainer` | `#DCE2F7` | `#394052` | `#3A4358` | `rgba(220, 226, 247, 0.90)` |
| 选中胶囊 / Tonal 按钮文字 | `theme.OnSecContainer` | `#2B3346` | `#E2E6F5` | `#DCE2F7` | `#2B3346` |
| 全局主色（Slate Primary） | `theme.Blue` | `#335CBD` | `#96B5EE` | `#8FAEE6` | `#335CBD` |
| 危险态强调色 | `theme.TomatoD` | `#B8563A` | `#F28B82` | `#F09C82` | `#B8563A` |
| 代码块凹陷底 | `theme.CodeBlockBg` | `#F4F5F9` | `#26262B` | `#1E2027` | `rgba(244, 245, 249, 0.80)` |
| 代码块细边 | `theme.CodeBlockEdge` | `#E5E7EE` | `#333339` | `#2C2F3A` | `rgba(225, 228, 236, 0.85)` |
| 行内代码底色 | `theme.InlineCodeBg` | `Ink @ 7%` | `Ink @ 10%` | `Ink @ 10%` | `Ink @ 7%` |
| 反相浮层底（Toast） | `theme.InvBg` | `#1A1C21` | `#E2E2E7` | `#F2F3F7` | `#335CBD` |
| 反相浮层字（Toast） | `theme.InvFg` | `#FFFFFF` | `#1A1A1E` | `#16181D` | `#FFFFFF` |

### 2.2 语义状态胶囊与浮层投影令牌（`theme.go`）

| 令牌角色 | Go 标识符 | `paper` | `softdark` | `dark` | `glass` |
|---|---|---|---|---|---|
| 成功底 / 字 | `OkBg` / `OkFg` | `#DDF3E4` / `#1F6E3D` | `rgba(52,211,153,0.16)` / `#86EBC0` | `rgba(52,211,153,0.16)` / `#7EE7B8` | `rgba(221,243,228,0.90)` / `#1F6E3D` |
| 运行中底 / 字 | `RunBg` / `RunFg` | `#ECE7F8` / `#3F3166` | `rgba(196,179,242,0.18)` / `#E3D9FB` | `rgba(196,179,242,0.18)` / `#E0D5FA` | `rgba(236,231,248,0.90)` / `#3F3166` |
| 等待告警底 / 字 | `WaitBg` / `WaitFg` | `#FDECC8` / `#8C5311` | `rgba(251,191,36,0.16)` / `#FDE073` | `rgba(251,191,36,0.16)` / `#FCD34D` | `rgba(253,236,200,0.90)` / `#8C5311` |
| 错误驳回底 / 字 | `ErrBg` / `ErrFg` | `#F9E6DF` / `#6E2B19` | `rgba(242,139,130,0.18)` / `#FACAC5` | `rgba(240,156,130,0.18)` / `#FAD0C3` | `rgba(249,230,223,0.90)` / `#6E2B19` |
| 1 级投影（输入框） | `theme.Elev1` | `0 2 6 -2 rgba(26,28,33,0.08)` | `0 2 8 -2 rgba(0,0,0,0.32)` | `0 2 8 -2 rgba(0,0,0,0.35)` | `0 2 6 -2 rgba(26,28,33,0.08)` |
| 2 级投影（菜单 / 浮动栏） | `theme.Elev2` | `0 8 24 -8 rgba(26,28,33,0.16)` | `0 10 28 -8 rgba(0,0,0,0.42)` | `0 10 28 -8 rgba(0,0,0,0.45)` | `0 8 24 -8 rgba(26,28,33,0.16)` |
| 3 级投影（弹窗 / Toast） | `theme.Elev3` | `0 24 48 -16 rgba(26,28,33,0.24)` | `0 24 48 -16 rgba(0,0,0,0.55)` | `0 24 48 -16 rgba(0,0,0,0.60)` | `0 24 48 -16 rgba(26,28,33,0.24)` |

---

## 三、七大 M3E HCT 种子色板与模块身份映射

系统内置七组经 HCT 推导并满足 WCAG 2.1 AA（`≥ 4.5:1`）对比度的 `SeedPalette`（`seeds.go`）。每个视图或扩展模块锁定唯一一组种子色，绝不跨色相混色。

### 3.1 亮色模式种子色板（`paper` / `glass`）

| Seed ID | Go 常量 | 色彩意象 | `Primary` | `OnPrimary` | `Container` | `OnContainer` | `Wash` | `Spark` |
|---|---|---|---|---|---|---|---|---|
| `slate` | `SeedSlate` | 冷静雾蓝 | `#335CBD` | `#FFFFFF` | `#DAE2FF` | `#1E3F8E` | `rgba(51, 92, 189, 0.085)` | `rgba(51, 92, 189, 0.22)` |
| `moss` | `SeedMoss` | 橄榄苔绿 | `#55612E` | `#FFFFFF` | `#E7EDD6` | `#333C19` | `rgba(85, 97, 46, 0.09)` | `rgba(85, 97, 46, 0.22)` |
| `iris` | `SeedIris` | 鸢尾淡紫 | `#6D5A9E` | `#FFFFFF` | `#ECE7F8` | `#3F3166` | `rgba(109, 90, 158, 0.085)` | `rgba(109, 90, 158, 0.22)` |
| `terracotta` | `SeedTerracotta` | 陶土暖红 | `#B8563A` | `#FFFFFF` | `#F9E6DF` | `#6E2B19` | `rgba(184, 86, 58, 0.085)` | `rgba(184, 86, 58, 0.22)` |
| `ochre` | `SeedOchre` | 暖纸赭黄 | `#916B23` | `#FFFFFF` | `#F6ECD6` | `#5E4311` | `rgba(145, 107, 35, 0.09)` | `rgba(145, 107, 35, 0.22)` |
| `teal` | `SeedTeal` | 矿物青绿 | `#2D7278` | `#FFFFFF` | `#DFEFEF` | `#17464A` | `rgba(45, 114, 120, 0.085)` | `rgba(45, 114, 120, 0.22)` |
| `rose` | `SeedRose` | 灰调玫瑰 | `#9E5263` | `#FFFFFF` | `#F6E5E9` | `#602835` | `rgba(158, 82, 99, 0.085)` | `rgba(158, 82, 99, 0.22)` |

### 3.2 暗色模式种子色板（`softdark` / `dark`）

| Seed ID | Go 常量 | `Primary` | `OnPrimary` | `Container` | `OnContainer` | `Wash` | `Spark` |
|---|---|---|---|---|---|---|---|
| `slate` | `SeedSlate` | `#8FAEE6` | `#14223D` | `rgba(143, 174, 230, 0.16)` | `#C6D8FA` | `rgba(143, 174, 230, 0.10)` | `rgba(143, 174, 230, 0.28)` |
| `moss` | `SeedMoss` | `#B4C87B` | `#212A0D` | `rgba(180, 200, 123, 0.16)` | `#D8E6AF` | `rgba(180, 200, 123, 0.10)` | `rgba(180, 200, 123, 0.28)` |
| `iris` | `SeedIris` | `#C4B3F2` | `#241942` | `rgba(196, 179, 242, 0.18)`* | `#E0D5FA`（柔暗 `#E3D9FB`） | `rgba(196, 179, 242, 0.10)` | `rgba(196, 179, 242, 0.28)` |
| `terracotta` | `SeedTerracotta` | `#F09C82` | `#3D160B` | `rgba(240, 156, 130, 0.16)` | `#FAD0C3` | `rgba(240, 156, 130, 0.10)` | `rgba(240, 156, 130, 0.28)` |
| `ochre` | `SeedOchre` | `#E4BD73` | `#362506` | `rgba(228, 189, 115, 0.16)` | `#F5DFB0` | `rgba(228, 189, 115, 0.10)` | `rgba(228, 189, 115, 0.28)` |
| `teal` | `SeedTeal` | `#79C7CE` | `#0D2E31` | `rgba(121, 199, 206, 0.16)` | `#BCE7EB` | `rgba(121, 199, 206, 0.10)` | `rgba(121, 199, 206, 0.28)` |
| `rose` | `SeedRose` | `#E89CAD` | `#3A141E` | `rgba(232, 156, 173, 0.16)` | `#F8CBD5` | `rgba(232, 156, 173, 0.10)` | `rgba(232, 156, 173, 0.28)` |

> 注：`seeds.go` 中 `darkSeed(SeedIris).Container` 为 `rgba(196, 179, 242, 0.16)`；`theme.go` 与 Studio CSS 的运行态鸢尾容器 `--m3-iris-container` 取 `rgba(196, 179, 242, 0.18)`，两者色相完全一致。

### 3.3 视图、撕出卡片与 Studio 编辑器身份映射（`consoleViewSeed`）

工作台页头左侧 `7px` 身份圆点、导航菜单圆点、撕出浮窗卡片与 Studio 编辑器顶栏严格共享同一身份映射：

| Seed | 控制台视图与内置模块 | Artifact Studio 编辑器与协同角色 |
|---|---|---|
| `slate` | 对话（`chat`）、设置（`settings`）、项目列表（`projects`，详情页读取项目所属领域 Seed）、`builtin:mcp` | Studio `Docs`（协作云文档） |
| `moss` | 扩展（`extensions`）、Hooks（`hooks`）、技能管理（`skills`）、快捷账本与习惯 | Studio `Sheets`（电子表格）、Studio `Verify`（设计对照验收） |
| `iris` | 自动化（`automations`）、后台任务（`tasks`）、动态流（`feed`）、动态扩展默认身份（`module:*`） | Studio `Design`（多画板设计）、Studio `Whiteboard`（无限白板）、`✦ Agent Lite` 协同光标与辅助按钮 |
| `terracotta` | 收件箱（`inbox`）、需要我（`attention`）、待办清单与专注计时器 | — |
| `ochre` | 点子（`ideas`）、随手笔记 | Studio `Slides`（演示文稿） |
| `teal` | 日程（`calendar`）、今日概览（`overview`）、内置应用集（`builtin:apps`） | Studio `Design System`（设计系统令牌库） |
| `rose` | 成果库（`resources`）、文件（`files`）、剪贴板与代码片段 | — |

---

## 四、自适应视觉引擎（`theme.Resolve`）

`app/internal/theme/look.go` 中的 `theme.Resolve(LookCtx{Host, Width, Seed, Skin}) Look` 是无副作用纯函数。每次界面渲染按当前容器实时计算 `Look`，禁止全局缓存。

### 4.1 宿主表达度 `E ∈ [0, 1]` 与双态阶跃

| 宿主类型 | 基础 `E` | 窄屏加成（`Host != HostBoard && 0 < Width < 420`） | 所属视觉方言 |
|---|---|---|---|
| `HostBoard`（桌面全屏工作台） | `0.00` | 无加成，恒为 `0.00` | 冷静工作台（`E < 0.5`） |
| `HostBoardSlot`（工作台内部分栏） | `0.15` | `+0.15` → `0.30` | 冷静工作台（`E < 0.5`） |
| `HostChat`（L2 悬浮对话窗） | `0.55` | `+0.15` → `0.70` | 表达态卡片（`E ≥ 0.5`） |
| `HostCard`（撕出独立浮窗卡） | `0.80` | `+0.15` → `0.95` | 表达态卡片（`E ≥ 0.5`） |
| `HostLite`（桌面原生轻卡片） | `1.00` | 封顶 `1.00` | 表达态卡片（`E ≥ 0.5`） |

`E = 0.5` 是两条视觉方言的阶跃分界线：

- **`E < 0.5`（冷静工作台）**：`Identity` 保持当前模块的种子色（仅点亮标题左侧 `7px` 圆点与图标徽章），交互强调色 `Accent` 统一固定为 `SeedSlate`，保证多视图切换沉稳不跳色；顶层卡片带 `1px` `TileBorder`。
- **`E ≥ 0.5`（表达态卡片）**：`Accent` 阶跃切换为模块自身的 `Identity`（严禁对两个不同种子色做色相插值，避免发灰）；卡片底色 `Tile` 在 Oklab 空间混入本模块的 `Identity.Container`（`paper`/`glass` 混合系数 `0.35*E`，`dark` 为 `0.18*E`，`softdark` 为 `0.17*E`），同时去掉描边（`TileBorderW = 0`）并开启顶部柔和色晕（`Wash = true`）。

### 4.2 四档响应式密度与排版字阶（`Density` & `TypeScale`）

字体族统一使用 `Inter, PingFang SC`（正文 `theme.Body`）与 `Bricolage Grotesque, Inter, PingFang SC`（大标题 `theme.Display`），代码与路径使用等宽字体。

| 容器宽度（DIP） | `Density` 档位 | `Display` | `Title` | `Heading` | `Body` | `Meta` | `Caption` |
|---|---|---|---|---|---|---|---|
| `< 480` | `DensityCompact` | `19` | `15` | `13.5` | `13` | `12` | `11` |
| `480 .. < 768` | `DensityMedium` | `22` | `15.5` | `14` | `13` | `12` | `11` |
| `768 .. < 1024` | `DensityExpanded` | `24` | `16` | `14` | `13` | `12` | `11` |
| `≥ 1024` | `DensityWide` | `24` | `16` | `14` | `13` | `12` | `11` |

> `Width <= 0` 时，`HostBoard` 默认取 `DensityExpanded`，其余宿主默认取 `DensityMedium`。

全局字重严格限制在三档之内：

- **`400`**：常规正文、长段落与代码说明。
- **`500`**：按钮文字、导航未选中项、分段标签、筛选芯片与表头。
- **`600`**：页面标题、区块标题、激活胶囊、关键指标数值以及正文加粗（`b, strong { font-weight: 600 }`）。

### 4.3 几何圆角、留白与指标降级（`MetricMode`）

- **自适应卡片圆角**：顶层卡片 `ROuter = round(16 + 6*E)`（`16..22`），列表悬停行 `RInner = round(10 + 4*E)`（`10..14`），表单域 `RField = round(10 + 2*E)`（`10..12`）。
- **固定形状档位**：单行紧凑按钮与分段器外轨统一用 `--m3-r-pill: 18px`（分段器内嵌按钮 `15px`，单行徽章 `14px`）；单行 IM 输入框与模态弹窗用 `28px`；工作台与 Studio 主工作区面板用 `24px`；多行批注输入框用 `20px`；下拉菜单、Popover、协同 HUD 胶囊与 `MetricStrip` 用 `16px`；多行列表项、双行协同光标名牌、浮动提示横幅与 Toast 统一用 `--m3-r-row: 12px`；建议芯片与引用底块用 `10–12px`；行内微操作按钮用 `8px`；单字徽标与行内代码用 `6–8px`。
- **响应式留白**：工作台宽屏取页边距 `28/32`、卡片内边距 `18/20`、间距 `16/8`；`HostCard`、`HostLite`、`HostChat` 或 `DensityCompact` 收紧为页边距 `4/2`、卡片内边距 `14/16`、间距 `12/6`。
- **KPI 指标呈现（`MetricMode`）**：
  1. `0 < Width < 340` → `MetricHidden`：极窄卡片自动隐藏汇总指标，把视口留给核心列表。
  2. `HostCard` / `HostLite` / `DensityCompact` → `MetricPills`：收拢为单行紧凑胶囊。
  3. 其余场景 → `MetricStrip`：合并进单个无描边 `SurfaceLow` 横向条（圆角 `16px`），内部单元之间仅用 `1px` `Line` 竖线分隔，彻底取代四个独立空心描边卡片。

### 4.4 胶囊与圆角长方形溢出铁律

CSS `border-radius: 999px` 会把圆角半径强制放大到元素高度的一半。当文本折入两行及以上（`height > 38px`）时，`999px` 会将两侧撑成 `30px` 以上的半圆弧，变成臃肿的大胶囊，还会把右侧行内按钮挤压成竖排断字。所有界面严格执行以下几何边界：

| 容器形态 | 高度与折行条件 | 圆角上限令牌 | 排版与截断约束 |
|---|---|---|---|
| **单行紧凑胶囊**（按钮、分段切换器、单行状态徽章、工作表页签） | `height <= 36px`，严格单行 | `--m3-r-pill: 18px`（内层分段钮 `15px`，单行小徽章 `14px`） | 强制 `white-space: nowrap; word-break: keep-all; flex-shrink: 0`；超长页签名与令牌名加 `max-width` 与 `text-overflow: ellipsis`（配 `title` 全称提示）。`18px` 在 `<= 36px` 高度下与 `999px` 半圆端视觉一致，极端窄屏即便折行也不会随高度继续膨胀。 |
| **双行与多行容器**（画板/文档/幻灯片两行侧栏项、`✦ Agent Lite` 双行动作光标牌、浮动提示条、锚点摘录块、多行 Toast） | `height > 38px`，或允许自动折行 | `--m3-r-row: 12px`（单行紧凑名牌与轻提示上限 `14px`） | 严禁使用 `999px`。第一行标题区设 `flex: 1; min-width: 0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis`；右侧行内微操作按钮（`复制`、`删除`、`改名`）固定 `white-space: nowrap; word-break: keep-all; flex-shrink: 0; border-radius: 8px`，禁止中日韩字符纵向折行。 |

---

## 五、核心组件语法

### 5.1 无框 `Surface` 外壳与 `24px` 内嵌主面板

控制台与全部七个 Studio 编辑器共享同一空间骨架，彻底摒弃传统 IDE 的横纵 `1px` 十字硬分割线：

```
外层窗口 Surface
├─ 顶栏 ……………………………………… 直接落在 Surface 上，无底部分隔线（border-bottom: 0），标题前配 7px 种子色圆点
├─ 左侧导航栏（可选）………… 直接落在 Surface 上，无右侧硬边线；单行导航选中项用 18px SecContainer 胶囊，双行列表项用 12px 圆角长方形
├─ 主内容面板 ………………………… SurfaceLowest，圆角 24px，外边距 0 10px 10px 10px（含左侧栏时右边距 10px），零投影
└─ 右侧辅助 / 批注抽屉 ……… SurfaceLow，圆角 24px，外边距 0 10px 10px 0，无外边框，零投影
```

### 5.2 四级 `--m3-r-pill` 胶囊按钮与单主按钮法则

| 级别 | 原生函数 / Studio 工具类 | 视觉样式 | 投放约束 |
|---|---|---|---|
| **主操作（Filled）** | `consolePrimaryBtn` / `.m3-btn-primary` | `Primary` 实心底 + `OnPrimary` 文字，圆角 `18px`（`--m3-r-pill`），单行不折行，无描边无投影 | **每个工具栏或局部区域最多只允许放一个主按钮** |
| **柔和次操作（Tonal）** | `consoleTintedBtn` / `.m3-btn-tonal` | `SecContainer` 底 + `OnSecContainer` 文字，圆角 `18px`，单行不折行，无描边 | 常用次级操作；`✦` AI 辅助触发器统一改用 `SeedIris` Tonal（`--m3-iris-container` 底 + `--m3-on-iris-container` 字），零渐变 |
| **克制描边（Quiet）** | `consoleQuietBtn` / `.m3-btn-quiet` | 透明底 + `1px Outline` 描边 + `Ink2` 文字，圆角 `18px`，单行不折行 | 低频工具与辅助动作 |
| **纯文本（Ghost）** | `consoleGhostBtn` / `.m3-btn-ghost` | 透明底 + `Primary` 文字，悬停叠 `SurfaceHigh`，圆角 `18px`，单行不折行 | 行内轻量动作、折叠开关 |

### 5.3 分段切换器、下划线标签页与列表流

- **分段控件（`consoleSegmented` / `.m3-seg`）**：外轨采用 `SurfaceContainer` 圆角 `18px`（`--m3-r-pill`，内边距 `3px`，无描边，无投影）；激活项采用 `SecContainer` 底 + `OnSecContainer` 文字（字重 `600`，圆角 `15px`，配合 `FLIP` 滑块过渡，无描边，无投影）；未激活项透明底 + `Ink2` 文字（字重 `500`）。
- **面板标签页（Tabs）**：用于右侧批注抽屉与工作台子面板；轨道完全透明，激活项文字取 `Primary`（字重 `600`）并配底部 `2px` `Primary` 指示条，未激活项取 `Ink2`（字重 `500`）。
- **评论与核验列表**：严格执行单容器原则；每条评论线程、修订建议或验收项均为透明底扁平行，行间以 `1px Line` 分隔；元素选择器与原文摘录合并进单个无描边 `SurfaceContainer`（圆角 `10px`）色块，仅底部多行输入框使用 `SurfaceLowest` + `1px Outline` + `20px` 圆角 + `Elev1` 轻投影。

---

## 六、WebView 扩展契约、Artifact Studio 主题桥与局域网实时协同规范

### 6.1 第三方与内置 WebView 扩展模块契约（`--al-*` 与 `theme` SPI）

宿主加载 WebView 模块页面时自动注入 `/_sdk/agentlite-sdk.js`，通过内存引导令牌连接 `GET /v1/host/theme` 并监听 `theme` 实时广播事件（`sdk.go`、`module_runtime.go`）。SDK 自动在 `<html>` 根节点同步 `data-al-skin`（`paper` | `softdark` | `dark` | `glass`）、`data-theme`（`light` | `dark`）、`color-scheme` 以及下列 `--al-*` CSS 变量：

| CSS 变量 | 映射来源（`ThemeSnapshot`） | 用途 |
|---|---|---|
| `--al-canvas` | `curLook().Canvas` | 页面画布底色 |
| `--al-surface` | `theme.Surface` | 外围栏位与外壳底色 |
| `--al-surfaceLowest` | `theme.SurfaceLowest` | 主内容卡片与输入框底色 |
| `--al-surfaceVariant` / `--al-card` | `theme.SurfaceContainer`（`Paper2`） | 次级填充容器与分段轨道 |
| `--al-ink` / `--al-ink2` / `--al-ink3` | `theme.Ink` / `Ink2` / `Ink3` | 三级文本颜色 |
| `--al-accent` / `--al-onAccent` | 模块 `Accent.Primary` / `OnPrimary` | 模块主强调色与反白文字 |
| `--al-accentContainer` / `--al-onContainer` | 模块 `Accent.Container` / `OnContainer` | 模块柔和选中底与前景文字 |
| `--al-border` | `theme.Line` | 细分隔线与弱描边 |
| `--al-ok` / `--al-warn` / `--al-err` | `OkFg` / `WaitFg` / `ErrFg` | 语义状态前景色 |

### 6.2 自研 Artifact Studio 七大编辑器 CSS 契约（`--m3-*`）

`oabridge` 托管的全部七个自研编辑器（`design`、`design-system`、`slides`、`sheets`、`whiteboard`、`docs`、`verify`，总体积预算 `< 900 KB`）由 `InjectEditorHTML` 统一注入四层桥接（`theme_bridge.go`）：

1. **挂载零闪白预填色（`StudioBackgroundForSkin`）**：原生 WebView 容器在首帧绘制前预先填充对应皮肤底色（`paper` → `#F3F4F9`，`softdark` → `#1E1E22`，`dark` → `#15161B`，`glass` → `#EEF1F8`）。
2. **早期主题同步脚本（`#__agentlite_theme_bridge__`）**：同步设置 `data-al-skin`、`data-theme`、`data-mode` 与 `color-scheme`，代理 `window.matchMedia('(prefers-color-scheme: ...)')`，并暴露 `window.__AGENTLITE_SET_SKIN__` 供宿主无刷新热切皮肤。局域网访客浏览器未携带 `al_skin` 参数时，自动回退至操作系统 `prefers-color-scheme`（亮色走 `paper`，暗色走 `softdark`）。
3. **共享 M3E 令牌与动效样式表（`#__agentlite_studio_theme__`）**：向编辑器外壳注入完整 6 级表面令牌（`--m3-surface`、`--m3-lowest`、`--m3-low`、`--m3-container`、`--m3-high`、`--m3-highest`）、文本与边线令牌（`--m3-ink`、`--m3-ink-2`、`--m3-ink-3`、`--m3-outline`、`--m3-line`）、交互与鸢尾令牌（`--m3-primary*`、`--m3-sec-container*`、`--m3-iris*`）、种子圆点色（`--m3-moss`、`--m3-ochre`、`--m3-teal`、`--m3-terracotta`、`--m3-rose`）、几何上限令牌（`--m3-r-pill: 18px`、`--m3-r-row: 12px`）、六条 Agent Lite 标准缓动曲线（`--al-spring`、`--al-velvet`、`--al-glide`、`--al-out`、`--al-radix-exit`、`--al-menu-pop`）、三级投影（`--m3-elev-1..3`）、兼容别名以及 `.m3-*` 与 `.al-*` 公共类。用户创作的画板 `iframe`、幻灯片画布与物理 A4 纸面保持独立隔离，不受宿主皮肤污染。
4. **共享微动效引擎与协同引导层（`#__agentlite_motion_craft__` & `#__agentlite_collab_boot__`）**：同步挂载 `window.AgentLiteMotion`（提供 `FLIP` 分段滑块、`PingBook` 单次 `20°` 镜面扫光、`BlurSettle` 内容落位、`14ms` 列表交错展开与上下柔边滚动渐隐）并按需拉起 `/_lan/collab-overlay.js` 多人光标层。

Studio WebView 下 `glass` 皮肤的合成半透明令牌取值为：`--m3-surface: #EEF1F8`、`--m3-lowest: rgba(255,255,255,.90)`、`--m3-low: rgba(243,244,249,.76)`、`--m3-container: rgba(237,239,245,.78)`、`--m3-high: rgba(231,233,240,.88)`、`--m3-highest: rgba(225,227,234,.90)`、`--m3-outline: rgba(221,224,232,.88)`、`--m3-line: rgba(226,228,234,.85)`。

### 6.3 局域网实时多人与 AI Agent 协同视觉规范（`lanhub`）

`app/internal/lanhub/{collab.go,js_sdk.go}` 为所有 Studio 编辑器与多人交互模块提供统一的在场光标与轨迹层（根节点 `#__al_collab_root__` 与浮动状态舱 `#__al_collab_hud__`）：

- **采样与平滑插值**：本地指针外发节流为 `32 ms`（约 `30 Hz`），同时穿透桥接同源子 `iframe` 内部指针事件；远端指针通过 `60–120 FPS` 临界阻尼弹簧模型平滑推进（人类成员自然角频率 `ω = 26`，AI Agent 优雅滑行 `ω = 14`）；Canvas/WebGL 多人游戏模块使用 `30 Hz` 三次 Hermite 插值加航位推算（`createInterpolator`）。
- **语义锚点跨视口对齐**：指针优先绑定 DOM 语义锚点（`[data-collab-anchor]`、`board:*`、`node:*`、`slide:*`、`check:*`、`verify-pane:*`、`comment:*`）并记录元素内相对坐标 `(rx, ry)`，不同屏幕尺寸的协作者看到的光标始终精确落在同一目标元素上。
- **人类协作者视觉呈现**：`ColorForPeer` 按成员 ID 的 FNV-1a 哈希从 10 色高对比 `PeerPalette`（`#3E63DD`、`#E5484D`、`#299764`、`#D97706`、`#8E4EC6`、`#0891B2`、`#D6409F`、`#0D9488`、`#5B5BD6`、`#65A30D`）中确定性分配颜色；光标配白色描边箭头、`14px` 圆角实心单行姓名牌（`22px` 高度下呈紧凑胶囊且折行绝不膨胀，字重 `600`，`Elev2` 阴影）、点击时 `0.52s` 扩散波纹，静置 `18s` 后自动淡出。
- **`✦ Agent Lite` 冷静鸢尾在场规范**：
  - **纯色 `SeedIris` 标识与 `12px` 双行名牌**：`AgentAccentColor` 固定为 `#6D5A9E`；WebView 内统一取 `background: var(--m3-iris, #6D5A9E)` 与 `color: var(--m3-on-iris, #FFFFFF)`（亮色 `#6D5A9E` / `#FFFFFF`，暗色 `#C4B3F2` / `#241942`）。因 Agent 名牌同时承载「`✦ Agent Lite` + 动作摘要」两行文本，`border-radius` 锁定为 `12px !important` 圆角长方形，阴影 `var(--m3-elev-2)`，严禁使用 `999px` 大椭圆胶囊、霓虹渐变底色或外发光阴影。
  - **四段时序节拍**：
    1. **彗星尾迹（`0.95s`）**：Agent 移动时在 `#__al_trail_svg__` 中绘制 `stroke: var(--m3-iris, #6D5A9E)`（线宽 `2.5px`、不透明度 `0.55`）的平滑路径，仅保留最近 `950 ms` 的轨迹点。
    2. **目标聚光脉冲（`1.35s`）**：Agent 开始操作或落点执行（`phase` 为 `start` 或 `act`）时，在目标元素外围生成 `2px solid var(--m3-iris, #6D5A9E)` 边框与 `rgba(109, 90, 158, 0.10)` 淡染底色的聚光框（圆角 `12px`，无外发光），经 `1.35s` 缓动淡出。
    3. **动作徽章驻留（`9.5s`）**：光标名牌下方的实时动作摘要（如「添加了批注回复 #1」「更新了公式 B4:E8」）保持可见 `9500 ms`，超时后平滑淡出并回收节点。
    4. **协同 HUD 胶囊驻留（`14s`）**：左下角协同状态舱 `#__al_collab_hud__`（在 Studio 编辑器内固定偏移至 `left: 236px; bottom: 54px; pointer-events: none`，避开左侧导航栏与底部页签栏）外框采用 `16px` 圆角与 `max-width: 340px`，内部 `#__al_hud_label__` 强制单行省略截断；收到 Agent 动作后的 `14000 ms` 内展示最新动作摘要，点击可展开最近 10 条协同轨迹流。

---

## 七、Agent Lite 原生微动效与质感工程规范（`anim.go` & `window.AgentLiteMotion`）

原生桌面客户端（`app/internal/shell/{anim.go,console_stream.go,bot_im_motion.go}`）与七个 Studio WebView 编辑器（`theme_bridge.go` 中的 `window.AgentLiteMotion`）共用同一套微动效参数。所有动画仅驱动 GPU 合成层属性（`transform`、`opacity`、`mask-image`），窗口静置或隐藏时动画帧率归零（`0%` 空闲 CPU）。

### 7.1 六条标准缓动曲线（`anim.go:18-27`）

| CSS 变量 | Go 标识符 | 三次贝塞尔参数 | 物理特性与适用场景 |
|---|---|---|---|
| `--al-spring` | `curveSpring` | `cubic-bezier(0.2, 1.5, 0.35, 1)` | 带可见弹性过冲的轻快回弹；用于按钮点击释放与 Toast 弹出。 |
| `--al-velvet` | `curveVelvet` | `cubic-bezier(0.22, 1, 0.36, 1)` | `120Hz` 临界阻尼顺滑落位，无尾部拖滞；用于 `FLIP` 分段胶囊滑块、下划线指示条与侧栏行展开。 |
| `--al-glide` | `curveGlide` | `cubic-bezier(0.22, 1.25, 0.36, 1)` | 面板与抽屉长距离滑入过渡。 |
| `--al-out` | `curveOut` | `cubic-bezier(0.16, 1, 0.3, 1)` | Agent Lite / Radix 指数减速落位；用于下拉菜单、模态框入场与 `BlurSettle` 内容切换。 |
| `--al-radix-exit` | `curveRadixExit` | `cubic-bezier(0.4, 0, 0.7, 0.2)` | 非对称利落收起曲线；用于菜单、浮层关闭与折叠行退出。 |
| `--al-menu-pop` | `curveMenuPop` | `cubic-bezier(0.23, 1, 0.32, 1)` | 五次减速微弹出；用于右键菜单与紧凑工具浮层。 |

### 7.2 核心微动效原语（`window.AgentLiteMotion`）

1. **`PingBook` 去重账本与单次 `20°` 镜面高光扫过（`sheenOnce` / `.al-sheen-once`）**：
   对标桌面端 `console_stream.go:408-518` 与 `bot_im_motion.go`。在目标圆角边界内裁剪一道 `skewX(-20deg)` 纯白镜面反光（亮色皮肤峰值 `rgba(255,255,255,0.72)`，暗色皮肤峰值 `rgba(255,255,255,0.20)`，零霓虹染色），以 `760ms cubic-bezier(0.22, 0.08, 0.25, 1)` 从 `-120%` 扫至 `260%` 并在结束时自动卸载临时节点。引擎内部维护 `pingBook`（`Set`）单次账本并在首屏挂载阶段静默登记存量条目，历史批注加载与视图重绘绝不二次重放闪卡；仅新插入的批注/修订行及核心动作按钮点击（`发给 Agent`、`通过验收`、`导出`、`接受`）触发单次扫光。
2. **`FLIP` 分段胶囊与下划线滑块（`syncFlip`）**：
   自动接管分段切换轨道（`.seg`、`.m3-seg`、`.mode-seg`、`#mode-seg`、`[data-al-seg]`，圆角 `15px`、`--m3-sec-container` 底色滑块）与下划线标签栏（`.drawer-tabs`、`.tabs-row`、`.filter-tabs`、`.rail-tabs`、`[data-al-tabs]`，`2px` 高 `--m3-primary` 底线滑块）。切换激活项时读取旧矩形（支持动画中途重定目标），通过 `translate3d(dx, 0, 0) scaleX(sx) → translate3d(0, 0, 0) scaleX(1)` 执行 `240ms var(--al-velvet)` 纯合成层滑动。
3. **`BlurSettle` 内容微模糊落位（`blurSettle` / `.al-blur-settle`）**：
   画板、文档页签、工作表、设计系统分栏与验收视图切换时，执行 `190ms var(--al-out)` 微落位过渡（`opacity: 0.76 → 1`、`filter: blur(2.2px) → blur(0)`、`transform: translateY(3px) → none`）。`animationend` 与 `230ms` 保护定时器双路即时清空 `filter` 与类名，保证内嵌 `iframe` 与 `canvas` 静止态绝对锐利。
4. **字符级流动扫光（`.al-text-shimmer` / `[data-al-busy="true"]` / `.is-busy`）**：
   忙碌状态文本采用 `112deg` 线性渐变配合 `-webkit-background-clip: text`（`--m3-ink-3` 底色扫过 `--m3-iris` / `--m3-primary` 高光峰）；实心忙碌按钮保持原胶囊底色并在内部叠加扫光层。任务空闲（`data-al-busy="false"`）或页面切入后台（`html[data-al-hidden="1"]`）时立即设为 `animation: none`。
5. **`14ms` 列表逐行交错展开（`staggerRows`）**：
   对标 `staggeredSidebarRowMotion`（`anim.go:79-95`），新填充的侧栏或核验列表按 `min(idx, 10) * 14ms` 阶梯延迟播放 `210ms var(--al-velvet)` 展开（`translateY(-5px)`、`opacity: 0 → 1`，`backwards` 填充模式，播完不残留合成层）。
6. **输入框聚焦扫光、触觉按压、Radix 浮层、可交互 Toast 与上下柔边滚动渐隐（`sbScrollFades`）**：
   - 多行 `<textarea>` 聚焦时落位 `1.5px --m3-primary-container` 柔环并触发单次 `680ms` 表面扫光。
   - 按钮 `:active` 按下时在 `75ms var(--al-out)` 内微缩至 `scale(0.97)`，松开时按 `220ms var(--al-spring)` 弹性复位（使用零特异度 `:where()` 选择器，不覆盖自定义定位变换）。
   - 下拉菜单与模态框入场统一从 `scale(0.95) translateY(-4px)` 按 `240ms var(--al-out)` 展开。
   - Toast 锁定 `12px` 圆角长方形，按 `280ms var(--al-spring)` 弹入；鼠标悬停期间自动冻结消失倒计时，点击或向右下轻扫即可立即关闭。
   - 滚动容器（`.al-scroll-fade` 及侧栏、批注流）基于被动捕获滚动监听实时维护 `data-al-fade="none|top|bottom|both"`，按滚动位置动态施加 `16px` 顶/底 `mask-image` 柔边渐隐，并搭配 `5px` 半透明窄滚动条。

### 7.3 `prefers-reduced-motion` 无障碍与零空闲功耗纪律

原生桌面端通过 `Shell.reduceMotion()` 读取操作系统减弱动态效果偏好，WebView 侧同时通过 `@media (prefers-reduced-motion: reduce)` 与 `AgentLiteMotion.reducedMotion()` 拦截动画：开启减弱动态效果后，所有位移、缩放、模糊、文字流光与镜面扫光全部瞬时降级关闭，同时保留 `pingBook` 去重状态与界面交互逻辑不变。

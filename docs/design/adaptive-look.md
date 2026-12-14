# Agent Lite 自适应视觉体系（Adaptive Look）设计规范

> **核心理念：一套语法，两种方言（One Grammar, Two Dialects）**
>
> 无论是全屏工作台（Board）、独立浮窗对话（Chat），还是撕出卡片与轻浮窗（Card / Lite），底层共享同一套排版字阶、间距体系、单容器层次与组件原语；由纯函数 `theme.Resolve(LookCtx)` 根据承载宿主（Host）、可用宽度（Width）、模块种子色（Seed）与皮肤（Skin）实时解算视觉表达度 `E ∈ [0, 1]`，在 **冷静克制的 Board 方言** 与 **富有 Material 3 Expressive 个性的 Card / Lite / Chat 方言** 之间自动适配。

---

## 一、现状诊断

本轮重构集中解决此前界面显得杂乱、割裂的 5 个根因：

1. **盒中套盒（多层嵌套边框）**：Board 底部画布为纯白，`consoleCard` 又是白底 + 描边，内部列表行再套浅灰圆角块，任务说明还可能再套一层描边框，形成 3~4 层视觉边框叠加，信息密度低且躁动。
2. **浅蓝紫（`SecContainer`）过度泛滥**：顶部导航、分段开关、次级按钮、KPI 激活态、通知条全部铺浅蓝紫，导致整页泛蓝、真正的主操作失去焦点。
3. **几何与字阶缺乏约束**：圆角散落 `3 / 4 / 6 / 8 / 10 / 12 / 13 / 14 / 16 / 999`，字号在 `10.5 ~ 13` 之间随意取值，缺乏清晰节拍。
4. **KPI 四格空心且喧宾夺主**：4 个大号空心卡片在宽屏下显得空荡，激活态蓝色描边像“选中项”；撕成小卡片后更是占去约 85% 视口高度，把真正的任务列表挤到底部。
5. **撕出卡片与 Board 身份割裂**：卡片标题栏用模块自己的 Seed 色（如 Teal），内容区却硬编码 Slate，导致同一视图在 Board 与撕出卡片中像两个不同产品。

---

## 二、两种方言：Calm Board ⇄ Expressive Card / Lite / Chat

| 维度 | Calm Board（`E < 0.5`） | Expressive Card / Lite / Chat（`E ≥ 0.5`） |
|---|---|---|
| **典型场景** | Board 全屏页面、Board 内部窄分栏 | L2 悬浮 Chat、撕出浮窗卡片、Lite 桌面原生卡 |
| **画布与卡片** | 冷静浅灰画布（`#F7F8FA`）+ 纯白卡片 + 极轻 1px 描边（`Ink@6%`） | 纯白画布 + 无描边种子色淡染卡片（`White` 混 `Identity.Container` `0.35*E`） |
| **交互强调色** | 全局统一 `Slate`（`#335CBD`），多页面切换不跳色 | 阶跃切换为当前模块自身的 `Identity` 种子色（永不做双色混色防发灰） |
| **模块身份识别** | 页面标题左侧 7px `Identity.Primary` 圆点 + 导航下拉圆点 | 整张卡片的头部、控件、选中胶囊、顶部有机 Wash 全部与 `Identity` 统一 |
| **选中态 / 分段器** | 浅灰轨道（`#EDEEF2`）+ 纯白凸起滑块（`#FFFFFF`）+ 极轻投影 | 种子色浅轨 + `Identity.Container` 柔和填充 + `Identity.OnContainer` 文本 |
| **圆角风格** | 克制利落（外 16 / 内 10 / 输入 10） | 饱满柔和、贴近 M3E（外最高 22 / 内 14 / 输入 12） |
| **指标呈现** | 单块横向合并条（`MetricStrip`），竖线分隔 | 紧凑换行胶囊（`MetricPills`），极窄（`< 340px`）自动隐藏 |

---

## 三、自适应解析算法（`theme.Resolve`）

实现位置：[look.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/theme/look.go)

输入 `LookCtx{Host, Width, Seed, Skin}`，输出不可变结构体 `Look`（每次渲染按当前宽度与皮肤实时计算，**禁止全局缓存**）。

### 3.1 表达度 `E ∈ [0, 1]`

| Host | 基础值 `E` | 窄屏加成（`Host != HostBoard && 0 < Width < 420`） |
|---|---|---|
| `HostBoard` | `0.00` | 无（Board 始终保持冷静） |
| `HostBoardSlot` | `0.15` | `+0.15`（仍 `< 0.5`，保持冷静） |
| `HostChat` | `0.55` | `+0.15` → `0.70` |
| `HostCard` | `0.80` | `+0.15` → `0.95` |
| `HostLite` | `1.00` | 封顶 `1.00` |

### 3.2 密度档位与字阶（`Density` & `TypeScale`）

| 宽度区间（DIP） | Density | Display | Title | Heading | Body | Meta | Caption |
|---|---|---|---|---|---|---|---|
| `< 480` | `DensityCompact` | `19` | `15` | `13.5` | `13` | `12` | `11` |
| `480 .. < 768` | `DensityMedium` | `22` | `15.5` | `14` | `13` | `12` | `11` |
| `768 .. < 1024` | `DensityExpanded` | `24` | `16` | `14` | `13` | `12` | `11` |
| `≥ 1024` | `DensityWide` | `24` | `16` | `14` | `13` | `12` | `11` |

> `Width == 0` 时，`HostBoard` 默认 `DensityExpanded`，其余宿主默认 `DensityMedium`。

### 3.3 Accent 与 Identity 阶跃规则

- `Identity = seedForSkin(Seed, Skin)`（空值默认 `SeedSlate`）。
- `Accent`：当 `E >= 0.5` 时等于 `Identity`；当 `E < 0.5` 时固定为 `SeedSlate`。
- **禁止跨色相插值**：只在 `E = 0.5` 处阶跃切换，确保色调始终纯净；卡片浅底仅在本种子色 `Container` 与基底之间做 Oklab 混合（`MixOklab`）。

### 3.4 几何圆角与留白

- 外层卡片圆角：`ROuter = round(16 + 6 * E)`（`E=0` → `16`，`E=1` → `22`）
- 内部行/悬浮圆角：`RInner = round(10 + 4 * E)`（`E=0` → `10`，`E=1` → `14`）
- 输入框圆角：`RField = round(10 + 2 * E)`（`E=0` → `10`，`E=1` → `12`）
- 按钮与胶囊控件保持全圆角 `999`。
- 留白：Board 宽屏页面 `28/32`、卡片内边距 `18/20`、块间距 `16/8`；Card / Lite / Chat / Compact 页面 `4/2`（由外框承担边距）、卡片内边距 `14/16`、块间距 `12/6`。

### 3.5 指标自适应降级（`MetricMode`）

1. `Width > 0 && Width < 340` → `MetricHidden`（极窄卡片不占主内容空间）
2. `HostCard` / `HostLite` / `DensityCompact` → `MetricPills`（紧凑一行胶囊）
3. 其余 → `MetricStrip`（单张卡片内多格并排，竖线分隔）

### 3.6 三套皮肤色彩基准与无障碍对比度

- **Paper（默认）**：全局底色微调为更纯净的中性灰（`Surface #F1F2F5`、`Canvas #F7F8FA`、`Tile #FFFFFF`、`Track/Field #EDEEF2`、`Ink3 #70747D`），去除了此前偏冷蓝的底色干扰；所有 7 种 Seed 的 `OnPrimary/Primary` 与 `SelFg/SelBg` 均通过 WCAG AA `≥ 4.5:1` 单测校验（`SeedOchre` 主色校准至 `#916B23`）。
- **Dark**：画布 `#15161B` 深于卡片 `#1D1F27`；冷静态使用 `White@7%` 细描边；表达态在 `#15161B` 上以 `0.18*E` Oklab 混入本种子色，选中态用 `Container.Over(#1D1F27)` 与 `OnContainer` 保持高对比。
- **Glass**：沿用纸白明度结构并保持磨砂透明度（Canvas `0.72` / Tile `0.88`），文字与选中态对比度同样 `≥ 4.5:1`。

---

## 四、单容器原则（One-Container Rule）

> **同一视觉层级下，页面上只允许一层“有底色 / 有边框的容器卡片”。**

- **深度 0（顶层区块）**：`consoleCard` / `consoleFilledCard` / `cardBox` 渲染为真正的 Tile（`lk.Tile` 背景、`lk.ROuter` 圆角、`lk.TileBorderW` 描边、`lk.PadTileV/H` 内边距）。
- **深度 ≥ 1（卡片内部子区块）**：自动降级为扁平分组（无背景、无边框、无圆角），顶部用 `1px lk.Divider` 分隔、上下留白 `12px`。
- **列表项**：不再给每一行套圆角灰盒，改用透明行 + `lk.RowHover` 悬浮态 + `1px lk.Divider` 行间分隔线。

---

## 五、页面与模块 Seed 身份映射表

Board 页标题圆点、导航下拉菜单圆点与撕出卡片头部/内容区严格共享同一映射（`consoleViewSeed`）：

| 视图 / 模块 | Seed | 色彩意象 |
|---|---|---|
| 对话（`chat`）、设置（`settings`） | `slate` | 冷静雾蓝 |
| 项目（`projects`） | 按项目所属领域 Seed（默认 `slate`） | 领域辨识 |
| 任务（`automations`）、后台任务（`tasks`） | `iris` | 鸢尾淡紫 |
| 日程（`calendar`）、概览（`overview`） | `teal` | 矿物青绿 |
| 点子（`ideas`） | `ochre` | 暖纸赭黄 |
| 成果库（`resources`）、文件（`files`） | `rose` | 灰调玫瑰 |
| 待办（`inbox`）、需要我（`attention`） | `terracotta` | 陶土暖红 |
| 扩展（`extensions`）、Hooks、技能（`skills`） | `moss` | 橄榄苔绿 |
| 动态扩展模块（`module:*`） | 模块 Manifest 指定 Seed（默认 `iris`） | 独立个性 |

---

## 六、公共原语目录

| 原语 | 职责 | 自适应行为 |
|---|---|---|
| `consolePage` | 页面容器 + 页头 + 通知条 | 画布取 `lk.Canvas`；Board 显示 `Identity` 圆点与 `Display` 标题，Card 省略重复标题栏 |
| `consoleCard` / `consoleFilledCard` | 单容器区块 | 深度 0 为 Tile，深度 ≥ 1 自动扁平为分隔线分组 |
| `consoleRow` / `consoleList` | 列表行与分隔列表 | 透明底 + `lk.RowHover` + 行间 `1px lk.Divider` |
| `consoleSegmented` | 分段切换器 | `lk.Track` 胶囊轨 + `lk.SelBg/SelFg` 滑块（冷静态带极轻投影） |
| `consoleFilterChips` | 状态筛选胶囊组 | 选中态取 `lk.SelBg/SelFg`（冷静态用 `SurfaceHigh/Ink`），其余透明 |
| `consoleMetrics` | KPI 指标组 | 自动在 `MetricStrip` / `MetricPills` / `MetricHidden` 间切换；激活态仅变色 + 3px 下划线 |
| `consoleSectionHeader` | 区块标题行 | `lk.Type.Heading` 600 字重 + 计数 + 右侧动作槽 |
| 按钮族（`consolePrimaryBtn` / `Tinted` / `Quiet` / `Ghost`） | 四级操作层次 | 统一读取 `lk.Accent` / `lk.TonalBg`；列表行内操作只用 Tinted / Quiet，主操作每页唯一 |

---

## 七、Do / Don't

- **Do**：任何组件需要强调色、底色、圆角或字号时，优先从当前 `curLook()` 读取，避免直接写死 `theme.SecContainer` 或 `theme.SeedSlate`。
- **Do**：在 `ui.Dynamic` 回调可能跨帧重建的位置使用 `lookDynamic`，确保异步刷新不丢失宿主 Look 与容器深度。
- **Do**：给每个模块只分配一个明确的主按钮（Primary），列表中的行级动作统一降级为 Tinted 或 Quiet。
- **Don't**：不要在卡片内部再嵌套带描边或圆角灰底的小卡片（特殊可视化组件如金鱼池塘画布除外）。
- **Don't**：不要用大面积 `SecContainer` 铺满筛选器、通知条和 KPI 框；不要把未激活的 KPI 卡片加上类似选中态的彩色描边。
- **Don't**：不要全局缓存 `Look` 结构体，也不要跨色相混合两个不同的 Seed。

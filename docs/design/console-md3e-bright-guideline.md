# Agent Lite 控制台设计准则 · Quiet M3E Bright

> 版本：v2（2026-12-12）· 适用：Agent Lite 桌面端控制台（对话 / 工作台 / 项目 / 文件 / 待办 / 技能 / 设置）
> 上一版：Quiet M3E 暖纸（tag `console-quiet-m3e-paper`，实施前打）
> 视觉参考：[md3e-bright-demo.html](../md3e-bright-demo.html)（切到「第二步 · 色调分层」）

本版不更换设计体系，仍然是 Material 3 Expressive。改的是两件事：

1. 色板严格按 MD3 从种子色推导：种子色仍是 Slate，方案从 Tonal Spot 换成 **Vibrant**，中性色改成带种子色相的冷白。
2. 层级改用 MD3 的 **Surface container 色调分层**表达，不再靠描边加投影。

种子色、形状体系、动效、组件交互全部保留。

---

## 1. 三条核心原则

| # | 原则 | 一句话 |
|---|---|---|
| 1 | **颜色有出处** | 界面上每个颜色都对应一个 MD3 角色，组件里不写死十六进制色值（红绿灯除外）。 |
| 2 | **填充即层级** | 层次用 surface 的色调差来区分；同一个元素只用一种区分手段：填充、描边、投影三选一。 |
| 3 | **阴影只给浮层** | 页面里固定不动的元素（卡片、气泡、选中态）不加投影；只有菜单、弹层、对话框、Toast、输入框带投影。 |

延续上一版的禁止项：

- 不用彩虹色导航
- 不用粗的彩色左边条（`border-left` 色条）
- 不用黑色实心选中胶囊
- 不做本地路径选择器
- 不用发光、渐变描边这类 AI 味很重的装饰

---

## 2. 颜色角色

### 2.1 亮色（SkinPaper）

种子色 Slate，方案 Vibrant；中性色色相跟随种子（偏冷），彩度约 4。

| MD3 角色 | 值 | Go token | 用途 |
|---|---|---|---|
| surface | `#F8F9FC` | `theme.Surface`（别名 `Paper`） | 窗口底：侧栏、顶栏、对话面板之外的区域 |
| surfaceContainerLowest | `#FFFFFF` | `theme.SurfaceLowest`（别名 `Elevated` / `White`） | 内容面板、描边卡片、输入框、建议芯片、对话框内卡片 |
| surfaceContainerLow | `#F3F4F9` | `theme.SurfaceLow` | AI 气泡、右侧辅助面板、摘录块、对话框底、代码块 |
| surfaceContainer | `#EDEFF5` | `theme.SurfaceContainer`（别名 `Paper2`） | 搜索框、分段控件轨道、工作台用户气泡、菜单底 |
| surfaceContainerHigh | `#E7E9F0` | `theme.SurfaceHigh`（别名 `Paper3`） | 悬停底色（替代旧的 Paper3） |
| surfaceContainerHighest | `#E1E3EA` | `theme.SurfaceHighest` | 开关未选中轨道、进度条底 |
| onSurface | `#1A1C21` | `theme.Ink` | 正文、标题 |
| onSurfaceVariant | `#44474F` | `theme.Ink2` | 次要文字、图标 |
| outline | `#6B6E77` | `theme.Ink3` | 三级文字、时间戳、占位符（在 Low 层上对比度 ≥ 4.5） |
| outlineVariant | `#DDE0E8` | `theme.Outline` | 输入框、芯片、描边卡片的边框 |
| divider | `#E2E4EA` | `theme.Line` | 分隔线（outlineVariant 弱化版） |
| primary | `#335CBD` | Slate `Primary` / `theme.Blue` | 发送按钮、主按钮、链接、未读点、头像、开关开启 |
| onPrimary | `#FFFFFF` | Slate `OnPrimary` | primary 上的文字和图标 |
| primaryContainer | `#DAE2FF` | Slate `Container` | IM 用户气泡、引用编号、图标底块 |
| onPrimaryContainer | `#1E3F8E` | Slate `OnContainer` | primaryContainer 上的文字 |
| secondaryContainer | `#DCE2F7` | `theme.SecContainer` | **选中指示器**：顶部导航、侧栏选中项、分段控件选中、Tonal 按钮 |
| onSecondaryContainer | `#2B3346` | `theme.OnSecContainer` | secondaryContainer 上的文字和图标 |

语义状态色（Ok / Run / Wait / Err）保持现有值不变。

### 2.2 暗色与毛玻璃

- **暗色（SkinDark）**：这次只为新增的 token 补上值，整体观感不调，下一轮单独验收。层级方向按 MD3 暗色规则：越靠上的层越亮，内容面板用最暗的 Lowest。

  | token | 建议值 |
  |---|---|
  | Surface | `#1B1C22` |
  | SurfaceLowest | `#15161B` |
  | SurfaceLow | `#1F2027` |
  | SurfaceContainer | `#252730` |
  | SurfaceHigh | `#2E313D` |
  | SurfaceHighest | `#363946` |
  | SecContainer | `#3A4358` |
  | OnSecContainer | `#DCE2F7` |
  | Outline | `#3F4350` |

- **毛玻璃（SkinGlass）**：新增 token 映射到现有的半透明白，不单独设计。

### 2.3 对比度（已校验，WCAG 2.x）

| 前景 / 背景 | 对比度 |
|---|---|
| onSurface / surface | 16.2 |
| onSurfaceVariant / surface | 8.8 |
| outline / surfaceContainerLow | 4.6 |
| onPrimary / primary | 6.2 |
| onPrimaryContainer / primaryContainer | 7.6 |
| onSecondaryContainer / secondaryContainer | 9.8 |

---

## 3. 层级结构（亮色）

```
窗口 surface #F8F9FC
├─ 侧栏（导航抽屉）……………… surface，不单独设色
├─ 顶栏 ……………………………………… surface，无底部分隔线
└─ 内容面板 …………………………… surfaceContainerLowest #FFFFFF，圆角 24，四周留 10px
    ├─ 对话流
    │   ├─ AI 气泡 ……………………… surfaceContainerLow，无描边无投影
    │   └─ 用户气泡 …………………… primaryContainer
    ├─ 建议芯片 / 输入框 ………… Lowest + outlineVariant 描边
    └─ 右侧辅助面板 ………………… surfaceContainerLow，左侧 1px 分隔线
        └─ 摘录块、文件行 …… Lowest
浮层（菜单 / 弹层 / 对话框 / Toast）…… 按第 5 节规则
```

规则：

- **内容面板**是控制台所有视图共用的容器，包括对话、工作台、项目、文件、待办、技能、日程、设置。
- 侧栏收起时，面板左侧也留 10px 边距。
- 面板里的卡片分两种：
  - **描边卡片**：Lowest 底 + outlineVariant 描边，用于项目卡、收件箱卡、技能卡等可点的列表项。
  - **填充卡片**：SurfaceLow 底、无描边，用于信息块、指引、摘录、代码。
- 不允许卡片套卡片超过两层；第二层只能是填充卡片。

---

## 4. 形状

沿用 M3E 形状体系，桌面端在规范值的基础上整体收一档。

| 档位 | 圆角 | 用在 |
|---|---|---|
| Full | 999 | 导航指示器、侧栏选中项、按钮、搜索框、图标按钮、徽标 |
| Extra-large | 28 | IM 输入框（单行胶囊）、对话框 |
| Large-increased | 24 | 内容面板 |
| Large | 18 | 气泡（贴近头像的一角为 6）、工作台输入框（多行，用 20） |
| Medium | 12–16 | 卡片、菜单、弹层 |
| Small | 10 | 建议芯片、筛选芯片 |
| Extra-small | 6–8 | 图标底块、代码行内块、单字徽标 |

---

## 5. 投影（Elevation）

| 级别 | 投影 | 用在 |
|---|---|---|
| 0 | 无 | 所有页面里固定不动的元素：面板、卡片、气泡、选中指示器、芯片、按钮 |
| 1 | `0 2 6 -2 rgba(26,28,33,.08)` | IM 输入框、工作台输入框 |
| 2 | `0 8 24 -8 rgba(26,28,33,.16)` | 菜单、下拉、模型选择、上下文选择、Hub 菜单 |
| 3 | `0 24 48 -16 rgba(26,28,33,.24)` + 遮罩 | 对话框、动态弹窗、Toast |

投影值统一放在 `theme` 里（`theme.Elev1/2/3`），组件里不再手写 `style.BoxShadow{...}`。

---

## 6. 字体

- 字体族不变：Inter + 系统中文字体；等宽字体用于代码和路径。
- 字重只用三档：

  | 字重 | 用在 |
  |---|---|
  | 400 | 正文 |
  | 500 | 标签：导航、按钮、芯片、表头 |
  | 600 | 强调：标题、选中项、正文加粗、数字指标 |

  **不再使用 700 及以上**，对应 M3E 的 emphasized 字体档。
- 字号保持现状，正文 13.5，行高 1.72。

---

## 7. 组件规范

### 7.1 导航与选中

- **顶部中央导航（对话 / 项目 / 文件 / 待办 / ⌄）**：
  - 轨道透明、无边框
  - 选中项用 secondaryContainer 底 + onSecondaryContainer 字，字重 600，圆角 Full
  - 未选中项用 onSurfaceVariant，字重 500
- **侧栏**：
  - 「主聊天」和会话项选中时用 secondaryContainer 胶囊（Full），未选中透明
  - 不再使用白色浮起卡片加投影
- **分段控件 / 筛选标签**（项目范围、待办筛选、文件团队 / 个人）：同上，选中用 secondaryContainer，轨道用 surfaceContainer
- **Tabs**（右侧抽屉、工作台面板）：选中项文字用 primary，下方 2px primary 指示条；未选中用 onSurfaceVariant
- **状态层**：
  - 悬停：surfaceContainerHigh，或者在有色底上叠 onSurface 8%
  - 按下：叠 onSurface 12%
  - 禁用：文字用 onSurface 38%，底用 onSurface 8%

### 7.2 按钮（四种，对应现有 4 个函数）

| 函数 | MD3 类型 | 样式 |
|---|---|---|
| `consolePrimaryBtn` | Filled | primary 底，onPrimary 字，圆角 Full |
| `consoleTintedBtn` | Tonal | secondaryContainer 底，onSecondaryContainer 字 |
| `consoleQuietBtn` | Outlined | 透明底，outlineVariant 描边，onSurfaceVariant 字 |
| `consoleGhostBtn` | Text | 透明底，primary 字，悬停时显示状态层 |

同一个区域最多放一个 Filled 按钮。

### 7.3 输入

- **IM 输入框**：
  - Lowest 底，outlineVariant 描边，圆角 28，投影 Elev1，高 46
  - 聚焦时描边换成 primary
- **工作台输入框**：同上，圆角 20（多行卡片形态）
- **搜索框**：surfaceContainer 底，无描边，圆角 Full
- **发送按钮**：可发送时用 primary 实心圆；不可发送时用 onSurface 8% 底 + 38% 图标

### 7.4 消息

- **IM AI 气泡**：surfaceContainerLow，圆角 18/18/18/6，无描边无投影，最大宽 600
- **IM 用户气泡**：primaryContainer + onPrimaryContainer，圆角 18/18/6/18
- **头像**：primary 圆形 + onPrimary 图标
- **工作台**（T3 形态）：AI 输出没有气泡；用户气泡用 surfaceContainer，圆角 20
- **建议芯片**：Lowest 底，outlineVariant 描边，圆角 10，onSurfaceVariant 字，字重 500

### 7.5 卡片、开关、徽标

- **卡片**：见第 3 节。`consoleCard` 默认是描边卡片，去掉投影。
- **开关**：
  - 开启：轨道 primary，圆点白色
  - 关闭：轨道 surfaceContainerHighest + outline 描边，圆点用 outline 色
  - 尺寸保持 36×20
- **单字徽标**（研 / 交 / 增 / 通）：
  - 底色用各自种子色的 Container，字用对应的 OnContainer
  - 保留右上角带白圈的状态点
  - 去掉投影
- **引用编号、计数徽标**：primaryContainer + onPrimaryContainer，圆形

### 7.6 浮层

| 类型 | 样式 |
|---|---|
| 菜单 / 下拉 / Popover | surfaceContainer 底，圆角 16，Elev2，菜单项悬停用 surfaceContainerHigh |
| 对话框 / 动态弹窗 | surfaceContainerLow 底，圆角 28，Elev3，遮罩 `rgba(26,28,33,.32)`；里面的内容卡片用 Lowest |
| Toast | 深色反相（InvBg / InvFg），圆角 Full，Elev3 |

---

## 8. 实现约束（mygo）

- 所有颜色和投影都从 `theme` 读取，并在 `themeSig` 变化时重绘。新增的 token 要在 `SetSkin` 的三个分支里都赋值。
- 渐变：本版不需要（demo 里没有用渐变）。
- 分角圆角用 `style.Radius(tl, tr, br, bl)`；面板边距用 `style.Margin`。
- 改 `bindInput` 的 `onChange` 时，不要在里面整树 invalidate，也不要换掉兄弟节点的组件类型，否则会丢焦点（上一轮踩过的坑）。

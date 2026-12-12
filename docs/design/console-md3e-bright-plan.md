# 改动方案 · 控制台升级到 Quiet M3E Bright（第二步：色调分层）

> 依据：[console-md3e-bright-guideline.md](./console-md3e-bright-guideline.md)
> 视觉目标：[md3e-bright-demo.html](../md3e-bright-demo.html) →「第二步 · 色调分层」
> 代码基线：`main @ 4886783`。下文行号以该提交为准，实施时以函数名和 Key 定位。
> 状态：**待实施**（下一轮开工）

---

## 0. 范围

**改的部分**

- **主题层**（`app/internal/theme`）：新增 MD3 角色 token，换 Slate 色板，加投影 token。
- **控制台**（`app/internal/shell/console*.go`）：
  - 窗口结构改成「surface 底 + 白色内容面板」
  - 侧栏、顶栏、对话、工作台、业务视图、浮层统一按准则调整
- **测试**：同步更新 `console_*_test.go` 里受文案、结构影响的断言。

**不改的部分**

- 种子色体系（7 个 Seed 只调 Slate）
- 动效
- 交互逻辑和数据
- 暗色、毛玻璃皮肤的整体观感（只补 token 值）

**连带影响**：轻浮窗（`panel.go`）也读 `theme.Paper*` 和 Slate，会随之变色。本轮只做截图核对、修明显问题，不重做结构。

---

## 1. 开工前

```bash
git tag console-quiet-m3e-paper 4886783   # 回退点
git switch -c feat/md3e-bright
```

---

## 2. 分阶段实施

### P1 主题 token（`theme.go` / `seeds.go`）

1. **`theme.go` 新增变量**，在 `SetSkin` 的三个分支里都要赋值，取值见准则 §2：

   ```go
   Surface, SurfaceLowest, SurfaceLow, SurfaceContainer, SurfaceHigh, SurfaceHighest style.Color
   Outline, SecContainer, OnSecContainer                                         style.Color
   Elev1, Elev2, Elev3                                                           style.BoxShadow
   ```

2. **旧 token 改成别名**。这样 190 多处 `Paper2` 不用一次性全改，整体观感也只是平滑变亮。

   | 旧 token | 改为 |
   |---|---|
   | `Paper` | `Surface` |
   | `Elevated`、`White` | `SurfaceLowest` |
   | `Paper2` | `SurfaceContainer` |
   | `Paper3` | `SurfaceHigh` |
   | `Line` | `#E2E4EA` |

3. **SkinPaper 分支的文字色**：

   | token | 新值 |
   |---|---|
   | `Ink` | `#1A1C21` |
   | `Ink2` | `#44474F` |
   | `Ink3` | `#6B6E77` |
   | `Blue` | `#335CBD` |

4. **`buildThemeLocked`**：`SurfacePressed` 的暖色 `#E0D8CA` 改为 `SurfaceHighest`。`AccentHover` 和 `AccentPressed` 改为 primary 的加深色，建议 `#2B4FA6` / `#24438E`。

5. **`seeds.go` 里 `lightSeed(SeedSlate)` 换值**：

   | 字段 | 新值 |
   |---|---|
   | Primary | `#335CBD` |
   | Container | `#DAE2FF` |
   | OnContainer | `#1E3F8E` |
   | Wash | `RGBA(51,92,189,.085)` |
   | Spark | `RGBA(51,92,189,.22)` |

   暗色的 Slate 不动。

**验收**：编译通过，测试全部通过。这一步只改了 token，截图的观感应该接近 demo 的「第一步」。

### P2 窗口结构：内容面板（`console.go`）

| 位置 | 改动 |
|---|---|
| 根布局 `console-root-wrap` / `console-root` / `console-stage`（约 L476–493） | 背景用 `theme.Surface` |
| `console-body`（约 L500） | 变成**内容面板**：`Background(SurfaceLowest)`、`Radius(24)`、`Overflow(Clip)`；边距在侧栏展开时 `Margin(0,10,10,0)`，收起时 `Margin(0,10,10,10)` |
| `consoleTopBar` → `c-topbar`（约 L580） | 去掉底部分隔线，背景透明；Hub 菜单的 `ZIndex` 要高于面板 |
| `consoleSubrail`（约 L937–981） | 删除写死的 `subrailBg = #F3F4F6`，改用 `theme.Surface`；去掉右侧分隔线 |
| `console.go` 约 L2368 | 删除写死的 `cardSoftBg = #FAFBFD`，改用 `theme.SurfaceLow` |

**验收**：七个视图都在白色圆角面板里；面板四周和窗口之间的缝隙是 `#F8F9FC`；侧栏收起和展开时边距都对。

### P3 侧栏与顶部导航（`console.go`）

- **`c-sr-search`（L987）**：底色 SurfaceContainer，去描边，圆角 Full。
- **`c-sr-main`（L1031）及会话行**：
  - 选中：SecContainer 底 + OnSecContainer 字，字重 600，圆角 Full，无投影
  - 未选中：透明
  - 「主聊天」图标去掉底块，直接用 OnSecContainer 色
- **工作台分组的图标底块**：用 primaryContainer。
- **`c-center-nav`（L637）**：
  - 轨道透明、无边框
  - 选中项：SecContainer 底 + OnSecContainer 字，字重 600
  - 未选中项：Ink2，字重 500
  - 圆角 Full，去掉选中投影
- **右侧动作区**：`c-feed-btn` 和各图标按钮改为圆角 Full，悬停用 SurfaceHigh。

### P4 IM 对话（`consoleChatView`，L1330 起）

| 元素 | 改动 |
|---|---|
| 用户气泡（约 L1781） | `Radius(18,18,6,18)`，底色 Slate `Container`，文字 `OnContainer` |
| AI 气泡（约 L1816） | `Radius(18,18,18,6)`，底色 `SurfaceLow`，**删除 BorderWidth 和 Shadow** |
| 头像 | Slate `Primary` |
| `c-chat-sugs`（L1470）建议芯片 | Lowest 底 + `Outline` 描边，`Radius(10)`，字重 500，文字 Ink2 |
| `c-comp-box`（L1500）输入框 | `Radius(28)`、描边 `Outline`、投影 `Elev1`；聚焦时描边换 primary（用 `OnFocus` 切换状态，**不要在 onChange 里整树 invalidate**） |
| 发送按钮 `c-send` | 禁用态改为 `RGBA(26,28,33,.08)` 底 + `.38` 图标 |
| 时间分隔、悬停操作条 | 颜色改用 Ink3 |

**右侧抽屉 `consoleRightDrawer`（L2273）**

- `c-rdrawer`：底色 SurfaceLow，左侧 1px `Line` 分隔，**位于面板内部**。
- Tabs `c-rd-tab-*`（L2294）：选中项 primary 字 + 底部 2px primary 指示条。
- 引用编号：primaryContainer 圆形。
- 摘录块：Lowest 底、无描边。文件行和团队行同理。

### P5 工作台（`console_workbench.go`）

- **工作台根**：继承面板，不再自己铺 Paper 背景。
- **`consoleWbTimeline`（L1076）**：
  - 用户气泡用 SurfaceContainer，圆角 20
  - 代码块、展开的思考区用 SurfaceLow
  - Worklog 行悬停用 SurfaceHigh
- **`consoleWbComposer`（L1513）**：Lowest 底 + `Outline` 描边，圆角 20，投影 `Elev1`。
- **`consoleWbModelPopover`（L1644）和 `consoleWbContextPicker`（L1811）**：
  - 底色 SurfaceContainer，圆角 16，投影 `Elev2`
  - 右栏 `wb-mp-right`（L1710）的背景从 `theme.Paper` 改为透明
- **`consoleWbRightPanel`（L2245）**：
  - 底色 SurfaceLow，左侧分隔线
  - Tabs `wbr-tab-*` 用 primary 指示条样式
  - Diff 和文件预览区用 Lowest
- **`consoleWbTurnMinimap`（L719）**：刻度用 `Outline`，当前轮用 primary。
- **`consoleWbDetailsCard`、`consoleWbRewindModal`、`consoleWbScriptModal`**：按浮层规则调整。

### P6 业务视图与通用组件（`console_views.go`）

**通用组件（L353–495）**

- `consoleCard`：改为描边卡片，Lowest 底 + `Outline` 描边，**去掉投影**。另加 `consoleFilledCard`，SurfaceLow 底、无描边。
- 四个按钮函数按准则 §7.2 改：Filled / Tonal / Outlined / Text，统一圆角 Full。
- `consoleToggleSwitch`：
  - 开启：primary 轨道
  - 关闭：SurfaceHighest 轨道 + `Outline` 描边，圆点用 Ink3
- `consoleMonogramGlyph`：去掉投影，保留带白圈的状态点。

**各视图**（把卡片和信息块逐个归到描边或填充两类）

- 项目 `consoleProjectsView`（L495）：
  - 范围筛选选中用 SecContainer
  - 项目卡用描边卡片
  - 空状态用填充卡片
- 文件 `consoleFilesView`（L1630）：
  - 左侧目录选中用 SecContainer 胶囊
  - 「工作区文件索引」信息块和指引框用填充卡片
  - 文件列表用描边卡片
- 待办 `consoleInboxView`（L2093）：
  - 收件箱卡用描边卡片
  - 「确认处理」用 Tonal 按钮
  - 个人待办清单里的条目底色用 SurfaceLow
- 技能 `consoleSkillsView`（L2934）、日程 `consoleCalendarView`（L2713）：卡片用描边卡片。
- 设置 `consoleSettingsView`（L3296）：
  - 左侧导航选中用 SecContainer 胶囊，去掉竖分隔线
  - 右侧各分组用描边卡片
  - 槽位注册表的行用 SurfaceLow

**全局清理**

- **字重**：`FontWeight(7xx)` 和 `FontWeight(800)` 统一改为 600。约 100 处：console 22、views 53、workbench 13、panel 12。
- **投影**：34 处手写 `BoxShadow{}` 逐个判断，页面里固定不动的元素删掉，浮层改用 `theme.Elev2` / `Elev3`。
- **写死的色值**：`grep 'style.Hex("#' console*.go` 的结果应该只剩红绿灯。

### P7 浮层（`console.go`）

- **Hub 菜单** `consoleHubPopover`（L852，`c-hub-pop`）：SurfaceContainer 底，圆角 16，`Elev2`；菜单项悬停用 SurfaceHigh。
- **动态弹窗** `consoleFeedModal`（L2725）：
  - `c-feed-card` 底色 SurfaceLow，圆角 28，`Elev3`
  - 帖子卡片用 Lowest
  - 遮罩 `c-feed-scrim` 用 `rgba(26,28,33,.32)`
- **新建工作台、审批确认弹窗**：同对话框规则。
- **Toast** `c-toast-pill`（L3097）：保持深色反相，圆角 Full。

### P8 测试、构建、验收

```bash
cd app && go vet ./... && go test ./... -count=1
cd .. && ./scripts/build-macos.sh --install
```

- 测试断言主要查文案、Key、交互，颜色改动一般不影响；结构变化（面板包裹、选中态）要看 `console_chat_test` 和 `console_workbench_test`。
- 用 `agent-desktop` 实机截图存到 `scratch/md3e_bright/`，共 12 张：
  1. IM 对话
  2. IM + 右侧抽屉
  3. 动态弹窗
  4. 工作台
  5. 工作台弹层
  6. 工作台右栏
  7. 项目
  8. 文件
  9. 待办
  10. Hub 菜单
  11. 技能
  12. 设置
  13. （另加）轻浮窗，作为连带影响核对
- 开一个只读子代理做零讨好审查，对照 demo 第二步和准则逐条找差异；改完再截一次图。

---

## 3. 验收清单

- [ ] 窗口底色 `#F8F9FC`，所有视图都在白色圆角 24 面板里，面板四周留 10px。
- [ ] 侧栏和顶栏没有单独的灰色，也没有分隔线。
- [ ] 顶部导航、侧栏、分段控件、设置导航的选中态都是 secondaryContainer 胶囊，全局没有白色浮起加投影的选中态。
- [ ] AI 气泡只有填充（SurfaceLow），没有描边和投影；用户气泡是 primaryContainer。
- [ ] 页面里固定不动的元素都没有投影；只有输入框（Elev1）、菜单（Elev2）、对话框和 Toast（Elev3）有。
- [ ] 全局没有 700 及以上的字重。
- [ ] `console*.go` 里除了红绿灯，没有写死的十六进制色值。
- [ ] 主色 `#335CBD` 只出现在：发送、主按钮、链接、未读点、头像、开关开启、Tab 指示条、Minimap 当前轮。
- [ ] 三级文字（Ink3）在 SurfaceLow 上的对比度 ≥ 4.5。
- [ ] 暗色和毛玻璃皮肤能正常切换，没有不可读的地方（不要求美观）。
- [ ] 轻浮窗没有明显的颜色问题。
- [ ] `go vet` 和测试全部通过，`/Applications/Agent Lite.app` 已更新并能正常启动。

---

## 4. 风险与对策

| 风险 | 对策 |
|---|---|
| `Paper2` 有 190 多处引用、语义混杂（轨道、悬停、底块） | 先做别名，整体平滑变亮；只在准则点名的位置改用新 token，别的地方不动 |
| SurfaceHigh 作悬停色时，和 SurfaceContainer 差别变小 | 悬停改用「叠 onSurface 8%」的 RGBA，在任何底色上都看得出来 |
| 白色面板上再放白色卡片，层次消失 | 一律用描边卡片或填充卡片区分，不靠投影 |
| 加了面板外层后，弹层被 `Overflow(Clip)` 裁掉 | 弹层挂在 `console-root-wrap` 或顶栏层级，不放进面板 |
| 轻浮窗跟着变色 | P8 单独截图核对；有问题只在 `panel.go` 局部覆盖 |

## 5. 回退

```bash
git switch main          # 分支开发，main 不受影响
# 或者已经合并后
git revert <merge-commit>  /  git reset --hard console-quiet-m3e-paper
```

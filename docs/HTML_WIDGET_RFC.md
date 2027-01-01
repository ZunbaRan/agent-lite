# RFC · Agent Lite 在聊天正文中呈现 HTML Widget（修订定稿版）

**状态**　已评审定稿，进入双端 M0 可行性验证与 M1 闭环落地。基于 `feat/html-widget-m0`（融合 `main` 与 `feat/windows-support` 双端基线）及 MyGo `v1.0.0-beta.2`。

**核心决议**
1. **双端同步铁律**：所有里程碑（含 M0 原型探针）必须在 **macOS（`WKWebView`）与 Windows 11（`WebView2` DirectComposition）** 双真机同步验收通过，不再将 Windows 延期至 M3。
2. **零新增产品概念与清晰界面分级**：不引入任何新的命名视图或导航入口；仅在宽度充裕的 **Workbench**（内宽 760 DIP）与 **Board 对话**（气泡 480–600 DIP，回复定稿后）内联挂载活视图；**Panel 悬浮小窗**（气泡可用内宽约 316 DIP）、Lite 胶囊、项目主控对话、撕裂会话小卡、侧边子任务统一走共用原生摘要卡 +「打开」入口。
3. **整轮（Turn）归属 + 模型语义别名定位**：以整轮回复（而非单条 `message`）为单位配对交付与 ```` ```al-widget ```` 顶层围栏；用模型自选语义别名 `id`（缺省自动分配 `widget-1`）替代服务端随机 `slot`，在 `TurnDone` 时对未引用交付执行轮末单次兜底。
4. **零网络拉取通道 + 原生输入框二次确认**：废除内联 HTTP `POST` 回传，改用宿主 `mygo.EvalAs` 长挂 Promise 拉取尺寸、状态与追问事件，内联页面锁死 `connect-src 'none'`。点击追问仅将问题安全填入/追加至当前活跃会话的底部原生输入框并挂载可移除筛选胶囊（2 次点击完成闭环，绝不自动发送、绝不切会话、绝不覆盖已有草稿）。
5. **状态分区与单写入者交接**：保留 `{modelContent, privateContent}`（合计 ≤ 16 KiB）分区契约，采用宿主签发 `(epoch, seq)` 代次序号控制内联态与右侧展开态（独立 `WebView`）之间的无损交接。

---

## 1. 用户应该获得什么

用户问「哪个渠道导致本季度退款上升？如果排除促销周，结论还成立吗？」。回答先给一句判断，紧接一张按渠道拆分的对比图。用户直接点击图中某个渠道柱子或切换「排除促销周」，图表与第二张联动拆解图在本地即时更新。图与图之间仍然是原生 Markdown 正文，可自由穿插解释。

用户点击图内「按当前筛选追问」，底部原生输入框填入或追加可编辑的问题，并在输入框上方挂出可随时移除的当前筛选胶囊。用户确认按回车或点击发送后，模型才收到问题与 `modelContent` 筛选数据。点击右上角「展开」进入右侧大视图、关闭返回、切换会话或重启应用再回来，已保存的筛选状态保持不变。用户在内联图上滑动触控板或鼠标滚轮时，整条对话顺滑滚动，不被网页截留。

| 场景 | 默认路由选择 | 理由 |
|---|---|---|
| 简短 KPI、列表、4 列以内标准对比 | 支持该工具的会话用原生 `show_card` | 固定原生组件零进程开销 |
| 公式推导、单组参数滑块实验、几何与函数曲线 | 原生 Readex（```` ```readex ````） | 纯 Go 120Hz 边流式生成边交互，原生参数回环 |
| **跨图点击下钻、自定义图解、自由可操作 UI 草图** | **内联 HTML Widget（`send_widget` `display:"inline"`）** | 模型按问题自由组合 DOM/SVG/Canvas 布局与联动行为 |
| 需持久录入业务记录、多页正式文档编辑或导出交付物 | 文件导出、Artifacts Studio 或 Artifacts Builder | 独立持久化数据库、协同审阅与文件生命周期 |

### 界面承载矩阵（D1 定稿）

| 宿主界面 | 可用宽度与特征 | 呈现策略 |
|---|---|---|
| **Workbench 主对话** | 正文列最大内宽 `760 DIP` | 流式阶段显示等高原生骨架；流式定稿后内联挂载活 `WebView` |
| **Board 对话（Muse / Bot）** | 气泡宽 `480–600 DIP`（`m.done` 后可见） | 回复完成后内联挂载活 `WebView` |
| **Panel 悬浮聊天小窗** | 气泡可用内宽约 `316 DIP` | 共用紧凑原生摘要卡 + 点击在右侧预览打开 |
| **Lite 胶囊 / 项目主控对话 / 撕裂会话卡 / 侧边子任务** | 窄视口或独立投影视图 | 统一通过 `messageForSurface` 渲染同一张原生摘要卡，绝不裸露 `al-widget` 代码围栏 |

---

## 2. 现状核查与前置修复

| 模块 | 现网核实行为 | 本方案改动 |
|---|---|---|
| [widget_vision_tools.go](../app/internal/mcpserver/widget_vision_tools.go) | 提交 ≤ 512 KiB HTML，创建 Artifact、记录交付并无条件打开右侧 Preview | 增加可选 `id` 与 `display`（`"preview"` 默认 / `"inline"`）；内联被宿主接受时跳过自动打开右侧 Preview |
| [model.go](../app/internal/artifact/model.go) 与 [filewrites.go](../app/internal/artifact/filewrites.go) | `DeliveryRecord` 固定不可变版本，分叉时重生 `DeliveryID` | 增加 `WidgetMeta{Version, Alias, Display}` 随交付持久化与分叉复制；内联交付按 `DeliveryID` 去重 |
| [console_workbench.go](../app/internal/shell/console_workbench.go) 与 [artifact_media.go](../app/internal/shell/artifact_media.go) | 工具调用前后拆分为多条 `provisional` + 最终 `message`，先画正文再画附件卡 | 引入 **Turn 级布局解析器**，跨同轮消息配对交付与顶层围栏，消除尾部重复卡片 |
| [wb_stream_reveal.go](../app/internal/shell/wb_stream_reveal.go) | 流式阶段使用 `markdown.Stream`，定稿后切换为 `markdown.View` | 流式期画原生骨架，定稿后挂载；`WebView` 存于外部注册表，跨越重绘与主题切换不重载 |
| [server.go](../app/internal/artifact/preview/server.go) 与 [context_bridge.go](../app/internal/shell/context_bridge.go) | 存量 `widgetCSP` 在 `sandbox` 不透明源下触发 WebKit `connect-src 'self'` 拦截；旧追问处理器直接自动发送 | 已移除测试后门、收紧仅可信 `send_widget` 启用桥接、改为只填原生草稿不自动发送；内联统一走 `mygo.EvalAs` 零网络拉取 |

---

## 3. 消息协议与整轮（Turn）定位（D2 定稿）

### 3.1 向后兼容的工具契约

扩展现有 `send_widget`：
- `title`（必填）：组件标题，用于原生摘要卡、无障碍标签、展开栏与复制投影。
- `html`（必填）：自包含离线 HTML/CSS/JS/SVG（UTF-8，≤ 512 KiB，禁止外链 CDN 与 `100vh`/`100dvh` 视口高度单位）。
- `caption`（可选）：一句话说明。
- `id`（可选）：模型自选语义定位别名，匹配 `^[a-z0-9][a-z0-9-]{0,31}$`（同轮重名明确报错；缺省由宿主自动分配 `widget-1`、`widget-2`）。
- `display`（可选）：缺省或 `"preview"` 完全沿用旧路径；`"inline"` 请求行间内联挂载；未知值明确报错。

模型在最终回答正文中需要放置图表的位置写入顶层 `al-widget` 围栏：

````markdown
退款增加主要集中在渠道 A 的促销周。

```al-widget
refund-by-channel
```

点击上方任一渠道柱子，或排除促销周后观察下方费率构成：

```al-widget
refund-rate-breakdown
```
````

**别名只决定排版位置，不授予任何权限。** HTML 字节、本地路径、网络 URL 与令牌均不进入正文。只有宿主确认属于当前会话、当前轮次（Turn）且 `Role != "user"` 的可信内联交付才能挂载。

### 3.2 整轮解析、回放与复制边界

1. **整轮（Turn）配对**：以两条用户消息之间的整轮助手消息及本轮关联的全部内联交付为输入，统一计算每份交付的唯一挂载点。中途 `provisional` 消息中的围栏在流式期仅作占位，重启后即使 `provisional` 文本被折叠，未匹配围栏的交付仍由轮末兜底稳定呈现，零丢失。
2. **顶层围栏校验**：通过 `markdown/parser` AST 校验 `CodeBlock` 父节点，仅顶层闭合 `al-widget` 块生效；引用块（blockquote）、列表嵌套或用户消息中的伪造围栏一律保持惰性提示。同别名首个合法引用挂载组件，重复引用仅渲染轻量定位提示。
3. **重放与分支隔离**：通过 `VisibleDelivery(sessionID, deliveryID, assetID)` 读取交付绑定的固定 `RevisionID`，历史回放绝不静默漂移至新版本。`ForkDeliveries` 复制 `WidgetMeta`（保留 `Alias` 与 `Display`），新分支从组件默认初始态启动，不继承原会话 `widget_states`。回退（Rewind）或隐藏交付时立即销毁对应活跃实例并清除快照。
4. **复制、引用与导出清洗**：提供统一 `sanitizeWidgetFences(text, turnDeliveries)` 投影，在「复制回复」按钮、追问引用与会话导出中将合法围栏替换为 `[图表：<标题>]`。MyGo `ui/markdown/copy.go` 跨块自由拖选目前直接切片原始源码，首版如实列为框架已知限制。

---

## 4. 交互运行时、状态分区与零网络隔离（D3 定稿）

### 4.1 最小页面运行时（宿主注入）

| 能力 | 页面侧 API | 宿主侧保证 |
|---|---|---|
| 读取初始状态 | 同步读取冻结快照 `window.widgetState`（无快照时为 `null`） | 注入前做 `<`/`>`/`&`/U+2028/U+2029 安全 JSON 转义，杜绝脚本闭合注入 |
| 保存交互状态 | `window.setWidgetState({ modelContent, privateContent })` | 结构化 JSON，深度 ≤ 16，合计 ≤ 16 KiB，按 `(epoch, seq)` 单调递增合并落盘 |
| 提议追问 | `await window.sendPrompt(text)`（强制校验 `navigator.userActivation.isActive`） | 仅限当前活跃会话，1.2 s 节流，剥离保留标签，填入/追加底部原生输入框并挂出可移除 `modelContent` 胶囊 |
| 尺寸与就绪上报 | 宿主包裹根节点 `#__al_widget_root` 的 `ResizeObserver` + 首帧 `ready` | 按 `requestAnimationFrame` 合并，忽略 `< 2 DIP` 抖动，识别宿主改高棘轮并锁高 |

### 4.2 零网络拉取通道与单写入者展开交接

- **彻底封禁网络（`connect-src 'none'`）**：内联组件使用 `Untrusted: true` + `mygo.NewEphemeralSession()` + `connect-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:`。所有页面事件存入内存队列，由宿主通过 `mygo.EvalAs` 长挂 Promise 零轮询拉取。回环 HTTP URL 仅用于首屏加载一次文档，彻底消除 `Origin: null` 预检、跨组件限流串扰以及 **10 分钟令牌过期导致重载丢状态**。
- **跨视图单写入者 `(epoch, seq)` 交接**：内联视图设 `ScrollToContainer: true`（高度上限 `640 DIP`，`overflow: hidden`），右侧展开视图设 `ScrollToContainer: false`（允许内部滚动与完整缩放）。点击「展开」时：
  1. 冻结内联输入并拉取最新状态快照（300 ms 超时回退最近已确认快照）；
  2. 宿主分配 `epoch + 1`，在右侧预览面板挂载展开实例并注入快照；
  3. 展开实例上报 `ready` 后切换写入所有权至 `epoch + 1`，内联实例转为静态快照挂起；若展开加载失败则销毁展开实例并恢复内联活跃态；
  4. 关闭展开视图时反向执行同一交接。SQLite `widget_states` 表拒绝任何旧 `(epoch, seq)` 的迟到写入。

---

## 5. 原生滚动、双端差异防护与全局实例池（D4 定稿）

1. **零轮询视口追踪**：通过 `ui.Watch` 订阅聊天列表 `ScrollState.Y()`、`ScrollState.MaxY()`、滚动容器尺寸与占位框尺寸。设置 `0.5×` 视口预取区，滚动停稳 `120 ms` 后再执行冷挂载；快速划过零创建开销。
2. **滚动列表渐变遮罩兼容**：MyGo `v1.0.0-beta.2` 的单层线性渐变 `ui.Mask` 下发直接 `OpPushClip` 渐变裁剪而非离屏组，`OpHole` 按遮罩 alpha 擦除前景背景色；M0 第 1 号探针在 macOS Metal 与 Windows DirectComposition 双端实拍验收顶底边缘过渡。
3. **高度棘轮死循环防护**：宿主强制注入 `html, body { height: auto !important; min-height: 0 !important; margin: 0; overflow: hidden }`，包裹 `#__al_widget_root` 测量 `getBoundingClientRect().height`（可正常增高与回缩）。对每次高度变化归因：若连续 **3 次**高度增长仅发生在宿主调整 `WebView` 高度之后而期间无用户输入与业务 DOM 变更（如子节点含 `100vh`），立即锁定高度并提示「展开查看完整视图」。上方离屏组件高度变化时同步补偿 `ScrollState`，保证首行可见阅读锚点漂移 `≤ 1 DIP`。
4. **Windows 11 `WebView2` 三项专属防护**：
   - **`SurfaceRenew` 空闲预热**：Windows 窗口首次调用 `NewWebView` 会触发 `SurfaceRenew` 重建交换链；必须在收到本窗口首个内联交付且滚动静止时提前预热，严禁在滚动途中首次触发。
   - **异步控制器原生盖板**：`ICoreWebView2CompositionController` 异步创建完成且页面上报首帧 `ready` 前，在 `ui.WebView` 上方覆盖不透明原生骨架盖板，杜绝挖洞黑闪。
   - **高速滑动快照兜底**：实测 Windows DirectComposition 独立提交与原生表面帧同步；若高速惯性滚动出现边框错位，滚动速率超阈值期间自动盖上内存缓存的 PNG 快照，停稳立即揭开。
5. **全应用 `WebView` 预算与彻底销毁**：全局统计 Studio、Builder、Strict Office、Preview 与模块已打开的 `WebView` 数量；内联可驱逐实例上限为 `min(3, max(1, 4 - 其他活跃WebView数))`，绝不驱逐当前聚焦或按住拖拽的实例。离屏超时（4 s）或被驱逐时可选缓存截图（内存 LRU ≤ 16 MiB），随后立即调用 `Destroy()` 彻底终止渲染进程，严守零空闲 CPU 消耗铁律。

---

## 6. 生成指南与双端验收门槛（D5 & 基准定稿）

### 6.1 零提示词膨胀与离线原语

- **系统提示词零增肥**：不在 `SYSTEM.md`、`SYSTEM_WORKBENCH.md`、`default_prompts.go`、`main.go`、`headless.go` 增加长段落，仅原位更新现有 `send_widget` 单行路由说明，并用单测校验五处一致性与字节上限。详细主题 CSS 变量、SVG 坐标轴/提示框写法与状态 API 放入按需读取的 `module:visualize` 技能指南（约 4 KB）。
- **不耦合重型框架**：内联组件由宿主注入 `< 20 KB` 的自适应深浅色 CSS 变量（`--al-bg`、`--al-card`、`--al-ink`、`--al-muted`、`--al-border`、`--al-primary`、`--al-series-1..6`、`.tabular-nums`）与标准按钮/开关样式，鼓励零依赖原生 HTML/SVG/Canvas；需要 React + Recharts + 数据库持久化的应用统一走 Artifacts Builder。

### 6.2 双端 M0 八项必过探针（macOS 120Hz + Windows 11 4K 真机）

| 序号 | 探针项 | 双端通过条件 |
|---|---|---|
| 1 | 渐变遮罩列表挖洞 | Workbench 滚动列表顶、中、底渐变区在深浅双主题下正常透出且圆角裁剪准确 |
| 2 | 首次挂载与预热 | Windows 空闲预热无滚动闪屏，异步控制器就绪前原生盖板零黑洞 |
| 3 | `ScrollToContainer` 滚动同步 | 指针悬停图上滚轮/触控板顺滑驱动外层对话滚动，无滚轮劫持与明显撕裂 |
| 4 | 零网络拉取通道 | `connect-src 'none'` 下 `ready`、尺寸、状态与追问均经 `mygo.EvalAs` 零网络送达 |
| 5 | 高度回缩与棘轮锁死 | `500 px → 150 px` 折叠误差 `≤ 2 DIP`；`100vh + 20px` 恶意样例 3 次内自动锁高 |
| 6 | 外部注册表保活 | 跨越流式定稿切换、深浅色切换与全量 `invalidate()` 仅触发 1 次页面加载 |
| 7 | 单写入者展开交接 | 内联操作后展开至右侧大视图再修改并关闭，`(epoch, seq)` 零丢状态、零旧写覆盖 |
| 8 | 50 图往返与空闲回收 | 50 图历史快速往返活跃实例 `≤ 3`，离屏回收后恶意定时器页面 CPU 回到空闲基线 |

### 6.3 端到端双图联动基准样本（合成退款下钻数据）

保留合成退款数据（各格为「退款单数 / 支付单数」），要求**图一支持点击渠道柱子下钻联动 + 排除促销周开关**（超越纯静态滑块 DSL 边界），**图二独立展示费率构成并支持带筛选状态追问**：

| 渠道 | 上季度常规 | 上季度促销 | 本季度常规 | 本季度促销 |
|---|---|---|---|---|
| A | 12 / 600 | 8 / 200 | 12 / 600 | 38 / 200 |
| B | 10 / 500 | 5 / 100 | 20 / 500 | 5 / 100 |

1. 默认渠道 A 季度退款增量 `+30` 单（常规 `+0`、促销 `+30`），渠道 B `+10` 单（常规 `+10`、促销 `+0`）。点击图一「渠道 A」柱子高亮下钻构成；开启图一「排除促销周」后，A 增量变为 `0`，B 仍为 `+10`，结论转向渠道 B。
2. 图二默认总退款率 `75 / 1400 ≈ 5.36%`；开启图二「排除促销周」后变为 `32 / 1100 ≈ 2.91%`。展开右侧大视图、返回、重启后两图状态均精确恢复。
3. 点击图二「按当前筛选追问」，底部原生输入框填入可编辑追问草稿并挂出可移除筛选胶囊（不自动发送）；分叉新会话从默认状态起步，原会话状态不受影响。

---

## 7. 开关与一键回滚

在设置中提供独立的 `InlineHTMLWidgets` 能力开关。关闭开关时：
- `send_widget` 停止接受 `display: "inline"` 并自动回退至原生摘要卡模式，不在提示词中暴露内联选项；
- 立即销毁所有活跃内联 `WebView` 实例并释放回环文档授权；
- 历史会话中已保存的 `al-widget` 消息无损回退为共用原生摘要卡（仍可点击在右侧安全预览打开，已落盘的 `widget_states` 保留不损坏）。

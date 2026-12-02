# Agent Lite V5 — Handoff（跨电脑 / 下一阶段开发交接文档）

> **更新日期**：2026-12-02  
> **适用对象**：换台电脑后接续开发的新 Session（人或 Agent）。先读本文件，再读 [ROADMAP_V5.md](./ROADMAP_V5.md)。  
> 历史 MVP 阶段交接记录仍保留在 [HANDOFF.md](./HANDOFF.md)。

---

## 1. 当前仓库进度总览（已完成并验证）

### 1.1 `app/` 原生客户端已完成升级（全部通过 `mygo vet` / `CGO_ENABLED=0 go test ./...` / `GOOS=windows go build ./...`）
- **交互与动效**：
  - Petals 右侧列表与 Lite Chat 采用双向 `Keyframes` 逐项错峰入场 + 2× 加速逆序退场，并接入 AppKit 全局点击监听（`macos.WatchOutsideClick`）实现点外部即收起；
  - 可折叠、可按住拖拽、默认贴右的 Dock 停靠点（持久化 `DockPos`）；
  - `By group` 升级为等大小斜阶叠放；`Stack` 拖出自动回正为 `0°`；卡片右下角支持真实像素级缩放（`Dragged()` 指针捕获）；
  - 新增原生零重绘位移 `macos.MoveWindow`（`setFrameOrigin:`）+ 单一 60fps 同步滑行循环，优化 `Tidy / Stack / By group` 切换流畅度；
  - Chat Panel 支持每轮对话后的 Cursor 风格动态建议（双语匹配 + `Tab` 补全）。
- **统一内存深度优化（Apple Silicon `vmmap` 实测）**：
  - `Panel` + `Chips` 合并为单一透明窗口；
  - 闲置/关闭的浮层窗口销毁 OS/GPU 表面，但完整保留 Go 内存态支持一键无损恢复；
  - 实测 `IOSurface` 从 `77.5 MB (41)` 降至 `23.0 MB (16)`（**-70.3%**），峰值 `Physical footprint` 从 `437.7 MB` 降至 `225.3 MB`（**-48.5%**），常驻约 `163 MB`。

### 1.2 V5 规划与交互原型已完成
- **正式 Roadmap**：[ROADMAP_V5.md](./ROADMAP_V5.md)（已按用户拍板定稿，分 Phase 0 → Phase 4）。
- **可离线预览的 V5 高保真交互原型**：[prototype/tags/v5-interactive-board-plugins/index.html](./prototype/tags/v5-interactive-board-plugins/index.html)
  - 含本地字体零外链依赖，已通过浏览器实机全量验收（零 console 报错）；
  - 本地预览命令：`python3 -m http.server 18956` 后打开 `http://localhost:18956/prototype/tags/v5-interactive-board-plugins/index.html`。

### 1.3 配套引擎 `pi-go` 已完工
- 独立仓库地址：**`https://github.com/ZunbaRan/pi-go.git`**
- 纯 Go、零 CGO 复刻 Pi 1.7.0 核心 Harness，提供 `pkg/sdk`（原生对接 `agent-lite/app/internal/agent` 的 `Backend` 接口）、`InMemoryMCPServers`（零 Socket 进程内直调）、DeepSeek Provider、MCP 三态暴露与 `wazero` QuickJS-WASI Codemode。

---

## 2. 换电脑后的快速环境搭建

在新电脑上将两个仓库克隆到**同级目录**（方便 Go `replace` 本地联调）：

```sh
git clone https://github.com/ZunbaRan/agent-lite.git
git clone https://github.com/ZunbaRan/pi-go.git
```

环境要求：
- **Go 1.27.3+**（`mygo v0.10.0` 要求）
- 验证构建门禁（每次改动必跑）：
  ```sh
  cd agent-lite/app
  go tool mygo vet .
  CGO_ENABLED=0 go test ./...
  GOOS=windows go build ./...
  ```
- 本地假数据快速跑桌面 Demo（无需 API Key）：
  ```sh
  AGENT_LITE_FAKE=1 AGENT_LITE_DEMO=cards AGENT_LITE_DATA=/tmp/agent-lite-demo go run .
  ```

---

## 3. 已拍板的产品与技术决策（直接执行，无需重复确认）

1. **视觉主题（3 套）**：
   - **Default**：当前 **Warm Paper**（“暖纸质 `#FBF8F3` + 高对比语义色块”极简温暖卡片风，`Pieces` 语言）；
   - **Optional**：**Dark Ink（暗黑墨纸）** 与 **Frosted Glass（轻玻璃拟态）**。
2. **MyGo 组件库策略（对齐 `mygo v0.10.0`）**：
   - 必选：MyGo 官方 `ui` + 动效，以及 **`github.com/oneo-me/onevra/source`**（唯一已对齐 `v0.10.0`，补齐 Markdown / 代码高亮 / Charts / Lucide 图标，用我们的三套主题 Token 统一覆写皮肤）；
   - 精选：按需抽取 `mygo-kubai-icons` 高频悬停微动效图标子集并适配 `v0.10.0`（切勿全量打进主二进制）；
   - 借鉴但不整包引入：`lobe-mygo`（Shared-Element 动效思路）、`CrychicUI`（微动效/可选轻音效思路）；
   - 明确不纳入：`smallnest/uix`、`MujicaUI`、`MintUI`。
3. **双形态 UI 空间交互边界（重点！）**：
   - **范式 A · 同源预设计大页拆拼（Blueprint Board）**：**绝不是把桌面上任意无关卡片强行拼一起**。只有创建之初就在蓝图中预先定义好大页网格及各槽位坐标（如 `ops-console` 的 12 列 × 3 行 4 槽位）的同源碎片，才带蓝图位置小地图与「拼回大页」按钮；拼回时桌面已有碎片按预设计槽位精确归位、未打开的同源槽位自动补全，合体为单 GPU 表面；无关卡片（`Todos`、`Notes`、`轻记账`）保持解耦不混入；大页内各槽位支持「单独拆出」。
   - **范式 B · 仿手机卡片 + PC 横向 Master-Detail 联动展开**：独立轻应用保持精致手机卡片宽度，点击列表项不替换当前页，而是向右（近右屏边向左）弹簧滑出关联详情卡，带连接锚点高亮与实时联动编辑。
4. **自建 App 演进重心**：
   - 后端采用按需启停的本地 **PocketBase** 子进程（空载 0 内存）；
   - **Phase 4 先把 L2 声明式自建 App 做扎实**（`manifest.json` + `skill.md` + `schema.pb.json` + `views.json` + 内置 `agent-lite-design` / `agent-lite-app-builder` Skill，零编译秒级出卡、风格 100% 统一），跑稳后再扩展 L3 全代码编译插件。

---

## 4. 开发纪律与 MyGo 避坑清单

- **红线（来自 `app/AGENTS.md`）**：
  - 全程保持 `CGO_ENABLED=0`，保证 macOS 与 Windows 直接交叉编译通过；
  - 绝不把剪贴板历史自动暴露给模型（仅用户主动点按触发）；
  - 绝不读写 `~/.pi`（宿主用户的个人 Pi 配置）。
- **已验证的 MyGo 实践坑点**：
  - 动画状态切换使用**单个双向 `Keyframes` key（`0 ↔ 1`）**，不要建单向退场 key 反复触发；
  - 需要越界追踪指针的交互（拖停靠点、卡片角落缩放）必须用 `g.Dragged()`（带指针捕获），不要用 `g.Pressed()`；
  - 多卡纯位移过渡优先走 `macos.MoveWindow`（`setFrameOrigin:`）单循环推进，避免 `Window.SetPosition` 触发每帧重绘；
  - 独立透明窗口的 `IOSurface` 显存按窗口数线性增长：非活跃浮层应销毁窗口壳并保留 Go 状态；同源大页拼合后应合并到单个容器窗口。

---

## 5. 下一步启动顺序（直接开始编码）

按 [ROADMAP_V5.md](./ROADMAP_V5.md) 顺次推进，建议下一个 Session 直接从 **Phase 0** 起步：

1. **Phase 0（优先落地，工作量小、收益最大）**：
   - 在 `app/go.mod` 引入同级 `../pi-go`（或远程 module），新增 `app/internal/agent/pigo` 实现 [agent.Backend](./app/internal/agent/agent.go)，通过 `InMemoryMCPServers` 直连本地 MCP 工具并加载外部 `mcp.json`；
   - 移除 Node.js `pi` 安装检测依赖，实测启动耗时与常驻内存。
2. **Phase 1**：
   - 升级 `app/internal/theme` 支持 `Warm Paper`（默认）/ `Dark Ink` / `Frosted Glass` 三皮肤切换；
   - 引入 `onevra` 升级 Markdown/代码高亮/图表，升级 `internal/card` 到 **Interactive UI v2**（支持静态交互卡与「撕出到桌面」），并内置 `agent-lite-design` Skill。
3. **Phase 2 → Phase 3 → Phase 4**：依次落地同源蓝图大页 + 仿手机横向展开、内置应用插件化重构、PocketBase + L2 声明式自建 App 闭环。

### 给新电脑 Session 的直接开场 Prompt

> 请先阅读 [HANDOFF_V5.md](./HANDOFF_V5.md) 和 [ROADMAP_V5.md](./ROADMAP_V5.md)，同级目录已有完工的 `../pi-go` 仓库。  
> 请直接开始执行 **Phase 0**：在 `app/internal/agent/pigo` 中接入 `pi-go/pkg/sdk`（使用 `InMemoryMCPServers` 进程内直调本地工具并支持外部 `mcp.json`），替换默认的 Node.js Pi RPC 子进程，确保 `go tool mygo vet .`、`CGO_ENABLED=0 go test ./...` 和 `GOOS=windows go build ./...` 全部通过。

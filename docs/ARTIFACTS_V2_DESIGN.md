# Alma Artifacts 深度逆向解析与 Agent Lite Artifacts v2 架构设计

> **研究方法**：基于 `morluto/rea` 方法论对本地 [alma-0.4.2754-mac-arm64.dmg](file:///Users/lu/Downloads/alma-0.4.2754-mac-arm64.dmg)（Go 原生客户端 + `alma-server` + 内置 Skills）进行架构与协议级分析；结合 Codex（`gpt-6.3-astra high`）对 [agent-lite/app](file:///Users/lu/Documents/data/local/agent-lite/app) 源码与 `mygo v1.0.0-beta.2` 能力的逐行审计及联合架构评审。  
> **原则**：只吸收产品理念、数据模型与工程边界，**零源码抄袭**，围绕 Agent Lite 纯 Go 单体、空间浮卡、120Hz 动效与跨端（macOS + Windows）特性原生构建。

---

## 一、最关键的底层发现：技术栈天然同源

分析 Alma 0.4.2754 后的第一个意外收获是：**Alma 桌面客户端本身并非 Electron，而是与 Agent Lite 使用完全相同 UI 框架的 Go 原生桌面应用**。

| 维度 | Alma 0.4.2754 | Agent Lite (当前) | 架构启示 |
|---|---|---|---|
| 客户端语言 & UI 框架 | Go 1.27 + `github.com/egoist/mygo` (`v0.7.4` fork) | Go 1.27 + `github.com/egoist/mygo` (`v1.0.0-beta.2`) | **Agent Lite 的 MyGo 版本甚至更新**，MyGo 原生编辑器、Diff 视图、Markdown 选区、WebView 均已就绪 |
| 后端形态 | 独立 Node/Bun 进程 (`alma-server/lib/server.mjs` + 多 Worker) | 进程内纯 Go (`pi-go` + 本地 MCP Server + SQLite) | Agent Lite 无需引入常驻 Node 服务，用纯 Go + 嵌入式静态前端资产即可实现同等甚至更轻量的体验 |
| 空间形态 | 单主窗 + 右侧 Artifact Sidebar（关闭侧栏时支持浮窗 PIP） | Console / Workbench / Lite + **原生桌面多浮卡 (`Surface`)** | Agent Lite 可将 Alma 的协作协议与**多成果桌面并排浮卡**融合，形成差异化优势 |

---

## 二、Alma 0.4.2754 Artifacts 体系核心理念拆解

通过分析 Alma 客户端模块图谱（`ap_*` / `artifacts_*` / `gw_*` / `hdc_*` / `dq_*`）、内置 Skills（`artifact-sidebar` / `send-file` / `presentations`）及后端协作协议，其 Artifacts 并非单一“右侧预览窗”，而是**四位一体的内容协作系统**：

```mermaid
flowchart LR
    Chat["对话流 Chat<br/>(零上下文图片/文件交付 + Artifact 卡片)"]
    Panel["Artifact Panel (ap_*)<br/>Preview ↔ Code ↔ Edit ↔ Outline<br/>HTML/React/SVG/Mermaid/Office/PDF"]
    Dock["Workspace Dock (artifacts_*)<br/>Files · Changes(Diff) · Commit<br/>Terminal · Preview(IAB/PIP)"]
    Lightbox["Lightbox & Annotate (gw_*)<br/>缩放画廊 + 编号矢量标注<br/>Annotate & Edit 闭环"]
    Collab["Versioned Artifact Protocol<br/>内容寻址版本 · Working/Settled<br/>锚定评论 · 批量 Review · unseen 游标"]

    Chat <--> Panel
    Chat <--> Lightbox
    Panel <--> Dock
    Panel <--> Collab
    Dock <--> Collab
    Lightbox -->|扁平化标注图 + 结构化指令| Chat
    Collab -->|原子批量 Review 注入| Chat
```

### 1. 双面合一的 Artifact 承载形态
- **Artifact Panel（内容级交付物视图）**：支持 `Preview ↔ Code ↔ Edit ↔ Outline` 无缝切换、缩放控制（`Zoom`）、本地 loopback 预览服务；当侧栏关闭且 Agent 主动打开预览（`openedByAgent`）时，自动以小画中画（PIP）浮现，点击展开。
- **Workspace Dock（工作区工程视图）**：集成 `Files`、`Changes (Diff)`、`Commit`、`Terminal`、`Preview`、`Tools`，并维护会话级 **AI 修改文件账本**（`/api/threads/:threadId/file-writes`），清楚区分“AI 这轮改了哪些文件”与“仓库全部未提交改动”，避免大文件卡死（`fileIsLarge` / `previewAnyway` / `truncatedNotice` 渐进保护）。

### 2. 纯 Go + 嵌入式轻量 Web 库的 Office / PDF 查看理念（零 LibreOffice 强依赖）
Alma 并没有把沉重的 LibreOffice 或 Electron 塞进安装包，而是采用**“按格式选最轻渲染层”**的混合策略：

| 文件格式 | Alma 的渲染方案 | 核心思路 |
|---|---|---|
| **DOCX** | `//go:embed assets/mammoth.browser.min.js` → 隔离 WKWebView 语义 HTML 预览（配 `word/document.xml` 兜底） | 放弃追求 Word 像素级克隆，换取零外部依赖、秒开、可选中文字与评论 |
| **PDF** | `//go:embed assets/pdf.min.mjs + pdf.worker.min.mjs` → WKWebView 分页预览 + 页码持久化 | 跨平台统一缩放/分页/文本层/选区能力 |
| **XLSX / XLS / CSV** | **纯 Go 原生解析**（`xl/sharedStrings.xml` / `workbook.xml` + `.xls` CFB/BIFF）→ MyGo 原生表格渲染 | 表格高频查看极快、内存可控，无需拉起 WebView |
| **PPTX** | **双层策略**：纯 Go 解析 `ppt/slides/slide*.xml` 秒开文本/结构预览 + 可选后端高保真渲染管线（`presentationRenderer.worker.js`） | 普通场景秒开大纲与页面内容；深度 PPT 生产场景配合独立视觉质检 |
| **Mermaid / HTML / SVG** | `//go:embed assets/mermaid.min.js` + KaTeX + DOMPurify → 隔离预览 | 离线可用，Mermaid 还支持栅格化后直接进入 **Annotate & Edit** |
| **Code / Diff** | MyGo 原生 `ui/editor`（语法高亮、行号、选行、`DiffLayout`） | 保持 120Hz 原生流畅编辑与行级选区 |

### 3. 对话流图片预览：**零上下文成本交付 + Lightbox + Annotate & Edit**
- **零上下文成本交付（Zero-Context-Cost Delivery）**：Alma 在 `send-file` 技能中确立了一条极聪明的工程铁律——给用户看图走专用通道（`alma send photo / file`），**绝不为了“展示给用户”而用 `Read` 把图片 Base64 塞进 LLM 上下文**（每张图会永久占用 1–2k tokens）。只有模型自己需要视觉理解时才读取图片。
- **原生 Lightbox + 画廊**：点击对话流或成果中的图片，弹出带缩放（Zoom）、拖拽平移（Pan）与多图切换的画廊预览。
- **Annotate & Edit（点图批注驱动 AI 改图/改图谱）**：
  - 不仅适用于普通图片/截图，还适用于 **Mermaid 流程图**（`"Annotate & Edit — mark the diagram and let AI rewrite it"`）。
  - 用户使用工具栏（矩形 / 椭圆 / 箭头 / 画笔 / 选择 / 撤销重做）在图上画带编号 ①②③ 的标记，为每个编号写局部修改说明，再补一条全局说明 → 点击应用时将矢量标注扁平化合成标注图，连同结构化修改指令直接发回对话让 AI 精准修订。

### 4. 版本化 Artifact Comments & PR 式批量 Review 协议
这是 Alma 最具产品护城河的设计（从其 Agent-API 22 个 Artifact 端点中提炼）：
- **不可变版本链 + 生命周期**：每个 Artifact 拥有独立 ID、递增版本号（`currentVersion`）、`changedPaths`、以及 `Working` ↔ `Settled` 状态（可 `settle` / `unsettle`）。
- **结构化多模态锚点**：每条评论绑定 `(version, path, anchor: {type, data}, place: {page, hash})`，并支持回复线程（`replyTo`）、最多 4 张配图（`comment-images`）、以及根节点级 `resolve` / `reopen`。
- **PR 式批量 Review（Atomic Batch Review）**：用户不必每留一条评论就触发一次 AI 回复，而是先攒 1–50 条跨位置/跨文件批注，加一段总评，通过 `idempotencyKey` **一次性原子提交给 Agent**，让 Agent 全局统筹修改。
- **Unseen 已读游标 + 并发保护**：Agent 读取评论默认只拉 `view: "unseen"`，避免反复吞入已解决的历史噪音；且对并发修改返回 `UNSEEN_CHANGES` 保护，防止基于过时版本盲改。

---

## 三、Agent Lite 现状审计：已有的强底座 vs 核心缺口

结合 Codex 对 [agent-lite/app](file:///Users/lu/Documents/data/local/agent-lite/app) 的源码核查，当前最大的惊喜是 **MyGo `v1.0.0-beta.2` 已经内置了大量尚未启用的原生能力**，而缺口集中在**统一内容模型与媒体数据链路**：

### 已可直接复用的强底座
1. **MyGo 原生编辑与批注原语（已在 `go.mod` 中，尚未接入 App）**：
   - `mygo/ui/editor`：原生代码编辑器（语法高亮、`Selection()` / `SelectedText()`、`SetBlocks()`、`Buffer.Version()`）。
   - `mygo/ui/editor/diffview.go`：原生 Split/Unified Diff，**自带 `LineSelection`、`OnLineSelection(DiffLineRange)`、`OnGutterButton`、`Annotations []DiffAnnotation`、`RenderAnnotation`**（天然适配 GitHub 风格行内评论！）。
   - `mygo/ui/markdown`：**自带 `Options.LoadImage`**（当前未配置，导致 Markdown 图片只显示 alt 文本！）以及 `Options.ShareSelection` + `Element.SelectedTexts()`。
   - `mygo` 原生 WebView（macOS WKWebView / Windows WebView2），[module_webview.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/module_webview.go) 已跑通创建、销毁、主题同步与 `WebViewAvailable()` 降级。
2. **Agent Lite 独有底座**：
   - 桌面 Surface 体系（[surfaces.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/surfaces.go)）：支持浮卡弹出（`TearOutSurface`）与停靠（`DockSurfaceToBoard`）。
   - 120Hz 流式 Signal 体系（[console_stream.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_stream.go)）：每条消息独立 `ui.Signal`，严格零全窗重建。
   - 已有附件前处理（[attachments.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/attachments.go)）：支持拖拽/粘贴/AppShot/sips 转码/2048px 缩放；已有 `clipThumb()` 缩略图解码范式。
   - 已有 Workbench 右栏框架（[console_workbench.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_workbench.go#L4861-L5392)）与文件级 `wbReviewNote` 原型、以及纯 Go SQLite（`modernc.org/sqlite`）。

### 五大工程缺口
1. **消息流“发图不见图”**：[chat.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/chat.go#L64) 的 `message` 与 `agent.SessionMessage` 缺少结构化媒体/成果引用（`parts`）；用户发图后 `pendingImages` 即被清空，历史恢复与 Agent 返图均无法在气泡中呈现缩略图或可点击文件卡片。
2. **Preview 面板停留在静态文本阶段**：[consoleWbPreviewSurface](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_workbench.go#L5311) 目前直接 `os.ReadFile`、3500 字符截断、拒绝二进制文件，无编辑器、无 HTML/Mermaid/PDF/Office 渲染、无多入口共享实例。
3. **无统一版本化 Artifact 模型**：[internal/apps/artifacts.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/apps/artifacts.go) 中 `FileArtifact.ID` 依赖文件路径哈希（重命名即失效），无不可变 Revision、无版本对比与回滚；`show_card` 受 10KB / 5-8 Block 密度约束，只适合轻量交互卡，不能硬塞完整文档或代码。
4. **批注缺锚点与协作协议**：`wbReviewNote` 仅挂在文件路径内存 map 上，无行号/选区/坐标锚点、无版本迁移、无批量 Review 提交与 Agent 已读游标。
5. **多会话路由隐藏风险**：`main.go` 多个 `pi-go` Backend 共用 MCP Server，而 `Shell.showCard()` 投递到当前前台 `s.sess.activeID`——后台并发会话产生成果时存在串会话风险；且 `pi-go/pkg/mcp/manager.go` 会直接把 MCP `ImageContent` 转成模型 `ai.ImageBlock`，必须另建旁路交付通道才能实现真正的零上下文传图。

---

## 四、理念取舍矩阵：Adopt / Adapt / Skip

> 核心判断：**最值得学习的是 Alma 的「内容版本与评论协作协议」及「零上下文交付 + Annotate & Edit 闭环」；其次才是文件格式覆盖率。**

| Alma 理念 / 能力 | 决策 | Agent Lite 落地策略 |
|---|---|---|
| Preview ↔ Code ↔ Edit ↔ Outline 切换 | **Adopt** | 统一 `ArtifactViewer`，按格式能力动态展示模式按钮 |
| 内容寻址版本快照 + Working / Settled | **Adopt** | SQLite 元数据 + SHA-256 不可变 Blob 目录，衔接工具写入与 TurnDone |
| 锚定 Comments + 批量 Review + unseen / resolve | **Adopt** | 作为 Artifacts v2 的核心协作协议，驱动人机多轮修订 |
| `send_photo` / `send_file` 零上下文交付 | **Adopt** | 旁路 Delivery Event 进 UI，MCP 仅返回极短文本回执 |
| 原生 Lightbox + Annotate & Edit 矢量标注 | **Adopt** | MyGo `ui.Painter` 原生实现，统一支持图片与 Mermaid 源码重绘 |
| 会话级 `file-writes` 修改账本 | **Adopt** | 独立于 Git Diff，记录本会话明确写入归因 |
| `openedByAgent` 主动展示 & PIP | **Adapt** | Agent 发出 `OpenArtifactIntent`，由 Shell 结合当前模式决定在侧栏或桌面浮卡打开；关闭侧栏默认收起，**用户显式“弹出”才转为独立浮卡**，避免强弹打扰 |
| Workspace Dock | **Adapt** | 升级现有 `consoleWbRightPanel`，与 Bot Chat / Lite / `builtin:artifacts` 共用同一 `ArtifactController` |
| 本地 loopback 预览服务 + Mammoth / PDF.js | **Adapt** | 进程内 Go 按需启动**独立端口 Preview Server** + `//go:embed` 预构建静态前端库，运行时零 Node 依赖，兼顾 macOS + Windows |
| PPTX 高保真渲染 Worker & 发布前截图 `check` | **Adapt** | 首期纯 Go OOXML 结构/大纲预览 + 锚定评论；高保真位图渲染与交付截图质检作为可选增强能力 |
| 独立常驻 `alma-server` 进程 | **Skip** | Agent Lite 纯 Go 进程内架构更轻、延迟更低，无需拆分 |
| 完整内置浏览器 + DOM Inspect / 完整 Git IDE | **Skip (首期)** | 与 Artifact 协作核心解耦，后续单独立项 |
| Office 原样所见即所得编辑 / 多人 CRDT | **Skip** | 工程风险极高且偏离 AI 协作主路径；采用**阅读 + 锚定批注 + 让 Agent 生成新修订版**的范式 |

---

## 五、Agent Lite Artifacts v2 完整架构设计

### 1. 架构总览：一个内容对象，多种空间宿主

```mermaid
flowchart TB
    subgraph Surfaces["多入口空间宿主 (共用 ArtifactController，零重复业务逻辑)"]
        S1["Bot Chat / Lite<br/>内联交付卡片 & 图片画廊"]
        S2["Workbench Right Dock<br/>Files · Diff · Preview"]
        S3["Desktop Floating Card<br/>SurfaceKindArtifact (可多卡并排)"]
        S4["builtin:artifacts<br/>统一成果检索与管理中心"]
    end

    Ctrl["ArtifactController<br/>共享文档态 (Buffer/Revisions/Threads)<br/>分离宿主态 (WebView/Scroll/Zoom/Focus)"]

    subgraph Renderers["Renderer Registry (Native First, WebView On-Demand)"]
        R1["Native Code/Diff<br/>mygo/ui/editor + DiffView"]
        R2["Native Markdown<br/>mygo/ui/markdown + LoadImage"]
        R3["Native Image/Lightbox<br/>ui.Image + ui.Painter 矢量标注"]
        R4["Native Spreadsheet/PPT Outline<br/>Go OOXML + 原生虚拟表格/大纲"]
        R5["Isolated WebView Host<br/>独立 Origin Preview Server<br/>Trusted Shell (PDF.js/Mammoth/Mermaid)<br/>Untrusted Sandbox (HTML/JS)"]
    end

    subgraph Core["internal/artifact (纯 Go，无 UI/MCP 依赖，兼容 Windows & Headless)"]
        Svc["ArtifactService"]
        DB[("SQLite index.sqlite<br/>Artifacts / Revisions / Threads / Reviews / Deliveries")]
        CAS[("Content-Addressed Blobs<br/>blobs/sha256 + thumbnails/")]
    end

    S1 & S2 & S3 & S4 --> Ctrl
    Ctrl --> R1 & R2 & R3 & R4 & R5
    Ctrl --> Svc
    Svc --> DB & CAS
```

#### 统一四大入口的边界约定
- **`show_card` 保持轻量交互卡片定位**：绝不把整份代码、HTML 或 Office 塞进 10KB 的 Card JSON；仅在 `internal/card` 新增 `ArtifactRef` 与 `open_artifact` Action，让交互卡一键跳转打开完整 Artifact。
- **`SurfaceKindArtifact` 接入现有桌面浮卡体系**：在 [surfaces.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/surfaces.go) 新增 `SurfaceKindArtifact`（ID 格式 `artifact:<id>`），天然复用 `TearOutSurface()` / `DockSurfaceToBoard()`。
- **MyGo WebView 跨窗迁移防坑**：因 `mygo.WebView` 强绑定创建它的 `*mygo.Window`，浮卡弹出/停靠时必须严格分离**共享文档态**（编辑 Buffer、未保存草稿、当前 Revision、评论线程）与**宿主视图态**（WebView 实例、滚动偏移、Zoom、选区），迁移时保留文档态、在目标窗口重建视图并恢复阅读位置。
- **Agent Lite 超越 Alma 的差异化体验**：用户可将一份设计图、一张 Mermaid 架构图、一份 PDF/Word 报告和一个代码编辑器同时作为桌面浮卡并排铺开，跨卡打标评论，再一键聚合为一份 Review 交给 Agent 统一修订。

---

### 2. 数据模型、版本链与目录规划

建议新增纯 Go 核心包 `internal/artifact/`（不依赖 MyGo、Shell、MCP，确保 `GOOS=windows go build ./...`、Headless 与单元测试完全干净）：

```text
internal/artifact/
├── model.go        # Artifact / Revision / ArtifactRef / DeliveryRecord
├── store.go        # SQLite 元数据 (复用 modernc.org/sqlite)
├── blob.go         # SHA-256 内容寻址存储 + 缩略图盘缓存
├── service.go      # Create / Open / Save(CAS) / Settle / Restore / Diff
├── review.go       # Thread / Comment / Review / UnseenCursor
├── anchor.go       # 多模态 Anchor 定义与跨版本迁移算法
├── filewrites.go   # 会话级文件写入账本 (独立于 Git Diff)
├── preview/        # 独立 loopback Preview Server + //go:embed 静态前端库
└── formats/        # OOXML(XLSX/PPTX/DOCX结构) / CSV 解析器

internal/shell/
├── artifact_controller.go   # OpenArtifactIntent 路由与共享文档态管理
├── artifact_viewer.go       # 统一顶栏 (Preview/Code/Edit/Outline/Versions)
├── artifact_editor.go       # 接入 mygo/ui/editor & editor.DiffView
├── artifact_webview.go      # 隔离 Preview WebView 宿主 (与 module_webview 隔离)
├── artifact_lightbox.go     # 原生大图 Lightbox (缩放/拖拽/画廊)
├── artifact_annotations.go  # ui.Painter 矢量标注 + 扁平化合成 + 指令生成
└── artifact_review.go       # 选区浮动菜单 / 评论侧栏 / 批量 Review 提交
```

**三层身份解耦**：
- `ArtifactID`：逻辑成果身份（文件重命名、移动不改变身份）。
- `RevisionID`：不可变版本节点（记录 `ParentID`、`BlobHash`、`Author(user|agent)`、`State(working|settled)`）。
- `BlobHash`：SHA-256 内容哈希（去重存储，回滚旧版生成新 Revision 保留完整历史）。
- **防覆盖保护**：所有保存携带 `expected_revision_id`；检测到外部磁盘修改或并发冲突时强制进入 Diff 合并，禁止静默覆盖。

---

### 3. Office / PDF 混合渲染与独立 WebView 安全边界

#### 格式渲染分层表
| 格式 | 渲染层 | 降级策略 | 协作编辑方式 |
|---|---|---|---|
| **Code** | MyGo 原生 `ui/editor` | 纯文本 | 直接编辑 + 选区/行级评论 |
| **Markdown** | `ui/editor` + `markdown.View` 双态 + Outline | 纯文本 | 源码编辑 + 段落/选区评论 |
| **HTML / SVG** | 隔离 Untrusted Playground WebView | 源码视图 | 源码编辑 + 实时预览 |
| **Mermaid** | 隔离 Trusted Shell (`mermaid.min.js`) | 源码视图 | 源码编辑 + **栅格化 Annotate & Edit** |
| **PDF** | 隔离 Trusted Shell (`pdf.min.mjs + worker`) | 系统默认打开 | 可见页懒渲染 + 页码坐标批注 |
| **DOCX** | 隔离 Trusted Shell (`mammoth.browser.min.js` → `DOMPurify`) + Go XML 提纲 | Go 提取纯文本大纲 | 语义阅读 + 段落批注 → Agent 生成新修订版 |
| **XLSX / CSV** | 纯 Go OOXML/CSV 解析 → MyGo 原生虚拟表格 | 文本/结构摘要 | CSV 支持编辑；XLSX 首期只读 + 单元格范围批注（禁用宏/外链） |
| **PPTX** | 纯 Go 按 `presentation.xml` + `.rels` 顺序解析大纲/文本/图片/备注 | 系统默认打开 | 幻灯片结构预览 + 按页/元素批注 → Agent 生成新修订版 |

> [!CAUTION]
> **WebView 安全隔离硬规则（禁止复用 Module Gateway Origin）**  
> 现有 [module_webview.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/module_webview.go) 的 Module Gateway 携带模块令牌与宿主能力。Agent 生成的 HTML、DOCX 转出的 HTML、第三方 SVG 均属于**不可信内容**，必须彻底隔离：
> 1. **独立 Origin**：`internal/artifact/preview` 在独立随机 loopback 端口启动专用 `PreviewServer`，不与 Module Gateway 共端口。
> 2. **零宿主权限**：不注入任何 Module SDK、Gateway Token 或 Broker 凭证；使用 `NewEphemeralSession()` + 严格 CSP（默认禁外网、禁弹窗、禁下载、禁跨域导航）。
> 3. **双层 WebView 区分**：`Trusted Renderer Shell`（只跑内嵌固定版 PDF.js / Mammoth / Mermaid，接收受限选区事件）与 `Untrusted Playground`（用 sandboxed iframe 隔离运行 Agent 生成的任意 HTML/JS）。
> 4. **不透明短生命周期资源 ID**：页面只能通过 `GET /r/<ephemeral-token>` 获取当前授权文档资源，严禁任意本地文件路径透传；服务端校验 Host、Token 归属，并限制 ZIP 解压比、单文件大小与解析超时防 Zip Bomb。

---

### 4. Comments & Review 协作协议与 MCP 工具

#### 数据与状态解耦（避免四大常见协议坑）
1. **四个独立状态机**：
   - `Thread.Status`: `open | resolved`（已读 ≠ 已解决）
   - `Review.Status`: `draft | submitted | delivered | failed`（幂等 `ReviewID`，重试不重复触发 Agent）
   - `UnseenCursor`: 按 `(SessionID, ConsumerID, ArtifactID)` 维护单调递增 `last_acknowledged_seq`（读取不自动确认，处理成功后 `acknowledge`）
   - `Anchor.State`: `attached | outdated | orphaned`
2. **跨版本锚点迁移**：当 Artifact 产生新 Revision 时，按 `原版精确偏移 → Diff 行映射 → Quote + Prefix/Suffix 唯一上下文匹配` 逐级迁移；无法唯一确定时明确标记为 `Outdated` 并保留旧版引用快照，**绝不悄悄错挂到错误段落**。
3. **坐标系显式统一**：MyGo `ui/textselect.go` 是 Rune 偏移，`ui/editor` 是 UTF-8 字节偏移，`DiffLineRange` 是 0-based 闭区间，WebView DOM 是 UTF-16 偏移——必须在 `anchor.go` 集中转换，避免中文与 Emoji 选区错位。
4. **极简 MCP 工具面**（控制工具列表上下文开销）：
   - 扩展 `artifact_manage`：`create | open | read | update | versions | restore | settle | list | delete`
   - 新增 `artifact_comment`：`list | unseen | read | reply | resolve | reopen | acknowledge`
   - 用户在 UI 中对代码（`ui/editor` 选区菜单 `Quote | Comment | Copy`）、Diff（`editor.DiffView` 行号 `+` 按钮）、Markdown（`ShareSelection`）或图片（Lightbox 标注）添加批注进入 `Draft Review`，点击 **Submit Review** 后打包为一条结构化 `<artifact_review>` 消息发送给 Agent，Agent 修订产出新 Revision 并自动呈现前后 Diff。

---

### 5. 对话流图片预览、零上下文交付与 120Hz 约束

#### 解决 `pi-go` 零上下文传图与多会话防串线
1. **旁路交付通道（防 Base64 污染上下文）**：
   - 新增 `send_media` / `send_file` MCP 工具，参数仅传受控的 `artifact_id`（或经工作区沙箱校验的路径导入为受控 Asset）。
   - 工具内部通过 `DeliveryService` 写入 `DeliveryRecord`（关联 `SessionID + EntryID + ToolCallID`）并向 Shell 发送独立 `DeliveryEvent`；**返回给 MCP 的仅为极短文本回执**（如 `delivered: dlv_018`，绝不返回 `gomcp.ImageContent` 或在 `StructuredContent` 中塞入 Base64）。
2. **可信 Session Scope（彻底根治多会话串线）**：
   - 宿主在创建每个 `pi-go` Backend 时注入不可伪造的 `Invocation{SessionID, TurnID, ToolCallID, Principal}`，**绝不读取模型自填的 `session_id` 或盲发给前台 `s.sess.activeID`**。
   - 后台会话产生成果仅静默更新该会话缓存与成果索引，绝不抢占当前前台焦点或 Viewer。
3. **统一 `MessagePart` 扩展与历史持久化**：
   - 为 [chat.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/chat.go#L64) 的 `message`、`agent.SessionMessage` 与 `pigo.extractMessagesFromEntries()` 增加 `parts []MessagePart`（`image | file | artifact`），只存轻引用与宽高元数据；Fork 继承分叉前交付，Rewind 隐藏回退后交付而不误删共享 Blob。
   - 同步为 [console_stream.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_stream.go) 的 `markdown.Options` 接入受控 `LoadImage`，让 Markdown 内联图片直接显示。
4. **三级缩略图缓存 + 120Hz 零卡顿红线**：
   - 缓存层级：`原始 Blob → 磁盘缩略图 (SHA256+size+ver: Composer 128px / 消息流 512px / Lightbox 1600px) → 内存按解码字节数限额的 ui.ImageSource LRU → 单图独立 Signal`。
   - **硬约束**：View 构建阶段严禁同步 IO/解码；提前读取宽高占位防止滚动跳动；后台有界 Worker 解码后走 `s.onMainNoInv()` 更新单图 Signal（与 `msgStreamSigs` 文本流信号拆分，图片到达绝不打断正在流畅打字的 `markdown.Stream()`）；Lightbox 关闭立即停动画并释放大图引用。
5. **Annotate & Edit 原生闭环**：
   - 在原生 Lightbox 中基于 `ui.Painter` 绘制矢量标注（编号矩形/椭圆/箭头/画笔），坐标全部存为原图归一化坐标 `[0..1]`。
   - 保留三份数据：原图 + 可再编辑矢量标注 JSON + 发送时按需合成的扁平化标注图。
   - **双模型模式**：视觉模型走 `PromptWithImages` 发送标注图 + 编号指令；纯文本模型降级发送结构化坐标/批注 + Artifact 源码引用并诚实提示无视觉能力；Mermaid/SVG/HTML 成果永远保留源码 Revision，让 Agent 优先修改源码并重新渲染。

---

## 六、分阶段实施路线图（M1–M4）

按**用户可独立体验的端到端闭环**拆分为四个里程碑：

| 阶段 | 核心目标 | 关键交付项 | 端到端验收闭环 |
|---|---|---|---|
| **M1 · 交付可见性** | 对话里直接看见图片与文件，点击即看 | `internal/artifact` 基础模型(ID/Blob/Revision)、可信 Session Scope、`send_media`/`send_file` 旁路交付、`MessagePart` + 持久化、`markdown.LoadImage`、三级缩略图缓存、原生 Lightbox | Agent 生成 3 张图 + 1 个 CSV → 对话出现图片网格与文件卡片 → 点击放大缩放 → 切会话/重启仍完整恢复；**验证工具结果零 Base64、多会话并发不串线、流式零全窗重建** |
| **M2 · 统一 Viewer 与编辑版本** | 四入口打开同一份可编辑、有版本的成果 | `ArtifactController`、`SurfaceKindArtifact` 浮卡迁移、替换 `consoleWbPreviewSurface`、接入 MyGo `ui/editor`、独立 Origin `PreviewServer`、HTML/SVG/Mermaid/Markdown/Code 的 `Preview↔Code↔Edit↔Outline`、Working/Settled 版本与 Diff、`file-writes` 账本 | Agent 生成 HTML/代码 → 侧栏预览 → 切代码编辑保存实时刷新 → 弹出桌面浮卡不丢未保存草稿 → 收回查看 Diff 与回滚；**验证 WebView 零越权访问** |
| **M3 · Comments、Review 与 Annotate & Edit** | 指着代码、文档、图片直接批注并打包交给 Agent 改 | `Anchor`/`Thread`/`Comment`/`Review` 持久化、Editor 选区菜单、MyGo `editor.DiffView` 行内评论、Markdown `ShareSelection` 段落评论、Lightbox 矢量标注（含 Mermaid）、批量 Review 幂等提交、`artifact_comment` 工具与 `unseen` 游标、跨版本锚点迁移 | 对代码两处 + 图片三处同时批注 → 一次提交 Review → Agent 生成修订版 → 自动对比 Diff 与新旧图 → 逐条 Resolve；**验证中文/Emoji 偏移准确、失配标 Outdated、未发送前标注图不进模型上下文** |
| **M4 · Office / PDF 与成熟交付** | 覆盖真实办公文档的阅读、批注与修订协作 | 嵌入式 `PDF.js` 分页阅读器、`Mammoth.js + DOMPurify` DOCX 语义阅读 + Go 提纲、纯 Go OOXML XLSX/CSV 原生虚拟表格、PPTX 关系序结构预览、页码/单元格/幻灯片锚点、大文件资源限额与无 WebView 降级 | Agent 交付 Word/Excel/PPT/PDF → 分别预览并对段落/单元格/幻灯片/PDF 页留言 → 打包发送 → Agent 产出修订版并保留历史对比（明确边界：首期不做 Office 原样所见即所得编辑） |

### 贯穿全阶段的工程门禁
- 常规校验：`go tool mygo vet .`、`CGO_ENABLED=0 go test ./...`、`go test -race ./internal/...`、`go test ./internal/shell -count=5`、`GOOS=windows go build ./...`
- 专项验证：多会话并发/Fork/Rewind 隔离、120Hz 流式零全窗重建与 Idle 零空转（macOS 实机抽帧验证）、WebView 同源隔离与 Zip Bomb/恶意 SVG 防护。

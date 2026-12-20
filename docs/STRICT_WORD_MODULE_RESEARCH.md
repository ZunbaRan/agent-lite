# Agent Lite 严格排版模式 Word 协作扩展模块（`strict-word-studio`）技术调研与架构规范

> [!IMPORTANT]
> **架构边界定位**：严格排版模式 Word 能力**不写入 Agent Lite 主程序二进制**，作为独立扩展市场模块（运行时模块 ID：`strict-word-studio`，扩展市场包坐标：`com.agentlite.strict-word`）按需安装。模块面向**纯内网无公网**政企、法务、军工与金融环境设计，在零外部 CDN、零云端授权依赖、`CGO_ENABLED=0` 约束下，解决国家标准公文（GB/T 9704 `22行×28字`、红头文件、精确页码）与外部客户合同 `.docx` 原件无损往返、Word 原生 `<w:ins>` / `<w:del>` 红线修订及局域网多人同屏共创问题。

---

## 一、Agent Lite 三层文档体系定位与物理边界

Agent Lite 将文档阅读、日常在线写作与像素锁定版式 Word 拆分为三层相互隔离的架构。任意上层模块未安装或被禁用时，下层能力保持 100% 独立运行，互不劫持文件焦点。

```mermaid
flowchart TB
  subgraph T1["Tier 1：本体原生单文件底座（Artifacts v2 · 永久内置）"]
    T1_Parse["纯 Go formats.ParseDOCX\n解析 document.xml / styles.xml / numbering.xml"]
    T1_Prev["PreviewServer 流式语义 HTML 投影\nMammoth 同级语义还原 · staticDocCSP 零脚本沙箱"]
    T1_Rev["120Hz 原生 mygo 大纲 + SQLite Revision 版本链\n前后文本 Diff + PR 式批量划词批注（artifact_comment）"]
  end

  subgraph T2["Tier 2：普通模式协作云文档（artifact-studio · type: docs）"]
    T2_Store["显式目录标记 project/doc.json\n开放标准 UTF-8 Markdown（project/pages/*.md）"]
    T2_UI["飞书文档式多页签富文本 / Markdown 双模写作\nQuiet-M3E 四套皮肤 + 修订建议卡片（接受 / 拒绝）"]
    T2_Export["lanhub /s/<token> 多人彩标 + Agent 彗星轨迹\n纯 Go docs_ooxml.go 标准 .docx 双向导入导出"]
  end

  subgraph T3["Tier 3：严格排版模式 Word 扩展（strict-word-studio · 独立 .almod）"]
    T3_ModeA["轨 A：公文与标准合同模板起草引擎\nMIT canvas-editor 分页 Canvas + TablePaging + Go GB/T 9704 编译器"]
    T3_ModeB["轨 B：外部客户 .docx 零损红线审阅引擎\n纯 Go 手术刀式 OOXML 字节切片修订器 + 分页 OOXML 视图"]
    T3_SPI["宿主十大 SPI 接入\nAgentLite.lan Yjs 同步 · AgentLite.blobs 版本库 · AgentLite.collab 彩标"]
  end

  T1 -->|"点击「转入工坊共创」单向派生副本"| T2
  T1 -->|"导入客户原件或新建公文工程（strict-word/manifest.json）"| T3
```

### 1.1 Tier 1：本体原生单文件查看与批注底座（`Artifacts v2`）

- **代码位置**：`app/internal/artifact/formats/docx.go`、`app/internal/artifact/preview/server.go`、`app/internal/shell/artifact_viewer.go`、`app/internal/shell/artifact_office.go`。
- **运行机制**：
  - `formats.ParseDOCX` 使用纯 Go 解析 `.docx` 归档内的 `word/document.xml`、`word/styles.xml` 与 `word/numbering.xml`，提取段落层级、列表编号、表格结构、字体颜色、高亮底纹与内嵌光栅图。
  - `officeHTML` 将结构化节点投影为 Mammoth 同级干净语义 HTML（`<h1>`–`<h6>`、`<blockquote>`、`<table>`、`<ul>`/`<ol>`、`data:` 内联图片），由本地回环 `PreviewServer`（单资源上限 `32 MiB`）在 `staticDocCSP`（`script-src 'none'`）沙箱策略下托管。
  - 右侧工作台提供 120Hz 原生 `mygo` 标题/段落大纲跳转、SQLite 内容寻址 `Revision` 历史快照、版本 Diff 与 PR 式批量划词评审（MCP 工具 `artifact_manage`、`artifact_comment`）。
- **设计边界**：定位于毫秒级只读语义审阅。流式 HTML 投影主动忽略 `w:sectPr` 纸张几何尺寸、页眉页脚、网格字距、硬分页符以及 Word 历史 `<w:ins>` / `<w:del>` 修订树。即使卸载全部扩展模块，任意 `.docx` 单文件双击均由 Tier 1 秒开。

### 1.2 Tier 2：普通模式协作云文档（`artifact-studio` · `type: "docs"`）

- **代码位置**：`app/internal/modules/oabridge/docscore/`（内置可启停扩展模块 `artifact-studio` 第 7 类产物）。
- **物理隔离规则**：仅识别包含 `project/doc.json` 清单的专用目录，绝不劫持普通 `.md` 或 `.docx` 单文件。用户在 Tier 1 点击「转入工坊共创」时，系统在工作区新建独立 `studio-<slug>/` 目录单向派生副本，原单文件与原 SQLite 版本链保持不变。
- **运行机制**：
  - 以标准 UTF-8 Markdown 文件（`project/pages/<id>.md`）为唯一正文真源，配合 `project/suggestions.json`（Agent 红绿对比修订建议卡片）与 `comments.json`（划词批注）。
  - 自有中文 Web 编辑器原生接入 Quiet-M3E 四套皮肤（`paper`、`softdark`、`dark`、`glass`），自动挂载 `/_lan/collab-overlay.js`，支持局域网 `/s/<token>` 多人彩色小人名光标与 `✦ Agent` 紫色彗星轨迹。
  - `docs_ooxml.go` 基于 Go 标准库 `archive/zip` 与 `encoding/xml` 实现干净的 `.docx` 导入与直出。
- **设计边界**：数据真源是流式 Markdown AST，而非 OOXML。适合方案撰写、PRD、会议纪要、知识库与日常团队协同写作；但若将外部客户发来的复杂格式合同 `.docx` 导入 Tier 2 再导出为 `.docx`，原件中的公文版心网格、跨页重复表头控制符、奇偶页眉、浮动公章定位及第三方已有 Word 修订记录会在 Markdown 归一化过程中丢失。

### 1.3 Tier 3：严格排版模式 Word 协作扩展（`strict-word-studio`）

- **分发形态**：独立 `.almod` 扩展包，通过客户端「扩展 → Modules」离线导入或内网静态 `registry.json` 一键安装。
- **核心刚需场景**（纯内网无公网环境）：
  1. **GB/T 9704-2012《党政机关公文格式》精确排版**：
     - A4 标准纸张（`210mm × 297mm`，OOXML `w:pgSz w:w="11906" w:h="16838"`，单位 `dxa/twips`，`1mm ≈ 56.6929 dxa`）；
     - 天头 `37mm ± 1mm`（`2098 dxa`）、订口（左）`28mm ± 1mm`（`1587 dxa`）、下白边 `35mm`（`1984 dxa`）、切口（右）`26mm`（`1474 dxa`），版心严格锁定 `156mm × 225mm`；
     - 正文 `3号仿宋_GB2312`（`16pt`，`w:sz w:val="32"`），每页严格 **`22行 × 28字`**（行距 `28.95pt` ≈ `579 dxa`，`w:docGrid w:type="linesAndChars" w:linePitch="579" w:charSpace="..."`）；
     - 版头红头（发文机关标志方正小标宋红色居中、发文字号、版头下 `4mm` 处红色分隔线及五角星/公章浮于文字上方定位）；
     - 页码 `4号半角宋体` 阿拉伯数字（`— 1 —`），单页居右空一字、双页居左空一字（`<w:evenAndOddHeaders/>`）。
  2. **法务合同与招投标标书高精度协同与外部 `.docx` 往返**：
     - 跨页长表格在分页处自动断开并重复渲染表头行（`<w:tblHeader/>`），禁止单行跨页劈裂（`<w:cantSplit/>`）；
     - 首页不同、奇偶页不同页眉页脚，精确动态总页数域（`PAGE` / `NUMPAGES` → `"第 X 页 共 Y 页"`）；
     - 多级法务条款自动编号（`1.` / `1.1` / `1.1.1`，绑定 `word/numbering.xml`）；
     - **外部第三方 `.docx` 零格式破坏红线修订**：接收对方律所或客户发来的任意 `.docx`，由法务人员与 Agent Lite 共同审阅、批注并打上标准 Word `<w:ins>` / `<w:del>` 修订痕迹；导出的 `.docx` 发回对方在桌面版 Microsoft Word 2016–2024 或金山 WPS 打开时，未修改段落、样式表、页边距、页眉 Logo 与公章 **100% 字节级原样保留**，所有增删批注直接显示在 Word 原生「审阅 → 修订」面板中。

### 1.4 三层文档能力全景对比矩阵

| 维度 | Tier 1：原生查看底座 (`Artifacts v2`) | Tier 2：普通云文档 (`Studio Docs`) | Tier 3：严格排版 Word (`strict-word-studio`) |
|---|---|---|---|
| **安装与体积负担** | 主程序内置（0 额外体积） | 内置扩展 `artifact-studio`（可随时禁用） | 独立 `.almod` 市场模块（按需安装，主程序 0 膨胀） |
| **识别触发条件** | 任意 `.md` / `.docx` 单文件 | 含 `project/doc.json` 的工坊目录 | 含 `strict-word/manifest.json` 的严格文档工程 |
| **底层数据真源** | 磁盘原单文件 + SQLite Blob 快照 | 标准 UTF-8 Markdown (`pages/*.md`) | 轨 A：结构化分页模型；轨 B：原始 `.docx` OOXML 字节流 |
| **排版与分页模型** | 连续流式 HTML（无纸张边界） | 连续流式富文本（浏览器打印分页） | 像素锁定 A4 分页画布（精确行高字距、页眉页脚、页码） |
| **GB/T 9704 `22×28` 与红头** | 不支持 | 不支持 | 原生精确支持（版心网格、红线、奇偶页码、模板控件） |
| **跨页表格重复表头** | 不支持（单张连续长表） | 仅浏览器打印 `@media print` 近似 | 编辑态实时跨页断行与表头重复渲染 |
| **外部 `.docx` 往返保真度** | 只读预览，不写回 `.docx` | 有损转换（仅保留基础语义块与表格） | **轨 B 100% 字节级无损**（仅手术刀修改目标 `<w:p>`） |
| **修订留痕机制** | SQLite 版本文本 Diff + 侧栏批注 | `suggestions.json` 红绿卡片（接受/拒绝） | Word 原生 `<w:ins>` / `<w:del>` + `word/comments.xml` |
| **局域网多人协同** | 单机 PR 式批量评审 | `/s/<token>` 实时同步 + 彩标 + Agent 轨迹 | `AgentLite.lan` Yjs CRDT 同步 + 彩标 + Agent 红线轨迹 |

---

## 二、四大开源底座深度横评与内网合规排雷

针对纯内网离线部署、跨平台一致渲染（macOS `WKWebView` 与 Windows `WebView2`）、开源许可证合规性及 OOXML 保真度四个硬指标，对当前主流四条技术路线逐一评估如下。

### 2.1 `Hufe921/canvas-editor`（HTML5 Canvas 2D 字符级排版引擎）

- **开源协议与离线体积**：**100% MIT 许可证**（无传染性，允许闭源商用、私有化分发与二次修改）；核心构建产物约 **300 KB**（Gzip 后约 **90 KB**），零外部网络请求。
- **核心架构优势**：
  1. **脱离 DOM `contenteditable` 的像素级确定性分页**：完全基于 HTML5 `<canvas>` 2D API 与 SVG 逐字测量字形宽度（`measureText`），自行实现断行、避头尾标点规则与跨页推算。同一份文档在 macOS 与 Windows 不同 DPI WebView 下的每行字数、每页行数和总页数完全一致，可精确锁死 GB/T 9704 的 `22行 × 28字` 版心网格与 `"第 X 页 共 Y 页"` 页脚。
  2. **`TablePaging` v1.0 跨页表格引擎**：v1.0 重写了约 740 行独立 `TablePaging` 分页切片模块与 `TableParticle` 渲染器。底层数据模型保持单张完整逻辑表不拆分（彻底规避早期 DOM 编辑器物理拆表引发的选区与撤销栈损坏），仅在渲染阶段按页面剩余可用高度精确切分行高、跨页断行并重复绘制表头行。
  3. **结构化表单控件与级联表达式**：原生内置文本、数值、下拉单选、复选框、日期等结构化控件（支持前后缀、占位符、必填校验、只读锁定区域与控件嵌套），并在 v1.0 提供**级联表达式**（例如修改「合同类型」控件自动显隐特定违约条款，或根据明细控件自动计算大写金额），契合政企公文填空起草与制式合同要素组装。
- **技术边界（外部 `.docx` 往返有损翻译墙）**：
  - `canvas-editor` 的内部唯一真源是自定义 `IElement[]` JSON 数组，而非 OOXML DOM。
  - 官方扩展 `@hufe921/canvas-editor-plugin-docx`（`executeImportDocx` / `executeExportDocx`）本质是 `.docx <-> IElement[]` 双向转译器。面对外部客户发来的任意复杂 `.docx`（包含多层继承 `styles.xml`、自定义 `numbering.xml` 抽象编号树、浮动 DrawingML `wp:anchor` 印章、VML 矢量框、复杂域代码以及对方已有的 `<w:ins>`/`<w:del>` 修订痕迹），导入再导出会发生**不可逆的样式坍塌与未支持标签丢失**。
  - 此外，官方内核不包含开箱即用的 Yjs 协同绑定与 Word 原生红线渲染器，需在模块层自行封装操作补丁同步。

### 2.2 `SuperDoc`（`Harbour-Enterprises/SuperDoc`）与 `eigenpal/docx-editor`（浏览器原生 OOXML 路线）

这两款新一代编辑器抛弃了传统的 `.docx -> HTML -> .docx` 有损中间层，直接在浏览器内存中解析、渲染并回写 OOXML 结构。

#### （1）`SuperDoc`（`Harbour-Enterprises/SuperDoc`）
- **架构能力**：直接以 OOXML 结构驱动分页视图，原生支持 Word `<w:ins>` / `<w:del>` 修订模式（编辑、建议、只读三态切换）、`word/comments.xml` 气泡批注链、复杂页眉页脚与表格，并内置 **Yjs CRDT** 实时多人状态同步及面向 AI Agent 的无头文档操作原语。
- **许可证红线（AGPLv3 传染风险）**：`SuperDoc` 采用 **GNU AGPLv3 + 商业授权** 双轨制。根据 AGPLv3 第 13 条（远程网络交互条款），即便部署在企业纯内网中，只要用户通过局域网浏览器连接协作房间（`/s/<token>` 或 `lanhub` WebSocket）使用包含 `SuperDoc` 的服务，分发方就必须向所有网络访问用户以 AGPLv3 协议开放整个协作模块及关联服务端的完整源代码，否则必须向 Harbour Enterprises 采购商业授权。这决定了 **`SuperDoc` 严禁合并进 Agent Lite 核心仓或 MIT/Apache 官方商业模块**，仅适合作为明确标注 AGPLv3 协议的社区可选独立插件，或由已采购商业授权的企业客户自行装载。

#### （2）`eigenpal/docx-editor`
- **架构能力**：在浏览器内直接读取与保存规范 OOXML，提供分页渲染、样式保留、`<w:ins>` / `<w:del>` 修订追踪与选区批注 API。
- **混合许可证拆分陷阱（Apache-2.0 + Pro 专有评估协议）**：该仓库并非全量 Apache-2.0，而是采用**目录级拆分授权**：
  - 核心包（`@eigenpal/docx-editor-core` 及 React/Vue 视图包装层）采用宽松的 **Apache-2.0** 协议，允许商业使用、修改与私有分发；
  - 但同仓库下的 `packages/pro/`、`packages/editor-api/`、`packages/docx-to-pdf/` 以及 `packages/telemetry/` 受 **EigenPal Pro Evaluation License 1.0** 约束——严禁未付费用于生产环境、严禁二次分发或再授权；且 `telemetry` 包存在遥测外发设计，直接违反政企纯内网零外联红线。
  - **工程结论**：若引入其分页 OOXML 渲染层，构建脚本必须像 `studio-web/` 治理一样，**仅白名单锁定纯净 Apache-2.0 的 `@eigenpal/docx-editor-core` 子包**，物理剔除 `pro`、`docx-to-pdf` 与 `telemetry` 目录，所有协同与修订回写由 Agent Lite 自有代码接管。

### 2.3 `Univer Docs`（`dream-num/univer`）—— 内网无限制场景一票否决分析

- **架构现状**：Univer 采用自研 Canvas 排版内核，基础包 `@univerjs/docs` 为 Apache-2.0 开源。
- **内网生产一票否决原因**：
  1. **核心协同与导入导出闭源卡脖子**：多人实时协同（`@univerjs-pro/collaboration`）与高保真 `.docx` 文件导入导出（`@univerjs-pro/exchange-client` 及服务端转换器）全部属于闭源商业 Pro 组件，强制依赖服务端挂载商业授权文件 `license.txt` 与 `licenseKey.txt`。
  2. **运行时硬配额熔断**：在无商业 License 的免费评估态下，Univer Pro 服务端内置硬编码限流守卫：
     - 协同节点限制为 **1 个节点、全局最多 3 个并发协同连接**，第 4 人加入即触发 `LICENSE_CONCURRENCY_TIMEOUT`（错误码 `9016` / `9017`）拒绝服务；
     - 文件无水印导出限制为 **每月 10 次**，超额立即抛出 `LICENSE_EXPORT_QUOTA_EXCEEDED` 或强制打上评估水印，同时伴随 `LICENSE_VERSION_NOT_ALLOWED` 与 `LICENSE_UNIT_TYPE_REJECTED` 校验。
  3. **Word 深度特性成熟度不足**：Univer 工程重心长期在电子表格，`Univer Docs` 对外部第三方复杂 `.docx` 原生 `<w:ins>` / `<w:del>` 红线往返与 GB/T 9704 公文要素的支持度远不及前两者。因此直接排除。

### 2.4 `ONLYOFFICE DocumentServer` 与 `LibreOfficeKit WASM / zetajs`

#### （1）`ONLYOFFICE DocumentServer`（内网独立 Docker 容器连接器）
- **架构特征**：C++ `x2t` OOXML 转换内核 + HTML5 Canvas 分页编辑器 + Node.js / PostgreSQL / RabbitMQ / Nginx 完整服务端栈（单容器常驻内存 **2–4 GB**），采用 **AGPLv3 / 商业企业版**。
- **工程权衡**：桌面 Word 视觉与修订还原度最高（99% 以上），但**绝对无法打包进几十 MB 的本地免运维 `.almod` 桌面模块**。此外，其前端必须通过跨域 `<iframe>` + WOPI/JWT 回调嵌入，与 Agent Lite 模块网关（`app/internal/modules/gateway/gateway.go` L121）强制下发的 `connect-src 'self'; frame-ancestors 'none'` CSP 安全策略冲突。仅适合在企业内网**已部署现成 ONLYOFFICE 服务器集群**时，作为 Phase 3 可选远程连接器通过本地 Sidecar 反向代理接入。

#### （2）`LibreOfficeKit WASM / zetajs`（Allotropia 浏览器 WebAssembly 完整版 Writer）
- **架构特征**：将完整桌面版 LibreOffice Writer C++ 排版与 PDF 渲染引擎通过 Emscripten 编译为 WebAssembly（`soffice.wasm` + `soffice.data` 虚拟文件系统 + `zetajs` Web Worker 通信桥），采用 **MPL-2.0 弱传染开源协议**（文件级开源，可安全集成于商业/MIT/Apache 软件中，无 AGPLv3 网络传染条款）。
- **工程权衡（体积与交互延迟代价）**：
  - **离线包体巨大**：裁剪后仅保留 Writer 与导出管线的 `soffice.wasm` + `soffice.data` 压缩后仍高达 **80–150 MB**（解压后超 **200 MB**）；纯内网公文场景还必须额外向 WASM 虚拟文件系统挂载中文字库（`仿宋_GB2312`、`方正小标宋`、`黑体`、`楷体_GB2312`，约 **20–40 MB**），否则中文全部退化为豆腐块或错误字距。
  - **资源开销与中文输入法体验短板**：WebView 冷启动加载耗时 **3–8 秒**，单实例线性内存占用 **512 MB–1 GB**；多线程 WASM 依赖 `SharedArrayBuffer`，要求网关额外配置 `Cross-Origin-Opener-Policy: same-origin` 与 `Cross-Origin-Embedder-Policy: require-corp`；且 LibreOfficeKit 瓦片渲染模式在中文拼音输入法（IME `compositionstart`/`compositionend`）高频上屏时存在明显光标滞后。
  - **定位结论**：不适合作为日常多人交互写作主画布，但非常适合拆分为**可选离线版式校验与 PDF/OFD 签章打印扩展包（`strict-word-pdf-pack`）**，在后台无头生成与桌面软件分毫不差的归档 PDF。

### 2.5 四大技术底座量化对比总表

| 评估维度 | `Hufe921/canvas-editor` | `SuperDoc` (`Harbour`) | `eigenpal/docx-editor` (Core) | `Univer Docs` | `ONLYOFFICE` (Docker) | `LibreOffice WASM / zetajs` |
|---|---|---|---|---|---|---|
| **开源许可证** | **MIT**（完全自由） | **AGPLv3** / 商业双授权 | **Apache-2.0**（需剥离 `pro/`） | Apache-2.0 + **闭源 Pro 锁** | **AGPLv3** / 商业版 | **MPL-2.0**（商用安全） |
| **内网无限制免费商用** | **支持** | 受 AGPLv3 网络开源约束 | Core 包支持（严禁碰 Pro 包） | **不支持**（3 并发 / 10 次导出限额） | 受 AGPLv3 约束 + 需运维服务器 | **支持** |
| **离线前端包体积** | **~300 KB** (Gzip ~90 KB) | ~1.8 MB | ~1.2 MB (Core) | ~3.5 MB+ | 需 2–4 GB 外部容器 | **80–150 MB** (+30 MB 字库) |
| **GB/T 9704 `22×28` 精度** | **极高**（Canvas 逐字网格锁死） | 中高 | 中高 | 中 | 极高 | 极高（需内置公文字库） |
| **跨页表格重复表头** | **原生支持** (`TablePaging` v1.0) | 支持 | 基础支持 | 部分支持 | 原生支持 | 原生支持 |
| **表单控件与级联计算** | **原生强项**（控件 + 级联表达式） | 弱（仅基础内容控件） | 弱 | 无 | 支持（OFORM / 内容控件） | 支持 |
| **外部 `.docx` 无损往返** | **弱**（JSON 中间层转换有损） | 强（原生 OOXML 模型） | 强（原生 OOXML 模型） | 弱（且受导出配额限制） | 极强（C++ `x2t`） | 强（LibreOffice 过滤器） |
| **Word 原生 `<w:ins>/<w:del>`** | 不支持（需外挂） | **原生支持** | **原生支持** | 不支持 | **原生支持** | **原生支持** |
| **Yjs CRDT 多人协同** | 需自封装操作同步层 | **原生内置 Yjs** | 需自接 Yjs / Patch 同步 | 闭源收费限流 | 自有服务端锁协同 | 无（单实例状态机） |

---

## 三、推荐双轨引擎架构与分阶段落地策略

### 3.1 核心架构判断：按「新建起草」与「外部原件审阅」物理分轨

政企内网对「严格模式 Word」的需求本质上包含两个截然不同的工程问题：
1. **我方主导起草**（机关公文、红头文件、公司标准合同模板填空）：需要绝对可控的版心字距、红头版式、防篡改表单控件与级联校验，从零生成标准 `.docx`。
2. **他方原件审阅**（客户、供应商或对方律所发来的任意 `.docx` 合同）：格式千奇百怪，核心诉求是**绝对不能弄乱对方原有的任何一处未修改版式**，同时在上面精准批注并打上标准 Word `<w:ins>` / `<w:del>` 修订红线发回。

试图用单一前端 JS 编辑器全量反序列化再重新序列化整份 `.docx`，要么踩入 `SuperDoc` 的 AGPLv3 许可证雷区，要么像 `canvas-editor` 一样在保存时破坏外部客户 `.docx` 的复杂样式表与浮动印章。

因此，`strict-word-studio` 采用 **100% 宽松开源协议（MIT + 纯净 Apache-2.0 + 自研纯 Go）的双轨合一架构**：

```mermaid
flowchart LR
  subgraph UI["strict-word-studio 前端 WebView（纯离线 · connect-src 'self'）"]
    Switch["工程模式路由器\nstrict-word/manifest.json"]
    TrackA["轨 A：公文与标准合同起草画布\nMIT Hufe921/canvas-editor (~300KB)\n22×28 网格 · TablePaging · 级联表单控件"]
    TrackB["轨 B：外部 .docx 原件红线审阅画布\n纯净 Apache-2.0 分页 OOXML 视图\n段落/Run 锚点映射 · 四态修订视图切换"]
    YjsSync["AgentLiteLanYjsProvider\nY.Doc 操作流 + RedlineOp[] 实时同步"]
    Collab["AgentLite.collab.mountOverlay\n多人彩色小人名光标 + ✦ Agent 紫色彗星轨迹"]
  end

  subgraph Sidecar["纯 Go 本地 Sidecar（CGO_ENABLED=0 · http-v1）"]
    GBT["GB/T 9704 OOXML 精确编译器\n输出红头 / w:docGrid / 奇偶页码 .docx"]
    Surgical["纯 Go 手术刀式 OOXML 红线引擎\nZIP 原样透传 + 目标 <w:p> 字节切片注入\n<w:ins> / <w:del> / word/comments.xml"]
  end

  subgraph Host["Agent Lite 宿主网关 SPI"]
    LAN["AgentLite.lan\n/v1/lan/ws/<roomId> & _remote 代理"]
    Blobs["AgentLite.blobs\nSHA-256 不可变 .docx 版本仓库"]
    LLM["AgentLite.llm & AgentLite.agent\n条款风险审查与会话唤醒"]
  end

  Switch -->|"mode = template_authoring"| TrackA
  Switch -->|"mode = ooxml_redline"| TrackB
  TrackA <--> YjsSync
  TrackB <--> YjsSync
  YjsSync <--> LAN
  Collab <--> LAN
  TrackA -->|"compile_gbt9704"| GBT
  TrackB -->|"apply_redlines（严禁前端重打包 .docx）"| Surgical
  GBT --> Blobs
  Surgical --> Blobs
  Sidecar <--> LLM
```

- **轨 A（公文与制式合同起草轨）**：前端采用 **MIT `Hufe921/canvas-editor`** + `Yjs` 状态同步；内置党政公文（通知、请示、批复、函、纪要 5 套 GB/T 9704 模板）与法务制式合同控件模板；导出时由纯 Go Sidecar 的 `compile_gbt9704` 编译器直接生成含精确 `w:pgSz`、`w:pgMar`、`w:docGrid`、矢量红线及奇偶页脚 `"— 1 —"` 的规范 `.docx`。
- **轨 B（外部客户 `.docx` 零损红线审阅轨）**：确立**「浏览器绝不重打包整个 `.docx`」铁律**。原始客户 `.docx` 作为不可变基准存入 `AgentLite.blobs`（`base_blob_id`）；前端使用剥离全部专有包的纯净 Apache-2.0 分页 OOXML 渲染器呈现版面，并为每个段落挂载确定性 OOXML 路径锚点（`body/p[12]`、`body/tbl[1]/tr[3]/tc[2]/p[0]`）；人工审阅者与 AI Agent 的一切增删改批注均转化为结构化修订指令集 `RedlineOp[]`，经 `Yjs` 实时同步后，统一交由 **纯 Go 手术刀式 OOXML 红线引擎** 在原 `.docx` 字节流上精准切片注入 `<w:ins>`、`<w:del>` 与 `<w:comment>`，确保未触碰部分 100% 字节级零损耗。

### 3.2 三阶段工程演进路线与体积预算

| 阶段 | 核心交付物 | `.almod` 离线包体积 | 许可证边界 |
|---|---|---|---|
| **Phase 1（MVP 双核底座）** | 1. 纯 Go Sidecar 手术刀式 OOXML 红线注入与解析引擎（支持任意第三方 `.docx` 段落级/跨 Run `<w:ins>`、`<w:del>`、`comments.xml` 注入与接受/拒绝）；<br>2. MIT `canvas-editor` 驱动的 GB/T 9704 公文 `22×28` 起草画布 + `TablePaging` 跨页表格 + 表单控件 + Go 公文 `.docx` 编译器；<br>3. `AgentLite.lan` Yjs 多人同步 + `AgentLite.collab` 彩标与 Agent 红线轨迹。 | **~4.5 MB**（含四平台静态编译 Go Sidecar + 300 KB 前端） | 100% MIT + 自研代码 |
| **Phase 2（所见即所得 OOXML 分页审阅画布）** | 引入白名单审计后的纯净 Apache-2.0 OOXML 分页视图层（物理剔除 `pro/` 与 `telemetry/`），实现外部复杂 `.docx` 在浏览器内的分页原貌展示、页内红线四态实时切换（「所有标记 / 简单标记 / 无标记 / 原始状态」）与划词直接生成 `RedlineOp`，后台仍由 Go 手术刀引擎落盘 `.docx`。 | **~6.2 MB** | MIT + Apache-2.0 + 自研代码 |
| **Phase 3（内网重型生态可选连接器）** | 1. 独立可选插件 `strict-word-pdf-pack`（封装 MPL-2.0 `LibreOffice WASM` + 国标公文字库，用于纯离线生成毫米级一致的归档 PDF / OFD 签章底件）；<br>2. 企业已有内网 `ONLYOFFICE DocumentServer` 集群反向代理连接器。 | 主包不变；可选离线 PDF 字库包 ~115 MB | MPL-2.0（独立包隔离） |

---

## 四、纯 Go 手术刀式 OOXML 原生红线修订引擎设计（零格式损耗）

本节定义纯 Go Sidecar 核心包 `ooxmlsurgical` 的完整实现规范。全程仅依赖 Go 标准库（`archive/zip`、`encoding/xml`、`bytes`、`unicode/utf8`），`CGO_ENABLED=0`，支持 macOS / Windows / Linux 交叉编译。

### 4.1 为什么常规 `encoding/xml` 全量反序列化会毁掉客户 `.docx`

许多开源工具将 `word/document.xml` 用 `xml.Unmarshal` 解析到 Go `struct` 再 `xml.Marshal` 写回，这在真实政企 `.docx` 上会立即引发三类破坏：
1. **扩展命名空间与未知属性静默丢失**：Word 2013–2024 与 WPS 大量使用 `w14:paraId`、`w15:appearance`、`wps:`、`wp14:sizeRelH`、`mc:AlternateContent`、`v:shape`（红头公章常用 VML 浮动框）等数十种扩展命名空间；Go `encoding/xml` 未显式建模的字段与命名空间前缀会在重序列化时全部蒸发。
2. **空白保留属性被改写**：未携带 `xml:space="preserve"` 的前导/尾随空格在重序列化后被 Word 折叠，导致合同条款缩进与英文单词间距错乱。
3. **样式与关系表连带污染**：全量重写往往改变元素闭合形态与属性顺序，导致 WPS 或老版本政企 OA 插件拒认文档。

### 4.2 双层外科手术式字节切片替换管线

`ooxmlsurgical` 遵循**「不修改的 ZIP 条目一字节不动，不修改的 `<w:p>` 段落一字节不重编码」**原则：

```mermaid
sequenceDiagram
  participant Caller as 前端 WebView / Agent Action
  participant Engine as Go Surgical Engine (CGO_ENABLED=0)
  participant ZipIn as 原始客户 .docx (zip.Reader)
  participant Splicer as Token-Offset 字节切片器
  participant ZipOut as 新版 .docx (AgentLite.blobs)

  Caller->>Engine: ApplySurgicalRedlines(baseDocxBytes, []RedlineOp)
  Engine->>ZipIn: 遍历全部归档条目 + 预扫描全局最大 w:id
  loop 非目标条目 (styles.xml / numbering.xml / header*.xml / footer*.xml / media/* / settings.xml)
    ZipIn->>ZipOut: 100% 原始字节流原样拷贝
  end
  ZipIn->>Splicer: 读取原始 word/document.xml []byte
  Splicer->>Splicer: xml.Decoder + InputOffset() 建立 <w:p> 与 <w:r> 精确字节区间索引
  Splicer->>Splicer: 跨 <w:r> 拼接段落可见文本 -> Myers 最小字符级 Diff -> 克隆原始 <w:rPr> 切分边界 Run
  Splicer->>Splicer: 仅替换命中 <w:p> 的 [StartByte:EndByte]，未命中段落与 <w:sectPr> 原片直拷
  Splicer->>ZipOut: 写入手术后的 word/document.xml
  opt 存在批注理由 (Rationale != "")
    Engine->>ZipOut: 在 word/comments.xml 末尾追加 <w:comment>（若首次创建则增量补齐 [Content_Types].xml 与 document.xml.rels）
  end
  ZipOut-->>Caller: 返回零格式损耗的新 .docx 字节流 + 修订审计报告
```

#### 第一层：ZIP 归档原样透传
遍历 `zip.Reader.File` 时，以下所有组件直接以原始字节流写入新归档，不做任何解析或格式化：
- `word/styles.xml`（全部段落样式、字符样式、表格样式继承链）
- `word/numbering.xml`（多级条款自动编号定义）
- `word/settings.xml`、`word/webSettings.xml`、`word/fontTable.xml`
- `word/header1.xml`..`headerN.xml`、`word/footer1.xml`..`footerN.xml`（奇偶页眉、红头徽标、动态页码 `PAGE`/`NUMPAGES` 域代码）
- `word/media/*`、`word/embeddings/*`、`word/theme/*`、`customXml/*`、`docProps/*`

仅当本次操作包含批注（`Rationale != ""`）且原 `.docx` 尚不存在 `word/comments.xml` 时，才对 `[Content_Types].xml`（在 `</Types>` 前插入一行 `<Override>`）和 `word/_rels/document.xml.rels`（在 `</Relationships>` 前插入一行 `<Relationship>`）执行尾部单点字符串插入。

#### 第二层：`xml.NewDecoder` + `InputOffset()` 精确字节偏移索引
对 `word/document.xml` 执行单遍只读流式扫描（`dec := xml.NewDecoder(bytes.NewReader(rawXML))`）：
- 每次读取一个 Token 前记录 `beforeOffset := dec.InputOffset()`，读取后记录 `afterOffset := dec.InputOffset()`：
  - 注意：`xml.StartElement` 的起始字节位置通过向前在 `rawXML[:afterOffset]` 中回溯对应 `<`（跳过属性值内的字面字符）获得精确 `StartByte`；对应 `xml.EndElement` 的 `afterOffset` 即为该元素的精确 `EndByte`（左闭右开区间 `rawXML[StartByte:EndByte]` 即为该节点在原文件中的完整原始 XML 字节切片）。
- 为每个 `<w:p>` 生成稳定结构路径键（例如顶层第 13 段为 `body/p[12]`，第 2 张表第 4 行第 2 列首段为 `body/tbl[1]/tr[3]/tc[1]/p[0]`），同时提取 `w14:paraId` 属性作为辅助校验锚点。
- 在每个 `<w:p>` 内部，记录每个直属 `<w:r>` 的 `[StartByte, EndByte)`、其内部 `<w:rPr>...</w:rPr>` 的原始字节切片 `RPrRaw []byte`（含字体、字号、加粗、颜色、东亚字体设置等一切细节），以及 `<w:t>` 的纯文本与字节范围（主动跳过已处于 `<w:del>` 内的 `<w:delText>` 与域指令 `<w:instrText>`）。

### 4.3 跨 `<w:r>` 锚点定位、字符级最小 Diff 与 `<w:rPr>` 原样克隆

真实客户 `.docx` 中，一句连续条款 `"违约金上限为合同总价的20%。"` 经常因为作者历史输入法上屏或拼写检查，在 XML 底层碎裂为 4 个独立的 `<w:r>`：
`["违约金上限为", "合同总价的", "20", "%。"]`。直接做 XML 字符串查找替换必然匹配失败。

引擎按以下四步执行跨 Run 手术切分：
1. **构建段落虚拟连续文本 `V` 与区间映射表**：将目标 `<w:p>` 内所有有效 `<w:r>` 的可见文本按序拼接为 `[]rune` 切片 `V`，同时维护映射表 `[]RunSpan{RunIdx, RuneStart, RuneEnd, RawStart, RawEnd, RPrRaw, HasNonTextBarrier}`（若某 `<w:r>` 内含 `<w:drawing>` 图片或 `<w:fldChar>` 域边界，标记为不可跨越屏障 `HasNonTextBarrier = true`）。
2. **锚点唯一定位**：在 `V` 中定位 `AnchorQuote`（上下文定界句）并在其范围内查找 `Original`。若匹配数为 `0` 或在无 `Occurrence` 指定时匹配数 `> 1`，立即拒绝该条操作并返回精确错误诊断，绝不盲目替换。
3. **Rune 级 Myers 最小差分**：对 `Original`（例如 `"违约金上限为合同总价的20%"`）与 `Replacement`（例如 `"违约金上限为合同总价的5%"`）计算字符级最小编辑序列：
   - 前缀 `"违约金上限为合同总价的"` 识别为 `Equal`，保持原有 `<w:r>` 不进入红线标签，版面干净清晰；
   - `"20"` 识别为 `Delete`；
   - `"5"` 识别为 `Insert`；
   - 后缀 `"%"` 识别为 `Equal`。
4. **边界 Run 样式无损克隆切分**：若差分切点落在某个 `<w:r>` 中间（例如一个 `<w:r>` 的文本是 `"总价的20%"`，切点在 `"总价的"` 之后），将该 `<w:r>` 一分为三：
   - 左保留段：`<w:r>` + 原 `RPrRaw` + `<w:t xml:space="preserve">总价的</w:t></w:r>`
   - 删除与插入红线段（继承同一份 `RPrRaw`，字号、仿宋字体与颜色与上下文分毫不差！）
   - 右保留段：`<w:r>` + 原 `RPrRaw` + `<w:t xml:space="preserve">%</w:t></w:r>`

### 4.4 标准 OOXML 修订与批注标签生成规范（Word / WPS 双端原生兼容）

1. **全局无冲突 `w:id` 分配器**：修改前预扫描 `word/document.xml` 与 `word/comments.xml` 中全部 `w:id` 整数属性（涵盖 `w:ins`、`w:del`、`w:moveFrom`、`w:moveTo`、`w:commentRangeStart`、`w:comment`），令起始计数器 `nextID = maxExistingID + 1`，杜绝与客户文档既有修订 ID 冲突。
2. **删除红线 `<w:del>`（必须使用 `<w:delText>`）**：
   > [!WARNING]
   > 根据 ECMA-376 WordprocessingML 规范，`<w:del>` 内部的文本节点**严禁使用 `<w:t>`，必须转换为 `<w:delText xml:space="preserve">`**。若误用 `<w:t>`，桌面版 Word 切换到「无标记（最终状态）」视图时仍会把已删除文字错误渲染在正文中。
3. **插入红线 `<w:ins>` 与批注区间 `<w:commentRangeStart>` / `<w:commentRangeEnd>`**：

手术前客户原始段落 XML：
```xml
<w:p w14:paraId="3A8F102B">
  <w:pPr><w:pStyle w:val="LegalClause"/><w:ind w:firstLineChars="200"/></w:pPr>
  <w:r><w:rPr><w:rFonts w:eastAsia="仿宋_GB2312"/><w:sz w:val="24"/></w:rPr><w:t>逾期付款违约金比例为合同总额的</w:t></w:r>
  <w:r><w:rPr><w:rFonts w:eastAsia="仿宋_GB2312"/><w:b/><w:sz w:val="24"/></w:rPr><w:t>20%</w:t></w:r>
  <w:r><w:rPr><w:rFonts w:eastAsia="仿宋_GB2312"/><w:sz w:val="24"/></w:rPr><w:t>。</w:t></w:r>
</w:p>
```

手术后生成的标准 OOXML（注意 `<w:pPr>`、`w14:paraId`、前后 `<w:r>` 以及加粗 `<w:rPr>` 全部原样保留）：
```xml
<w:p w14:paraId="3A8F102B">
  <w:pPr><w:pStyle w:val="LegalClause"/><w:ind w:firstLineChars="200"/></w:pPr>
  <w:r><w:rPr><w:rFonts w:eastAsia="仿宋_GB2312"/><w:sz w:val="24"/></w:rPr><w:t>逾期付款违约金比例为合同总额的</w:t></w:r>
  <w:commentRangeStart w:id="104"/>
  <w:del w:id="105" w:author="Agent Lite" w:date="2026-12-20T02:30:00Z">
    <w:r><w:rPr><w:rFonts w:eastAsia="仿宋_GB2312"/><w:b/><w:sz w:val="24"/></w:rPr><w:delText xml:space="preserve">20</w:delText></w:r>
  </w:del>
  <w:ins w:id="106" w:author="Agent Lite" w:date="2026-12-20T02:30:00Z">
    <w:r><w:rPr><w:rFonts w:eastAsia="仿宋_GB2312"/><w:b/><w:sz w:val="24"/></w:rPr><w:t xml:space="preserve">5</w:t></w:r>
  </w:ins>
  <w:r><w:rPr><w:rFonts w:eastAsia="仿宋_GB2312"/><w:b/><w:sz w:val="24"/></w:rPr><w:t xml:space="preserve">%</w:t></w:r>
  <w:commentRangeEnd w:id="104"/>
  <w:r><w:rPr><w:rStyle w:val="CommentReference"/></w:rPr><w:commentReference w:id="104"/></w:r>
  <w:r><w:rPr><w:rFonts w:eastAsia="仿宋_GB2312"/><w:sz w:val="24"/></w:rPr><w:t>。</w:t></w:r>
</w:p>
```

同时向 `word/comments.xml` 尾部 `</w:comments>` 之前增量拼接：
```xml
<w:comment w:id="104" w:author="Agent Lite" w:date="2026-12-20T02:30:00Z" w:initials="AL">
  <w:p>
    <w:r>
      <w:rPr><w:rFonts w:eastAsia="微软雅黑"/><w:sz w:val="20"/></w:rPr>
      <w:t xml:space="preserve">依据《民法典》第585条及司法解释，违约金超过实际损失30%面临调减风险，建议下调至合同总额的5%。</w:t>
    </w:r>
  </w:p>
</w:comment>
```

### 4.5 纯 Go 核心数据结构与切片器参考实现

```go
package ooxmlsurgical

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"time"
)

// RedlineOp 描述单条针对目标段落的无损修订或独立批注指令。
type RedlineOp struct {
	OpID        string    `json:"op_id"`
	ParaPath    string    `json:"para_path,omitempty"`    // 可选精确路径，如 "body/p[12]" 或 "body/tbl[0]/tr[2]/tc[1]/p[0]"
	AnchorQuote string    `json:"anchor_quote"`           // 段落内唯一定位上下文
	Original    string    `json:"original"`               // 待替换原文；为空字符串时表示纯批注或定点插入
	Replacement string    `json:"replacement"`            // 替换新文本；与 Original 相同时仅挂载批注气泡
	Rationale   string    `json:"rationale,omitempty"`    // Word 右侧批注栏显示的修订依据
	Author      string    `json:"author"`                 // 如 "Agent Lite" 或 "法务-林工"
	Initials    string    `json:"initials,omitempty"`     // 如 "AL"
	Timestamp   time.Time `json:"timestamp"`
}

// BytePatch 表示对原始 word/document.xml 的一处非重叠字节区间替换。
type BytePatch struct {
	StartByte   int
	EndByte     int
	Replacement []byte
}

// SpliceBytes 在不触碰任何未命中区间的前提下，按字节偏移倒序或分段拼接生成新 XML。
func SpliceBytes(src []byte, patches []BytePatch) ([]byte, error) {
	if len(patches) == 0 {
		return append([]byte(nil), src...), nil
	}
	sort.Slice(patches, func(i, j int) bool { return patches[i].StartByte < patches[j].StartByte })
	var out bytes.Buffer
	out.Grow(len(src) + len(patches)*256)
	cursor := 0
	for _, p := range patches {
		if p.StartByte < cursor || p.EndByte < p.StartByte || p.EndByte > len(src) {
			return nil, fmt.Errorf("overlapping or out-of-bounds OOXML byte patch [%d:%d]", p.StartByte, p.EndByte)
		}
		// 未修改段落、w:pPr、w:sectPr 100% 原始字节直拷
		out.Write(src[cursor:p.StartByte])
		out.Write(p.Replacement)
		cursor = p.EndByte
	}
	out.Write(src[cursor:])
	return out.Bytes(), nil
}

// RewriteDOCXArchive 透传所有无关 OOXML 组件，仅对命中的 XML 条目执行外科手术替换。
func RewriteDOCXArchive(rawDOCX []byte, mutatedParts map[string][]byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(rawDOCX), int64(len(rawDOCX)))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	written := make(map[string]bool, len(mutatedParts))

	for _, f := range zr.File {
		hdr := f.FileHeader
		// CreateHeader 保留原有修改时间与压缩方法；未变更文件直接拷贝解压流，绝不重解析 XML
		if replacement, mutated := mutatedParts[f.Name]; mutated {
			hdr.Method = zip.Deflate
			w, werr := zw.CreateHeader(&hdr)
			if werr != nil {
				return nil, werr
			}
			if _, werr = w.Write(replacement); werr != nil {
				return nil, werr
			}
			written[f.Name] = true
			continue
		}
		w, werr := zw.CreateHeader(&hdr)
		if werr != nil {
			return nil, werr
		}
		rc, oerr := f.Open()
		if oerr != nil {
			return nil, oerr
		}
		_, cerr := io.Copy(w, rc)
		_ = rc.Close()
		if cerr != nil {
			return nil, cerr
		}
	}

	// 新增组件（例如原文档无批注时首次新增的 word/comments.xml）
	for name, content := range mutatedParts {
		if written[name] {
			continue
		}
		w, werr := zw.Create(name)
		if werr != nil {
			return nil, werr
		}
		if _, werr = w.Write(content); werr != nil {
			return nil, werr
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// EscapeXMLText 安全转义插入到 <w:t> / <w:delText> 内的纯文本，杜绝 XML 注入。
func EscapeXMLText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
```

---

## 五、与 Agent Lite 宿主十大 SPI 的精确集成蓝图

对照宿主真实网关代码 `app/internal/modules/gateway/gateway.go`、`spi.go`、`sdk.go`、`app/internal/modules/manifest.go`、`blobstore.go` 以及 `app/internal/lanhub/hub.go`、`js_sdk.go`，`strict-word-studio` 无需改动宿主一行 Go 代码即可完整挂载十大宿主能力。

### 5.1 模块包结构与 `module.json` 清单（严守 `manifest.go` 校验规则）

> [!NOTE]
> **模块 ID 命名规范**：`app/internal/modules/manifest.go`（L267）强制执行正则 `^[a-z0-9][a-z0-9-]{0,62}$`，**`module.json` 的 `id` 字段不允许包含点号 `.`**。因此模块运行时 `id` 定为 `"strict-word-studio"`，而在扩展市场静态源 `registry.json` 的元数据与反向域名标识中映射 `com.agentlite.strict-word`。

模块包目录树：
```text
strict-word-studio-1.0.0.almod
├── module.json                                      # schema_version: 2 模块清单
├── SKILL.md                                         # 供 Agent Lite skill_read("module:strict-word-studio") 读取
├── icon.png                                         # 模块图标
├── web/
│   ├── index.html                                   # 双轨主画布（公文 Canvas 轨 + 外部 .docx 红线审阅轨）
│   ├── panel.html                                   # 项目详情页业务面板（合同版本链与待确认红线统计）
│   └── vendor/
│       ├── canvas-editor.min.js                     # MIT Hufe921/canvas-editor 离线包（~300 KB）
│       └── yjs.min.js                               # MIT Yjs CRDT 离线包（~65 KB）
└── backend/
    ├── darwin-arm64/strict-word-sidecar             # CGO_ENABLED=0 纯 Go 手术刀红线与 GB/T 9704 引擎
    ├── darwin-amd64/strict-word-sidecar
    ├── linux-amd64/strict-word-sidecar
    └── windows-amd64/strict-word-sidecar.exe
```

完整 `module.json` 规范（全部字段均通过 `modules.ValidateManifest` 校验）：
```json
{
  "schema_version": 2,
  "id": "strict-word-studio",
  "name": "严格排版 Word 工坊",
  "version": "1.0.0",
  "min_host_version": "0.8.0",
  "author": "Agent Lite Team",
  "seed": "crimson",
  "description": "纯内网国标公文（GB/T 9704 22×28 / 红头文件）与法务合同零损红线修订（<w:ins>/<w:del>）多人协同扩展 [com.agentlite.strict-word]",
  "icon": "icon.png",
  "permissions": {
    "llm": {
      "tiers": ["fast", "default", "quality"],
      "max_output_tokens": 4096,
      "daily_token_limit": 200000
    },
    "storage": { "max_mb": 256 },
    "project_read": { "scope": "current" },
    "lan": true,
    "native_execution": true
  },
  "pages": [
    {
      "id": "editor",
      "title": "严格 Word 工坊",
      "subtitle": "国标公文排版 · 合同无损红线修订",
      "entry": "web/index.html",
      "board": true,
      "surface": { "enabled": true, "width": 980, "height": 720 }
    }
  ],
  "project_categories": [
    {
      "id": "legal-gov-docs",
      "label": "公文与合同审阅",
      "description": "GB/T 9704 标准公文起草、法务合同红线修订与版本审计",
      "sort_order": 25
    }
  ],
  "project_panels": [
    {
      "id": "redline-overview",
      "slot": "project.businessPanel",
      "categories": ["legal-gov-docs"],
      "entry": "web/panel.html",
      "height": 320,
      "scroll_to_container": true
    }
  ],
  "artifact_types": [
    {
      "slug": "strict-word",
      "title": "严格排版 Word (Strict DOCX)",
      "detect": "strict-word/manifest.json",
      "content_dir": "strict-word",
      "entry": "web/index.html"
    }
  ],
  "backend": {
    "type": "sidecar",
    "protocol": "http-v1",
    "activation": "on_demand",
    "executables": {
      "darwin-arm64": "backend/darwin-arm64/strict-word-sidecar",
      "darwin-amd64": "backend/darwin-amd64/strict-word-sidecar",
      "linux-amd64": "backend/linux-amd64/strict-word-sidecar",
      "windows-amd64": "backend/windows-amd64/strict-word-sidecar.exe"
    }
  },
  "actions": [
    {
      "name": "inspect_docx",
      "description": "无损解析 .docx 段落路径索引（body/p[i]、表格坐标）、页面版心参数及既有修订与批注列表",
      "handler": "sidecar",
      "read_only": true,
      "expose_to_agent": true,
      "params_hint": "{\"blob_id\":\"<32位hex>\"}"
    },
    {
      "name": "apply_redlines",
      "description": "在原始 .docx 上执行纯 Go 手术刀式修订，注入原生 Word <w:ins>/<w:del> 与批注气泡并返回新 blob_id",
      "handler": "sidecar",
      "read_only": false,
      "expose_to_agent": true,
      "params_hint": "{\"base_blob_id\":\"...\",\"author\":\"Agent Lite\",\"ops\":[{\"para_path\":\"body/p[12]\",\"anchor_quote\":\"...\",\"original\":\"20%\",\"replacement\":\"5%\",\"rationale\":\"...\"}]}"
    },
    {
      "name": "accept_reject_revision",
      "description": "按 w:id 批量接受或拒绝 .docx 中的原生 <w:ins>/<w:del> 修订节点，生成定稿清样 .docx",
      "handler": "sidecar",
      "read_only": false,
      "expose_to_agent": true,
      "params_hint": "{\"base_blob_id\":\"...\",\"decisions\":[{\"revision_id\":\"105\",\"accept\":true}]}"
    },
    {
      "name": "compile_gbt9704",
      "description": "将公文模板与结构化正文编译为严格符合 GB/T 9704-2012（22行×28字、红头、奇偶页码）的标准 .docx",
      "handler": "sidecar",
      "read_only": false,
      "expose_to_agent": true,
      "params_hint": "{\"template\":\"notice|request|letter|minutes\",\"header_org\":\"...\",\"doc_no\":\"...\",\"title\":\"...\",\"elements\":[...]}"
    },
    {
      "name": "export_docx",
      "description": "导出指定版本 blob_id 的 .docx 下载地址与校验摘要（支持带红线审阅版或接受修订后的定稿清样）",
      "handler": "sidecar",
      "read_only": true,
      "expose_to_agent": true,
      "params_hint": "{\"doc_id\":\"...\",\"mode\":\"redlined|clean_accepted\"}"
    }
  ],
  "skill": {
    "name": "strict-word-studio",
    "entry": "SKILL.md"
  }
}
```

### 5.2 十大宿主 SPI 对接总表

| 宿主 SPI 命名空间 | 底层网关路由 / 机制（`gateway/spi.go` & `sdk.go`） | 在 `strict-word-studio` 中的具体职责 |
|---|---|---|
| `1. AgentLite.context` | `GET /v1/host/context` | 读取当前 `module_id`、`instance_id`、`project_id` 与已授权 `permissions` 位图（确认 `lan` 与 `storage` 已就绪）。 |
| `2. AgentLite.theme` | `GET /v1/host/theme` + `onThemeChange` | 实时同步外壳工具栏与左右侧栏 `--al-*` CSS 变量（`paper` / `softdark` / `dark` / `glass` 四套皮肤）；中间物理 A4 纸面锁定印刷级白底 `#FFFFFF`、黑字 `#000000` 与国标红头 `#FF0000`（暗色皮肤下仅降低纸张外围阴影亮度，绝不污染导出颜色）。 |
| `3. AgentLite.lan` | `POST /v1/lan/rooms/open`、`POST /v1/lan/rooms/discover`（UDP `19822`）、`GET /v1/lan/ws/<roomId>?ticket=...`、`/v1/lan/ws/_remote` | 在严格 `connect-src 'self'` CSP 下建立同源回环 WebSocket 隧道，承载 **Yjs CRDT 增量状态与 `RedlineOp` 实时广播**。 |
| `4. AgentLite.collab` | `mountOverlay`（动态加载 `/_sdk/agentlite-collab.js`）+ `POST /v1/agent/activity` | 渲染 60–120Hz 弹簧平滑多人彩色小人名光标（`PeerPalette` 10 色）与 `✦ Agent Lite` 皇家紫（`#7C3AED`）950ms 彗星尾迹、聚光灯脉冲及修订动作徽章。 |
| `5. AgentLite.blobs` | `POST/GET/DELETE /v1/storage/blobs` + 同源只读 `GET /m-blob/strict-word-studio/<id>` | 内容寻址存储不可变 `.docx` 二进制快照与 Yjs 压缩检查点（SHA-256 前 16 字节 32 位 hex ID，单次上传上限 `32 MiB`，模块配额 `256 MB`）。 |
| `6. AgentLite.storage` | `GET/PUT/DELETE /v1/storage/kv/<key>` | 持久化文档元数据索引 `doc:<docId>`（记录 `base_blob_id`、`head_blob_id`、修订版本有向链、公文模板参数与房间绑定关系）。 |
| `7. AgentLite.actions` | `POST /v1/actions/<name>` -> `http-v1` Sidecar `POST /actions/<name>` | WebView 与主会话 Agent 统一调用本地纯 Go Sidecar 执行 `inspect_docx`、`apply_redlines`、`accept_reject_revision`、`compile_gbt9704` 与 `export_docx`。 |
| `8. AgentLite.llm` | `POST /v1/llm/chat`（支持 SSE `stream: true`）+ `GET /v1/llm/usage` | 页内选中单条合同条款直接流式调用宿主已配置大模型（`tier: "quality"`）做风险速查与公文语病校对，全程不暴露任何宿主 API Key。 |
| `9. AgentLite.agent` | `POST /v1/agent/wake`（`deliver: "send" \| "draft"`，`blob_ids`） | 点击「交由主会话 Agent 全文审阅」时唤醒绑定的 Agent Lite 会话，将当前 `.docx` `blob_id` 与审阅要求送入多步推理循环。 |
| `10. AgentLite.project` & `AgentLite.ui` | `GET /v1/project/current`、`POST /v1/ui/{open-page,open-surface,toast,clipboard,open-external}` | 关联当前项目上下文；一键复制局域网协同口令到剪贴板（`ui.copyText`）、弹出桌面悬浮审阅窗（`ui.openSurface`）及原生系统提示（`ui.toast`）。 |

### 5.3 在严格 `connect-src 'self'` CSP 下桥接 Yjs CRDT 与 `AgentLite.lan`

阅读 `app/internal/modules/gateway/gateway.go`（L121）与 `app/internal/lanhub/hub.go`（L681–L828）可见两个必须严密适配的底层约束：
1. **CSP 跨域直连封锁**：模块页面运行于 `http://127.0.0.1:<gatewayPort>/m/strict-word-studio/<gen>/web/index.html`，响应头强制 `connect-src 'self'`。若直接使用社区版 `y-websocket` 连接同事局域网 IP（如 `ws://192.168.10.24:54321`），浏览器会立即拦截并报 CSP 违规。
   - **合规路径**：房主调用 `AgentLite.lan.openRoom(...)` 拿到同源 `local_ws_url`；局域网同事通过 `AgentLite.lan.discover()`（UDP `19822` 广播探测）发现房间 `ws_url` 后，调用 `AgentLite.lan.wsUrlForRoom(remoteRoom.ws_url, myName)`。`sdk.go`（L237）自动申请 60 秒一次性 `wsTicket` 并返回同源地址 `ws://127.0.0.1:<gatewayPort>/v1/lan/ws/_remote?ticket=...&ws_url=...`，由宿主 Go 网关 `proxyRemoteLANWS`（`spi.go` L542，内置 RFC1918 私网与 Tailscale `100.64.0.0/10` 白名单校验 `isSafeLANWebSocketTarget`）在内核态转发流量，100% 满足 `connect-src 'self'`。
2. **可靠帧信封与 64 条环形日志压缩**：`lanhub.Room.peerReadLoop`（`hub.go` L687）仅解析 JSON 文本帧，且 `spi.go`（L604 `looksUnreliableTick`）会将 `tick`/`cursor`/`entity` 走不可靠快通道丢包降级，唯独 `type: "event"` 走 `SendReliable` 并在服务端 `Room.eventLog` 中缓存最近 **64 条** 历史事件（新成员握手收到 `hello` 帧时自动回放）。

基于上述机制，前端必须使用如下自定义 `AgentLiteLanYjsProvider` 封装 Yjs 二进制更新（Base64 装入 `event` 可靠帧 + 每 40 次更新自动向 `AgentLite.blobs` 写入压缩检查点，彻底规避 64 条环形缓冲区溢出丢帧）：

```javascript
// web/lan-yjs-provider.js — 100% 适配 AgentLite.lan 与 lanhub.Room 可靠事件协议
export class AgentLiteLanYjsProvider {
  constructor(ydoc, docId, { wsUrl, isHost = false }) {
    this.ydoc = ydoc;
    this.docId = docId;
    this.wsUrl = wsUrl;
    this.isHost = isHost;
    this.opCountSinceCheckpoint = 0;
    this.ws = new WebSocket(wsUrl);

    this._onLocalUpdate = (updateU8, origin) => {
      if (origin === 'lan-remote') return;
      this._sendEvent('yjs_update', { b64: u8ToBase64(updateU8) });
      this.opCountSinceCheckpoint++;
      if (this.isHost && this.opCountSinceCheckpoint >= 40) {
        this._publishBlobCheckpoint().catch(() => {});
      }
    };
    this.ydoc.on('update', this._onLocalUpdate);

    this.ws.addEventListener('message', async (ev) => {
      const msg = JSON.parse(ev.data);
      if (msg.type === 'hello') {
        // 1. 先恢复 eventLog 中最新的二进制检查点，再按序重放后续增量事件
        const events = (msg.events || []).filter(e => e.target_id === this.docId);
        const lastCpIdx = events.findLastIndex(e => e.kind === 'yjs_checkpoint');
        if (lastCpIdx >= 0 && events[lastCpIdx].payload?.blob_id) {
          await this._loadBlobCheckpoint(events[lastCpIdx].payload.blob_id);
        }
        for (let i = Math.max(0, lastCpIdx + 1); i < events.length; i++) {
          this._applyRoomEvent(events[i]);
        }
        // 2. 主动发起 Sync Step 1 状态向量对齐，弥补任何间隔差异
        this._sendEvent('yjs_sync_step1', {
          sv_b64: u8ToBase64(Y.encodeStateVector(this.ydoc)),
        });
      } else if (msg.type === 'event' && msg.event?.target_id === this.docId) {
        await this._applyRoomEvent(msg.event);
      }
    });
  }

  _sendEvent(kind, payload) {
    if (this.ws.readyState !== WebSocket.OPEN) return;
    this.ws.send(JSON.stringify({
      type: 'event',
      event: { kind, target_id: this.docId, payload },
    }));
  }

  async _applyRoomEvent(ev) {
    const p = ev.payload || {};
    if (ev.kind === 'yjs_update' && p.b64) {
      Y.applyUpdate(this.ydoc, base64ToU8(p.b64), 'lan-remote');
    } else if (ev.kind === 'yjs_sync_step1' && p.sv_b64 && this.isHost) {
      const diff = Y.encodeStateAsUpdate(this.ydoc, base64ToU8(p.sv_b64));
      if (diff.byteLength > 2) {
        this._sendEvent('yjs_sync_step2', { diff_b64: u8ToBase64(diff) });
      }
    } else if (ev.kind === 'yjs_sync_step2' && p.diff_b64) {
      Y.applyUpdate(this.ydoc, base64ToU8(p.diff_b64), 'lan-remote');
    } else if (ev.kind === 'yjs_checkpoint' && p.blob_id) {
      await this._loadBlobCheckpoint(p.blob_id);
    }
  }

  async _publishBlobCheckpoint() {
    this.opCountSinceCheckpoint = 0;
    const snap = Y.encodeStateAsUpdate(this.ydoc);
    const desc = await window.AgentLite.blobs.put(snap, 'application/octet-stream');
    this._sendEvent('yjs_checkpoint', { blob_id: desc.id });
  }

  async _loadBlobCheckpoint(blobId) {
    const res = await fetch('/m-blob/strict-word-studio/' + encodeURIComponent(blobId));
    if (!res.ok) return;
    const buf = new Uint8Array(await res.arrayBuffer());
    Y.applyUpdate(this.ydoc, buf, 'lan-remote');
  }

  destroy() {
    this.ydoc.off('update', this._onLocalUpdate);
    this.ws.close();
  }
}

function u8ToBase64(u8) {
  let s = '';
  for (let i = 0; i < u8.length; i += 0x8000) {
    s += String.fromCharCode.apply(null, u8.subarray(i, i + 0x8000));
  }
  return btoa(s);
}

function base64ToU8(b64) {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}
```

### 5.4 基于 `AgentLite.blobs` 与 `AgentLite.storage` 的不可变 `.docx` 版本链

对照 `app/internal/modules/blobstore.go`（L45–L106）与 `app/internal/modules/gateway/spi.go`（L136–L248）：
1. **内容寻址自动去重**：调用 `window.AgentLite.blobs.put(docxUint8Array, "application/vnd.openxmlformats-officedocument.wordprocessingml.document")` 时，网关将数据落盘至 `modules_data/strict-word-studio/blobs/<id>.bin`，其中 `<id>` 为 `hex(sha256(data)[:16])`（32 位小写十六进制字符串）。相同字节内容的 `.docx` 快照天然幂等去重，且可通过同源只读路由 `GET /m-blob/strict-word-studio/<id>`（附带 `Content-Security-Policy: sandbox` 响应头）直接下载或喂给分页预览器。
2. **版本有向链 KV 索引**：`window.AgentLite.storage.set("doc:" + docId, docRecord)` 在模块隔离 KV 中记录从客户原始导入件（`base_blob_id`）到历次红线修订件（`head_blob_id`）的完整审计谱系：

```json
{
  "doc_id": "contract_2026_09",
  "mode": "ooxml_redline",
  "title": "核心设备采购框架合同（对方初稿）.docx",
  "room_id": "sw_contract_2026_09",
  "base_blob_id": "4f8a9c12e03b71d4a88201f9c3e56b10",
  "head_blob_id": "9d21b40ce7712a08f45109bc2e88a341",
  "revisions": [
    {
      "rev": 1,
      "blob_id": "4f8a9c12e03b71d4a88201f9c3e56b10",
      "author": "客户原件导入",
      "op_count": 0,
      "created_at": "2026-12-20T02:15:00Z"
    },
    {
      "rev": 2,
      "blob_id": "9d21b40ce7712a08f45109bc2e88a341",
      "parent_blob_id": "4f8a9c12e03b71d4a88201f9c3e56b10",
      "author": "Agent Lite",
      "op_count": 3,
      "summary": "修订违约金上限、争议管辖地与验收逾期默示条款",
      "created_at": "2026-12-20T02:30:00Z"
    }
  ]
}
```

### 5.5 分页语义锚点光标与 `✦ Agent` 红线彗星轨迹（`AgentLite.collab`）

查看 `app/internal/lanhub/js_sdk.go`（L157 `capturePointerSemantic` 与 L205 `findSemanticElement`）可知，宿主协同浮层原生识别 DOM 上的 `data-collab-anchor="<key>"` 属性，自动将其编码为 `target_key: "anchor:<key>"` 及元素包围盒内的归一化相对坐标 `(rx, ry)`。

- **跨分辨率与跨缩放比例精确对齐**：
  - 在轨 B（OOXML 分页审阅视图）中，直接为每张 A4 纸容器标注 `data-collab-anchor="page:1"`，为每个段落与单元格块标注 `data-collab-anchor="p:body/p[12]"`。
  - 在轨 A（`canvas-editor` `<canvas>` 画布）中，由于 Canvas 内部无子 DOM 节点，前端在 `<canvas>` 上方叠加一层 `pointer-events: none`（或透明穿透）的轻量语义热区镜像层，按当前可见页的页面矩形与段落行高同步生成 `<div data-collab-anchor="page:2" style="...">`。这样无论甲乙双方屏幕是 `1440×900` 缩放 `100%` 还是 `2560×1600` 缩放 `150%`，同事的彩色小人名鼠标都能精确落在同一页的同一行字上。
- **Agent 手术刀修订实时彗星轨迹回传**：
  当 Sidecar 执行 `apply_redlines` 逐条审阅合同时，按段落顺序通过 `POST <AGENTLITE_HOST_URL>/v1/agent/activity`（携带 `Authorization: Bearer <AGENTLITE_MODULE_TOKEN>`）发射 `AgentTrajectoryEvent`：
  ```json
  {
    "room_id": "sw_contract_2026_09",
    "activity": {
      "actor_id": "agent:strict-word",
      "actor_name": "✦ Agent Lite 法务审阅",
      "color": "#7C3AED",
      "phase": "act",
      "action_kind": "edit_file",
      "surface": "strict-word:contract_2026_09",
      "target_key": "anchor:p:body/p[12]",
      "target_label": "第12条 违约责任",
      "rx": 0.62,
      "ry": 0.45,
      "has_rel": true,
      "summary": "已注入修订红线：违约金比例 20% → 5%（附民法典第585条批注）"
    }
  }
  ```
  所有在线法务同事与房主画面将同步看到皇家紫 `✦ Agent Lite 法务审阅` 光标沿阻尼弹簧轨迹（`omega = 14.0`）滑向第 12 条段落，触发聚光灯脉冲并实时浮现红线修订标记。

### 5.6 暴露给 Agent Lite 主会话的 `SKILL.md` 路由契约

模块根目录下的 `SKILL.md` 明确划分与 Tier 1（`artifact_manage`）、Tier 2（`artifact_studio` `type: "docs"`）的调用分流规则，防止 Agent 误用重型工具：

```markdown
---
name: strict-word-studio
description: 严格排版模式 Word 扩展（GB/T 9704 党政公文 22行×28字/红头文件，以及外部客户合同 .docx 原件零格式损耗原生 <w:ins>/<w:del> 红线修订）。
---

# Strict Word Studio 调用准则

1. **三层路由判断（严禁越级滥用）**：
   - 用户仅需阅读 `.docx` 或做文字问答/轻量划词评审 → 直接使用内置 `artifact_manage` / `artifact_comment`（Tier 1）。
   - 用户需要撰写普通方案、PRD、纪要或多页签协作文档，无严格公文版心或外部客户 `.docx` 原件保真要求 → 使用 `artifact_studio`（`type: "docs"`，Tier 2）。
   - **仅在以下两类场景调用本模块（`module_control`，`module_id: "strict-word-studio"`）**：
     - 场景 A：起草符合 **GB/T 9704-2012** 标准的正式公文/红头文件，或含锁定控件与跨页重复表头的制式合同 → 调用 `compile_gbt9704`。
     - 场景 B：审阅修订外部第三方发来的 `.docx` 合同/标书原件，要求保留原件 100% 既有格式并输出带 Word 原生「审阅 → 修订」红线（`<w:ins>`/`<w:del>`）与批注气泡的 `.docx` → 先调用 `inspect_docx` 获取精确 `para_path` 与原文锚点，再调用 `apply_redlines`。

2. **外部合同无损红线三步标准流**：
   - 第一步：调用 `inspect_docx({"blob_id": "..."})`，读取段落结构路径（如 `body/p[12]`、`body/tbl[0]/tr[3]/tc[1]/p[0]`）与精确可见文本。
   - 第二步：构造 `ops` 数组，每条修订必须包含可唯一定位的 `anchor_quote`、与原文字节一致的 `original`、修改后的 `replacement` 及法务依据 `rationale`，调用 `apply_redlines`。严禁整段重写未修改的句子，保持红线最小化。
   - 第三步：待人工在工坊画布或桌面 Word 确认后，调用 `export_docx` 获取带红线审阅版下载链接，或先调用 `accept_reject_revision` 生成接受全部修订后的正式签署版清样 `.docx`。
```

### 5.7 工程验收硬指标清单

| 验收项 | 判定标准 |
|---|---|
| **零外网依赖** | 拔断网线或配置防火墙全禁公网出站（仅放行 `127.0.0.1` 与局域网网段）状态下，模块加载、公文排版、红线注入、多人彩标与 `.docx` 导出 100% 正常，浏览器控制台 0 网络报错、0 CSP 违规。 |
| **外部 `.docx` 字节级无损度** | 取含页眉企业 Logo、奇偶页脚动态页码、三级自定义自动编号、跨页表格、浮动公章 PNG 及既有第三方修订的真实复杂合同 `.docx`，经 `apply_redlines` 修改其中 3 处条款后解包比对：`styles.xml`、`numbering.xml`、`header*.xml`、`footer*.xml`、`media/*` 的 SHA-256 哈希与原件 **100% 一致**。 |
| **桌面 Word / WPS 双向兼容** | 手术后导出的 `.docx` 在 Microsoft Word（macOS / Windows）与金山 WPS Office 中直接打开无任何「文件已损坏/需要恢复」弹窗；切换「所有标记 / 无标记 / 原始状态」视图时，`<w:ins>`、`<w:delText>` 与右侧批注气泡显示完全正常。 |
| **GB/T 9704 版心精度** | `compile_gbt9704` 导出的 `.docx` 在安装了 `仿宋_GB2312` 与 `方正小标宋简体` 的内网终端打开时，A4 版心严格为 `156mm × 225mm`，满页正文严格为 `22行 × 28字`，跨页表格自动重复表头，奇偶页码 `"— 1 —"` 左右留空符合国标。 |
| **编译与许可证纯净度** | Go Sidecar 通过 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build` 静态交叉编译；前端依赖树仅含 MIT / 纯净 Apache-2.0 代码，零 AGPLv3 传染包、零闭源限流 SDK、零遥测代码。 |

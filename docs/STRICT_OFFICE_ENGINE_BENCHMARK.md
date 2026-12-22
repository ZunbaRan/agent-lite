# 严肃版式 Office（Word 为主）开源引擎选型对比与持续评测记录

> **用途**：长期跟踪并定期复测开源/自托管严肃版式 Office 引擎的真实格式还原度、架构轻量化程度与协议兼容性，作为独立开源项目及 Agent Lite 后续严肃 Office 模组选型的唯一基线文档。
>
> **评测原则**：同一份高复杂度中文 `.docx` 压测原件真机渲染 + Retina 逐页核验；**不看宣传页，只看实际渲染结果**。

---

## 一、标准压测原件与复测方法

- **压测原件**：[complex_torture_test.docx](benchmark/strict-word/complex_torture_test.docx)
- **生成脚本**：[generate_complex_docx.py](benchmark/strict-word/generate_complex_docx.py)

每次复测执行以下 10 项核心维度打分（每项 0–1 分，满分 10 分）：

| # | 压测维度 | OOXML 关键特征 | 常见翻车点 |
| :-: | :--- | :--- | :--- |
| 1 | **红头公文头与双横线** | `GB/T 9704` A4、`28pt` 红字、`<w:pBdr><w:bottom w:val="double" w:color="C00000"/>` | 双线丢失或退化为单线 |
| 2 | **首页不同与动态页码** | `<w:titlePg/>`、灰色底线页眉、`PAGE` / `NUMPAGES` 域代码 | 第 1 页误显页眉、页码读成静态缓存或整区缺失 |
| 3 | **段落提示框与行内样式** | 4pt 蓝左边框 + 灰底纹、`w:highlight`、`w:u w:val="wave"`、首行缩进 2 字符 | 边框底纹丢失、波浪线变直线或压字 |
| 4 | **中文多级自动编号** | `word/numbering.xml` 的 `chineseCountingThousand`（`一、` → `一.1` → `(1)`） | 降级为阿拉伯数字 `1、` 或扁平塌陷为全 `1.` |
| 5 | **Word 原生修订** | `<w:del>` + `<w:ins>` 含作者与时间戳 | 丢失审阅标记，甚至静默吞掉修订正文 |
| 6 | **Word 原生批注** | `word/comments.xml`（正文段 + 跨页表内小计行各 1 条） | 批注丢失、表内批注无法锚定、气泡中文行高叠压 |
| 7 | **跨页复杂合并表格** | 18 行表、`<w:tblHeader/>` 重复表头、`<w:cantSplit/>`、`<w:vMerge/>`、`<w:gridSpan/>`、内竖虚线 | 不分页撑破 A4、跨页不重复表头、孤立表头、虚线变实线 |
| 8 | **页底脚注** | `word/footnotes.xml`（上标 `¹` + 页底分隔短横线 + 注释正文） | 只画上标不画页底正文，或误落到末页页底 |
| 9 | **嵌入式图表与签章页** | 硬分页符后高清 PNG 柱状图 + 双栏签章表 + 红色圆形公章 | 固定行距 `lineRule="exact"` 裁剪图片或比例失真 |
| 10 | **纯内网轻量化架构** | 无 Docker、无云端、纯浏览器/嵌入式可行性、源码体积与可维护性 | 重型服务端（>1 GB）或强绑重型桌面壳 |

---

## 二、首轮 + 二轮实测总榜（评测日期：2026-12-20）

| 梯队 | 引擎 / 项目 | 评测版本 / 日期 | 协议 | 核心技术栈 | 格式得分 | 架构形态与体量 | 核心优势 | 实测短板 / 复测关注点 |
| :-: | :--- | :--- | :--- | :--- | :-: | :--- | :--- | :--- |
| **T0** | **ONLYOFFICE DocumentServer** | `latest` (`arm64`) / 2026-12-20 | AGPLv3 | C++/JS 服务端 + Canvas | **10.0** | Docker 服务端（~1.5 GB） | 全项对齐桌面 MS Word，连 `lineRule="exact"` 裁剪都一致 | 重服务端，不适合轻量嵌入 |
| **T0** | **WordCraft** (`storytold/wordcraft`) | `v0.21.0-nightly` / 2026-12-20 | **Apache-2.0** | 纯 Rust Clean-Room | **10.0** | 原生桌面包（macOS zip 114 MB） | 非 Docker 唯一满分，P1 脚注/中文编号/动态页码/修订批注全过；自带 `--control` & MCP | 持续关注其 **WASM 浏览器轻量化嵌入** 进展 |
| **T0.5** | **GenOffice** (`genspark-ai/genoffice`) | `v0.14.1121` / 2026-12-20 | **Apache-2.0** | React + TipTap v3 + 自研 OOXML/分页核 | **9.4** | **纯浏览器零 Docker**（核心引擎 3.3 MB TS，去自带字体后很轻） | **纯浏览器综合第一**：四角裁切线、中文编号、动态页码、虚线表、缺失字体替代提示、字节级 `paragraph-patch` 保存；全家桶含 Docs/Slides/PDF/Sheets | 复测关注：① P1 底孤立表头修复；② 脚注落回 P1 页底；③ Sheets 摆脱原生 Rust 依赖或平滑封装 |
| **T1** | **VibeOffice** (`tcchen2026/VibeOffice`) | `main` / 2026-12-20 | **Apache-2.0** | 零依赖纯 Vanilla JS 静态页 | **9.0** | **极致轻量**：Word 仅 2.0 MB，三件套打包仅 7.65 MB | 体积保真比全场第一；居然完整画出 P1 精准脚注、红双线、四角裁切线、横纵标尺与虚线合并表 | Office 2003 外观；中文编号退化数字；批注气泡中文行高略挤 |
| **T1** | **EigenPal DOCX Editor** (`@eigenpal/docx-editor`) | `v1.9.0` / 2026-12-20 | Apache-2.0 (Core) | React + ProseMirror + OOXML | **8.8** | 纯浏览器 npm 包（8.7 MB 源码/产物） | 纯浏览器中**跨页拆表 + 重复表头 + 重复纵合并标签**表现最利落，带横纵标尺 | 复测关注：页底脚注渲染、中文大写编号支持 |
| **T1** | **SuperDoc** (`superdoc`) | `v2.42.0` / 2026-12-20 | AGPLv3 / 商业 | ProseMirror + OOXML | **8.7** | 纯浏览器 npm 包（19 MB） | 中文编号（`一、` / `一.1`）准确，现代审阅右栏质感好 | 脚注底栏与页脚动态页码未渲染；AGPLv3 限制 |
| **T2** | **CasualOffice · OpenDoc** (`CasualOffice/opendoc`) | `online` / 2026-12-20 | **Apache-2.0** | 纯 Rust → WASM | **7.8** | 纯浏览器 WASM | 纯 Rust WASM 直接跑在浏览器，现代 Ribbon 与表内批注可用 | 缺页眉/页脚/脚注，红双线退化单线，波浪线压字；可半年后复测 |
| **备注** | **HermesOffice** (`criptogus/HermesOffice`) | `v0.9.0` / 2026-12-20 | Apache-2.0 | GenOffice 早期分支 | — | 同 GenOffice 架构 | 与 GenOffice 共用 `@genoffice/docx-engine` | 更新节奏大幅落后于上游 GenOffice，直接跟踪 GenOffice 即可 |
| **淘汰** | **docx-preview** | `v0.4.1` / 2026-12-20 | MIT | 轻量 DOM 渲染器 | **6.0** | ~100 KB | 只读快览极快 | 无真分页（长表撑破 A4）、不可编辑 |
| **淘汰** | **canvas-editor + plugin-docx** | `v1.4.0` / 2026-12-20 | MIT | Canvas 2D | **3.5** | ~300 KB | 仅适合自建固定 JSON 模板（病历/表单） | 导入外部 `.docx` **静默吞掉修订正文**、丢红双线/提示框/编号/重复表头 |

---

## 三、当前选型结论（2026-12-20）

1. **当前首选工程落地基座**：**`GenOffice`**（Apache-2.0）
   - 纯浏览器渲染器可脱离 Electron 直接运行（`vite.renderer.config.ts` 原生分离）；
   - 格式还原度在纯浏览器方案中排第一（9.4/10），且 `paragraph-patch` 字节级局部写回极度契合 AI Agent 协同改稿；
   - 不止 Docs，同时覆盖 Slides、PDF、Sheets、Markdown、HTML，便于一次性拼齐严肃办公场景。
2. **长期重点观察对象**：
   - **`WordCraft`**（Apache-2.0，纯 Rust 10/10）：一旦官方 WASM 嵌入包成熟，可作为下一代零误差纯浏览器候选。
   - **`VibeOffice`**（Apache-2.0，7.65 MB 零依赖）：若未来需要极小包体或自研纯 JS 排版内核，它的脚注/分页/OOXML 实现极具参考价值。

---

## 四、后续定期复测日志模板

后续每 1–3 个月复测时，在下方追加记录，不覆盖历史行：

### 2026-12-20（基线建档）
- 完成 9 款引擎跨两轮实机对比，确立 `GenOffice` 为现阶段独立开源协作办公项目的严肃 Office 底座，`WordCraft` 与 `VibeOffice` 列为长期观察对象。
- 关键发现：测试脚本第一版在 `w:docDefaults` 中误设 `lineRule="exact"`，暴露了 ONLYOFFICE（与桌面 MS Word 一致）对行内图片按固定行高裁剪的严格行为；现已将 `generate_complex_docx.py` 中图片段落显式设为 `lineRule="auto"`，保证后续复测口径一致。

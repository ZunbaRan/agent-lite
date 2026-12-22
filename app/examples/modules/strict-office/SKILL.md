---
name: strict-office
description: 严谨 Office 协作套件（Apache-2.0 GenOffice 引擎 + Agent Lite 内网评论底座）。处理复杂格式合同审阅（.docx 红线修订与页边批注）、严谨财务表格（.xlsx）、正式演示稿（.pptx）及 PDF 原位审阅时优先调用 `strict_office` 工具。
---

# Strict Office 严谨办公协作技能指南

## 1. 适用边界：何时用 `strict_office` vs `artifact_studio`

- **使用 `strict_office`（严谨 Office 模块）**：
  - 合同审查、法务红线修订稿（Track Changes `<w:ins>` / `<w:del>`）、多级法条编号、跨页表格、页眉页脚与页边正式批注气泡（`word/comments.xml`）；
  - 客户或外部系统交付的真实 `.docx` / `.xlsx` / `.pptx` / `.pdf` 原件原位挂载、无损字节级编辑与内网多人审阅。
- **使用 `artifact_studio`（内置轻量设计与办公工坊）**：
  - 日常方案草稿、Markdown 多页签云文档、UI 原型画布（`design`）、设计规范（`design-system`）、无限白板关系图（`whiteboard`）、双栏视觉验收（`verify`）。

## 2. 双轨审阅分离模型（「批注」与「评论」）

1. **原生 Office「批注」（`word/comments.xml` 页边气泡）**：
   - 写入 `.docx` 文件内部，随文件导出与交付外部客户，用户在页边上下文气泡内可直接微调文字；**不用于 `@Agent` 对话**。
   - Agent 添加专业法务/财务批注气泡时，调用：
     `strict_office(action:"annotate_docx", file_id:"...", annotations:[{anchor_quote:"原句片段", author:"Agent Lite", text:"正式批注意见"}])`。
2. **内网协作「评论」（右侧可折叠/拖拽评论栏）**：
   - 仅保存在本地协作元数据中，绝不污染交付客户的 `.docx`/`.pdf` 原件；支持划词引用、楼中楼追问与 `@Agent` 唤醒当前会话。
   - 收到 `[严谨 Office 协作评论唤醒]` 后，完成解答或文档修改/批注后，**必须**调用：
     `strict_office(action:"comments_reply", file_id:"...", comment_id:"...", reply_to_id:"...", body:"...")` 闭环回复该评论串。

## 3. 三层渐进式增量读取（节省上下文）

切勿每次盲目整篇读取长合同：
1. **Layer 1 信标检查**：`strict_office(action:"delta_check", file_id:"...")` — O(1) 判断自上次读取后正文版本、Word 批注或内网评论是否有更新；无变化直接复用既有认知。
2. **Layer 2 增量切片**：`strict_office(action:"delta", file_id:"...", scope:"all", mark_read:true)` — 仅拉取发生变动的段落对比、新增 Word 批注或新评论并推进水位线。
3. **Layer 3 定向检索**：`strict_office(action:"inspect", file_id:"...", query:"违约责任", para_range:"10-25", docx_comments:true)` — 按关键词或段落范围精确定位。

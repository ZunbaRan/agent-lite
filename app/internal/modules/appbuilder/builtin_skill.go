package appbuilder

const (
	BuiltinModuleID      = "artifacts-builder"
	BuiltinModuleVersion = "1.0.0"
)

const builtinSkillMarkdown = `---
name: artifacts-builder
description: 100% 离线纯 Go 全栈微应用工坊（React 18 TSX + Three.js + Recharts + D3 + Mermaid + Twind + 响应式 SQLite 数据库 + 跨产物嵌套 + 一键固化为桌面 .almod v3 模块）。用于构建交互式业务小工具、数据看板、台账/预算计算器、3D 可视化与多步表单应用。
---

# 应用工坊（Artifacts Builder）使用指南

## 1. 三套产物工具分工边界

- **` + "`strict_office`" + `**：在位读写与审阅字节级保真的原生 ` + "`.docx / .xlsx / .pptx / .pdf`" + ` 办公原件及 Word 页边批注气泡。
- **` + "`artifact_studio`" + `**：协作式云文档 ` + "`docs`" + `、无限画布 HTML 画板 ` + "`design`" + `、设计规范 ` + "`design-system`" + `、幻灯片 ` + "`slides`" + `、多表公式表格 ` + "`sheets`" + `、白板 ` + "`whiteboard`" + ` 与双栏验收 ` + "`verify`" + `。
- **` + "`artifact_builder`" + `（本模块）**：构建拥有**真实本地 SQLite 状态、乐观并发事务、实时 ` + "`onSnapshot`" + ` 推送、二进制附件与版本溯源**的全栈 React 18 TSX 微应用，并可一键固化为桌面端 ` + "`.almod v3`" + ` 模块。

---

## 2. 100% 离线 ESM 依赖规范（禁止远程 CDN 与 ` + "`node:*`" + `）

编译器在 Go 进程内通过 ` + "`esbuild`" + ` 毫秒级打包 TSX/TS/JSX/CSS，**严禁**引入任何 ` + "`https://`" + ` 远程 CDN 或 ` + "`node:fs`" + ` 模块。可直接导入以下内置离线包：

- ` + "`react`" + ` / ` + "`react-dom/client`" + `：React 18.3（默认导出 ` + "`export default function App()`" + ` 会自动挂载到 ` + "`#root`" + ` 并包裹崩溃捕获 ` + "`ErrorBoundary`" + `）
- ` + "`twind`" + `：Tailwind CSS 原子类名已在启动时自动激活，可直接在 JSX 中写 ` + "`className=\"p-6 grid grid-cols-3 gap-4 ...\"`" + `
- ` + "`lucide-react`" + `：全量矢量图标（如 ` + "`import { Plus, TrendingUp, CheckCircle2 } from \"lucide-react\"`" + `）
- ` + "`recharts`" + `：响应式统计图表（` + "`ResponsiveContainer, BarChart, LineChart, AreaChart, PieChart, XAxis, YAxis, Tooltip`" + ` 等）
- ` + "`three`" + `：Three.js 3D 场景与几何可视化（` + "`import * as THREE from \"three\"`" + `）
- ` + "`d3`" + `：D3 比例尺、力导向图与高级数据可视化（` + "`import * as d3 from \"d3\"`" + `）
- ` + "`mermaid`" + `：流程图、时序图与架构图渲染
- ` + "`@builder/sdk`" + `：微应用全栈宿主原语（` + "`db, FieldValue, storage, blobs, embed, ui, llm`" + `）

---

## 3. ` + "`@builder/sdk`" + ` 五大核心原语

` + "```tsx" + `
import React, { useEffect, useState } from "react";
import { db, FieldValue, storage, blobs, embed, ui } from "@builder/sdk";

export default function App() {
  const [rows, setRows] = useState<any[]>([]);

  // 1) 实时响应式 SQLite 订阅（多窗口 / 局域网访客 / Agent db_write 毫秒级同步）
  useEffect(() => {
    return db
      .collection("expenses")
      .where("amount", ">=", 0)
      .orderBy("createdAt", "desc")
      .limit(100)
      .onSnapshot((snap) => setRows(snap.docs));
  }, []);

  // 2) CRUD 与 FieldValue 原子算子（increment / serverTimestamp / arrayUnion / arrayRemove / deleteField）
  async function addItem(title: string, amount: number) {
    await db.collection("expenses").add({
      title,
      amount,
      tags: ["active"],
      createdAt: FieldValue.serverTimestamp(),
    });
    // 同步更新 summary_kpi 供固化后的桌面悬浮微控件展示
    await storage.set("summary_kpi", ` + "`共 ${rows.length + 1} 笔记录`" + `);
    ui.toast("已保存记录");
  }

  // 3) 乐观并发事务 runTransaction（跨行校验，自动 409 冲突重试）
  async function transferBudget(fromId: string, toId: string, delta: number) {
    await db.runTransaction(async (tx) => {
      const fromDoc = await tx.get("budgets", fromId);
      if (!fromDoc || (fromDoc.amount ?? 0) < delta) {
        throw new Error("预算余额不足");
      }
      tx.update("budgets", fromId, { amount: FieldValue.increment(-delta) });
      tx.update("budgets", toId, { amount: FieldValue.increment(delta) });
    });
  }

  return <div className="p-6">...</div>;
}
` + "```" + `

补充原语：
- **二进制文件上传**：` + "`const asset = await blobs.upload(file)`" + ` -> 返回 ` + "`{ id, name, url, size, mime }`" + `；` + "`await blobs.list()`" + `
- **受控跨产物嵌套（最大深度 2）**：` + "`embed.render(containerEl, childArtifactId, { height: 360 })`" + `
- **唤醒 Agent 协作**：` + "`await ui.requestAgent(\"请按月份补充同比折线图\", { deliver: \"draft\" })`" + `
- **声明式定时任务提议**（需用户在宿主确认）：` + "`await ui.proposeSchedule({ title: \"每日汇总\", cron: \"0 9 * * *\", action: \"daily_digest\" })`" + `

---

## 4. 数据与代码解耦规范（` + "`data_space_id`" + ` & 数据溯源）

1. **迭代不丢数据**：修改已有微应用 UI 时，务必传 ` + "`action: \"update\"`" + ` 与原 ` + "`artifact_id`" + `。系统保持 ` + "`data_space_id`" + ` 不变，代码升级或历史版本回滚绝不丢失用户已录入的 SQLite 业务数据。
2. **预置初始数据与溯源（Provenance）**：若微应用基于用户的 Excel / Word / CSV 数据构建，在 ` + "`create`" + ` 时填写 ` + "`provenance: [{ label: \"案件费用台账.xlsx\", range: \"Sheet1!A2:F48\", note: \"导入 46 条初始台账\" }]`" + `，并调用 ` + "`action: \"db_write\"`" + ` 批量写入种子数据，Viewer Shell 的「溯源 Trace」与「数据 DB」页签将自动呈现完整血缘链路。
3. **编译自愈**：若 ` + "`create`" + ` / ` + "`update`" + ` 返回 TSX 编译诊断（精确到 ` + "`file:line:column`" + `），请直接按报错行修复并重新调用。
`

// BuiltinSkillMarkdown returns the embedded SKILL.md guidance for Artifacts Builder.
func BuiltinSkillMarkdown() string {
	return builtinSkillMarkdown
}

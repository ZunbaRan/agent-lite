package appbuilder

const (
	BuiltinModuleID      = "artifacts-builder"
	BuiltinModuleVersion = "1.0.0"
)

const builtinSkillMarkdown = `---
name: artifacts-builder
description: Artifacts Builder 全栈微应用模块（React 18 TSX + Three.js + Recharts + D3 + Mermaid + Twind + 响应式 SQLite DataSpace + 多层防回环嵌套 + .almod v3 桌面模块固化）。用于构建需要跨会话持久化用户录入数据的业务工具、台账、看板与可视化应用。
---

# Artifacts Builder 使用指南

## 1. 三大核心模块分工边界

- **Artifacts Studio（` + "`artifact_studio`" + `）**：在应用内协同编辑多标签云文档 ` + "`docs`" + `（修订留痕与 ` + "`.docx`" + ` 导出）、HTML 画板原型 ` + "`design`" + `、设计规范 ` + "`design-system`" + `、演示文稿 ` + "`slides`" + `、多表公式工作簿 ` + "`sheets`" + `、白板 ` + "`whiteboard`" + ` 与双栏验收 ` + "`verify`" + `。
- **Artifacts Builder（` + "`artifact_builder`" + `，本模块）**：构建带本地 SQLite 持久化表、乐观并发事务、实时 ` + "`onSnapshot`" + ` 同步、多层防回环组件嵌套（` + "`embed.render`" + `）的 React 18 TSX 微应用，并可导出固化为桌面 ` + "`.almod v3`" + ` 模块。
- **Intelligent UI（内联 ` + "```readex" + ` 块 / ` + "`module:readex`" + `）**：讲解公式、原理、参数敏感度、2D 几何光路或 3D 曲面流形时的原生流式交互图解与双栏精读空间。

---

## 2. 离线 ESM 依赖规范（禁止远程 CDN 与 ` + "`node:*`" + `）

编译器在进程内通过 ` + "`esbuild`" + ` 打包 TSX/TS/JSX/CSS，**严禁**引入任何 ` + "`https://`" + ` 远程 CDN 或 ` + "`node:fs`" + ` 模块。可直接导入以下内置包：

- ` + "`react`" + ` / ` + "`react-dom/client`" + `：React 18.3（默认导出 ` + "`export default function App()`" + ` 自动挂载到 ` + "`#root`" + ` 并带错误捕获横幅）
- ` + "`twind`" + `：Tailwind CSS 原子类名已自动激活，直接在 JSX 中写 ` + "`className=\"p-6 grid grid-cols-3 gap-4 ...\"`" + `
- ` + "`lucide-react`" + `：全量矢量图标（如 ` + "`import { Plus, TrendingUp, CheckCircle2 } from \"lucide-react\"`" + `）
- ` + "`recharts`" + `：统计图表（` + "`ResponsiveContainer, BarChart, LineChart, AreaChart, PieChart, XAxis, YAxis, Tooltip`" + ` 等）
- ` + "`three`" + `：Three.js 3D 场景可视化（` + "`import * as THREE from \"three\"`" + `）
- ` + "`d3`" + `：D3 比例尺、力导向图与数据可视化（` + "`import * as d3 from \"d3\"`" + `）
- ` + "`mermaid`" + `：流程图、时序图与架构图渲染
- ` + "`@builder/sdk`" + `：宿主原语（` + "`db, FieldValue, storage, blobs, embed, ui, llm, project`" + `）

---

## 3. ` + "`@builder/sdk`" + ` 核心原语

` + "```tsx" + `
import React, { useEffect, useState } from "react";
import { db, FieldValue, storage, blobs, embed, ui } from "@builder/sdk";

export default function App() {
  const [rows, setRows] = useState<any[]>([]);

  // 1) 实时响应式 SQLite 订阅（顶层单连接多路复用 SSE，支持 snap.docs 与 doc.data()）
  useEffect(() => {
    return db
      .collection("expenses")
      .where("amount", ">=", 0)
      .orderBy("createdAt", "desc")
      .limit(100)
      .onSnapshot((snap) => setRows(snap.docs.map((d) => ({ id: d.id, ...d.data() }))));
  }, []);

  // 2) CRUD 与 FieldValue 原子算子（increment / serverTimestamp / arrayUnion / arrayRemove / deleteField）
  async function addItem(title: string, amount: number) {
    await db.collection("expenses").add({
      title,
      amount,
      tags: ["active"],
      createdAt: FieldValue.serverTimestamp(),
    });
    await storage.set("summary_kpi", ` + "`共 ${rows.length + 1} 笔记录`" + `);
    ui.toast("已保存记录");
  }

  // 3) 乐观并发事务 runTransaction（仅针对单记录 tx.get 读集做 ETag 冲突校验与自动 409 重试）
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
- **多层防回环子产物嵌套（支持 2～6 层无环 DAG 组合）**：
  - 父级挂载：` + "`const sub = embed.render(containerEl, childArtifactId, { height: 360, props: { filter: \"active\" } })`" + `；支持 ` + "`sub.updateProps(nextProps)`" + `、` + "`sub.on(event, fn)`" + `、` + "`sub.destroy()`" + `
  - 子级通信：` + "`embed.onProps((props) => ...)`" + `、` + "`embed.emit(\"select\", payload)`" + `
  - 服务端按运行时祖先路径自动拦截任何直接或跨层回环（如 ` + "`A -> B -> A`" + `），超限或成环时自动降级为占位提示卡，不中断父界面渲染
- **唤醒 Agent 协作**：` + "`await ui.requestAgent(\"请按月份补充同比折线图\", { deliver: \"draft\" })`" + `
- **项目自举编排桥（` + "`project`" + ` / ` + "`window.agentLiteProject`" + `）**：微应用挂载在某个 Project 下时，可直接按当前访问者角色（` + "`project.role()`" + ` / ` + "`project.canWrite()`" + `）实时读取与协同编排宿主项目数据：` + "`await project.context()`" + `、` + "`await project.listTodos()`" + `、` + "`await project.addTodo(title)`" + `、` + "`await project.toggleTodo(id)`" + `、` + "`await project.listWorkItems()`" + `、` + "`await project.claimWorkItem(id, touches)`" + `、` + "`await project.listArtifacts()`" + `，并通过 ` + "`project.onChange((ev) => ...)`" + ` 订阅多人实时变更。

---

## 4. 数据与代码解耦规范（` + "`data_space_id`" + `）

1. **迭代不丢数据**：修改已有微应用 UI 时，务必传 ` + "`action: \"update\"`" + ` 与原 ` + "`artifact_id`" + `。系统保持 ` + "`data_space_id`" + ` 不变，代码升级或「版本 & 源码」页回滚均保留用户已录入的 SQLite 数据。
2. **预置初始数据**：若微应用基于用户的 Excel / Word / CSV 数据构建，可在 ` + "`create`" + ` 后调用 ` + "`action: \"db_write\"`" + ` 批量写入种子记录，用户可在「数据」页签直接查看、增删或导出 JSON。
3. **编译自愈**：若 ` + "`create`" + ` / ` + "`update`" + ` 返回 TSX 编译诊断（精确到 ` + "`file:line:column`" + `），按报错行修复后重新调用即可。

---

## 5. 响应就地点选元素、红笔圈画与 ` + "`@Agent`" + ` 批注线程

1. 本机用户或局域网同事（` + "`/s/<token>`" + `）可通过顶栏「◎ 点选」点击微应用或嵌套子应用中的任意 DOM 组件，或通过「✎ 圈画」框选区域并在 ` + "`lo-comments`" + ` 侧栏 ` + "`@Agent`" + ` 提问/提改稿要求。
2. 收到锚定批注唤醒后，结合提示中的 ` + "`thread_id`" + `、` + "`DOM 选择器`" + `、组件片段及任何附带的红笔标注截图定位问题：
   - 若涉及嵌套子应用（提示中标有 ` + "`所属嵌套子应用: artifact_id=...`" + `），请对该子应用的 ` + "`artifact_id`" + ` 执行 ` + "`update`" + `；否则对当前父微应用执行 ` + "`update`" + `。
   - 完成后调用 ` + "`artifact_builder`" + ` 的 ` + "`action: \"comments_reply\"`" + `（传入 ` + "`artifact_id`" + `、` + "`thread_id`" + `、` + "`text`" + `，代码修改完成后设 ` + "`resolve: true`" + `，纯解答疑问设 ` + "`resolve: false`" + `）在原批注线程内回写结果。
`

// BuiltinSkillMarkdown returns the embedded SKILL.md guidance for Artifacts Builder.
func BuiltinSkillMarkdown() string {
	return builtinSkillMarkdown
}

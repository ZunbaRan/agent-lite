# Agent Lite

Agent Lite 是一款基于原生 Go（`MyGo`）与 `pi-go` 运行时构建的跨平台（**macOS & Windows**）个人与工程智能体桌面客户端。所有界面形态、对话角色与专业模组共享同一套本地/云端执行引擎、分片记忆库与产物系统。

---

## 核心模式架构（Window Tiers × Session Modes × Modules）

Agent Lite 的交互架构由**「三层桌面窗口形态」**、**「三种对话/执行模式」**与**「专业模组空间」**正交组成：

### 一、3 种顶层窗口形态（Shell Window Tiers）

三种窗口形态共享当前会话与未发送草稿，可通过 `⌘E` 或顶栏缩放按钮逐级切换：

1. **`Lite` 模式（L1 轻浮窗 / 悬浮球）**
   - 桌面边缘常驻悬浮球 + 悬停花瓣快捷菜单 + 单行胶囊输入框 + 临时轻卡片（最高 `420px`）。
   - 面向零打断随手提问、前台双按 `⌘` 截屏提问、灵感速记与后台审批。
2. **`Chat` 模式（L2 悬浮聊天小窗）**
   - 独立悬浮在屏幕一角的紧凑 IM 聊天窗（下方挂载快捷技能胶囊 Chips）。
   - 面向边看网页/文档边连续对话的轻量多轮陪伴场景。
3. **`Board` 控制台大窗模式（L3 全尺寸工作空间）**
   - 三栏桌面主窗口（左侧会话与 Bot 栏 + 中间主舞台 + 右侧预览/支线抽屉 + 顶栏「对话 / 项目 / 模块」切换）。
   - **跨模式独立撕裂卡片（Floating Cards）**：全部 19 个设置标签页、功能模块、单条便签/会话及局部产物均可撕裂为 `400×640` 竖屏独立小 App 留在桌面上；即使关闭 L3 大窗退回 `Lite` 或 `Chat`，撕裂卡片依然独立存活可操作（支持 `< 768px` 竖屏钻取/专用紧凑 UI 与 `>= 768px` 桌面双栏实时切换）。

---

### 二、3 种核心对话与执行模式（Session Modes）

1. **`Muse` 模式（主聊 `main` + 旁聊 `side` / Side Task）**
   - 定位：个人思考伙伴、全局记忆伴随与灵感延展。
   - 支持从任意回复或文档段落划词发起「旁聊支线（Side Task / BTW）」无损分叉追问，不污染主线上下文。
2. **`Bot` 模式（Grok Bot 模式：主聊 `main` + 专职 `bot` + 多 Bot 群聊 `bot_group`）**
   - 定位：具象人格化的专职助手与多智能体群聊陪伴。
   - 配备独立分片记忆、角色舞台与动态吉祥物（Mascot Stage）、`正在输入…` 缓冲成段气泡交付、表情贴纸反馈以及苹果短信原生物理惯性滚屏（`imSpringScrollEngine`）。
3. **`Workbench` 模式（工作台模式 `workbench`）**
   - 定位：无气泡沉浸式工程编码与深度任务执行工作台。
   - 配备可折叠思考与工具步骤时间线、右侧实时 Git 文件 Diff 与产物预览、底部内嵌 PTY 终端，支持本地目录、Git Worktree 隔离以及云端 Linux 沙箱 Runner。
   - 采用 Alma 级 `120Hz` 流式排版引擎：**自适应突发间隔匀整吐字（`wbAdaptivePacer`）+ 词/汉字级 `300ms` GPU 透明度渐显 + 结构块 `4px` 柔和浮现 + 动态高度地板防抖（`LiveHeightFloor`）+ 完成态无截断尾段淡入 + `500ms` 临界阻尼连续速度平滑跟随滚动**。

> **两栖核心交集：主聊（`main` / Chief）**  
> **主聊既是 `Bot` 模式，又是 `Muse` 模式** —— 它既拥有主 Bot 的人格形象、IM 气泡交互与群聊协同身份，又承载全局个人助理 `Muse` 的跨项目长期记忆、悬浮球直连与旁聊（Side Task）思维分叉能力。

---

### 三、专业模组空间（Modules —— 额外的最佳领域工作模式）

除上述三种对话执行模式外，模组系统为特定创作与阅读场景提供原生定制的最佳专业界面（均支持在 L3 主舞台运行或撕裂为独立竖屏小 App）：

- **`Artifacts Studio`**：纯 Go 零云端局域网协同创作工作台（`Docs`、`Slides`、`Sheets`、`Design` 多画板原型、`Velvet Canvas` 无限画布、`Whiteboard` 白板）及严格 `.docx / .pptx / .xlsx / .pdf` 交付。
- **`Artifacts Builder`**：`React 18 TSX + SQLite` 本地持久化微应用构建器，支持防回环多层嵌套产物与独立微应用卡片撕裂（`microapp:<id>`）。
- **`Intelligent UI`（`Readex`）**：双栏交互精读与 `<Lab>` 实时公式/参数仿真实验空间，支持划词悬浮追问栈及单实验台（`readex-lab`）/ 单追问卡（`readex-qa`）独立撕裂。
- **内建生产力模组**：`项目空间 (Projects)`、`动态简报 (Feed)`、`日程与里程碑 (Calendar)`、`待办与自动化` 等。

---

## 快速开发与构建命令

在 `app/` 目录下执行：

```sh
go tool mygo dev                      # 开发模式运行
AGENT_LITE_FAKE=1 go tool mygo dev    # 使用本地 Fake Agent 调试 UI
go tool mygo vet .                    # MyGo 响应式与构建期静态检查
CGO_ENABLED=0 go test ./...           # 运行全量单元测试
GOOS=windows go build ./...           # Windows 跨平台编译检查
../scripts/build-macos.sh --install   # 签名构建并原地更新 /Applications/Agent Lite.app
```

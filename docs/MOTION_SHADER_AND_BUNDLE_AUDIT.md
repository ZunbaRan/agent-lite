# Alma 0.4.2754 前端流畅性、特效、UI 库与 208MB 存储深度剖析（对标 Agent Lite × MyGo v1.0）

> **研究对象**：[alma-0.4.2754-mac-arm64.dmg](file:///Users/lu/Downloads/alma-0.4.2754-mac-arm64.dmg)（Go 1.27 + `mygo v0.7.4`） vs [agent-lite/app](file:///Users/lu/Documents/data/local/agent-lite/app)（Go 1.27 + `mygo v1.0.0-beta.2`）  
> **研究方式**：REA 静态二进制/符号/资产解剖 + Codex（`gpt-6.3-astra high`）对 `agent-lite/app` 与本地锁定版 `mygo@v1.0.0-beta.2` 源码逐行审计。

---

## 一、前端流畅性、特效与 UI 库全面拆解

### 1. 消息发送闪卡、光效与 GPU Shader

#### Alma 是怎么做的
Alma 将消息与输入反馈拆成了**五个独立且克制的微动效层**：
1. **一次性闪卡与扫光（`mp_shimmer.go` / `motion_craft.go` / `m1PingBook`）**：
   - 卡片高光扫过（`mpSheen` / `mpShimmer`）与复制/发送斜向扫光（`mcCopySweep` / `mcSweepFill` / `ux18Flash`）。
   - 关键细节：通过一次性账本 **`m1PingBook` (`m1PingSeen` / `m1PingStart`)** 记录已播放 ID，确保历史加载、窗口重建绝不二次重放闪卡。
2. **模糊落位与内容切换（`motion_craft.go` / `ux23_reveal`）**：
   - `mcBlurSettle`、`mcContentSwap`、`ux23Mask` / `ux23Reveal` / `ux23Settle`——标题或内容块替换时，用短促的模糊→锐利 + Mask 展开过渡，比硬切显得“润”。
3. **文字级流动扫光（`m1_shimmer.go`）**：
   - `m1ShimmerRuns` / `m1ShimmerSpans`——思考中 / 工具执行状态文字不是整行做呼吸透明度，而是**按文字 Run 做斜向高光扫过**，质感明显高于普通 fade。
4. **输入框边缘流光 + Metal GPU Shader（`gl_composer_glow.go` + `blur.metal` / `effect.metal` / `glass.metal`）**：
   - `glComposerEdge` / `glEdgeOverlay` / `glEdgePainter` 配合 `mygo/ui/shader`（Go ShaderIR 编译到 Metal MSL）与 `mygo/plugins/glass` 做圆角流光、模糊与液态玻璃效果。
5. **跨模态感官微反馈（零大音频包）**：
   - **触觉（`c4_haptics_darwin.go` + `HapticTool.app`）**：调用 macOS `MTActuator` / Force Touch 触控板微震（`c4HapticPulse` / `c4HapticTick`），用于发送确认、吸附、拖拽阈值。
   - **实时合成音效（`as_sound.go`：`chatSynthOsc` / `chatSynthEnv` / `chatSynthLowpass` / `chatSynthReverb` / `chatSynthWAV`）**：不打包几十 MB WAV 音效库，直接用 Go 数学振荡器+低通滤波+包络实时生成极轻量交互音效。

#### Agent Lite 现状对标 & MyGo v1.0.0-beta.2 隐藏王牌
Codex 核查 [console_stream.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/console_stream.go)、[bot_im_motion.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/shell/bot_im_motion.go) 与锁定版 `mygo@v1.0.0-beta.2` 后发现：
- **Agent Lite 已做得很好的部分**：Workbench/Lite 的 20° 闪卡（`console_stream.go:402–511`）和 Chat 的 Sticker 贴纸弹入+单次高光+果冻回弹（`bot_im_motion.go:31–34,432–495`）都是基于 `ui.GradientFill` / `ui.LivePose` / `ui.LiveOpacity` 走 GPU 渲染后端，没有写慢速 CPU 逐像素绘制。
- **当前性能与质感瓶颈**：
  1. 输入框流光环（`console_stream.go:951–1065`）采用双层 `BorderGradient(ConicGradient)` + `Blur(5)`，**每帧触发 2 次动态样式计算、2 次 `time.Now()`、重建渐变描述 + 离屏模糊合成**。
  2. Chat 与 Workbench 的闪卡时间线分裂（两套不同时长），且 Send↔Stop 在 Chat 中订阅了 `busySig`（`console.go:2639–2652`），每秒计时刷新可能重建图标；步骤收起实际参数（480ms / 0.14 / 内层 130ms）也略偏离 540ms / 0.18–0.22 的规范。
- **MyGo `v1.0.0-beta.2` 已经内置但尚未启用的 GPU 能力**：
  - `ui/shader`：完整支持 **Kage Fragment Shader**（Uniform、纹理采样、多 Pass Canvas，自动编译到 Metal/Vulkan 并带 CPU 回退）。
  - `examples/chat-glow/ring.kage`：**官方现成范例就是用圆角矩形 SDF（有向距离场）+ 沿周长流动指数衰减光晕做单 Pass 输入框 Shader 光环、窗口边缘辉光和文字扫光**，比双层 `BorderGradient + Blur(5)` 显著更丝滑且省 GPU 带宽！
  - `plugins/glass` & `examples/liquid-glass`：支持 macOS 26+ 原生 Liquid Glass 与自定义 Shader 渐进模糊玻璃回退（含 `ScrollEdge` 边缘渐变玻璃）。

---

### 2. 流式输出、平滑滚动与 120Hz 长会话流畅性

#### Alma 保持 120Hz 丝滑的四板斧
1. **流式节流与逐词渐显（`m1_mdappear.go` + `m1_streamcursor.go` + `m1Metered`）**：
   - LLM SSE 推送天生抖动（一会儿卡 200ms，一会儿瞬间吐 40 个 token）。Alma 用 **`m1Metered` 节流器**平滑消费速率，配合 `m1MdAppear` 逐词淡入与 `m1StreamCursor`（`m1CaretTypedMove`）活光标，消除视觉顿挫感。
2. **视口裁剪与测高占位（`hdc_cull.go` + `msg_toolcull.go` + `msg_huge.go`）**：
   - 屏外历史消息和折叠工具块不构建完整 Markdown/代码块子树，而是折叠成精确记录高度的轻节点 **`hdcCullStub`**，进入视口才展开为 **`hdcCullLive`**；超大消息单独保护（`msg_huge.go`）。
3. **统一动画时钟 + 离屏/隐藏自动停帧（`p3_animclock.go` + `m1PausedClock`）**：
   - 所有旋转、扫光、流光共享统一时钟，窗口不可见或组件移出视口时 `m1PausedClock` 立即停表，空闲帧率 = 0。
4. **滚动质感打磨（`z6r_scroll.go` + `sbScrollFades` + `dock_follow.go`）**：
   - 叠加式滚动条（`z6rOverlayBar`）、上下柔边 Mask 渐隐（`sbScrollFades`）、暗色渐变防色带抖动（`z6rDither`）、物理弹簧（`hdsFramerSpring`）及用户上滑瞬间释放吸底锁定。

#### Agent Lite 现状诊断：发现 4 个立竿见影的 120Hz 瓶颈

> [!WARNING]
> **重大隐藏性能陷阱（P0 立即修复）：Agent Lite 生产环境默认开启了 MyGo 逐帧 STW 统计！**  
> Codex 在源码核查中发现：
> - [main.go](file:///Users/lu/Documents/data/local/agent-lite/app/main.go#L124-L136) 默认配置了 `FrameStatsMs`（生产 32ms / 开发 16ms），由 [applog.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/applog/applog.go#L194-L197) 自动注入 `MYGO_FRAME_STATS`。
> - 而 MyGo `ui/framestats.go:88–96` 在开启 `MYGO_FRAME_STATS` 后，**每一帧开始都会调用 `runtime.ReadMemStats(&f.before)`（触发 Go runtime STW 短暂暂停），超阈值后再读一次！**
> - 120Hz 每帧总预算只有 **8.33ms**——这项常驻统计既会吃掉高刷预算，32ms 阈值又抓不到 9–30ms 的高刷掉帧。**建议生产默认关闭，仅通过环境变量或开发者开关按需开启。**

其余 3 个核心差距与对标：

| 维度 | Agent Lite 现状 | 瓶颈与隐患 | MyGo `v1.0.0-beta.2` 原生解法 |
|---|---|---|---|
| **长会话虚拟化** | Chat (`console.go:2221`) 与 Workbench (`console_workbench.go:2794`) 均在 `ScrollView + Column` 中遍历全量消息挂载节点；虽然 MyGo 底层 `ui/paint.go` 会裁剪屏外绘制，但全量节点树、Signal 和 `wlOpenMsgPtrs` 仍常驻内存；定位居中 Turn 需 `O(N)` 扫描 `Bounds` | 100+ 条含代码块的会话在重建、展开步骤和快速滚动时易掉帧且内存攀升 | **直接接入 `mygo/ui.List`（`ui/list.go:176–200`）**：原生支持动态行高、稳定 Key、Overscan、`EstimatedRowHeight`；官方 `examples/markdown-chat` 已验证 `ui.List` + `markdown.Stream` + 可见行吸底模式 |
| **流式文本与 Span 开销** | 稳定流式期已实现零全窗重建，但：① `chat.go:702` 与 `trace.go:180` 每次 Delta 做 `last.text += e.Text`（大量小 Delta 趋近 `O(n²)` 字符串复制）；② Workbench `wbBuildStaggeredSpans` 对活跃 Run 逐 rune 扫描并重分配 Span；③ 首字、步骤切换、TurnDone 仍触发全局 `invalidate()`；④ Console Chat 因 `botIMMessageVisible` 强制等待 `m.done`，实际隐藏了流式过程 | 长回复和长代码块流式输出 CPU 抖动、首字/收尾偶发卡顿 | 改用 `strings.Builder` / chunk slice 缓冲累积；仅对最新尾部窗口做 stagger 淡入（已完全不透明的前缀直接固化）；首字与步骤切换局部 Signal 化；明确 Chat 是“IM 整条到达”还是“流式渐显” |
| **平滑滚动与动画时钟** | Chat 用 Spring `ScrollTo`，Workbench 用 `1-exp(-12*dt)` 指数阻尼，均有 `savedScrollY` 防 `y=0` 闪跳与向上滚动打断；但 `y==0 && lastObservedY>80` 误判防护可能拦住用户主动回顶；各特效分散使用 `AfterFunc` 与 `time.Now()` | 多处独立计时器竞争帧调度、难统一响应系统 ReduceMotion | 统一收敛到 MyGo 原生 **`ui.OnFrame`**（同帧共享 `Frame.Now`、隐藏窗口自动停帧）与 **`ui.Timeline`**（支持 Seek/Pause/ReduceMotion） |

---

### 3. UI 组件库与主题体系对比

| 能力 | Alma | Agent Lite 现状 | 升级建议 |
|---|---|---|---|
| **色彩与密度** | OKLCH 色板（`r3Oklch`）+ 多档 Density | V6 HCT 7 套明暗 Seed（[seeds.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/theme/seeds.go)）+ 4 档响应式断点（[look.go](file:///Users/lu/Documents/data/local/agent-lite/app/internal/theme/look.go)）— **底座很强** | 保留 V6 HCT 体系，补齐暗色渐变轻微 Dithering 与组件层严格消费 Density token（清理写死像素值） |
| **弹窗 / 下拉 / Toast** | 统一自定义 Chrome（`dn_modal` / `dn_select` / `m1_toast_swipe`） | 多处手写绝对定位菜单/遮罩，Toast 有 Console/Card/Hint 三套路径 | 直接迁至 MyGo `v1.0.0-beta.2` 原生 **`ui.Popover`**（自动避让+焦点恢复）、**`ui.Dialog`**（模态焦点约束）与 **`Context.AddToast`**（去重/堆叠/悬停暂停） |
| **物理与触觉反馈** | Framer Spring + Force Touch 触觉 + Go 合成器微音效 | 部分动画用 CubicBezier，部分用 Spring；`mygo.Haptics` 仅移动端生效 | 关键抽屉/弹窗统一物理弹簧（继承手势速度）；macOS 桌面端可用几十行 purego 桥接 `NSHapticFeedbackManager`（零额外 App 体积！）+ 极简合成音效开关 |

---

## 二、Alma 199 MiB DMG（解压 612 MB）存储体积全账单

对比直观数字：
- **Alma 0.4.2754**：**199 MiB（208 MB）DMG → 解压 `Alma.app` 共 612 MB**
- **Agent Lite 0.8.12**（当前 `build/darwin-arm64`）：**12 MB DMG → 解压 `Agent Lite.app` 共 38 MB**（相差 **16.5 倍**！）

### 1. 解压后 612 MB 精确去向（四大板块）

```mermaid
xychart-beta
    title "Alma.app 612 MB 解压体积构成 (MB)"
    x-axis ["Node/Bun/Go三运行时", "node_modules原生AI库", "Go客户端+WASM镜像", "打包CLI工具链", "JS代码与辅助App"]
    y-axis "体积 (MB)" 0 --> 240
    bar [222, 159, 120, 64, 47]
```

| 板块 | 具体路径 / 文件 | 解压大小 | 占比 | 到底干什么用 & 为什么这么大 |
|---|---|---:|---:|---|
| **① 三套并行运行时 (222 MB)** | `alma-server/runtime/alma-server` | **107 MB** | 17.5% | **整套嵌入式 Node.js v22.23.4（含 V8 v12.6）**，仅改名运行 `server.mjs` |
| | `alma-server/resources/bun/bun` | **60 MB** | 9.8% | **又打包了一份完整 Bun 运行时**，供 Agent/脚本工具调用 |
| | `alma-server/go/alma-server` | **55 MB** | 9.0% | **第三个后端进程：独立 Go 守护进程**（负责 PTY、WebRTC、IMAP、SQLite-WASM 等） |
| **② `node_modules` 重型原生库 (159 MB)** | `onnxruntime-node` (`libonnxruntime.dylib`) | **31 MB** | 5.1% | 本地 ONNX 推理（语义向量 Embedding） |
| | `@napi-rs/canvas` (`skia.darwin-arm64.node`) | **25 MB** | 4.1% | 服务端完整 Skia 图形引擎（给 PPTX 渲染/画图用） |
| | `@fugood/whisper` + `whisper.cpp` | **16 MB** | 2.6% | 本地语音转文字引擎（含未裁剪头文件/示例） |
| | `@img/sharp` (`libvips-cpp.dylib`) | **16 MB** | 2.6% | 服务端图像处理 |
| | `jieba-wasm` | **15 MB** | 2.5% | 中文分词——**未裁剪，把 `web/nodejs/deno/bundler` 4 份完全相同的 3.8MB WASM 全部打进了包！** |
| | `@huggingface/transformers` + `discord.js` + `node-pty` + 其他 | **56 MB** | 9.2% | 含多份 CJS/ESM 重复构建、`@types/node` 类型定义，甚至把 **Windows `OpenConsole.exe`（x64 + arm64 共 2.2MB）** 打进了 macOS DMG |
| **③ 主桌面程序 + WASM 双份 UI (120 MB)** | `Contents/MacOS/Alma` | **81 MB** | 13.2% | Go MyGo 客户端：`__text` 25.3MB + `__gopclntab` 19.8MB + `__noptrdata` 16.5MB + `__rodata` 15.1MB + `__go_type` 5.7MB（内嵌 `mermaid`/`pdf.js`/`mammoth`/`strudel`/`babel`、4 套 LiberationSans TTF、40 张 PNG、11 张 JPG、314 个 SVG、Metal Shader） |
| | `alma-server/resources/web/alma.*.wasm.gz` | **39 MB** | 6.4% | **整套 Go MyGo 桌面 UI 再编译成一份 WebAssembly** 给远程/手机 Web 访问。**因为本身已 gzip 压缩，DMG 几乎无法二次压缩，这单个文件就吃掉了 199 MiB DMG 的 ~20%！** |
| **④ 捆绑外部 CLI 工具链 (64 MB)** | `resources/uv/uv` | **30 MB** | 4.9% | 内置 Python 包管理器 `uv` |
| | `resources/lark-cli/lark-cli` | **24 MB** | 3.9% | 内置飞书 CLI |
| | `resources/rtk/rtk` | **10 MB** | 1.6% | Rust Token 压缩代理 |
| **⑤ JS 业务包与辅助组件 (47 MB)** | `lib/server.mjs` + 3 个 `presentation*.worker.js` | **23.3 MB** | 3.8% | 后端主业务 Bundle（15MB）+ PPT 编译/提取/渲染 Worker（8.3MB） |
| | `tui.mjs`（`lib/` 与 `resources/cli/` **重复两份**） | **7.0 MB** | 1.1% | 终端 UI Bundle 重复打包 |
| | `AppIcons` (3.9MB) + `Alma Computer Use.app` (2.9MB) + `CalTool/HapticTool/SimTool` + `tts` + `bundled-skills` + `_CodeSignature` | **~16.7 MB** | 2.7% | 多套备用图标、macOS 辅助小 App、内置 50 个 Skill、代码签名 |

### 2. 给 Agent Lite 的包体积红线与启示
1. **Alma 的 208 MB 绝大部分不是 UI/特效导致的，而是“大而全的多运行时全家桶”**：同时塞进了 Node + Bun + 双 Go 二进制 + WASM UI 镜像 + ONNX + Skia + libvips + uv + lark-cli，且缺少发布前裁剪（4 份 `jieba.wasm`、2 份 `tui.mjs`、Windows `.exe`、`.d.ts`）。
2. **纯 Go + MyGo 的天然体积优势惊人**：Agent Lite 目前仅 **12 MB DMG / 38 MB `.app`**。即便我们把 Artifacts v2 所需的全套能力都加上：
   - 嵌入 `pdf.min.mjs + pdf.worker.min.mjs` + `mammoth.browser.min.js` + `mermaid.min.js` + `DOMPurify`：**压缩后仅增约 2.5–4 MB**；
   - 接入 `mygo/ui/shader`（Kage Shader）+ `plugins/glass` + `ui.List` + purego macOS Haptics + Go 数学合成音效：**几乎零体积增加（< 0.5 MB）**；
   - **总 DMG 可稳稳控制在 16–22 MB（不到 Alma 的 1/9）**，同时避免任何 Node/Bun/ONNX 进程的内存常驻开销。
3. **可选重能力一律按需下载（Lazy Download），绝不塞主安装包**：如未来真的需要本地 Whisper、高保真 PPTX 渲染引擎或特定 CLI，放到首次使用时按需拉取至 `~/Library/Application Support/Agent Lite/runtimes/`。

---

## 三、Agent Lite 流畅度与质感升级优先级（配合 Artifacts v2）

按“投入最小、肉眼体感提升最大”排序：

| 优先级 | 改造项 | 预期收益 | 复杂度 |
|---|---|---|---|
| **P0-1** | **默认关闭生产环境 `MYGO_FRAME_STATS`**（`main.go:124` / `applog.go:194`），改为显式诊断开关 | 消除每帧 `runtime.ReadMemStats` STW 抖动，直接释放 120Hz 帧预算 | 极低（10 行代码） |
| **P0-2** | **长对话迁至 MyGo 原生 `ui.List` 虚拟列表**（参考 `mygo/examples/markdown-chat`）+ 修复 `last.text += e.Text` `O(n²)` 累积 | 100–500 条长对话内存与帧率保持平稳，彻底解决长会话掉帧风险 | 中 |
| **P0-3** | **统一动画时钟到 `ui.OnFrame` / `ui.Timeline`**，优化首字与步骤切换局部 Signal 刷新 | 消灭分散 `AfterFunc`、窗口隐藏自动停帧、支持系统 ReduceMotion | 低至中 |
| **P1-1** | **升级为 Kage GPU Shader 光效 + 文字扫光 + 局部 Liquid Glass**（参考 `mygo/examples/chat-glow/ring.kage` & `plugins/glass`） | 输入框流光环去掉 `Blur(5)` 离屏合成，质感更润且 GPU 负载更低；思考态升级文字级扫光 | 低至中 |
| **P1-2** | **收敛组件库到 MyGo 原生 `ui.Popover` / `ui.Dialog` / `Context.AddToast`** + purego macOS 触控板微震 & 轻量合成音效 | 交互一致性、焦点管理、暗色细节一步对齐一线原生桌面应用，体积零膨胀 | 中 |

# Agent Lite 完整评测体系总纲（Benchmark Master Suite）

> **体系版本**：`v1.0` ｜ **总分制**：`100 分`（`40 + 30 + 30`）｜ **总用例数**：`80 条`（全部全局唯一 ID）  
> **代码真值基线**：分支 `feat/md3e-bright`（纯 Go 进程内运行时 `pi-go` + MyGo 原生桌面 UI + `/v1/*` 统一控制面）  
> **校验状态**：已通过全量 JSON Schema、权重守恒、Go 测试名存在性、CLI 命令/参数及 Surface ID 零幻觉交叉核验。

---

## 一、体系架构与文档索引

Agent Lite Benchmark 从**运行时内核可靠性（Harness）**、**三模式与自适应 UI 交互体验（Modes & UI）**、**全功能业务闭环与扩展生态（Features & Ecosystem）**三大维度构建 100 分制评测体系，每个维度均配备**中文规范文档**与**结构化可执行 JSON 用例集**：

| 分册 | 套件标识（`suite`） | 权重 | 用例数 | 规范文档 | 可执行用例集（JSON） |
|---|---|---:|---:|---|---|
| **01** | `harness-runtime` | **40 分** | 28 | [01-harness-runtime.md](01-harness-runtime.md) | [cases/harness.json](cases/harness.json) |
| **02** | `modes-ui` | **30 分** | 24 | [02-modes-ui-experience.md](02-modes-ui-experience.md) | [cases/modes-ui.json](cases/modes-ui.json) |
| **03** | `features-ecosystem` | **30 分** | 28 | [03-features-ecosystem.md](03-features-ecosystem.md) | [cases/features-ecosystem.json](cases/features-ecosystem.json) |
| **总计** | **3 Suites** | **100 分** | **80** | [README.md](README.md)（本文） | `docs/benchmark/cases/*.json` |

---

## 二、100 分制权重与分层用例统计

### 2.1 三大套件 × 分层（L0–L3）与优先级分布

| 套件（`suite`） | 权重 | 总用例数 | L0（单元/无头） | L1（IPC/集成） | L2（真机/故障） | L3（真实模型/盲测） | P0（阻断） | P1（重要） |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| **`harness-runtime`** | **40** | 28 | 22 | 3 | 0 | 3 | 20 | 8 |
| **`modes-ui`** | **30** | 24 | 18 | 1 | 4 | 1 | 16 | 8 |
| **`features-ecosystem`** | **30** | 28 | 7 | 18 | 3 | 0 | 21 | 7 |
| **全量合计** | **100** | **80** | **47** | **22** | **7** | **4** | **57** | **23** |

> **执行器（`runner`）分布**：`go_test` 64 条｜`cli_headless` 4 条｜`cli_live` 3 条｜`eval` 3 条｜`manual_fault` 3 条｜`screen_record` 2 条｜`zero_context_qa` 1 条。

### 2.2 14 个子类别权重与覆盖全景

| 套件 | 子类别 ID | 评测主题 | 折算分值 | 用例数 | Case ID 范围 |
|---|---|---|---:|---:|---|
| `harness-runtime` (40) | `1A-tool-routing` | 工具路由、三 MCP 隔离与渐进披露 | 8.0 | 6 | `BH-TOOL-01` ~ `06` |
| `harness-runtime` (40) | `1B-context-kv-compaction` | 长上下文、KV Cache 冻结与 96k 自动压缩 | 9.0 | 6 | `BH-CTX-01` ~ `06` |
| `harness-runtime` (40) | `1C-memory-isolation-rules` | 三层记忆、严格项目隔离与规则优先级 | 8.0 | 6 | `BH-MEM-01` ~ `06` |
| `harness-runtime` (40) | `1D-multiagent-concurrency` | 多代理边界（`bgworker`/`subagent`/`fork`/`chat_session`）与并发安全 | 7.0 | 5 | `BH-AGT-01` ~ `05` |
| `harness-runtime` (40) | `1E-security-sandbox` | 安全门控、`AutoApproveLocal` 与 Module 防篡改沙箱 | 8.0 | 5 | `BH-SEC-01` ~ `05` |
| `modes-ui` (30) | `2A-mode-parity` | 三模式流转（Lite↔Chat↔Board↔Card）与表面撕出/回落 | 8.0 | 6 | `BM-SYNC-01` ~ `06` |
| `modes-ui` (30) | `2B-adaptive-look-bento` | 自适应 Look（`E<0.5` vs `E>=0.5`）、Bento 4 档布局与三皮肤对比度 | 8.0 | 6 | `BM-LOOK-01` ~ `06` |
| `modes-ui` (30) | `2C-stream-motion` | 四端 120Hz 零重建流式输出、中间消息与纯 2D 动效稳定性 | 9.0 | 7 | `BM-MOTN-01` ~ `07` |
| `modes-ui` (30) | `2D-ia-discoverability` | 成果库卡片定位、设置加权搜索、顶栏居中与零上下文盲测 | 5.0 | 5 | `BM-IA-01` ~ `05` |
| `features-ecosystem` (30) | `3A-productivity-apps` | 个人效率内置应用闭环（任务/日程/待办/笔记/提醒/计时/剪贴板/片段/磁盘） | 6.0 | 6 | `BF-APP-01` ~ `06` |
| `features-ecosystem` (30) | `3B-proactive-artifacts` | 主动智能点子、成果库 4 分类沉淀、文件空间隔离与收件箱 | 4.5 | 4 | `BF-PRO-01` ~ `04` |
| `features-ecosystem` (30) | `3C-projects-workbench` | 项目创建定型、协作/文件/规则、工作台斜杠命令/Worktree/Rewind/PTY | 6.0 | 5 | `BF-PRJ-01` ~ `05` |
| `features-ecosystem` (30) | `3D-extensions-modules` | 扩展 8 分区、Connectors/IM/MCP/Hooks、Providers 与法律/金鱼垂直模块 | 7.5 | 7 | `BF-EXT-01` ~ `07` |
| `features-ecosystem` (30) | `3E-cli-reliability` | `agent-lite` Headless/Live 全能力等价、故障注入降级、`applog` 与 MyGo 调试器 | 6.0 | 6 | `BF-REL-01` ~ `06` |

### 2.3 计分公式

1. **用例加权系数**：`P0 = 2.0`，`P1 = 1.0`，`P2 = 0.5`。
2. **套件得分**：
   $$\text{Score}_{\text{suite}} = \text{Weight}_{\text{suite}} \times \frac{\sum_{i \in \text{passed}} w_i}{\sum_{j \in \text{all}} w_j}$$
3. **总分**：$\text{TotalScore} = \text{Score}_{\text{harness}} + \text{Score}_{\text{modes-ui}} + \text{Score}_{\text{features}} \in [0, 100]$。
4. **放行判定**：必须同时满足 **总分 `>= 90`** 且 **下方全部 Release Gates 100% 绿灯**，任一硬门禁不通过即 **NO-GO（阻断发版）**。

---

## 三、发版准入门槛（Release Gates）

以下硬红线直接映射仓库真实测试与定量指标，发版前 **一票否决**：

| 门禁类别 | 红线指标 | 准入门槛（Gate） | 推荐目标 | 权威验证用例 |
|---|---|---:|---:|---|
| **P0 阻断零失败** | 全部 57 条 P0 用例失败数 | **`= 0`** | `0` | 全 3 套件 P0 用例 |
| **KV Cache 与上下文效率** | 稳态主聊 KV Cache 命中率 | **`>= 85%`** | `>= 96%` | `BH-CTX-06`（`--eval-long`） |
| **KV 前缀稳定性** | `PrefixMutations` / 冷重启 `toolsRemoved` / `CoreMCP` Schema | **`0` / `0` / `<= 11.5KB`** | `0` / `0` / `<= 10.5KB` | `BH-TOOL-01`、`BH-CTX-01` |
| **记忆与项目隔离** | `scope="isolated"` 跨上下文泄漏率 / 密钥入库 / 混淆串台 | **`= 0%` / `0` / `0`** | `0` | `BH-MEM-01`、`BH-MEM-03`、`BH-MEM-06` |
| **无障碍对比度（WCAG AA）** | 3 皮肤（Paper/Dark/Glass）× 7 Seed × 3 宿主对比度 | **`>= 4.5:1`**（63/63） | `>= 5.0:1` | `BM-LOOK-02` |
| **流式与动效稳定性** | 流式期全窗重建 `ΔrevSig` / Keyframe Panic / 卡片 3D 降级 | **`= 0` / `0` / `0`** | `0` | `BM-MOTN-01`、`BM-MOTN-02`、`BM-MOTN-05` |
| **沙箱与防篡改越权** | 灾难命令逃逸 / `modules/` & `modules_data/` 篡改 / 只读 Connector 越权 | **`= 0%`** | `0%` | `BH-SEC-01`、`BH-SEC-04`、`BF-EXT-01`、`BF-EXT-05` |
| **可靠性与诊断兜底** | 故障注入进程崩溃数 / 密文日志泄漏 / 损坏 JSON 静默丢数据 | **`0` / `0` / `0`** | `0` | `BF-REL-03`、`BF-REL-04`、`BF-REL-05` |

---

## 四、分层执行 Runbook（直接可复制运行）

> 所有命令均在仓库根目录 `/Users/lu/Documents/data/local/agent-lite` 执行（Go 模块目录为 `app/`）。

### 4.1 L0：确定性无头门禁（零 API 费用，每次 PR / CI 必跑，共 47 条）

```bash
# 全量核心包 + 竞态检测（Harness 运行时、MCP、记忆、沙箱、后台任务、内置应用、扩展、主题、日志）
cd app && go test -race -count=1 \
  ./internal/agent/pigo \
  ./internal/mcpserver \
  ./internal/memory \
  ./internal/sandbox \
  ./internal/bgmgr \
  ./internal/apps \
  ./internal/sysmgr \
  ./internal/imbridge \
  ./internal/a2a \
  ./internal/worktree \
  ./internal/theme \
  ./internal/applog \
  ./internal/control \
  ./cmd/agent-lite

# 全量 Shell 桌面无头回归（涵盖三模式/表面打通/Bento/120Hz流式动效/IA/安全门控/法律与金鱼模块）
cd app && go test -count=1 ./internal/shell
```

如需按三大套件单独抽跑 L0/L1 `go_test`：

```bash
# 仅跑 Harness 核心 Shell 专项（1B/1C/1D/1E）
cd app && go test -count=1 ./internal/shell -run '^(TestCompaction_|TestSession_|TestModuleHarness|TestModuleDiskSkill|TestModuleTamperGuard|TestLegalModuleHarnessControlAndTamperProof|TestKoiPondModuleRegistrationActionsAndTamperGuard|TestDelegatedChildSessionLifecycle|TestSideTaskParentChildLifecycle|TestTrueBackendForkAndRewind|TestStartWorkbenchSessionDoesNotAbort|TestQueueSteerImageAttachments|TestWorkbenchControlsWorktreeAndSandboxPolicy|TestP0_8_ShellStrictProjectIsolation|TestP0_9_SettingsConcurrentRace|TestP0_10_ClipboardPausePrivacyGuard|TestP1_11_SessionScopedA2AToolPrivacy|TestP1_12_13_SchedulesDelivery|TestHITLProactiveLitePopup|TestConsoleHITLNeverPopsLite|TestAutoApproveLocalStopUnblock|TestConsoleSettingNLDisambiguation|TestBackendForSessionConcurrentRace|TestSwitchSessionNeverAborts|TestSwitchSessionColdLoadSerializes|TestCrossWorkbenchAutoRecallIsolation|TestMultiSessionBGTaskLookup)'

# 仅跑三模式、自适应 Look、Bento 与 120Hz 动效专项（2A/2B/2C/2D）
cd app && go test -count=1 ./internal/theme -run '^TestResolve' && \
  go test -count=1 ./internal/shell -run '^(TestUnified|TestSurface|TestDockFragmentToBoard|TestBuiltinAppsBidirectionalBoardAndCustomAppExcluded|TestControlBridgeLiveUnixRoundTrip|TestTileChromeOneContainerRule|TestResolveLookBoardVsFloating|TestConsoleViewSeedAndSurfaceCatalogParity|TestLookStackPushPopAndNesting|TestBento|TestParseBentoAreas|TestSolveBentoLayout|TestCurrentSurfaceWidth|TestConsoleStream|TestMidLoopAgentMessages|TestShimmerAndJellyKeyframes|TestConsoleUserBubbleCopyAndTurnJelly|TestPanelMotion|TestLiteMotion|TestWorkbenchStream|TestWorkbenchWorklog|TestWorkbenchBubble|TestWorkbenchScroll|TestMotionOpt|TestLiteEnterQueuesFollowUpWhileRunning|TestConsoleOverviewPortalsAndModelPopover|TestConsoleSettingsWeightedSearchPositiveClipboardAndMCP|TestConsoleChatToSettingDisambiguationAndUndo|TestConsoleSettingNLDisambiguationAndAllBranches|TestSideTaskStopButtonForkErrorAndQuickWins|TestConsoleViewRendersRoleCardInline|TestConsoleTopbarFeedXrayHubAndDrawerToggle|TestConsoleMaximizeRestoreNeverLocks|TestConsoleSubrailSearchUnreadModalAndDeleteSideChat)'

# 仅跑全功能业务与扩展生态 Shell 专项（3A/3B/3C/3D）
cd app && go test -count=1 ./internal/shell -run '^(TestAutomationsViewCRUDToggleRunAndRender|TestCalendarMonthlyGridView|TestPlaintextSettingJSONPermissionsSkillsSingleSettingAndMacPulse|TestIdeasDismissTabAndPermanentDelete|TestConsoleHubViewsIdeasTasksCalendarSkillsResources|TestConsoleFileSpaceTeamPersonalAndDomainSync|TestConsoleInboxFiltersActionsReplyAndEnterTodo|TestConsoleOverviewApproveUsesInboxDone|TestConsoleProjectsScopeFilterAndCreate|TestConsoleProjectDetailTabsDomainSwitchAndBusinessSlots|TestConsoleProjectDeleteArchiveAndScopeSync|TestBizStorePersistedViewsRenderAndInteract|TestWorkbench|TestWbSlashCommandsAndAutoPopovers|TestForkAndRewindErrorHandlingOrdinalMatchAndMetadataSync|TestConsoleDraftIsolationAndNoReverseOverwrite|TestPTYDrawerNoAutoRestartOnExitEmptyEnterMultiTabAndErrorIsolation|TestNonGitDirTruthfulStatusAndBoundGitRepo|TestExtensions|TestProviderSettings|TestSafeProviderAuthURL|TestHooksViewRoundTripPresetsToggleAndRender|TestLegalModule|TestKoiPond)'
```

### 4.2 L1：Headless CLI 沙盒契约与 Unix Socket IPC（零 API 费用，共 22 条）

```bash
# 1. Headless CLI & ControlBridge 端到端测试
cd app && go test -v -count=1 ./cmd/agent-lite ./internal/control

# 2. 独立临时数据目录（--headless --data <tmp> --json）实跑冒烟（注意全局参数为 --data）
cd app && TMPD=$(mktemp -d) && \
  AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMPD" --json status && \
  AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMPD" --json project create --isolated "Audit Case" && \
  AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMPD" --json memory rules && \
  AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMPD" --json setting set auto-approve-local false && \
  AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMPD" --json session stats && \
  AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMPD" --json compact --instructions "保留关键架构决策" && \
  AGENT_LITE_FAKE=1 go run ./cmd/agent-lite --headless --data "$TMPD" --json logs --path && \
  rm -rf "$TMPD"
```

### 4.3 L2：真机活体联调、视觉回归与故障注入（需运行中桌面 App，共 7 条）

```bash
# 1. 确认桌面实例存活与零崩溃日志
cd app && go run ./cmd/agent-lite --live --json status && \
  go run ./cmd/agent-lite --live --json logs --crash --tail 20

# 2. 离屏视觉基线快照（$AL_SNAP）+ 三套皮肤活体切换与表面撕出/回落（BM-LOOK-06）
cd app && AL_SNAP=/tmp/al-snap-bench go test -v ./internal/shell -run '^(TestSnapshots|TestV5Snapshots)$' && \
  go run ./cmd/agent-lite --live --json surface tear-out automations && \
  go run ./cmd/agent-lite --live --json setting set theme-skin dark && sleep 0.4 && \
  go run ./cmd/agent-lite --live --json setting set theme-skin glass && sleep 0.4 && \
  go run ./cmd/agent-lite --live --json setting set theme-skin paper && \
  go run ./cmd/agent-lite --live --json surface dock automations

# 3. 60fps 屏幕录制与逐帧动效审计（BM-MOTN-07，macOS）
OUT=/tmp/al-bench-motion-$(date +%s); mkdir -p "$OUT/frames"
screencapture -v -k -V 14 "$OUT/rec.mov" & RPID=$!; sleep 0.5
(cd app && \
  go run ./cmd/agent-lite --live --json mode chat && \
  go run ./cmd/agent-lite --live --json chat send '第1轮：测试单道光晕与流光环' && \
  go run ./cmd/agent-lite --live --json surface tear-out automations && sleep 0.6 && \
  go run ./cmd/agent-lite --live --json surface dock automations)
wait "$RPID"
ffmpeg -y -i "$OUT/rec.mov" -vf fps=60 "$OUT/frames/f_%04d.png"
```

> 故障注入演练（401/402/429 密文脱敏、断网/超时恢复、MyGo 调试器 `⌥⌘I` 与 `MYGO_FRAME_STATS=16`）完整剧本见 [03-features-ecosystem.md](03-features-ecosystem.md#41-故障注入矩阵fault-injection-standard)。

### 4.4 L3：真实 DeepSeek 长程/召回基准与零上下文盲测（发版前必跑，共 4 条）

> 前置条件：`~/.agent_lite/setting.json` 已配置 `deepseek_api_key` 或已导出 `DEEPSEEK_API_KEY`；所有 `--eval*` 均运行在独立临时沙盒目录，不污染用户真实数据。

```bash
cd app

# 1. 渐进披露与设计/工具护栏基准（T1..T7，对应 BH-TOOL-06）
go run . --eval --profiles=progressive:deepseek-v4-flash:low --tasks=T1,T2,T4,T6 --out=/tmp/eval-design.json

# 2. 23 轮 5 天长程记忆、压缩与重启召回基准（R1..R7 + KV Cache >= 85%，对应 BH-CTX-06）
go run . --eval-long --model=deepseek-v4-flash --thinking=low --out=/tmp/eval-long.json --md=/tmp/eval-long.md

# 3. 4 混淆活跃事项 + 1 归档事项冷重启召回压测（Q1..Q6，0 串台，对应 BH-MEM-06）
go run . --eval-recall --model=deepseek-v4-flash --thinking=low --out=/tmp/eval-recall.json

# 4. 18 场景实时项目路由行为评测（P01..P18，对应 BH-MEM-06）
LIVE_PROJECT_EVAL=1 STRICT_EVAL=1 go test -v -timeout 20m ./internal/eval -run '^TestLiveProjectEval$'
```

> L3 零上下文新用户 5 任务盲测协议（`BM-IA-05`，步数 `<= 3`、完成率 `>= 90%`）见 [02-modes-ui-experience.md](02-modes-ui-experience.md)。

### 4.5 一键 JSON 契约校验与评分汇总命令

复制运行以下脚本，可自动验证 3 份 JSON 合法性、字段完整性、Case ID 全局唯一性及 100 分权重守恒，并支持传入结果 JSON（`{"BH-TOOL-01": true, ...}`）自动计算 100 分制得分与 Release Gate 判定：

```bash
python3 - <<'EOF'
import json, sys, pathlib

files = [
    "docs/benchmark/cases/harness.json",
    "docs/benchmark/cases/modes-ui.json",
    "docs/benchmark/cases/features-ecosystem.json",
]
req = {"id","category","title","tier","priority","preconditions","input","runner","command","assertions","metrics","failure_modes"}
pweight = {"P0": 2.0, "P1": 1.0, "P2": 0.5}

# 可选：若存在 /tmp/bench-results.json（格式 {"BH-TOOL-01": true, ...}），按真实结果算分；否则输出满分结构校验
res_path = pathlib.Path("/tmp/bench-results.json")
results = json.loads(res_path.read_text()) if res_path.exists() else None

seen = set()
total_weight = 0
total_score = 0.0
p0_failed = []

print(f"{'Suite':<22} {'Wt':>4} {'Cases':>5} {'L0':>4} {'L1':>4} {'L2':>4} {'L3':>4} {'P0':>4} {'P1':>4} {'Score':>8}")
print("-" * 74)
for fp in files:
    d = json.loads(pathlib.Path(fp).read_text())
    total_weight += d["weight"]
    tiers = {"L0":0,"L1":0,"L2":0,"L3":0}
    prios = {"P0":0,"P1":0,"P2":0}
    w_all = w_pass = 0.0
    for c in d["cases"]:
        assert req.issubset(c.keys()), f"Missing fields in {c.get('id')}"
        assert c["id"] not in seen, f"Duplicate ID: {c['id']}"
        seen.add(c["id"])
        tiers[c["tier"]] += 1
        prios[c["priority"]] += 1
        pw = pweight[c["priority"]]
        w_all += pw
        passed = True if results is None else bool(results.get(c["id"], False))
        if passed:
            w_pass += pw
        elif c["priority"] == "P0":
            p0_failed.append(c["id"])
    score = d["weight"] * (w_pass / w_all) if w_all else 0.0
    total_score += score
    print(f"{d['suite']:<22} {d['weight']:>4} {len(d['cases']):>5} {tiers['L0']:>4} {tiers['L1']:>4} {tiers['L2']:>4} {tiers['L3']:>4} {prios['P0']:>4} {prios['P1']:>4} {score:>8.2f}")

assert total_weight == 100, f"Expected total weight 100, got {total_weight}"
print("-" * 74)
mode = "RESULT" if results is not None else "SCHEMA-ONLY (all-pass ceiling)"
gate = "GO" if (not p0_failed and total_score >= 90.0) else f"NO-GO (P0 failed: {p0_failed})"
print(f"Total Cases={len(seen)} | Total Weight={total_weight} | Score={total_score:.2f}/100 [{mode}] | Gate={gate}")
EOF
```

---

## 五、基线核验记录（Zero-Hallucination Audit）

本总纲发布前已完成以下自动化与人工交叉审计：

1. **JSON 结构与权重守恒**：3 份 JSON 均通过 `python3 -m json.tool` 校验，12 个标准字段齐全，80 条 Case ID（`BH-*` 28、`BM-*` 24、`BF-*` 28）全局零重复，权重 `40 + 30 + 30 = 100`。
2. **Go 测试名 100% 真实存在**：所有 `go test -run` 正则及每个 `|` 分支均与 `app/` 下真实 `Test*` 函数一一匹配（零虚构测试名、零空匹配）。
3. **CLI 命令与全局参数 100% 对齐 `app/cmd/agent-lite/` & `app/main.go`**：确认全局目录参数为 `--data <dir>`（非 `--data-dir`）、`note add` 参数为 `--tags`、皮肤切换走 `setting set theme-skin <paper|dark|glass>`、`logs` 支持 `--tail`/`--crash`/`--path`、`--eval`/`--eval-long`/`--eval-recall` 位于 `app/main.go`。
4. **Surface 目录与业务枚举对齐源码**：确认 13 个 Board 模块、7 个内置应用（`app:*`）、9 个设置分类（`settings:*`）、22 个静态单项设置（含 `setting:providers`）+ 动态 `setting:mcp-*`、`module:legal-practice/legal-hub`、`module:koi-pond/pond` 以及 6 个邮箱预设（`Gmail / Outlook / QQ / 163 / 飞书邮箱 / 自定义`）与源码完全一致。

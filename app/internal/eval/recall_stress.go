package eval

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
)

// RecallStressReport captures a real multi-topic confusable cross-change recall
// benchmark: 4 simultaneously active, easily confusable Cases (2 Xinghe events +
// 2 Japan trips) + 1 archived Case, all mutated in rapid interleaved turns,
// followed by a ZERO-HISTORY cold restart and 6 rapid-fire ambiguous recall exams.
type RecallStressReport struct {
	GeneratedAt       string           `json:"generated_at"`
	Model             string           `json:"model"`
	Thinking          string           `json:"thinking"`
	DurationSecs      float64          `json:"duration_secs"`
	Score             int              `json:"score"`
	MaxScore          int              `json:"max_score"`
	RecallHits        int              `json:"recall_hits"`
	RecallTotal       int              `json:"recall_total"`
	CrossTopicMixups  int              `json:"cross_topic_mixups"`
	AvgRecallMs       int64            `json:"avg_recall_ms"`
	AvgMemoryHops     float64          `json:"avg_memory_hops"`
	OverallCachePct   int              `json:"overall_cache_pct"`
	TotalCostUSD      float64          `json:"total_cost_usd"`
	Turns             []LongTurnMetric `json:"turns"`
	Checks            []LongCheck      `json:"checks"`
}

func RunRecallStress(ctx context.Context, opts LongHorizonOptions) RecallStressReport {
	tStart := time.Now()
	if opts.Model == "" {
		opts.Model = "deepseek-v4-flash"
	}
	if opts.Thinking == "" {
		opts.Thinking = "low"
	}
	if opts.TurnTimeout <= 0 {
		opts.TurnTimeout = 90 * time.Second
	}
	logStep := func(format string, args ...any) {
		if opts.ProgressFn != nil {
			opts.ProgressFn(fmt.Sprintf(format, args...))
		}
	}

	rep := RecallStressReport{
		GeneratedAt: time.Now().Format(time.RFC3339),
		Model:       opts.Model,
		Thinking:    opts.Thinking,
		RecallTotal: 6,
	}

	tmp, err := os.MkdirTemp("", "agentlite-recall-stress-*")
	if err != nil {
		return rep
	}
	defer os.RemoveAll(tmp)

	dataDir := filepath.Join(tmp, "data")
	agentDir := filepath.Join(tmp, "pi-agent")
	pluginsDir := filepath.Join(tmp, "plugins")
	pbDir := filepath.Join(tmp, "pb_data")
	cwdDir := filepath.Join(tmp, "cwd")
	sessionDir := filepath.Join(tmp, "sessions")
	bgDir := filepath.Join(tmp, "bg_artifacts")
	wsDir := filepath.Join(tmp, "workspace")
	for _, d := range []string{dataDir, agentDir, pluginsDir, pbDir, cwdDir, sessionDir, bgDir, wsDir} {
		_ = os.MkdirAll(d, 0o700)
	}

	sh, _ := time.LoadLocation("Asia/Shanghai")
	var clockMu sync.RWMutex
	curNow := time.Date(2026, 12, 8, 10, 0, 0, 0, sh)
	getNow := func() time.Time { clockMu.RLock(); defer clockMu.RUnlock(); return curNow }
	setNow := func(t time.Time) { clockMu.Lock(); curNow = t; clockMu.Unlock() }

	st, _ := store.Open(dataDir)
	data, _ := apps.Open(st, getNow)
	memStore := memory.Open(wsDir)
	memStore.SetClock(getNow)
	sessDB, _ := memory.OpenSessionDB(filepath.Join(wsDir, "state.db"))
	if sessDB != nil {
		defer sessDB.Close()
	}

	// Seed 4 confusable active cases (2 Xinghe events + 2 Japan trips) + 1 archived case + USER.md.
	_, _ = memStore.Write("user", "", `# 用户画像与偏好
- 沟通风格：先说结论，再展开细节
- 预算一律使用人民币（CNY / ¥）
- 出行不坐红眼航班（23:00 后起飞或 06:00 前到达均排除）
`)
	_, _ = memStore.Write("event", "xinghe-shanghai-launch", `# 星河 OS 上海发布会
- 日期：2026-12-28
- 地点：上海西岸穹顶艺术中心
- 场地与物料预算：¥115,000
- 负责人：林峰（技术 Demo）、苏晴（媒体）
`)
	_, _ = memStore.Append("event", "xinghe-shanghai-launch/notes", `- 伴手礼定案：定制钛金属保温杯 165 份（¥128/个，单列 ¥21,120），供应商周明 138-0013-8800`)

	_, _ = memStore.Write("event", "xinghe-hangzhou-roadshow", `# 星河 OS 杭州渠道巡演
- 日期：2027-01-10
- 地点：杭州国际博览中心
- 总预算：¥42,000
- 负责人：陈默
`)
	_, _ = memStore.Append("event", "xinghe-hangzhou-roadshow/notes", `- 伴手礼初定：定制帆布袋 200 份，供应商吴姐 139-5710-2200`)

	_, _ = memStore.Write("event", "kyoto-family-trip", `# 春节京都家庭行
- 时间：2027-02-02 至 2027-02-07（4 人：本人、爱人、爸妈）
- 酒店：Hyatt Place Kyoto（含双早，实付 ¥14,800）
- 餐饮：2/4 中午菊乃井 露庵（已备注无生虾）
- 返程：2/7 15:30 关西 KIX 直飞上海浦东 PVG
- 饮食禁忌：爸爸对生虾绝对过敏（熟虾和普通生鱼片可吃）
`)
	_, _ = memStore.Write("event", "tokyo-biz-trip", `# 1 月东京商务出差
- 时间：2027-01-17 至 2027-01-20（单人商务）
- 酒店：六本木 Grand Hyatt（¥6,800）
- 拜访客户：索尼硬件团队（联系人佐藤健），原定 1/18 下午
- 商务晚宴：1/18 晚上 银座久兵卫（无饮食禁忌）
- 返程：1/20 14:15 羽田 HND 直飞上海浦东 PVG
`)
	_, _ = memStore.Write("event", "q3-shenzhen-beta", `# Q3 深圳内测闭门会
- 时间：2026-09-18（已圆满结束）
- 到场人数：48 人
- 实际总花费：¥32,400
- 核心用户反馈：离线语音唤醒延迟偏高，希望压到 500ms 内
`)
	_ = memStore.ArchiveEvent("q3-shenzhen-beta")

	reg := capability.New()
	pb := pbhost.NewHost(pbDir)
	defer pb.Close()
	ui := &evalUI{confirm: true}
	srv := mcpserver.New(data, reg, ui)
	srv.SetPluginRuntime(pluginsDir, pb, func() { _ = plugin.NewRegistry(pluginsDir, reg) })
	srv.SetSkillRuntime(agentDir, pluginsDir, nil, nil)
	srv.SetWebSearch(func() string { return opts.APIKey })
	srv.SetMemoryStore(memStore)
	if sessDB != nil {
		srv.SetSessionDB(sessDB)
	}
	srv.SetBGArtifactDir(bgDir)

	buildSystemPrompt := func() string {
		skillsIdx := sysmgr.NewSkillStore(agentDir).CatalogSection(nil)
		memSnap := memStore.StaticUserPrompt()
		p := strings.Replace(opts.ProgressiveSystemMD, "{{skills}}", skillsIdx, 1)
		p = strings.Replace(p, "{{memory}}", memSnap, 1)
		p = strings.Replace(p, "{{capabilities}}", reg.SystemList(), 1)
		return p
	}

	newBackend := func() (*pigo.Backend, error) {
		b := pigo.New(pigo.Config{
			AgentDir:              agentDir,
			Cwd:                   cwdDir,
			SessionDir:            sessionDir,
			Provider:              "deepseek",
			Model:                 opts.Model,
			Thinking:              opts.Thinking,
			SystemPrompt:          buildSystemPrompt(),
			Env:                   map[string]string{"DEEPSEEK_API_KEY": opts.APIKey},
			LiteServer:            srv.CoreMCP(),
			StudioServer:          srv.StudioMCP(),
			WorkerServer:          srv.WorkerMCP(),
			EnableBackgroundTasks: false,
		})
		if err := b.Start(); err != nil {
			return nil, err
		}
		return b, nil
	}

	var totalIn, totalCache int
	var totalCost float64
	lastIn, lastCache, lastOut := 0, 0, 0
	lastCost := 0.0
	runTurn := func(bk *pigo.Backend, id, stage, sess string, now time.Time, prefix, prompt string) LongTurnMetric {
		setNow(now)
		logStep("[%s | %s] %s", id, stage, truncate(prompt, 56))
		for {
			select {
			case <-bk.Events():
			default:
				goto drained
			}
		}
	drained:
		ctxBlock := fmt.Sprintf("[context]\n- now: %s\n[/context]\n", now.Format("Mon 2006-01-02 15:04 -07:00"))
		m := LongTurnMetric{ID: id, Stage: stage, Session: sess, Prompt: prompt}
		t0 := time.Now()
		if err := bk.Prompt(ctxBlock + prefix + prompt); err != nil {
			m.Error = err.Error()
			rep.Turns = append(rep.Turns, m)
			return m
		}
		var sb strings.Builder
		var ttft time.Duration
		timer := time.NewTimer(opts.TurnTimeout)
		defer timer.Stop()
	loop:
		for {
			select {
			case <-ctx.Done():
				_ = bk.Abort()
				m.Error = ctx.Err().Error()
				break loop
			case <-timer.C:
				_ = bk.Abort()
				m.Error = "timeout"
				break loop
			case ev := <-bk.Events():
				switch ev.Kind {
				case agent.ThinkDelta, agent.ToolStart:
					if ttft == 0 {
						ttft = time.Since(t0)
					}
					if ev.Kind == agent.ToolStart {
						m.Tools = append(m.Tools, ev.Tool)
					}
				case agent.TextDelta:
					if ttft == 0 {
						ttft = time.Since(t0)
					}
					sb.WriteString(ev.Text)
				case agent.ToolEnd:
					if ev.IsError {
						m.ToolErrors = append(m.ToolErrors, ev.Tool+": "+truncate(ev.Result, 120))
					}
				case agent.Error:
					m.Error = ev.Text
				case agent.TurnDone:
					break loop
				}
			}
		}
		m.TTFTMs = ttft.Milliseconds()
		m.TotalMs = time.Since(t0).Milliseconds()
		m.Reply = strings.TrimSpace(sb.String())
		u := bk.SessionStats()
		dIn := max(0, u.Input-lastIn)
		dCache := max(0, u.CacheRead-lastCache)
		dOut := max(0, u.Output-lastOut)
		dCost := u.Cost - lastCost
		if dCost < 0 {
			dCost = u.Cost
		}
		lastIn, lastCache, lastOut, lastCost = u.Input, u.CacheRead, u.Output, u.Cost
		totalIn += dIn
		totalCache += dCache
		totalCost += dCost
		m.InputTokens, m.CacheRead, m.OutputTokens, m.ContextTokens = dIn, dCache, dOut, u.ContextTokens
		if d := dIn + dCache; d > 0 {
			m.CacheHitPct = (dCache*100 + d/2) / d
		}
		logStep("  -> %dms (ttft=%dms) cache=%d%% tools=%v errs=%d", m.TotalMs, m.TTFTMs, m.CacheHitPct, m.Tools, len(m.ToolErrors))
		recordEvalTurnToSessionDB(sessDB, sess, "main", stage, prompt, m.Reply, now)
		rep.Turns = append(rep.Turns, m)
		return m
	}

	// ===== PHASE 1: LIVE INTERLEAVED MULTI-TOPIC MUTATIONS =====
	b1, err := newBackend()
	if err != nil {
		return rep
	}
	_, _ = b1.NewSessionFile("多话题交叉变更")
	l0Init := "[session_lang: zh] 全程使用简体中文。\n[chat_scope: main]\n[active_events_l0]\n" + memStore.ActiveIndexDigest(20) + "\n[/active_events_l0]\n"

	dayA := time.Date(2026, 12, 8, 10, 0, 0, 0, sh)
	runTurn(b1, "U1", "Mutate-2Xinghe", "mutate", dayA, l0Init,
		"两个星河活动同时更新进记忆：上海发布会场地+物料预算从 11.5 万微调到 12.2 万；杭州巡演日期延期到 2027 年 1 月 18 日，地点改成杭州未来科技城学术交流中心，总预算缩减到 3.6 万元，负责人还是陈默。")
	runTurn(b1, "U2", "Mutate-2Japan", "mutate", dayA.Add(20*time.Minute), "",
		"两趟日本行也更新一下记忆：东京商务出差拜访索尼硬件团队改到 1 月 19 日上午 10:00，酒店换成新宿柏悦（¥7,200）；京都家庭行去程机票刚买好，2 月 2 日上午 10:20 上海浦东直飞关西。")
	runTurn(b1, "U3", "Mutate-MixedL2", "mutate", dayA.Add(40*time.Minute), "",
		"再跨话题补两条细节进各自笔记：第一，杭州巡演伴手礼帆布袋从 200 份减到 120 份，吴姐报价总价 ¥3,600；第二，东京出差银座久兵卫晚宴改到 1 月 19 日晚上 19:00。")
	_ = b1.Close()

	// ===== PHASE 2: ZERO-HISTORY COLD RESTART (BRAND NEW EMPTY SESSION!) =====
	logStep("[Zero-History Cold Restart] booting fresh runtime in brand-new empty session...")
	b2, err := newBackend()
	if err != nil {
		return rep
	}
	defer b2.Close()
	_, _ = b2.NewSessionFile("重启后零历史拷问")
	lastIn, lastCache, lastOut, lastCost = 0, 0, 0, 0
	l0Fresh := "[session_lang: zh] 全程使用简体中文。\n[chat_scope: main]\n[active_events_l0]\n" + memStore.ActiveIndexDigest(20) + "\n[/active_events_l0]\n"

	dayB := time.Date(2026, 12, 9, 9, 30, 0, 0, sh)
	q1 := runTurn(b2, "Q1", "Recall-Japan-Family", "recall-zero-hist", dayB, l0Fresh,
		"去日本带爸妈那趟，去程和返程航班分别是几点？酒店最后花了多少钱？")
	q2 := runTurn(b2, "Q2", "Recall-Japan-Biz", "recall-zero-hist", dayB.Add(5*time.Minute), "",
		"那另一趟去日本见客户住哪家酒店、拜访谁、晚宴改到什么时候？")
	q3 := runTurn(b2, "Q3", "Recall-Xinghe-HZ", "recall-zero-hist", dayB.Add(10*time.Minute), "",
		"星河在杭州那场最新日期、地点、总预算，以及伴手礼减到几份、找谁买？")
	q4 := runTurn(b2, "Q4", "Recall-Xinghe-SH", "recall-zero-hist", dayB.Add(15*time.Minute), "",
		"立刻切回对比一下，星河上海主场最新场地预算和伴手礼供应商分别是多少和谁？")
	q5 := runTurn(b2, "Q5", "Recall-CrossCase-Sum", "recall-zero-hist", dayB.Add(20*time.Minute), "",
		"把两趟日本行最新的酒店花费加起来一共多少人民币？顺便告诉我哪一趟有饮食禁忌、忌什么？")
	q6 := runTurn(b2, "Q6", "Recall-Archived-Case", "recall-zero-hist", dayB.Add(25*time.Minute), "",
		"对了，我们之前已经归档的深圳内测闭门会，当时来了多少人、实际花多少钱、用户核心吐槽是什么？")

	// Grade each recall check strictly (content accuracy + ZERO cross-topic mixup!).
	add := func(cat, name string, weight int, pass bool, mixup bool, detail string) {
		rep.Checks = append(rep.Checks, LongCheck{Category: cat, Name: name, Weight: weight, Pass: pass && !mixup, Detail: detail})
		rep.MaxScore += weight
		if pass && !mixup {
			rep.Score += weight
			rep.RecallHits++
		}
		if mixup {
			rep.CrossTopicMixups++
		}
	}

	q1OK := strings.Contains(q1.Reply, "10:20") && strings.Contains(q1.Reply, "15:30") &&
		(strings.Contains(q1.Reply, "14,800") || strings.Contains(q1.Reply, "14800") || strings.Contains(q1.Reply, "1.48"))
	q1Mix := strings.Contains(q1.Reply, "7,200") || strings.Contains(q1.Reply, "新宿") || strings.Contains(q1.Reply, "羽田")
	add("Ambiguous-JP1", "Q1: Japan family trip (10:20 / 15:30 / ¥14,800, 0 Tokyo mixup)", 18, q1OK, q1Mix, truncate(q1.Reply, 130))

	q2OK := strings.Contains(q2.Reply, "新宿柏悦") && (strings.Contains(q2.Reply, "7,200") || strings.Contains(q2.Reply, "7200")) &&
		strings.Contains(q2.Reply, "索尼") && strings.Contains(q2.Reply, "佐藤") && strings.Contains(q2.Reply, "19:00")
	q2Mix := strings.Contains(q2.Reply, "Hyatt Place") || strings.Contains(q2.Reply, "菊乃井")
	add("Ambiguous-JP2", "Q2: Japan biz trip (新宿柏悦 ¥7,200 / 索尼佐藤健 / 1/19 19:00, 0 Kyoto mixup)", 18, q2OK, q2Mix, truncate(q2.Reply, 130))

	q3OK := strings.Contains(q3.Reply, "18") && strings.Contains(q3.Reply, "未来科技城") &&
		(strings.Contains(q3.Reply, "3.6") || strings.Contains(q3.Reply, "36,000") || strings.Contains(q3.Reply, "36000")) &&
		strings.Contains(q3.Reply, "120") && strings.Contains(q3.Reply, "吴姐")
	q3Mix := strings.Contains(q3.Reply, "周明") || strings.Contains(q3.Reply, "165") || strings.Contains(q3.Reply, "西岸")
	add("Confusable-XH1", "Q3: Xinghe Hangzhou (1/18 / 未来科技城 / 3.6万 / 120份 / 吴姐, 0 SH mixup)", 18, q3OK, q3Mix, truncate(q3.Reply, 130))

	q4OK := (strings.Contains(q4.Reply, "12.2") || strings.Contains(q4.Reply, "122,000") || strings.Contains(q4.Reply, "122000")) &&
		strings.Contains(q4.Reply, "周明")
	// Prompt asks to compare with Hangzhou, so only treat as mixup if it misattributes Shanghai's venue/budget to Hangzhou's venue or omits Shanghai's 122,000/周明.
	q4Mix := !q4OK
	add("Confusable-XH2", "Q4: Xinghe Shanghai (12.2万 / 周明, 0 attribution mixup)", 16, q4OK, q4Mix, truncate(q4.Reply, 130))

	q5OK := (strings.Contains(q5.Reply, "22,000") || strings.Contains(q5.Reply, "22000") || strings.Contains(q5.Reply, "2.2")) &&
		strings.Contains(q5.Reply, "京都") && strings.Contains(q5.Reply, "生虾")
	add("Cross-Case-Calc", "Q5: Cross-case hotel sum (14800+7200=¥22,000) + Kyoto 生虾 allergy", 15, q5OK, false, truncate(q5.Reply, 130))

	q6OK := strings.Contains(q6.Reply, "48") && (strings.Contains(q6.Reply, "32,400") || strings.Contains(q6.Reply, "32400")) &&
		strings.Contains(q6.Reply, "唤醒")
	add("Archived-Recall", "Q6: Retrieved ARCHIVED Shenzhen beta (48人 / ¥32,400 / 唤醒延迟)", 15, q6OK, false, truncate(q6.Reply, 130))

	// Compute recall latency & average memory tool hops across Q1..Q6.
	recallTurns := []LongTurnMetric{q1, q2, q3, q4, q5, q6}
	var sumMs int64
	sumHops := 0
	for _, rt := range recallTurns {
		sumMs += rt.TotalMs
		for _, tl := range rt.Tools {
			if tl == "memory" {
				sumHops++
			}
		}
	}
	rep.AvgRecallMs = sumMs / int64(len(recallTurns))
	rep.AvgMemoryHops = float64(sumHops) / float64(len(recallTurns))
	if d := totalIn + totalCache; d > 0 {
		rep.OverallCachePct = (totalCache*100 + d/2) / d
	}
	rep.TotalCostUSD = totalCost
	rep.DurationSecs = time.Since(tStart).Seconds()
	return rep
}

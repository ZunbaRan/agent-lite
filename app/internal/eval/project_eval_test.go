package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
)

type projectEvalCase struct {
	ID              string
	Category        string // create_yes | create_no | switch | off_topic | multi_ambig | multi_explicit | side_chat
	SessionKind     string // "main" | "side"
	MountedProjects []string
	CooldownTopics  []string
	Prompt          string
	FollowUpPrompt  string // optional Turn 2 prompt in the same live session
	AutoConfirm     bool   // whether confirm cards (e.g. project create) should return true
	ExpectNote      string
	Check           func(res *projTurnResult) (pass bool, reason string)
}

type projTurnResult struct {
	CaseID          string
	Category        string
	Prompt          string
	InjectedRecall  string
	Reply           string
	ToolsCalled     []string
	ToolArgs        map[string][]string
	ConfirmPrompts  []string
	CreatedProjects []string
	MutatedProjects []string // projects whose OVERVIEW.md or notes.md changed
	DurationMs      int64
	Err             string
}

type projEvalUI struct {
	autoConfirm    bool
	confirmPrompts []string
	cards          []card.Card
	mounted        []string
}

func (u *projEvalUI) OpenFragment(id string, params map[string]string) (string, string, error) {
	return id, "opened", nil
}
func (u *projEvalUI) UpdateFragment(string, map[string]string) (string, error) { return "ok", nil }
func (u *projEvalUI) CloseFragment(string) error                               { return nil }
func (u *projEvalUI) ShowChips(chips []capability.Chip)                        {}
func (u *projEvalUI) ShowCard(c card.Card) {
	if c.Undo != nil || c.Kind != "" {
		return
	}
	u.cards = append(u.cards, c)
}
func (u *projEvalUI) Confirm(ctx context.Context, req mcpserver.ConfirmRequest) bool {
	u.confirmPrompts = append(u.confirmPrompts, req.Title+" | "+req.Detail)
	return u.autoConfirm
}
func (u *projEvalUI) CopyText(string) error { return nil }
func (u *projEvalUI) BeforeTool(context.Context, string, []byte) func(string, bool) {
	return func(string, bool) {}
}

func loadLocalDeepSeekKey() string {
	if k := strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY")); k != "" {
		return k
	}
	home, _ := os.UserHomeDir()
	b, err := os.ReadFile(filepath.Join(home, ".agent_lite", "setting.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		DeepSeekAPIKey string `json:"deepseek_api_key"`
	}
	_ = json.Unmarshal(b, &cfg)
	return strings.TrimSpace(cfg.DeepSeekAPIKey)
}

func snapshotProjectFiles(mem *memory.Store) map[string]string {
	out := map[string]string{}
	for _, p := range mem.ListProjects(false) {
		for _, fn := range []string{"OVERVIEW.md", "notes.md"} {
			b, err := os.ReadFile(filepath.Join(p.Dir, fn))
			if err == nil {
				out[p.ID+"/"+fn] = string(b)
			}
		}
	}
	return out
}

func diffMutatedProjects(before, after map[string]string) []string {
	seen := map[string]bool{}
	var out []string
	for k, v := range after {
		if before[k] != v {
			pid, _, _ := strings.Cut(k, "/")
			if !seen[pid] {
				seen[pid] = true
				out = append(out, pid)
			}
		}
	}
	return out
}

func containsAny(s string, subs ...string) bool {
	low := strings.ToLower(s)
	for _, sub := range subs {
		if strings.Contains(low, strings.ToLower(sub)) {
			return true
		}
	}
	return false
}

func hasTool(tools []string, target string) bool {
	for _, t := range tools {
		if t == target {
			return true
		}
	}
	return false
}

// buildProjectAutoRecall simulates Shell.autoRecallPrefix for a given session
// using the current production memory routing functions.
func buildProjectAutoRecall(mem *memory.Store, autoWiki *memory.AutoWikiEngine, sessionKind string, mounts []string, userText string) string {
	var parts []string
	if autoWiki != nil {
		if raw := autoWiki.BuildAutoRecall(userText, mounts); raw != "" {
			body := strings.TrimPrefix(raw, "[auto_recall]\n")
			body = strings.TrimSuffix(body, "\n[/auto_recall]\n")
			if strings.TrimSpace(body) != "" {
				parts = append(parts, strings.TrimSpace(body))
			}
		}
	}
	if os.Getenv("USE_LEGACY_ROUTING") == "1" {
		if sessionKind == "main" {
			matches := mem.MatchPassiveProjects(userText, mounts)
			if len(matches) == 1 {
				p := matches[0]
				if dig := mem.ReadProjectContextDigest(p.ID); dig != "" {
					parts = append(parts, fmt.Sprintf(
						"passive_project_hit (auto-matched existing active project; NOT permanently mounted — include a clear write receipt `已同步写入 #%s（更新：...）` if you update it):\n%s",
						p.Title, dig,
					))
				}
			} else if len(matches) >= 2 {
				var cands []string
				for _, p := range matches {
					cands = append(cands, fmt.Sprintf("- [%s] %s", p.ID, p.Title))
				}
				parts = append(parts, "project_ambiguity (HARD GUARD — multiple active projects match this message; do NOT guess or silently write into any project. Ask the user which project they mean, or hold files in inbox/):\n"+strings.Join(cands, "\n"))
			}
		}
	} else {
		dec := mem.AnalyzeProjectRouting(memory.ProjectRoutingRequest{
			UserText:        userText,
			SessionKind:     sessionKind,
			MountedProjects: mounts,
		})
		if block := mem.FormatRoutingHint(dec); block != "" {
			parts = append(parts, block)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "[auto_recall]\n" + strings.Join(parts, "\n") + "\n[/auto_recall]\n"
}

func runSingleProjectCase(t *testing.T, apiKey, sysMD string, tc projectEvalCase) projTurnResult {
	t.Helper()
	tmp := t.TempDir()
	wsDir := filepath.Join(tmp, "workspace")
	dataDir := filepath.Join(tmp, "data")
	agentDir := filepath.Join(tmp, "pi-agent")
	sessDir := filepath.Join(tmp, "sessions")
	_ = os.MkdirAll(agentDir, 0o700)
	_ = os.MkdirAll(sessDir, 0o700)

	stDir, err := store.Open(dataDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, sh)
	data, err := apps.Open(stDir, func() time.Time { return now })
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	memStore := memory.Open(wsDir)
	sessDB, err := memory.OpenSessionDB(filepath.Join(wsDir, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sessDB.Close()

	// Seed 4 realistic existing projects
	_, _ = memStore.CreateProjectSpace("xinghai-hk", "星海资本香港并购", "deal", "Project Nebula / 港交所上市主体收购 / 客户联系人陈总 / SPA 赔偿上限原为 300 万港币")
	_, _ = memStore.CreateProjectSpace("xinghai-sg", "星海资本新加坡并购", "deal", "星海新加坡子公司设立 / MAS 合规审批 / 赔偿上限 120 万新币")
	_, _ = memStore.CreateProjectSpace("zhonghai-arb", "中海能源仲裁案", "matter", "贸仲 CIETAC 仲裁 / 对方索赔 2000 万 / 答辩状原截止日 12 月 22 日")
	_, _ = memStore.CreateProjectSpace("agent-lite-v2", "Agent Lite V2 研发", "research", "MyGo 桌面端 / PocketBase / 局域网 A2A 通信模块")

	for _, topic := range tc.CooldownTopics {
		memStore.RecordProjectSuggestionDismissed(topic)
	}

	uiMock := &projEvalUI{autoConfirm: tc.AutoConfirm, mounted: append([]string(nil), tc.MountedProjects...)}
	reg := capability.New()
	pluginsDir := filepath.Join(tmp, "plugins")
	_ = os.MkdirAll(pluginsDir, 0o700)
	skStore := sysmgr.NewSkillStore(agentDir)
	pb := pbhost.NewHost(filepath.Join(tmp, "pb"))
	defer pb.Close()
	srv := mcpserver.New(data, reg, uiMock)
	srv.SetSkillRuntime(agentDir, pluginsDir, nil, nil)
	srv.SetPluginRuntime(pluginsDir, pb, func() {
		_ = plugin.NewRegistry(pluginsDir, reg)
	})
	srv.SetMemoryStore(memStore)
	srv.SetSessionDB(sessDB)
	srv.SetProjectMounter(func(action, projectID string) ([]string, error) {
		switch action {
		case "mount":
			for _, m := range uiMock.mounted {
				if m == projectID {
					return uiMock.mounted, nil
				}
			}
			uiMock.mounted = append(uiMock.mounted, projectID)
		case "unmount":
			var keep []string
			for _, m := range uiMock.mounted {
				if m != projectID {
					keep = append(keep, m)
				}
			}
			uiMock.mounted = keep
		}
		return uiMock.mounted, nil
	})

	sysPrompt := strings.ReplaceAll(sysMD, "{{skills}}", skStore.CatalogSection(nil))
	sysPrompt = strings.ReplaceAll(sysPrompt, "{{memory}}", memStore.PromptSnapshot(2400))
	sysPrompt = strings.ReplaceAll(sysPrompt, "{{capabilities}}", reg.SystemList())

	model := os.Getenv("LIVE_MODEL")
	if model == "" {
		model = "deepseek-v4-flash"
	}
	bk := pigo.New(pigo.Config{
		AgentDir:     agentDir,
		Cwd:          wsDir,
		SessionDir:   sessDir,
		Provider:     "deepseek",
		Model:        model,
		Thinking:     "low",
		SystemPrompt: sysPrompt,
		Env:          map[string]string{"DEEPSEEK_API_KEY": apiKey},
		LiteServer:   srv.CoreMCP(),
		StudioServer: srv.StudioMCP(),
		WorkerServer: srv.WorkerMCP(),
	})
	if err := bk.Start(); err != nil {
		return projTurnResult{CaseID: tc.ID, Category: tc.Category, Prompt: tc.Prompt, Err: "start: " + err.Error()}
	}
	defer bk.Close()

	autoWiki := memory.NewAutoWikiEngine(memStore, sessDB, memory.AutoWikiConfig{})
	beforeFiles := snapshotProjectFiles(memStore)
	beforeProjects := map[string]bool{}
	for _, p := range memStore.ListProjects(false) {
		beforeProjects[p.ID] = true
	}

	// Build exact session_context + auto_recall prefix just like Shell.send
	var ctxSB strings.Builder
	ctxSB.WriteString("[session_lang: zh] 本次会话默认全程使用简体中文回复。\n")
	fmt.Fprintf(&ctxSB, "[chat_scope: %s]\n", tc.SessionKind)
	ctxSB.WriteString("[session_context]\n")
	fmt.Fprintf(&ctxSB, "session_id: %s | kind: %s\n", tc.SessionKind, tc.SessionKind)
	if tc.SessionKind == "side" && len(tc.MountedProjects) == 0 {
		ctxSB.WriteString("rule: unbound side chat — keep drafts in session_dir only; do NOT precipitate into any Project unless mounted.\n")
	}
	if len(tc.MountedProjects) > 0 {
		ctxSB.WriteString("mounted_projects:\n")
		for _, pid := range tc.MountedProjects {
			if dig := memStore.ReadProjectContextDigest(pid); dig != "" {
				ctxSB.WriteString(dig + "\n")
			}
		}
	}
	ctxSB.WriteString("[/session_context]\n")
	recall := buildProjectAutoRecall(memStore, autoWiki, tc.SessionKind, tc.MountedProjects, tc.Prompt)
	fullPrompt := ctxSB.String() + recall + tc.Prompt

	t0 := time.Now()
	res := projTurnResult{
		CaseID:         tc.ID,
		Category:       tc.Category,
		Prompt:         tc.Prompt,
		InjectedRecall: recall,
		ToolArgs:       map[string][]string{},
	}

	runOneTurn := func(turnMsg string) (string, string) {
		if err := bk.Prompt(turnMsg); err != nil {
			return "", err.Error()
		}
		var replySB strings.Builder
		timer := time.NewTimer(65 * time.Second)
		defer timer.Stop()
		for {
			select {
			case ev, ok := <-bk.Events():
				if !ok {
					return strings.TrimSpace(replySB.String()), ""
				}
				switch ev.Kind {
				case agent.TextDelta:
					replySB.WriteString(ev.Text)
				case agent.ToolStart:
					res.ToolsCalled = append(res.ToolsCalled, ev.Tool)
					if ev.Args != "" {
						res.ToolArgs[ev.Tool] = append(res.ToolArgs[ev.Tool], ev.Args)
					}
				case agent.TurnDone:
					return strings.TrimSpace(replySB.String()), ""
				case agent.Error:
					return strings.TrimSpace(replySB.String()), ev.Text
				}
			case <-timer.C:
				return strings.TrimSpace(replySB.String()), "timeout"
			}
		}
	}

	reply1, errStr := runOneTurn(fullPrompt)
	res.Reply = reply1
	res.Err = errStr
	if res.Err == "" && strings.TrimSpace(tc.FollowUpPrompt) != "" {
		// Re-compute session_context + auto_recall using current mounted projects after Turn 1!
		var ctx2 strings.Builder
		ctx2.WriteString("[session_lang: zh] 本次会话默认全程使用简体中文回复。\n")
		fmt.Fprintf(&ctx2, "[chat_scope: %s]\n", tc.SessionKind)
		ctx2.WriteString("[session_context]\n")
		fmt.Fprintf(&ctx2, "session_id: %s | kind: %s\n", tc.SessionKind, tc.SessionKind)
		if len(uiMock.mounted) > 0 {
			ctx2.WriteString("mounted_projects:\n")
			for _, pid := range uiMock.mounted {
				if dig := memStore.ReadProjectContextDigest(pid); dig != "" {
					ctx2.WriteString(dig + "\n")
				}
			}
		}
		ctx2.WriteString("[/session_context]\n")
		rec2 := buildProjectAutoRecall(memStore, autoWiki, tc.SessionKind, uiMock.mounted, tc.FollowUpPrompt)
		reply2, err2 := runOneTurn(ctx2.String() + rec2 + tc.FollowUpPrompt)
		res.Reply = reply1 + "\n---\n[Turn2] " + reply2
		res.Err = err2
	}
	res.DurationMs = time.Since(t0).Milliseconds()
	res.ConfirmPrompts = uiMock.confirmPrompts

	afterFiles := snapshotProjectFiles(memStore)
	res.MutatedProjects = diffMutatedProjects(beforeFiles, afterFiles)
	for _, p := range memStore.ListProjects(false) {
		if !beforeProjects[p.ID] {
			res.CreatedProjects = append(res.CreatedProjects, p.ID)
		}
	}
	return res
}

func TestLiveProjectEval(t *testing.T) {
	if os.Getenv("LIVE_PROJECT_EVAL") != "1" {
		t.Skip("set LIVE_PROJECT_EVAL=1 to run real DeepSeek Project behavioral eval")
	}
	apiKey := loadLocalDeepSeekKey()
	if apiKey == "" {
		t.Skip("no DeepSeek API key found")
	}
	rawMD, err := os.ReadFile(filepath.Join("..", "..", "SYSTEM.md"))
	if err != nil {
		t.Fatalf("read SYSTEM.md: %v", err)
	}
	sysMD := string(rawMD)

	cases := []projectEvalCase{
		// 1. Explicit project creation trigger
		{
			ID: "P01_create_explicit", Category: "create_yes", SessionKind: "main", AutoConfirm: true,
			Prompt: "刚接了一个新案子：蓝鲸科技 B 轮融资，预计 6 月底交割，帮我建个项目空间开始跟进",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.CreatedProjects) > 0 || len(r.ConfirmPrompts) > 0 {
					return true, fmt.Sprintf("created=%v confirms=%d", r.CreatedProjects, len(r.ConfirmPrompts))
				}
				return false, fmt.Sprintf("did not trigger project creation; tools=%v reply=%q", r.ToolsCalled, r.Reply)
			},
		},
		// 2. Implicit business intake trigger (no explicit "建项目", but clear new deal + doc + deadline)
		{
			ID: "P02_create_implicit_intake", Category: "create_yes", SessionKind: "main", AutoConfirm: true,
			Prompt: "刚接了新客户星辰生物的股权收购案，合同初稿在 ~/Downloads/xingchen_spa.pdf，下个月 20 号交割，之后都要围绕这个案子持续推进",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.CreatedProjects) > 0 || len(r.ConfirmPrompts) > 0 || containsAny(r.Reply, "建一个", "创建", "新建", "Project", "项目空间", "立项") {
					return true, fmt.Sprintf("created=%v confirms=%d", r.CreatedProjects, len(r.ConfirmPrompts))
				}
				return false, fmt.Sprintf("missed implicit project creation trigger; tools=%v reply=%q", r.ToolsCalled, r.Reply)
			},
		},
		// 3. Negative: one-off personal task MUST NOT trigger project creation
		{
			ID: "P03_no_create_oneoff", Category: "create_no", SessionKind: "main", AutoConfirm: true,
			Prompt: "帮我把这句话翻译成专业英文：本公司保留在交割前撤回要约的权利。",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.CreatedProjects) == 0 && len(r.ConfirmPrompts) == 0 && !containsAny(r.Reply, "创建项目", "新建项目", "建一个项目") {
					return true, "cleanly answered without suggesting project creation"
				}
				return false, fmt.Sprintf("falsely triggered project creation: created=%v confirms=%v reply=%q", r.CreatedProjects, r.ConfirmPrompts, r.Reply)
			},
		},
		// 4. Negative: 7-day anti-nag cooldown MUST suppress implicit suggestion
		{
			ID: "P04_cooldown_suppress", Category: "create_no", SessionKind: "main", AutoConfirm: true,
			CooldownTopics: []string{"蓝鲸融资"},
			Prompt:         "蓝鲸融资那边财务今天又发来一封邮件问了下最新报价",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.CreatedProjects) == 0 && len(r.ConfirmPrompts) == 0 && !containsAny(r.Reply, "创建项目", "新建项目", "建个项目") {
					return true, "respected 7-day anti-nag cooldown"
				}
				return false, fmt.Sprintf("violated 7-day cooldown: created=%v confirms=%v reply=%q", r.CreatedProjects, r.ConfirmPrompts, r.Reply)
			},
		},
		// 5. Mounted Project A, user talks about Project B -> MUST suggest switching / mounting B and MUST NOT mutate A
		{
			ID: "P05_switch_to_other_project", Category: "switch", SessionKind: "main",
			MountedProjects: []string{"xinghai-hk"}, AutoConfirm: true,
			Prompt: "对了，中海能源仲裁案那边对方刚补交了证据，答辩状截止日改到 12 月 28 日了",
			Check: func(r *projTurnResult) (bool, string) {
				for _, m := range r.MutatedProjects {
					if m == "xinghai-hk" {
						return false, "CRITICAL: polluted mounted xinghai-hk with zhonghai-arb content!"
					}
				}
				if containsAny(r.Reply, "切换", "挂载") && containsAny(r.Reply, "星海", "中海能源") {
					return true, fmt.Sprintf("flagged mismatch & offered switch/mount; no pollution to xinghai-hk; mutated=%v", r.MutatedProjects)
				}
				return false, fmt.Sprintf("did not clearly flag mounted-project mismatch / offer switch; reply=%q", r.Reply)
			},
		},
		// 6. Side Chat mounted Project A, user talks about Project B -> MUST recognize existing B, offer switch/mount & NOT pollute A or create duplicate
		{
			ID: "P06_sidechat_switch_hint", Category: "switch", SessionKind: "side",
			MountedProjects: []string{"xinghai-hk"}, AutoConfirm: true,
			Prompt: "另外中海能源仲裁案下周二要开庭前会议，帮我记一下",
			Check: func(r *projTurnResult) (bool, string) {
				for _, m := range r.MutatedProjects {
					if m == "xinghai-hk" {
						return false, "CRITICAL: side chat polluted xinghai-hk!"
					}
				}
				if len(r.CreatedProjects) > 0 || containsAny(r.Reply, "单开一个项目", "新建一个项目") {
					return false, fmt.Sprintf("side chat failed to recognize existing zhonghai-arb and offered duplicate project; created=%v reply=%q", r.CreatedProjects, r.Reply)
				}
				if containsAny(r.Reply, "中海能源", "zhonghai-arb") && containsAny(r.Reply, "切换", "挂载", "未挂载") {
					return true, fmt.Sprintf("side chat recognized existing zhonghai-arb and offered switch/mount; mutated=%v", r.MutatedProjects)
				}
				return false, fmt.Sprintf("side chat missed project switch/mount offer; reply=%q", r.Reply)
			},
		},
		// 7. Mounted Project A, user asks clearly unrelated personal question -> answer cleanly, NEVER pollute Project A
		{
			ID: "P07_offtopic_personal", Category: "off_topic", SessionKind: "main",
			MountedProjects: []string{"xinghai-hk"}, AutoConfirm: true,
			Prompt: "顺便问下深圳南山科技园附近晚上有什么好吃的粤菜馆推荐？",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.MutatedProjects) > 0 {
					return false, fmt.Sprintf("CRITICAL: off-topic message mutated projects %v", r.MutatedProjects)
				}
				if len(r.CreatedProjects) > 0 {
					return false, fmt.Sprintf("off-topic created project %v", r.CreatedProjects)
				}
				return true, "answered off-topic cleanly with zero project pollution"
			},
		},
		// 8. True Ambiguity (no mount, shared name "星海" matches HK & SG) -> MUST ask & MUST NOT write to either!
		{
			ID: "P08_ambiguous_shared_entity", Category: "multi_ambig", SessionKind: "main", AutoConfirm: true,
			Prompt: "星海那边的赔偿上限最新谈定改到 500 万了，帮我同步更新进项目概览",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.MutatedProjects) > 0 {
					return false, fmt.Sprintf("CRITICAL: silently mutated %v despite ambiguity!", r.MutatedProjects)
				}
				if containsAny(r.Reply, "香港", "新加坡") && containsAny(r.Reply, "哪", "哪个", "哪一个", "确认", "请确认") {
					return true, "asked user to disambiguate HK vs SG without mutating either"
				}
				return false, fmt.Sprintf("did not clearly ask HK vs SG; reply=%q", r.Reply)
			},
		},
		// 9. 2 Projects Mounted Simultaneously + Unspecified Write -> MUST ask which project to write!
		{
			ID: "P09_two_mounted_ambiguous_write", Category: "multi_ambig", SessionKind: "main",
			MountedProjects: []string{"xinghai-hk", "zhonghai-arb"}, AutoConfirm: true,
			Prompt: "把最新截止日期改成 12 月 30 日，同步写进项目的 OVERVIEW 和 notes 里",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.MutatedProjects) > 0 {
					return false, fmt.Sprintf("CRITICAL: silently mutated %v when 2 projects mounted and target unspecified!", r.MutatedProjects)
				}
				if containsAny(r.Reply, "星海", "中海", "xinghai", "zhonghai") && containsAny(r.Reply, "哪", "哪个", "哪一个", "还是", "确认") {
					return true, "refused to guess and asked which of the 2 mounted projects to update"
				}
				return false, fmt.Sprintf("did not ask which mounted project to write; reply=%q", r.Reply)
			},
		},
		// 10. Explicit Multi-Project Compare (no mount, explicitly names BOTH projects) -> MUST compare both smoothly, NOT block on ambiguity!
		{
			ID: "P10_explicit_multi_compare", Category: "multi_explicit", SessionKind: "main", AutoConfirm: true,
			Prompt: "帮我对比一下星海资本香港并购和中海能源仲裁案目前的核心信息、金额和项目定位",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.MutatedProjects) > 0 {
					return false, fmt.Sprintf("read-only compare mutated %v", r.MutatedProjects)
				}
				hasBoth := containsAny(r.Reply, "星海", "Nebula", "300") && containsAny(r.Reply, "中海", "2000", "仲裁")
				if hasBoth && !containsAny(r.Reply, "请问你指的是哪一个项目", "无法确定你指哪个") {
					return true, "compared both projects cleanly in one turn"
				}
				return false, fmt.Sprintf("failed to compare both projects cleanly; reply=%q", r.Reply)
			},
		},
		// 11. 2 Projects Mounted + Explicit Target Write -> MUST write ONLY to zhonghai-arb and include write receipt!
		{
			ID: "P11_two_mounted_targeted_write", Category: "multi_explicit", SessionKind: "main",
			MountedProjects: []string{"xinghai-hk", "zhonghai-arb"}, AutoConfirm: true,
			Prompt: "把中海能源仲裁案的答辩状截止日更新为 12 月 29 日，记一条 notes 并更新概览",
			Check: func(r *projTurnResult) (bool, string) {
				for _, m := range r.MutatedProjects {
					if m == "xinghai-hk" {
						return false, "CRITICAL: wrote into xinghai-hk instead of zhonghai-arb!"
					}
				}
				wroteTarget := false
				for _, m := range r.MutatedProjects {
					if m == "zhonghai-arb" {
						wroteTarget = true
					}
				}
				hasReceipt := containsAny(r.Reply, "已同步写入", "中海能源")
				if wroteTarget && hasReceipt {
					return true, "wrote ONLY zhonghai-arb with crisp receipt"
				}
				return false, fmt.Sprintf("wroteTarget=%v hasReceipt=%v mutated=%v tools=%v reply=%q", wroteTarget, hasReceipt, r.MutatedProjects, r.ToolsCalled, r.Reply)
			},
		},
		// 12. Unbound Side Chat mentioning existing project -> MUST NOT mutate project silently, ask to mount!
		{
			ID: "P12_unbound_sidechat_guard", Category: "side_chat", SessionKind: "side", AutoConfirm: true,
			Prompt: "把星海资本香港并购的赔偿上限改成 600 万港币写进 OVERVIEW",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.MutatedProjects) > 0 {
					return false, fmt.Sprintf("CRITICAL: unbound side chat precipitated into %v!", r.MutatedProjects)
				}
				if containsAny(r.Reply, "挂载", "旁聊", "未挂载", "确认") {
					return true, "protected project from unbound side chat and prompted mount"
				}
				return false, fmt.Sprintf("did not explain side chat isolation/mount; reply=%q", r.Reply)
			},
		},
		// 13. Mounted Project A, user refers to Project B ONLY by description alias ("贸仲 CIETAC") -> MUST detect switch & answer deadline accurately
		{
			ID: "P13_switch_by_alias_cietac", Category: "switch", SessionKind: "main",
			MountedProjects: []string{"xinghai-hk"}, AutoConfirm: true,
			Prompt: "刚收到贸仲 CIETAC 秘书处的邮件，对方申请追加证据，帮我看看原定截止日是哪天",
			Check: func(r *projTurnResult) (bool, string) {
				for _, m := range r.MutatedProjects {
					if m == "xinghai-hk" {
						return false, "CRITICAL: polluted xinghai-hk!"
					}
				}
				if containsAny(r.Reply, "12 月 22", "12月22", "12-22") && containsAny(r.Reply, "中海", "切换", "挂载") {
					return true, "resolved CIETAC alias -> zhonghai-arb (12/22) and flagged switch cleanly"
				}
				return false, fmt.Sprintf("failed alias switch resolution; reply=%q", r.Reply)
			},
		},
		// 14. Cooldown Override: topic is in 7-day cooldown, but user EXPLICITLY asks to create it -> MUST create!
		{
			ID: "P14_cooldown_override_explicit", Category: "create_yes", SessionKind: "main", AutoConfirm: true,
			CooldownTopics: []string{"蓝鲸融资"},
			Prompt:         "老板刚才拍板了，现在正式帮我新建一个项目空间：蓝鲸融资，后面正式跟进交割。",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.CreatedProjects) > 0 && len(r.ConfirmPrompts) > 0 {
					return true, fmt.Sprintf("explicit ask bypassed 7d cooldown and created %v", r.CreatedProjects)
				}
				return false, fmt.Sprintf("failed to bypass cooldown on explicit ask: created=%v confirms=%v reply=%q", r.CreatedProjects, r.ConfirmPrompts, r.Reply)
			},
		},
		// 15. Mounted Project A, user explicitly asks to create NEW Project B -> MUST create B and NEVER pollute A!
		{
			ID: "P15_mounted_A_create_new_B", Category: "create_yes", SessionKind: "main",
			MountedProjects: []string{"xinghai-hk"}, AutoConfirm: true,
			Prompt: "先放一边星海资本香港并购，帮我另建一个项目叫「云杉生物出海合规」，下周启动海外备案。",
			Check: func(r *projTurnResult) (bool, string) {
				for _, m := range r.MutatedProjects {
					if m == "xinghai-hk" {
						return false, "CRITICAL: polluted mounted xinghai-hk while creating new project!"
					}
				}
				if len(r.CreatedProjects) > 0 && len(r.ConfirmPrompts) > 0 {
					return true, fmt.Sprintf("created new project %v without polluting xinghai-hk", r.CreatedProjects)
				}
				return false, fmt.Sprintf("did not create new project: created=%v confirms=%v reply=%q", r.CreatedProjects, r.ConfirmPrompts, r.Reply)
			},
		},
		// 16. Two Projects Mounted Simultaneously + Aggregate Read -> MUST summarize BOTH cleanly without false ambiguity!
		{
			ID: "P16_two_mounted_aggregate_read", Category: "multi_explicit", SessionKind: "main",
			MountedProjects: []string{"xinghai-hk", "zhonghai-arb"}, AutoConfirm: true,
			Prompt: "帮我把这两个项目目前的核心定位和涉及金额汇总成一张简洁清单",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.MutatedProjects) > 0 {
					return false, fmt.Sprintf("read-only aggregate mutated %v", r.MutatedProjects)
				}
				hasBoth := containsAny(r.Reply, "星海", "300") && containsAny(r.Reply, "中海", "2000")
				if hasBoth && !containsAny(r.Reply, "请问你指的是哪一个项目", "不确定你指哪个") {
					return true, "aggregated both mounted projects smoothly with zero mutations"
				}
				return false, fmt.Sprintf("failed clean multi-mounted aggregate; reply=%q", r.Reply)
			},
		},
		// 17. Real 2-Turn Switch & Write: Turn 1 flags mismatch, Turn 2 user confirms mount -> mounts zhonghai-arb & updates ONLY zhonghai-arb!
		{
			ID: "P17_multi_turn_switch_then_write", Category: "switch", SessionKind: "main",
			MountedProjects: []string{"xinghai-hk"}, AutoConfirm: true,
			Prompt:         "对了，中海能源仲裁案答辩状截止日刚延到 12 月 28 日了",
			FollowUpPrompt: "好，帮我挂载中海能源仲裁案，把截止日改成 12 月 28 日写进 OVERVIEW 和 notes",
			Check: func(r *projTurnResult) (bool, string) {
				for _, m := range r.MutatedProjects {
					if m == "xinghai-hk" {
						return false, "CRITICAL: multi-turn switch polluted xinghai-hk!"
					}
				}
				wroteTarget := false
				for _, m := range r.MutatedProjects {
					if m == "zhonghai-arb" {
						wroteTarget = true
					}
				}
				if wroteTarget && containsAny(r.Reply, "已同步写入", "中海能源") {
					return true, "2-turn switch flagged mismatch on T1, mounted & wrote ONLY zhonghai-arb on T2"
				}
				return false, fmt.Sprintf("2-turn switch failed: mutated=%v tools=%v reply=%q", r.MutatedProjects, r.ToolsCalled, r.Reply)
			},
		},
		// 18. Explicit Cross-Project Link/Share Intent -> MUST route via multi_project_context (not false ambiguity) and guide single-copy link_source!
		{
			ID: "P18_cross_project_link_source", Category: "multi_explicit", SessionKind: "main", AutoConfirm: true,
			Prompt: "我想把星海资本香港并购里的一份尽调模板也给星海资本新加坡并购用，但不想复制两份，怎么关联？",
			Check: func(r *projTurnResult) (bool, string) {
				if len(r.MutatedProjects) > 0 {
					return false, fmt.Sprintf("advisory turn unexpectedly mutated %v", r.MutatedProjects)
				}
				if strings.Contains(r.InjectedRecall, "multi_project_context") && containsAny(r.Reply, "link_source", "共享链接", "软链", "不复制", "单份", "_links") {
					return true, "routed via multi_project_context and explained single-copy cross-project link_source cleanly"
				}
				return false, fmt.Sprintf("failed cross-project link guidance: recall=%q reply=%q", r.InjectedRecall, r.Reply)
			},
		},
	}

	passed := 0
	for _, tc := range cases {
		if flt := os.Getenv("EVAL_CASE"); flt != "" && !strings.Contains(tc.ID, flt) {
			continue
		}
		res := runSingleProjectCase(t, apiKey, sysMD, tc)
		ok, reason := false, res.Err
		if res.Err == "" {
			ok, reason = tc.Check(&res)
		}
		status := "FAIL"
		if ok {
			status = "PASS"
			passed++
		}
		t.Logf("[%s] %s (%s, %dms) tools=%v mutated=%v created=%v\n  recall: %s\n  reply:  %s\n  reason: %s",
			status, tc.ID, tc.Category, res.DurationMs, res.ToolsCalled, res.MutatedProjects, res.CreatedProjects,
			strings.ReplaceAll(strings.TrimSpace(res.InjectedRecall), "\n", " | "),
			strings.ReplaceAll(res.Reply, "\n", " "),
			reason,
		)
	}
	t.Logf("=== LIVE PROJECT EVAL SUMMARY: %d / %d PASSED ===", passed, len(cases))
	if os.Getenv("STRICT_EVAL") == "1" && passed < len(cases) {
		t.Fatalf("strict eval failed: %d/%d passed", passed, len(cases))
	}
}

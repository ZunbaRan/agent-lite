package memory

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// ProjectRoutingKind classifies how a user message relates to the user's
// mounted and active Projects so the agent receives a crisp, deterministic
// routing signal (KV-Cache safe, ~1ms pure Go, zero extra LLM calls).
type ProjectRoutingKind string

const (
	RouteNone                 ProjectRoutingKind = "none"
	RouteCreateSuggest        ProjectRoutingKind = "create_suggest"
	RouteCreateCooldown       ProjectRoutingKind = "create_cooldown"
	RouteMountedStay          ProjectRoutingKind = "mounted_stay"
	RouteMountedTargeted      ProjectRoutingKind = "mounted_targeted"
	RoutePassiveHit           ProjectRoutingKind = "passive_hit"
	RouteSwitchHint           ProjectRoutingKind = "switch_hint"
	RouteOffTopic             ProjectRoutingKind = "off_topic"
	RouteAmbiguity            ProjectRoutingKind = "ambiguity"
	RouteMultiProjectExplicit ProjectRoutingKind = "multi_project_explicit"
	RouteSideChatUnboundRef   ProjectRoutingKind = "side_chat_unbound_ref"
)

// ProjectRoutingRequest is the per-turn input to AnalyzeProjectRouting.
type ProjectRoutingRequest struct {
	UserText        string
	SessionKind     string   // "main" | "side"
	MountedProjects []string // active project IDs mounted to this session
}

// ProjectRoutingDecision is the structured routing diagnosis for one turn.
type ProjectRoutingDecision struct {
	Kind               ProjectRoutingKind `json:"kind"`
	Reason             string             `json:"reason,omitempty"`
	MatchedProjects    []ProjectMeta      `json:"matched_projects,omitempty"`
	MountedProjects    []ProjectMeta      `json:"mounted_projects,omitempty"`
	SuggestedTopic     string             `json:"suggested_topic,omitempty"`
	ExplicitCreate     bool               `json:"explicit_create,omitempty"`
	ExplicitSwitch     bool               `json:"explicit_switch,omitempty"`
	WriteIntent        bool               `json:"write_intent,omitempty"`
	CooldownTopic      string             `json:"cooldown_topic,omitempty"`
}

// AnalyzeProjectRouting deterministically analyzes a user's message against all
// active Projects, mounted session state, 7-day anti-nag cooldowns, write/switch
// intents, off-topic personal requests, and multi-project disambiguation.
func (s *Store) AnalyzeProjectRouting(req ProjectRoutingRequest) ProjectRoutingDecision {
	raw := strings.TrimSpace(req.UserText)
	q := strings.ToLower(raw)
	if q == "" || isTrivialChitchat(q) {
		return ProjectRoutingDecision{Kind: RouteNone, Reason: "trivial_or_empty"}
	}

	sessionKind := strings.ToLower(strings.TrimSpace(req.SessionKind))
	if sessionKind == "" {
		sessionKind = "main"
	}

	rawActive := s.ListProjects(false)
	mountedSet := map[string]bool{}
	var mountedMetas []ProjectMeta
	for _, id := range req.MountedProjects {
		sl := SanitizeSlug(id)
		if sl == "" || mountedSet[sl] {
			continue
		}
		mountedSet[sl] = true
		for _, p := range rawActive {
			if p.ID == sl {
				mountedMetas = append(mountedMetas, p)
				break
			}
		}
	}
	// Strictly exclude isolated projects unless actively mounted in this session.
	var allActive []ProjectMeta
	for _, p := range rawActive {
		if strings.EqualFold(strings.TrimSpace(p.Scope), "isolated") && !mountedSet[p.ID] {
			continue
		}
		allActive = append(allActive, p)
	}

	writeIntent := hasProjectWriteIntent(q)
	explicitSwitch := hasExplicitSwitchIntent(q)
	multiReadIntent := hasMultiProjectReadIntent(q)

	// 0. Check explicit project creation FIRST (even if user mentions putting aside another project
	// or if a topic was previously in 7-day cooldown).
	createSig := detectProjectCreateSignal(raw, q)
	if createSig.Explicit {
		// Only skip if the user's explicit topic is ALREADY an existing active project's exact title/ID.
		if !topicMatchesExistingExact(createSig.Topic, allActive) {
			return ProjectRoutingDecision{
				Kind:            RouteCreateSuggest,
				Reason:          "explicit_create_request",
				MountedProjects: mountedMetas,
				SuggestedTopic:  createSig.Topic,
				ExplicitCreate:  true,
			}
		}
	}

	// 1. Score ALL active projects (mounted + unmounted) with shared vs distinct token tracking.
	matches := scoreAllActiveProjects(q, allActive)

	// Prune weak loose sibling matches whenever a single project had a strong distinct/exact match
	// (e.g. "星海资本香港并购" exact-matches xinghai-hk with score 12; drop loose score-4 xinghai-sg).
	if len(matches) >= 2 {
		var strongDistinct []projectMatchScore
		for _, m := range matches {
			if m.distinct {
				strongDistinct = append(strongDistinct, m)
			}
		}
		if len(strongDistinct) == 1 && strongDistinct[0].score >= 8 {
			matches = strongDistinct
		}
	}

	// 2. Unbound Side Chat / Workbench isolation guard (PRD 5.1): never precipitate into any Project unless mounted.
	if (sessionKind == "side" || sessionKind == "workbench") && len(mountedMetas) == 0 {
		if len(matches) > 0 {
			return ProjectRoutingDecision{
				Kind:            RouteSideChatUnboundRef,
				Reason:          "unbound_side_chat_mentions_project",
				MatchedProjects: extractMetas(matches),
				WriteIntent:     writeIntent,
			}
		}
	}

	// 3. Evaluate multi-project matches (>=2 projects matched).
	if len(matches) >= 2 {
		var matchedMounted []projectMatchScore
		var matchedUnmounted []projectMatchScore
		for _, m := range matches {
			if mountedSet[m.meta.ID] {
				matchedMounted = append(matchedMounted, m)
			} else {
				matchedUnmounted = append(matchedUnmounted, m)
			}
		}

		// 3a. Explicit switch away from mounted project(s) to 1 specific unmounted project
		// (e.g. "先放一边香港这边，看看新加坡并购的 MAS 合规进度" or "先不管星海香港，切到中海仲裁").
		if explicitSwitch && !multiReadIntent && len(matchedMounted) >= 1 && len(matchedUnmounted) == 1 {
			return ProjectRoutingDecision{
				Kind:            RouteSwitchHint,
				Reason:          "explicit_switch_away_from_mounted",
				MatchedProjects: []ProjectMeta{matchedUnmounted[0].meta},
				MountedProjects: mountedMetas,
				ExplicitSwitch:  true,
				WriteIntent:     writeIntent,
			}
		}

		// 3b. Two+ mounted projects where user says "只更新 A，B 先不动": target A specifically.
		if len(mountedMetas) >= 2 && hasExcludeOtherTargetIntent(q) {
			if target, ok := pickPrimaryTargetedProject(q, matches); ok && mountedSet[target.ID] {
				return ProjectRoutingDecision{
					Kind:            RouteMountedTargeted,
					Reason:          "targeted_one_excluding_other",
					MatchedProjects: []ProjectMeta{target},
					MountedProjects: mountedMetas,
					WriteIntent:     writeIntent,
				}
			}
		}

		distinctCount := 0
		var distinctMatches []projectMatchScore
		for _, m := range matches {
			if m.distinct {
				distinctCount++
				distinctMatches = append(distinctMatches, m)
			}
		}
		// 3c. User explicitly named >=2 distinct projects (e.g. "对比星海香港并购和中海能源仲裁案").
		if distinctCount >= 2 {
			return ProjectRoutingDecision{
				Kind:            RouteMultiProjectExplicit,
				Reason:          "explicit_multi_project_reference",
				MatchedProjects: extractMetas(distinctMatches),
				MountedProjects: mountedMetas,
				WriteIntent:     writeIntent,
			}
		}
		// 3d. Exactly 1 project had a distinct exact match while another only overlapped loosely.
		if distinctCount == 1 && distinctMatches[0].score >= 8 {
			matches = distinctMatches
		} else {
			// 3e. Shared/ambiguous token hit (e.g. "星海" hits both xinghai-hk and xinghai-sg).
			// If user explicitly mounted ONLY ONE of the candidates and did NOT ask about "另一个/切换",
			// resolve cleanly to the mounted project rather than false-alarming.
			if len(matchedMounted) == 1 && !explicitSwitch && !mentionsOtherProject(q) {
				return ProjectRoutingDecision{
					Kind:            RouteMountedStay,
					Reason:          "mounted_resolves_shared_prefix",
					MatchedProjects: []ProjectMeta{matchedMounted[0].meta},
					MountedProjects: mountedMetas,
					WriteIntent:     writeIntent,
				}
			}
			if len(matchedMounted) == 1 && len(matchedUnmounted) == 1 && (explicitSwitch || mentionsOtherProject(q)) {
				return ProjectRoutingDecision{
					Kind:            RouteSwitchHint,
					Reason:          "switch_to_sibling_project",
					MatchedProjects: []ProjectMeta{matchedUnmounted[0].meta},
					MountedProjects: mountedMetas,
					ExplicitSwitch:  true,
					WriteIntent:     writeIntent,
				}
			}
			return ProjectRoutingDecision{
				Kind:            RouteAmbiguity,
				Reason:          "ambiguous_shared_entity",
				MatchedProjects: extractMetas(matches),
				MountedProjects: mountedMetas,
				WriteIntent:     writeIntent,
			}
		}
	}

	// 4. Single matched project.
	if len(matches) == 1 {
		hit := matches[0].meta
		if mountedSet[hit.ID] {
			if len(mountedMetas) >= 2 {
				return ProjectRoutingDecision{
					Kind:            RouteMountedTargeted,
					Reason:          "targeted_one_of_multiple_mounted",
					MatchedProjects: []ProjectMeta{hit},
					MountedProjects: mountedMetas,
					WriteIntent:     writeIntent,
				}
			}
			return ProjectRoutingDecision{
				Kind:            RouteMountedStay,
				Reason:          "matched_mounted_project",
				MatchedProjects: []ProjectMeta{hit},
				MountedProjects: mountedMetas,
				WriteIntent:     writeIntent,
			}
		}
		// Matched an UNMOUNTED project!
		if len(mountedMetas) > 0 {
			return ProjectRoutingDecision{
				Kind:            RouteSwitchHint,
				Reason:          "mentions_unmounted_project_while_mounted",
				MatchedProjects: []ProjectMeta{hit},
				MountedProjects: mountedMetas,
				ExplicitSwitch:  explicitSwitch,
				WriteIntent:     writeIntent,
			}
		}
		return ProjectRoutingDecision{
			Kind:            RoutePassiveHit,
			Reason:          "unique_passive_project_hit",
			MatchedProjects: []ProjectMeta{hit},
			WriteIntent:     writeIntent,
		}
	}

	// 5. No existing project matched by name/alias.
	// 5a. Check project creation signals (explicit, implicit deal/project intake, or formal document).
	if createSig.Triggered {
		if !createSig.Explicit && !createSig.HasFormalDoc {
			if cooling, _ := s.IsProjectSuggestionCoolingDown(createSig.Topic); cooling {
				return ProjectRoutingDecision{
					Kind:            RouteCreateCooldown,
					Reason:          "topic_in_7d_cooldown",
					MountedProjects: mountedMetas,
					CooldownTopic:   createSig.Topic,
				}
			}
			if cooled := s.matchCoolingDownTopic(q); cooled != "" {
				return ProjectRoutingDecision{
					Kind:            RouteCreateCooldown,
					Reason:          "topic_in_7d_cooldown",
					MountedProjects: mountedMetas,
					CooldownTopic:   cooled,
				}
			}
		}
		return ProjectRoutingDecision{
			Kind:            RouteCreateSuggest,
			Reason:          createSig.Reason,
			MountedProjects: mountedMetas,
			SuggestedTopic:  createSig.Topic,
			ExplicitCreate:  createSig.Explicit,
		}
	}

	// Check if user mentioned a topic currently in 7-day suggestion cooldown (even without full intake phrasing).
	if cooled := s.matchCoolingDownTopic(q); cooled != "" {
		return ProjectRoutingDecision{
			Kind:            RouteCreateCooldown,
			Reason:          "topic_in_7d_cooldown",
			MountedProjects: mountedMetas,
			CooldownTopic:   cooled,
		}
	}

	// 5b. Multiple mounted projects with NO specific project named in message.
	if len(mountedMetas) >= 2 {
		if writeIntent {
			return ProjectRoutingDecision{
				Kind:            RouteAmbiguity,
				Reason:          "multiple_mounted_unspecified_write",
				MatchedProjects: mountedMetas,
				MountedProjects: mountedMetas,
				WriteIntent:     true,
			}
		}
		if multiReadIntent {
			return ProjectRoutingDecision{
				Kind:            RouteMultiProjectExplicit,
				Reason:          "multi_mounted_compare_or_aggregate",
				MatchedProjects: mountedMetas,
				MountedProjects: mountedMetas,
			}
		}
	}

	// 5c. Mounted project(s) present, check if message is clearly unrelated/off-topic personal request.
	if len(mountedMetas) > 0 {
		if isClearlyOffTopicForProject(q) {
			return ProjectRoutingDecision{
				Kind:            RouteOffTopic,
				Reason:          "clearly_unrelated_personal_or_utility",
				MountedProjects: mountedMetas,
			}
		}
		return ProjectRoutingDecision{
			Kind:            RouteMountedStay,
			Reason:          "continuing_mounted_context",
			MountedProjects: mountedMetas,
			WriteIntent:     writeIntent,
		}
	}

	return ProjectRoutingDecision{Kind: RouteNone, Reason: "general_conversation"}
}

// FormatRoutingHint converts a ProjectRoutingDecision into a concise, actionable
// block inside [auto_recall] so the LLM executes the right policy deterministically.
func (s *Store) FormatRoutingHint(dec ProjectRoutingDecision) string {
	switch dec.Kind {
	case RoutePassiveHit:
		if len(dec.MatchedProjects) == 0 {
			return ""
		}
		p := dec.MatchedProjects[0]
		if s.IsProjectIsolated(p.ID) {
			return ""
		}
		dig := s.ReadProjectContextDigest(p.ID)
		if dig == "" {
			return ""
		}
		return fmt.Sprintf(
			"passive_project_hit (auto-matched existing active project; NOT permanently mounted — include a clear write receipt `已同步写入 #%s（更新：...）` if you update it):\n%s",
			p.Title, dig,
		)

	case RouteSwitchHint:
		if len(dec.MatchedProjects) == 0 {
			return ""
		}
		target := dec.MatchedProjects[0]
		if s.IsProjectIsolated(target.ID) {
			return ""
		}
		var mountedNames []string
		for _, m := range dec.MountedProjects {
			mountedNames = append(mountedNames, fmt.Sprintf("[%s] %s", m.ID, m.Title))
		}
		dig := s.ReadProjectContextDigest(target.ID)
		return fmt.Sprintf(
			"project_switch_hint (IMPORTANT — currently mounted: %s, but this message refers to UNMOUNTED project [%s] %s. NEVER write this into the currently mounted project(s)! Clearly inform the user of the mismatch and offer to switch or mount `#%s`; if they explicitly asked to switch, mount `%s` first):\n%s",
			strings.Join(mountedNames, ", "), target.ID, target.Title, target.Title, target.ID, dig,
		)

	case RouteOffTopic:
		var mountedNames []string
		for _, m := range dec.MountedProjects {
			mountedNames = append(mountedNames, fmt.Sprintf("#%s", m.Title))
		}
		return fmt.Sprintf(
			"project_off_topic (this message appears unrelated to mounted project(s) %s. Answer the user's request directly and helpfully, do NOT write or pollute %s, and do NOT suggest creating a new Project unless they ask.)",
			strings.Join(mountedNames, ", "), strings.Join(mountedNames, ", "),
		)

	case RouteAmbiguity:
		var cands []string
		for _, p := range dec.MatchedProjects {
			cands = append(cands, fmt.Sprintf("- [%s] %s", p.ID, p.Title))
		}
		extra := "multiple active projects match this message"
		if dec.Reason == "multiple_mounted_unspecified_write" {
			extra = "multiple projects are mounted and this write/update request does not specify which project to modify"
		}
		return "project_ambiguity (HARD GUARD — " + extra + "; do NOT guess and do NOT silently call memory/project_space/bash/write/edit to mutate ANY project file. Ask the user in 1 concise sentence naming each candidate's human-readable Title which project they mean, or offer to hold files in inbox/):\n" + strings.Join(cands, "\n")

	case RouteMultiProjectExplicit:
		mountedIDs := map[string]bool{}
		for _, m := range dec.MountedProjects {
			mountedIDs[m.ID] = true
		}
		var blocks []string
		for _, p := range dec.MatchedProjects {
			if s.IsProjectIsolated(p.ID) && !mountedIDs[p.ID] {
				continue
			}
			if dig := s.ReadProjectContextDigest(p.ID); dig != "" {
				blocks = append(blocks, dig)
			}
		}
		if len(blocks) == 0 {
			return ""
		}
		return "multi_project_context (user explicitly referenced multiple distinct projects — this is NOT ambiguity; read/compare/aggregate across all listed projects cleanly, use `link_source` if cross-sharing files, and if writing, write ONLY to the explicitly specified target with clear per-project receipts):\n" + strings.Join(blocks, "\n")

	case RouteMountedTargeted:
		if len(dec.MatchedProjects) == 0 {
			return ""
		}
		target := dec.MatchedProjects[0]
		return fmt.Sprintf(
			"mounted_project_target (multiple projects are mounted; this turn specifically targets [%s] %s — operate ONLY on `%s`, do NOT modify other mounted projects, and include write receipt `已同步写入 #%s（更新：...）` if updated).",
			target.ID, target.Title, target.ID, target.Title,
		)

	case RouteCreateSuggest:
		topicHint := ""
		if dec.SuggestedTopic != "" {
			topicHint = fmt.Sprintf(" (suggested topic: %q)", dec.SuggestedTopic)
		}
		if dec.ExplicitCreate {
			return "project_create_hint (user explicitly requested creating a new Project" + topicHint + ". Load and call `project_space(action:\"create\", ...)` — it triggers a native human-confirmation card. Do NOT write this new project into any unrelated currently mounted project.)"
		}
		return "project_create_hint (this message looks like a new multi-step Project/case intake" + topicHint + ". Propose creating a dedicated Project space or call `project_space(action:\"create\", ...)` for human confirmation. Do NOT pollute unrelated mounted projects.)"

	case RouteCreateCooldown:
		return fmt.Sprintf(
			"project_create_cooldown (HARD GUARD — topic %q was recently declined and is within the 7-day anti-nag cooldown. Answer helpfully and do NOT suggest or call project creation unless the user explicitly asks or attaches formal contract/project files.)",
			dec.CooldownTopic,
		)

	case RouteSideChatUnboundRef:
		var names []string
		for _, p := range dec.MatchedProjects {
			names = append(names, fmt.Sprintf("[%s] %s", p.ID, p.Title))
		}
		return "side_chat_unbound_project_guard (HARD GUARD — this is an UNBOUND Side Chat sandbox mentioning existing project(s): " + strings.Join(names, ", ") + ". NEVER write or precipitate into those projects while unbound! Ask the user if they want to mount the project to this Side Chat first, or keep drafts local to session_dir.)"
	}
	return ""
}

// ---------- Scoring & Signal Detection Internals ----------

type projectMatchScore struct {
	meta     ProjectMeta
	score    int
	distinct bool // matched via full title/ID or a token unique to this project
}

func extractMetas(ms []projectMatchScore) []ProjectMeta {
	out := make([]ProjectMeta, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.meta)
	}
	return out
}

func scoreAllActiveProjects(q string, projects []ProjectMeta) []projectMatchScore {
	if len(projects) == 0 {
		return nil
	}
	// Never match existing projects on pure one-off translation/utility sentences
	// that happen to contain a generic legal word like "并购条款".
	isOneOffTranslate := containsAnySub(q, "翻译成", "润色一下", "帮我写一封")

	titleToks := make([][]string, len(projects))
	compoundToks := make([][]string, len(projects))
	qualToks := make([][]string, len(projects))
	descToks := make([][]string, len(projects))
	tokenFreq := map[string]int{}

	for i, p := range projects {
		// Primary distinctive entity tokens from title (excluding standalone generic domain/location words).
		rawTitle := extractDistinctiveProjectTokens(p.Title)
		var tt []string
		for _, tok := range rawTitle {
			if standaloneQualifierStopwords[tok] {
				continue
			}
			tt = append(tt, tok)
		}
		tt = dedupStrings(tt)
		titleToks[i] = tt
		for _, tok := range tt {
			tokenFreq[tok]++
		}

		// High-precision compound tokens (e.g. "星海香港", "香港并购", "新加坡并购", "中海仲裁")
		// and disambiguator qualifiers (e.g. "香港", "新加坡") that only activate alongside a
		// matched entity or explicit "<qual>项目" / "<qual>这边" reference.
		comp, quals := extractCJKCompoundsAndQualifiers(p.Title)
		compoundToks[i] = dedupStrings(comp)
		qualToks[i] = dedupStrings(quals)
		for _, tok := range compoundToks[i] {
			tokenFreq[tok]++
		}
		for _, tok := range qualToks[i] {
			tokenFreq[tok]++
		}

		dt := dedupStrings(extractDescriptionEntityTokens(p.Description))
		descToks[i] = dt
		for _, tok := range dt {
			tokenFreq[tok]++
		}
	}

	var hits []projectMatchScore
	for i, p := range projects {
		sc := 0
		distinct := false
		idLow := strings.ToLower(p.ID)
		titleLow := strings.ToLower(strings.TrimSpace(p.Title))

		if titleLow != "" && len([]rune(titleLow)) >= 2 && strings.Contains(q, titleLow) {
			sc = 12
			distinct = true
		} else if idLow != "" && (len(idLow) >= 4 || strings.Contains(idLow, "-")) && strings.Contains(q, idLow) {
			sc = 12
			distinct = true
		} else if !isOneOffTranslate {
			matchedPrimary := false
			for _, tok := range titleToks[i] {
				if !strings.Contains(q, tok) {
					continue
				}
				matchedPrimary = true
				freq := tokenFreq[tok]
				rlen := len([]rune(tok))
				pts := 4
				if rlen >= 3 {
					pts = 6
				}
				if freq == 1 {
					pts += 3 // unique entity to this project!
					distinct = true
				}
				if pts > sc {
					sc = pts
				}
			}
			// High-precision compounds (e.g. "新加坡并购", "星海香港").
			for _, tok := range compoundToks[i] {
				if !strings.Contains(q, tok) {
					continue
				}
				pts := 9
				if tokenFreq[tok] == 1 {
					distinct = true
					pts = 10
				}
				if pts > sc {
					sc = pts
				}
			}
			// Qualifiers:
			// (a) If a primary entity already matched (e.g. "星海"), a unique qualifier ("香港"/"新加坡")
			//     disambiguates the sibling cleanly!
			// (b) Explicit contextual qualifier like "并购项目" / "香港这边" / "新加坡那边" also counts.
			for _, qual := range qualToks[i] {
				if !strings.Contains(q, qual) {
					continue
				}
				if matchedPrimary && tokenFreq[qual] == 1 {
					if 9 > sc {
						sc = 9
					}
					distinct = true
					continue
				}
				if strings.Contains(q, qual+"项目") || strings.Contains(q, qual+"这边") || strings.Contains(q, qual+"那边") {
					pts := 5
					if tokenFreq[qual] == 1 {
						pts = 8
						distinct = true
					}
					if pts > sc {
						sc = pts
					}
				}
			}
			// Description proper-entity aliases (ONLY count tokens unique to 1 project).
			for _, tok := range descToks[i] {
				if tokenFreq[tok] != 1 {
					continue
				}
				if strings.Contains(q, tok) {
					pts := 8
					if pts > sc {
						sc = pts
					}
					distinct = true
				}
			}
		}
		if sc > 0 {
			hits = append(hits, projectMatchScore{meta: p, score: sc, distinct: distinct})
		}
	}
	if len(hits) == 0 {
		return nil
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].distinct != hits[j].distinct {
			return hits[i].distinct
		}
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].meta.UpdatedAt.After(hits[j].meta.UpdatedAt)
	})
	return hits
}

var cjkLocationQualifiers = []string{
	"香港", "新加坡", "上海", "北京", "深圳", "广州", "美国", "欧洲", "日本", "开曼", "离岸",
}

var cjkDomainQualifiers = []string{
	"仲裁", "诉讼", "并购", "融资", "上市", "合规", "研发", "重构", "出海", "一期", "二期", "三期",
}

var standaloneQualifierStopwords = map[string]bool{
	"香港": true, "新加坡": true, "上海": true, "北京": true, "深圳": true, "广州": true,
	"美国": true, "欧洲": true, "日本": true, "开曼": true, "离岸": true,
	"仲裁": true, "诉讼": true, "并购": true, "融资": true, "上市": true, "合规": true,
	"研发": true, "重构": true, "出海": true, "一期": true, "二期": true, "三期": true,
	"仲裁案": true, "并购案": true, "收购案": true, "诉讼案": true, "项目": true,
}

func extractCJKCompoundsAndQualifiers(title string) (compounds []string, qualifiers []string) {
	low := strings.ToLower(strings.TrimSpace(title))
	var locs, doms []string
	for _, l := range cjkLocationQualifiers {
		if strings.Contains(low, l) {
			locs = append(locs, l)
			qualifiers = append(qualifiers, l)
		}
	}
	for _, d := range cjkDomainQualifiers {
		if strings.Contains(low, d) {
			doms = append(doms, d)
			qualifiers = append(qualifiers, d)
		}
	}
	// Location + Domain compounds (e.g. "香港并购", "新加坡并购").
	for _, l := range locs {
		for _, d := range doms {
			compounds = append(compounds, l+d)
		}
	}
	// 2-char entity prefix + qualifier compounds (e.g. "星海香港", "星海新加坡", "中海仲裁").
	rs := []rune(low)
	if len(rs) >= 4 && isHanRune(rs[0]) && isHanRune(rs[1]) {
		pref := string(rs[:2])
		if !standaloneQualifierStopwords[pref] {
			for _, q := range qualifiers {
				compounds = append(compounds, pref+q)
			}
		}
	}
	return compounds, qualifiers
}

func isHanRune(r rune) bool { return unicode.Is(unicode.Han, r) }

var descStopwords = map[string]bool{
	"project": true, "client": true, "system": true, "module": true, "version": true,
	"update": true, "status": true, "deadline": true, "amount": true, "default": true,
	"notes": true, "overview": true, "draft": true, "contract": true, "report": true,
	"spa": true, "ipo": true, "nda": true, "pdf": true, "csv": true, "sql": true,
	"api": true, "kpi": true, "okr": true, "url": true, "llm": true, "mcp": true,
}

func extractDescriptionEntityTokens(desc string) []string {
	raw := strings.TrimSpace(desc)
	if raw == "" {
		return nil
	}
	// Preserve original casing first so we can extract ALL-CAPS institutional/module acronyms
	// like MAS, CIETAC, A2A, HKEX, SEC.
	origParts := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	var out []string
	for _, orig := range origParts {
		low := strings.ToLower(orig)
		if low == "" || genericProjectStopwords[low] || descStopwords[low] {
			continue
		}
		isCJK := false
		for _, r := range orig {
			if unicode.Is(unicode.Han, r) {
				isCJK = true
				break
			}
		}
		if !isCJK {
			if allDigits(orig) {
				continue
			}
			// Distinctive Latin/brand/code names >=4 chars (e.g. "nebula", "cietac", "pocketbase", "mygo")
			// OR 3-char ALL-CAPS acronyms (e.g. "MAS", "A2A", "SEC").
			if len(orig) >= 4 || (len(orig) == 3 && isUpperAcronym(orig)) {
				out = append(out, low)
			}
			continue
		}
		// Only high-signal CJK proper-name anchors (specific institutions / named contacts),
		// never generic nouns like "桌面端" or "赔偿上限".
		for _, anchor := range []string{"港交所", "贸仲", "证监会", "金管局", "陈总", "王总", "李总", "张总", "赵总", "刘总"} {
			if strings.Contains(low, anchor) {
				out = append(out, anchor)
			}
		}
	}
	return out
}

func isUpperAcronym(s string) bool {
	hasUpper := false
	for _, r := range s {
		if unicode.IsLower(r) {
			return false
		}
		if unicode.IsUpper(r) {
			hasUpper = true
		}
	}
	return hasUpper
}

func topicMatchesExistingExact(topic string, projects []ProjectMeta) bool {
	t := strings.ToLower(strings.TrimSpace(topic))
	if t == "" {
		return false
	}
	tslug := SanitizeSlug(t)
	for _, p := range projects {
		if strings.ToLower(strings.TrimSpace(p.Title)) == t || (tslug != "" && p.ID == tslug) {
			return true
		}
	}
	return false
}

func hasExcludeOtherTargetIntent(q string) bool {
	return containsAnySub(q, "只更新", "只改", "只修改", "先不动", "不要动", "别动", "only update")
}

func pickPrimaryTargetedProject(q string, matches []projectMatchScore) (ProjectMeta, bool) {
	// Exclude projects that appear right next to "先不动"/"不要动"/"别动".
	bestIdx := -1
	bestScore := -1
	for i, m := range matches {
		titleLow := strings.ToLower(strings.TrimSpace(m.meta.Title))
		pref := titleLow
		if rs := []rune(titleLow); len(rs) >= 2 {
			pref = string(rs[:2])
		}
		excluded := false
		for _, neg := range []string{"先不动", "不要动", "别动"} {
			if idx := strings.Index(q, neg); idx > 0 {
				windowStart := max(0, idx-24)
				win := q[windowStart:idx]
				if strings.Contains(win, pref) || strings.Contains(win, strings.ToLower(m.meta.ID)) {
					excluded = true
					break
				}
			}
		}
		if excluded {
			continue
		}
		if m.score > bestScore {
			bestScore = m.score
			bestIdx = i
		}
	}
	if bestIdx >= 0 {
		return matches[bestIdx].meta, true
	}
	return ProjectMeta{}, false
}

func allDigits(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return len(s) > 0
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

type createSignal struct {
	Triggered    bool
	Explicit     bool
	HasFormalDoc bool
	Topic        string
	Reason       string
}

func detectProjectCreateSignal(raw, q string) createSignal {
	// Never trigger creation on project-list queries or pure conceptual Q&A.
	for _, neg := range []string{
		"有哪些项目", "什么项目", "项目列表", "有什么区别", "怎么理解", "是什么",
		"翻译成", "润色一下", "帮我写一封", "提醒我", "定个闹钟", "闹钟",
		"查航班", "机票", "天气", "好吃的", "推荐几家", "菜馆",
	} {
		if strings.Contains(q, neg) {
			return createSignal{}
		}
	}

	hasFormalDoc := strings.Contains(q, ".pdf") || strings.Contains(q, ".docx") ||
		strings.Contains(q, ".xlsx") || strings.Contains(q, "~/") ||
		strings.Contains(q, "spa协议") || strings.Contains(q, "spa 协议") ||
		strings.Contains(q, "股权收购协议") || strings.Contains(q, "正式合同") ||
		strings.Contains(q, "正式协议")

	explicitPhrases := []string{
		"新建项目", "创建项目", "建个项目", "建一个项目", "另建一个项目", "建个专案",
		"立个案子", "立个项目", "立项", "项目空间", "新建一个项目",
		"create a new project", "create project", "new project", "start a project",
	}
	for _, ep := range explicitPhrases {
		if strings.Contains(q, ep) {
			return createSignal{
				Triggered:    true,
				Explicit:     true,
				HasFormalDoc: hasFormalDoc,
				Topic:        extractTopicHint(raw),
				Reason:       "explicit_create_phrase",
			}
		}
	}

	// Implicit intake: new workstream/deal verb + project/case/matter noun + commitment/doc signal.
	intakeVerbs := []string{"刚接了", "新接了", "接了一个", "新客户", "启动", "承接了", "新启动", "要做一个新"}
	workNouns := []string{"案子", "项目", "专案", "融资", "并购", "收购案", "仲裁", "诉讼", "重构", "合规", "合作", "ipo", "上市", "尽调", "合同", "协议"}
	commitSignals := []string{"交割", "持续跟进", "持续推进", "长期跟踪", "答辩状", "归档", "围绕它", "下周启动", "预计"}

	hasVerb := containsAnySub(q, intakeVerbs...)
	hasNoun := containsAnySub(q, workNouns...)
	hasCommit := containsAnySub(q, commitSignals...) || hasFormalDoc

	if hasVerb && hasNoun && hasCommit {
		return createSignal{
			Triggered:    true,
			Explicit:     false,
			HasFormalDoc: hasFormalDoc,
			Topic:        extractTopicHint(raw),
			Reason:       "implicit_project_intake",
		}
	}
	if hasFormalDoc && hasNoun && (strings.Contains(q, "收进项目") || strings.Contains(q, "持续跟进") || strings.Contains(q, "帮我跟进")) {
		return createSignal{
			Triggered:    true,
			Explicit:     false,
			HasFormalDoc: true,
			Topic:        extractTopicHint(raw),
			Reason:       "formal_document_intake",
		}
	}
	return createSignal{}
}

func extractTopicHint(raw string) string {
	// Look for explicit colon or "叫..." pattern first, else return compact prefix.
	for _, sep := range []string{"：", ":", "叫"} {
		if _, after, ok := strings.Cut(raw, sep); ok {
			cand := strings.TrimSpace(after)
			for _, stop := range []string{"，", ",", "。", "（", "(", "帮我", "预计", "合同"} {
				if idx := strings.Index(cand, stop); idx > 0 {
					cand = strings.TrimSpace(cand[:idx])
				}
			}
			cand = strings.Trim(cand, "「」『』《》\"'“”` ")
			if len([]rune(cand)) >= 2 && len([]rune(cand)) <= 24 {
				return cand
			}
		}
	}
	rs := []rune(strings.Trim(strings.TrimSpace(raw), "「」『』《》\"'“”` "))
	if len(rs) > 18 {
		return string(rs[:18])
	}
	return string(rs)
}

func (s *Store) matchCoolingDownTopic(q string) string {
	s.mu.RLock()
	m := s.readCooldownsLocked()
	now := s.currentTime()
	s.mu.RUnlock()
	for slug, ts := range m {
		if !now.Before(ts.Add(ProjectSuggestionCooldown)) {
			continue
		}
		if slug != "" && strings.Contains(q, strings.ToLower(slug)) {
			return slug
		}
	}
	return ""
}

func hasProjectWriteIntent(q string) bool {
	return containsAnySub(q,
		"更新", "改到", "改成", "改为", "修改", "写进", "写入", "记一下", "记一条",
		"同步", "补充", "放到项目", "存入", "落盘", "overview", "notes", "新增一条", "保存进",
	)
}

func hasExplicitSwitchIntent(q string) bool {
	return containsAnySub(q,
		"切到", "切换", "换到", "先放一边", "先放一放", "转到", "挂载", "switch to", "@",
	)
}

func mentionsOtherProject(q string) bool {
	return containsAnySub(q, "另外一个", "另一个", "那个项目", "别的项目", "other project")
}

func hasMultiProjectReadIntent(q string) bool {
	return containsAnySub(q,
		"对比", "比较", "汇总", "盘点", "这两个", "这三个", "所有项目", "几个项目", "跨项目", "共享链接",
		"compare", "across", "both projects", "all projects",
	)
}

func isClearlyOffTopicForProject(q string) bool {
	return containsAnySub(q,
		"天气", "航班", "机票", "高铁", "酒店", "好吃的", "菜馆", "餐厅", "美食", "外卖", "咖啡",
		"买牛奶", "剪头发", "喝水", "电影", "音乐", "翻译成", "冒泡排序", "csv 转", "csv转",
		"乘以", "除以", "汇率", "时区", "笑话", "写首诗", "番茄钟", "倒计时",
	)
}

func containsAnySub(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

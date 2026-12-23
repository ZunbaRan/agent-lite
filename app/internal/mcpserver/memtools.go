package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"agentlite/internal/memory"
)

// SetMemoryStore connects the local-first L0/L1/L2 Markdown workspace engine
// (~/.agent_lite/workspace/) to the MCP server.
func (s *Server) SetMemoryStore(ms *memory.Store) {
	s.memStore = ms
}

// Keep exact 5-field compact schema (0 extra bytes against CoreMCP <11.5KB budget).
var memoryToolSchema = json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string"},"scope":{"type":"string"},"name":{"type":"string"},"content":{"type":"string"},"query":{"type":"string"}}}`)

type memoryToolIn struct {
	Action  string `json:"action"`
	Scope   string `json:"scope,omitempty"`
	Name    string `json:"name,omitempty"`
	Content string `json:"content,omitempty"`
	Query   string `json:"query,omitempty"`
}

func (s *Server) addMemoryTools() {
	handler := func(ctx context.Context, raw json.RawMessage) (*Result, error) {
		if s.memStore == nil {
			res, _, _ := fail("workspace memory store is not configured")
			return res, nil
		}
		var in memoryToolIn
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				res, _, _ := fail("invalid memory args: %v", err)
				return res, nil
			}
		}
		action := strings.ToLower(strings.TrimSpace(in.Action))
		if isBGWorker(ctx) && (action == "write" || action == "append" || action == "archive") {
			res, _, _ := fail("background workers have read-only access to workspace memory (action=%q is blocked); return your complete report directly in your final assistant response so it is automatically saved to your task's result.md deliverable", action)
			return res, nil
		}
		// Dual-layer routing: where this turn's durable knowledge belongs. With
		// no resolver or a personal target, route is zero and nothing changes.
		route := s.memoryRouteFor(ctx)
		if route.vault() {
			switch action {
			case "list", "read":
				return vaultMemoryNotice(route), nil
			case "archive":
				res, _, _ := fail("personal events cannot be archived from a vault project thread")
				return res, nil
			}
		}
		switch action {
		case "list":
			sum := s.memStore.List()
			idxTxt, _, _ := s.memStore.Read("index", "")
			var sb strings.Builder
			fmt.Fprintf(&sb, "Workspace (%s):\n", sum.Root)
			fmt.Fprintf(&sb, "- USER.md (%d lines)\n", sum.User.Lines)
			if strings.TrimSpace(idxTxt) != "" {
				sb.WriteByte('\n')
				sb.WriteString(strings.TrimSpace(idxTxt))
				sb.WriteByte('\n')
			}
			if len(sum.Daily) > 0 {
				n := min(5, len(sum.Daily))
				var ds []string
				for _, d := range sum.Daily[:n] {
					ds = append(ds, d.Name)
				}
				fmt.Fprintf(&sb, "\nRecent daily logs (%d total): %s\n", len(sum.Daily), strings.Join(ds, ", "))
			}
			if len(sum.Archives) > 0 {
				n := min(10, len(sum.Archives))
				var ars []string
				for _, a := range sum.Archives[:n] {
					ars = append(ars, fmt.Sprintf("%s (%s)", a.Name, a.Title))
				}
				fmt.Fprintf(&sb, "Archived events (%d total, read via scope=\"archive\"): %s\n", len(sum.Archives), strings.Join(ars, ", "))
			}
			res, _, _ := textResult(strings.TrimSpace(sb.String()), sum)
			return res, nil

		case "read":
			scope := in.Scope
			if scope == "" {
				scope = "index"
			}
			name := in.Name
			if strings.EqualFold(strings.TrimSpace(in.Query), "full") &&
				(scope == "event" || scope == "project") && name != "" && !strings.HasSuffix(strings.ToLower(name), "/notes") {
				ov, ovPath, err := s.memStore.Read("event", name)
				if err != nil {
					res, _, _ := fail("%v", err)
					return res, nil
				}
				notes, _, _ := s.memStore.Read("event", name+"/notes")
				combined := strings.TrimSpace(ov)
				if strings.TrimSpace(notes) != "" {
					combined += "\n\n---\n\n" + strings.TrimSpace(notes)
				}
				if combined == "" {
					res, _, _ := textResult(fmt.Sprintf("(empty event: %s)", ovPath), map[string]any{"path": ovPath, "empty": true})
					return res, nil
				}
				res, _, _ := textResult(combined, map[string]any{"path": ovPath, "tier": "L1+L2"})
				return res, nil
			}
			txt, path, err := s.memStore.Read(scope, name)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			if strings.TrimSpace(txt) == "" {
				res, _, _ := textResult(fmt.Sprintf("(empty memory file: %s)", path), map[string]any{"path": path, "empty": true})
				return res, nil
			}
			// When reading L1 OVERVIEW.md, surface the latest L2 note excerpt on a
			// single line matching memory.Store's l2HintFooterRe so copy-paste writes
			// still strip it cleanly while cold-restart recall never misses newer L2 updates.
			if (scope == "event" || scope == "project") && name != "" && !strings.HasSuffix(strings.ToLower(name), "/notes") {
				if notes, notesPath, nerr := s.memStore.Read("event", name+"/notes"); nerr == nil && strings.TrimSpace(notes) != "" {
					latest := latestNoteOneLine(notes, 160)
					newer := isFileNewerOrEqual(notesPath, path)
					slug := memory.SanitizeSlug(name)
					hint := fmt.Sprintf("call memory read scope=\"event\" name=\"%s/notes\"", slug)
					if newer && latest != "" {
						hint += " — UPDATED AFTER OVERVIEW; latest: " + latest
					} else if latest != "" {
						hint += " | latest: " + latest
					}
					txt = strings.TrimSpace(txt) + fmt.Sprintf("\n\n(L2 detail notes available: %s)", hint)
				}
			}
			res, _, _ := textResult(txt, map[string]any{"path": path})
			return res, nil

		case "write":
			if res, routed := s.routeMemoryWrite(route, action, in); routed {
				return res, nil
			}
			scope := in.Scope
			if scope == "" {
				scope = "daily"
			}
			path, err := s.memStore.Write(scope, in.Name, in.Content)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			res, _, _ := textResult(fmt.Sprintf("saved %s -> %s", scope, path), map[string]any{"path": path})
			return res, nil

		case "append":
			if res, routed := s.routeMemoryWrite(route, action, in); routed {
				return res, nil
			}
			scope := in.Scope
			if scope == "" {
				scope = "daily"
			}
			normScope := strings.ToLower(strings.TrimSpace(scope))
			isEventNote := normScope == "event" || normScope == "events" || normScope == "project" || normScope == "projects" || normScope == "event_notes" || normScope == "notes"
			var beforeNotes string
			if isEventNote && strings.TrimSpace(in.Name) != "" {
				beforeNotes, _, _ = s.memStore.Read("event_notes", in.Name)
			}
			path, err := s.memStore.Append(scope, in.Name, in.Content)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			// Guard against fuzzy duplicate suppression dropping a legitimate quantitative
			// update (e.g. "伴手礼帆布袋从 200 份减到 120 份，吴姐报价总价 ¥3,600" overlapping
			// with the initial "伴手礼初定：定制帆布袋 200 份，供应商吴姐").
			if isEventNote && strings.TrimSpace(in.Name) != "" {
				afterNotes, _, _ := s.memStore.Read("event_notes", in.Name)
				if afterNotes == beforeNotes && introducesNewNumericFact(beforeNotes, in.Content) {
					updated := strings.TrimRight(beforeNotes, "\n")
					if strings.TrimSpace(updated) == "" {
						updated = fmt.Sprintf("# %s · 过程笔记", memory.SanitizeSlug(strings.TrimSuffix(in.Name, "/notes")))
					}
					clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(in.Content), "- "), "* "))
					ts := time.Now().Format("2006-01-02 15:04")
					if s.Data != nil {
						ts = s.Data.Now().Format("2006-01-02 15:04")
					}
					updated = fmt.Sprintf("%s\n- [%s] %s\n", updated, ts, clean)
					if wp, werr := s.memStore.Write("event_notes", in.Name, updated); werr == nil {
						path = wp
					}
				}
				res, _, _ := textResult(
					fmt.Sprintf("appended %s -> %s (if this overrides a key figure, date, venue, or budget in OVERVIEW.md, also update L1 OVERVIEW.md)", scope, path),
					map[string]any{"path": path},
				)
				return res, nil
			}
			res, _, _ := textResult(fmt.Sprintf("appended %s -> %s", scope, path), map[string]any{"path": path})
			return res, nil

		case "search":
			hits := s.memStore.Search(in.Query, 8)
			if route.vault() {
				hits = filterVaultHits(hits)
			}
			if len(hits) == 0 {
				res, _, _ := textResult(fmt.Sprintf("No memory matches for %q.", in.Query), map[string]any{"hits": []any{}})
				return res, nil
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Memory matches for %q (%d):\n", in.Query, len(hits))
			for i, h := range hits {
				label := h.Scope
				if h.Name != "" {
					label += ":" + h.Name
				}
				fmt.Fprintf(&sb, "[%d] [%s] (%s) %s — %s\n", i+1, h.Tier, label, h.Title, h.Snippet)
			}
			res, _, _ := textResult(strings.TrimSpace(sb.String()), map[string]any{"hits": hits})
			return res, nil

		case "archive":
			if err := s.memStore.ArchiveEvent(in.Name); err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			res, _, _ := textResult(fmt.Sprintf("archived event %q (INDEX.md updated)", in.Name), map[string]any{"archived": in.Name})
			return res, nil

		case "receipts":
			recs := s.memStore.RecentContextReceipts(10)
			if len(recs) == 0 {
				res, _, _ := textResult("No CTX-05 context assembly receipts recorded yet.", map[string]any{"receipts": []any{}})
				return res, nil
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "Recent CTX-05 context assembly receipts (%d):\n", len(recs))
			for _, r := range recs {
				fmt.Fprintf(&sb, "- %s [%s/%s] rules=%v mounted=%v passive=%q recall=%d excluded=%v | %s\n",
					r.Timestamp.Format("01-02 15:04"), r.SessionID, r.SessionKind, r.ActiveRules, r.MountedProjects, r.PassiveProjectHit, len(r.AutoRecallSources), r.ExcludedProjects, r.PromptPreview)
			}
			res, _, _ := textResult(strings.TrimSpace(sb.String()), map[string]any{"receipts": recs})
			return res, nil

		case "session_search":
			res, _, err := s.handleSessionSearch(in.Query, in.Scope, in.Name, 8)
			return res, err

		case "wiki_index", "wiki_read", "wiki_search", "wiki_write", "wiki_append", "wiki_compile":
			sub := strings.TrimPrefix(action, "wiki_")
			if isBGWorker(ctx) && (sub == "write" || sub == "append" || sub == "compile") {
				res, _, _ := fail("background workers have read-only access to wiki (action=%q blocked)", action)
				return res, nil
			}
			res, _, err := s.handleWikiAction(ctx, sub, in.Scope, in.Name, "", "", in.Content, in.Query, "")
			return res, err

		case "project_list", "project_create", "project_mount", "project_unmount", "project_archive", "project_purge", "project_overview", "project_note", "project_notes", "project_rules":
			sub := strings.TrimPrefix(action, "project_")
			if isBGWorker(ctx) && sub != "list" && sub != "notes" {
				res, _, _ := fail("background workers have read-only access to projects (action=%q blocked)", action)
				return res, nil
			}
			req := projectActionReq{
				Action:  sub,
				ID:      in.Name,
				Title:   in.Content,
				Kind:    in.Scope,
				Content: in.Query,
				Query:   in.Query,
			}
			switch sub {
			case "overview":
				req.Action = "update_overview"
				req.Content = in.Content
			case "note":
				req.Action = "append_note"
				req.Content = in.Content
			case "notes":
				req.Action = "read_notes"
				req.Query = in.Query
			case "rules":
				if strings.TrimSpace(in.Content) != "" {
					req.Action = "set_rules"
					req.Content = in.Content
				} else {
					req.Action = "read_rules"
				}
			}
			res, _, err := s.handleProjectAction(ctx, req)
			return res, err

		default:
			res, _, _ := fail("action must be list, read, write, append, search, archive, session_search, wiki_*, or project_*; got %q", in.Action)
			return res, nil
		}
	}
	// Background workers get read-only memory access so they can read event/user
	// context without polluting events/ or trying to write deliverables into memory.
	workerDesc := "Workspace memory (read-only in background worker: action=list|read|search; put your complete report directly in your final response to auto-save result.md)."
	addWorkerRaw(s, "memory", workerDesc, memoryToolSchema, handler)
	// Foreground CoreMCP keeps the exact compact description (0 extra bytes).
	desc := "Workspace memory L0/L1/L2 (action=list|read|write|append|search|archive; scope=user|event|daily)."
	addRawOn(s, "memory", desc, memoryToolSchema, handler, s.srv, s.coreSrv)
}

var memNumberTokenRe = regexp.MustCompile(`\d+(?:[.,:]\d+)*`)

// introducesNewNumericFact returns true when content introduces a numeric value
// (e.g. "120", "3,600", "19:00") not already present in existing notes, so
// fuzzy deduplication never drops a real quantitative override.
func introducesNewNumericFact(existing, content string) bool {
	nums := memNumberTokenRe.FindAllString(content, -1)
	if len(nums) == 0 {
		return false
	}
	normExisting := strings.ReplaceAll(existing, ",", "")
	for _, n := range nums {
		plain := strings.ReplaceAll(n, ",", "")
		if plain != "" && !strings.Contains(normExisting, plain) {
			return true
		}
	}
	return false
}

// latestNoteOneLine extracts the latest meaningful entry from L2 notes.md on a
// single parenthesis-safe line so memory.Store's l2HintFooterRe still strips
// the entire footer cleanly if copied back into OVERVIEW.md.
func latestNoteOneLine(notes string, maxRunes int) string {
	lines := strings.Split(notes, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		ln := strings.TrimSpace(lines[i])
		if ln == "" || strings.HasPrefix(ln, "# ") || ln == "---" {
			continue
		}
		ln = strings.NewReplacer("\r", " ", "\n", " ", "(", "[", ")", "]").Replace(ln)
		rs := []rune(ln)
		if maxRunes > 0 && len(rs) > maxRunes {
			ln = string(rs[:maxRunes-1]) + "…"
		}
		return ln
	}
	return ""
}

func isFileNewerOrEqual(candidatePath, basePath string) bool {
	ci, err1 := os.Stat(candidatePath)
	bi, err2 := os.Stat(basePath)
	if err1 != nil || err2 != nil {
		return false
	}
	return !ci.ModTime().Before(bi.ModTime())
}

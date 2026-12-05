package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agentlite/internal/memory"
)

// SetMemoryStore connects the local-first Markdown workspace memory engine
// (~/.agent_lite/workspace/) to the MCP server.
func (s *Server) SetMemoryStore(ms *memory.Store) {
	s.memStore = ms
}

var memoryToolSchema = json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string"},"scope":{"type":"string"},"name":{"type":"string"},"content":{"type":"string"},"query":{"type":"string"}}}`)

type memoryToolIn struct {
	Action  string `json:"action"`
	Scope   string `json:"scope,omitempty"`
	Name    string `json:"name,omitempty"`
	Content string `json:"content,omitempty"`
	Query   string `json:"query,omitempty"`
}

func (s *Server) addMemoryTools() {
	desc := "Workspace memory (action=list|read|write|append|search|archive; scope=user|core|project|area|daily)."
	addRawOn(s, "memory", desc, memoryToolSchema, func(_ context.Context, raw json.RawMessage) (*Result, error) {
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
		switch action {
		case "list":
			sum := s.memStore.List()
			var sb strings.Builder
			fmt.Fprintf(&sb, "Workspace memory (%s):\n", sum.Root)
			fmt.Fprintf(&sb, "- user: USER.md (%d lines)\n", sum.User.Lines)
			fmt.Fprintf(&sb, "- core: MEMORY.md (%d lines)\n", sum.Core.Lines)
			if len(sum.Projects) > 0 {
				var ps []string
				for _, p := range sum.Projects {
					ps = append(ps, fmt.Sprintf("%s (%s)", p.Name, p.Title))
				}
				fmt.Fprintf(&sb, "- projects (%d): %s\n", len(sum.Projects), strings.Join(ps, ", "))
			}
			if len(sum.Areas) > 0 {
				var as []string
				for _, a := range sum.Areas {
					as = append(as, a.Name)
				}
				fmt.Fprintf(&sb, "- areas (%d): %s\n", len(sum.Areas), strings.Join(as, ", "))
			}
			if len(sum.Daily) > 0 {
				n := min(5, len(sum.Daily))
				var ds []string
				for _, d := range sum.Daily[:n] {
					ds = append(ds, d.Name)
				}
				fmt.Fprintf(&sb, "- recent daily (%d total): %s\n", len(sum.Daily), strings.Join(ds, ", "))
			}
			res, _, _ := textResult(strings.TrimSpace(sb.String()), sum)
			return res, nil

		case "read":
			scope := in.Scope
			if scope == "" {
				scope = "core"
			}
			txt, path, err := s.memStore.Read(scope, in.Name)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			if strings.TrimSpace(txt) == "" {
				res, _, _ := textResult(fmt.Sprintf("(empty memory file: %s)", path), map[string]any{"path": path, "empty": true})
				return res, nil
			}
			res, _, _ := textResult(txt, map[string]any{"path": path})
			return res, nil

		case "write":
			scope := in.Scope
			if scope == "" {
				scope = "daily"
			}
			path, err := s.memStore.Write(scope, in.Name, in.Content)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			res, _, _ := textResult(fmt.Sprintf("saved %s memory -> %s", scope, path), map[string]any{"path": path})
			return res, nil

		case "append":
			scope := in.Scope
			if scope == "" {
				scope = "daily"
			}
			path, err := s.memStore.Append(scope, in.Name, in.Content)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			res, _, _ := textResult(fmt.Sprintf("appended to %s memory -> %s", scope, path), map[string]any{"path": path})
			return res, nil

		case "search":
			hits := s.memStore.Search(in.Query, 8)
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
				fmt.Fprintf(&sb, "[%d] (%s) %s — %s\n", i+1, label, h.Title, h.Snippet)
			}
			res, _, _ := textResult(strings.TrimSpace(sb.String()), map[string]any{"hits": hits})
			return res, nil

		case "archive":
			if err := s.memStore.ArchiveProject(in.Name); err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			res, _, _ := textResult(fmt.Sprintf("archived project memory %q", in.Name), map[string]any{"archived": in.Name})
			return res, nil

		default:
			res, _, _ := fail("action must be list, read, write, append, search, or archive; got %q", in.Action)
			return res, nil
		}
	}, s.srv, s.coreSrv, s.workerSrv)
}

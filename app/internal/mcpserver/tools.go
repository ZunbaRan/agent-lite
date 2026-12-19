package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/quick"
)

func sprintf(format string, args ...any) string {
	if len(args) == 0 {
		return format
	}
	return fmt.Sprintf(format, args...)
}

// ---------- UI tools ----------

type chipIn struct {
	ID string `json:"id" jsonschema:"a capability ID from the list in your instructions"`
}
type showChipsIn struct {
	Chips []chipIn `json:"chips" jsonschema:"1 to 4 chips to show under your reply"`
}
type openFragmentIn struct {
	ID     string            `json:"id" jsonschema:"open capability ID (e.g. todo:list)"`
	Params map[string]string `json:"params,omitempty" jsonschema:"optional params (filter, query, kind, key)"`
}
type updateFragmentIn struct {
	Instance string            `json:"instance" jsonschema:"instance from open_fragment"`
	Params   map[string]string `json:"params" jsonschema:"params to update"`
}
type closeFragmentIn struct {
	Instance string `json:"instance" jsonschema:"instance from open_fragment"`
}

// uiControlSchema is a compact raw JSON Schema giving the agent full visible
// simulated-UI control over Agent Lite while keeping CoreMCP lean (< 11.5KB).
var uiControlSchema = json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string"},"target":{"type":"string"},"x":{"type":"integer"},"y":{"type":"integer"},"dx":{"type":"integer"},"dy":{"type":"integer"},"anchor":{"type":"string"},"width":{"type":"integer"},"height":{"type":"integer"},"op":{"type":"string"},"group":{"type":"string"},"board_id":{"type":"string"},"setting":{"type":"string"},"value":{"type":"string"}}}`)

type uiControlIn struct {
	Action  string `json:"action"`
	Target  string `json:"target,omitempty"`
	X       *int   `json:"x,omitempty"`
	Y       *int   `json:"y,omitempty"`
	DX      int    `json:"dx,omitempty"`
	DY      int    `json:"dy,omitempty"`
	Anchor  string `json:"anchor,omitempty"`
	Width   int    `json:"width,omitempty"`
	Height  int    `json:"height,omitempty"`
	Op      string `json:"op,omitempty"`
	Group   string `json:"group,omitempty"`
	BoardID string `json:"board_id,omitempty"`
	Setting string `json:"setting,omitempty"`
	Value   string `json:"value,omitempty"`
}
// showCardSchema is a minified, forgiving JSON Schema (~1.0KB vs 4.4KB reflected)
// without additionalProperties:false so card.ParseFlexible can auto-heal weak-model
// aliases and structural slips instead of wasting retry round-trips.
var showCardSchema = json.RawMessage(`{"type":"object","required":["card"],"properties":{"card":{"type":"object","required":["title"],"properties":{"title":{"type":"string"},"tone":{"type":"string","description":"slate|moss|iris|terracotta|ochre|teal|rose"},"width":{"type":"integer","description":"optional px (480-620 for wide tables/charts)"},"pinnable":{"type":"boolean"},"blocks":{"type":"array","description":"1-4 blocks: markdown{text}|list{items:[{title,meta?}]}|kv{pairs:[[k,v]]}|kpi_grid{kpis:[{label,value,delta?,tone?:ok|warn|danger|neutral}]}|chart{chart:{kind:bar|line|area|donut,labels:[],series:[{name?,values:[]}],unit?}}|compare{compare:{headers:[],rows:[[]],highlight_col?}}|timeline{steps:[{time?,title,detail?,status?:done|active|pending}]}|tabs{tabs:[{label,text?,items?,pairs?}]}|checklist{checks:[{label,done?,meta?}]}|simulator{sim:{label,unit?,min,max,step?,default,output_label,output_unit?,formula?:linear|percent|compound,base?,factor?}}","items":{"type":"object"}},"actions":{"type":"array","description":"{id?,label,kind:copy|open|ask|fill|open_artifact,value?,target?,prompt?,artifact_ref?:{id,revision_id?,open_mode?}}","items":{"type":"object"}}}}}}`)

func (s *Server) addUITools() {
	addUI(s, "show_chips", "Optional: attach 1-3 capability chips. Call BEFORE your final text reply (batch with tools), never after.",
		func(ctx context.Context, in showChipsIn) (*Result, any, error) {
			ids := make([]string, 0, len(in.Chips))
			seen := map[string]bool{}
			for _, c := range in.Chips {
				if c.ID == "" || seen[c.ID] {
					continue
				}
				seen[c.ID] = true
				ids = append(ids, c.ID)
			}
			// Weak-model floor: if the model mixed a tool name (like "quick_calc")
			// alongside valid capability IDs, keep the valid ones cleanly rather
			// than failing the turn; only error when zero valid IDs remain.
			if err := s.Reg.Validate(ids); err != nil {
				var valid []string
				for _, id := range ids {
					if c, ok := s.Reg.Get(id); ok && len(c.Needs) == 0 {
						valid = append(valid, id)
					}
				}
				if len(valid) == 0 || len(valid) > 4 {
					return fail("%v", err)
				}
				ids = valid
			}
			chips := make([]capability.Chip, 0, len(ids))
			for _, id := range ids {
				ch, _ := s.Reg.Chip(id, "", nil, "agent")
				chips = append(chips, ch)
			}
			s.UI.ShowChips(chips)
			return textResult("Chips attached. Write your concise reply now ONLY if you have not answered yet; if you already answered above, do NOT repeat yourself.", nil)
		})

	addUI(s, "open_fragment", "Open a desktop app card (e.g. todo:list, builtin:setting, builtin:workspace).",
		func(ctx context.Context, in openFragmentIn) (*Result, any, error) {
			c, ok := s.Reg.Get(in.ID)
			if !ok || c.Kind != capability.Open {
				return fail("id must be a capability of kind open; got %q. Valid: %s", in.ID, strings.Join(s.openIDs(), ", "))
			}
			if f := in.Params["filter"]; f != "" && in.ID == "todo:list" && !validFilter(f) {
				return fail("filter must be one of %v; got %q", apps.ValidFilters, f)
			}
			inst, sum, err := s.UI.OpenFragment(c.Fragment, in.Params)
			if err != nil {
				return fail("could not open %s: %v", in.ID, err)
			}
			return textResult(fmt.Sprintf("opened %s (instance %s): %s", in.ID, inst, sum), map[string]any{"instance": inst, "summary": sum})
		})

	addUI(s, "update_fragment", "Change the params of an open fragment, as its filter or search.",
		func(ctx context.Context, in updateFragmentIn) (*Result, any, error) {
			sum, err := s.UI.UpdateFragment(in.Instance, in.Params)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(sum, map[string]any{"summary": sum})
		})

	addUI(s, "close_fragment", "Close an open fragment.",
		func(ctx context.Context, in closeFragmentIn) (*Result, any, error) {
			if err := s.UI.CloseFragment(in.Instance); err != nil {
				return fail("%v", err)
			}
			return textResult("closed", nil)
		})

	addRaw(s, "ui_control", "Control Agent Lite UI visibly with pointer: action=list|move|resize|arrange|setting.", uiControlSchema,
		func(ctx context.Context, raw json.RawMessage) (*Result, error) {
			dc, ok := s.UI.(DesktopController)
			if !ok {
				res, _, _ := fail("desktop controller unavailable")
				return res, nil
			}
			var in uiControlIn
			if err := json.Unmarshal(raw, &in); err != nil {
				res, _, _ := fail("invalid ui_control args: %v", err)
				return res, nil
			}
			switch strings.ToLower(strings.TrimSpace(in.Action)) {
			case "list":
				snap := dc.DesktopSnapshot()
				b, _ := json.Marshal(snap)
				res, _, _ := textResult(string(b), snap)
				return res, nil
			case "move":
				info, err := dc.MoveCard(ctx, in.Target, in.X, in.Y, in.DX, in.DY, in.Anchor)
				if err != nil {
					res, _, _ := fail("%v", err)
					return res, nil
				}
				res, _, _ := textResult(fmt.Sprintf("moved %s (%s) to (%d, %d) %dx%d", info.Title, info.Instance, info.X, info.Y, info.Width, info.Height), info)
				return res, nil
			case "resize":
				info, err := dc.ResizeCard(ctx, in.Target, in.Width, in.Height)
				if err != nil {
					res, _, _ := fail("%v", err)
					return res, nil
				}
				res, _, _ := textResult(fmt.Sprintf("resized %s (%s) to %dx%d", info.Title, info.Instance, info.Width, info.Height), info)
				return res, nil
			case "arrange":
				op := in.Op
				if op == "" {
					op = in.Value
				}
				msg, err := dc.ArrangeDesktop(ctx, op, in.Target, in.Group, in.BoardID)
				if err != nil {
					res, _, _ := fail("%v", err)
					return res, nil
				}
				res, _, _ := textResult(msg, map[string]any{"status": msg})
				return res, nil
			case "close":
				msg, err := dc.ArrangeDesktop(ctx, "close", in.Target, in.Group, in.BoardID)
				if err != nil {
					res, _, _ := fail("%v", err)
					return res, nil
				}
				res, _, _ := textResult(msg, map[string]any{"status": msg})
				return res, nil
			case "setting":
				msg, err := dc.ControlApp(ctx, in.Setting, in.Value)
				if err != nil {
					res, _, _ := fail("%v", err)
					return res, nil
				}
				res, _, _ := textResult(msg, map[string]any{"status": msg})
				return res, nil
			default:
				res, _, _ := fail("action must be list, move, resize, arrange, or setting; got %q", in.Action)
				return res, nil
			}
		})

	addRaw(s, "show_card", "Show an Interactive UI v2 card (keep <= 6 blocks and <= 8KB JSON; split larger outputs into 2 cards). Call skill_read('agent-lite-design') for rich layouts.", showCardSchema,
		func(ctx context.Context, raw json.RawMessage) (*Result, error) {
			if len(raw) > 10*1024 {
				res, _, _ := fail("show_card JSON is too large (%d bytes > 10KB limit); split this output into 2 smaller cards with <= 6 blocks each and retry", len(raw))
				return res, nil
			}
			cd, _, err := card.ParseFlexible(raw)
			if err != nil {
				res, _, _ := fail("show_card JSON invalid or truncated (%v); keep each card under 6 blocks and 8KB, or split into 2 cards and retry", err)
				return res, nil
			}
			if len(cd.Blocks) > 8 {
				res, _, _ := fail("show_card has too many blocks (%d > 8); split into 2 focused cards for crisp readability", len(cd.Blocks))
				return res, nil
			}
			if err := cd.Validate(func(id string) bool {
				c, ok := s.Reg.Get(id)
				return ok && c.Kind == capability.Open
			}); err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			if err := cd.CheckDesignFloor(); err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			s.UI.ShowCard(cd)
			totalMD := 0
			for _, b := range cd.Blocks {
				if b.Type == "markdown" {
					totalMD += len([]rune(b.Text))
				}
			}
			if totalMD > 1500 {
				res, _, _ := textResult("shown (tip: long markdown will scroll inside the 2/3-screen cap; consider splitting future long plans into 2 cards or a tabs block)", nil)
				return res, nil
			}
			res, _, _ := textResult("shown", nil)
			return res, nil
		})

	add(s, "catalog_list", "List every capability ID with when to use it.",
		func(ctx context.Context, _ struct{}) (*Result, any, error) {
			return textResult(s.Reg.SystemList(), nil)
		})

	add(s, "quick_calc", "Compute exact math, unit conversions, time zones, and date math.",
		func(ctx context.Context, in struct {
			Expr string `json:"expr" jsonschema:"expression or question"`
		}) (*Result, any, error) {
			now := s.Data.Now()
			if a, ok := quick.Ask(in.Expr, now); ok {
				return textResult(a.Text, map[string]any{"answer": a.Text, "value": a.Copy})
			}
			if txt, cp, ok := evalQuickCalcBatch(in.Expr, now); ok {
				return textResult(txt, map[string]any{"answer": txt, "value": cp})
			}
			if v, err := quick.Eval(in.Expr); err == nil {
				formatted := quick.FormatNumber(v)
				return textResult(formatted, map[string]any{"answer": formatted, "value": strconv.FormatFloat(v, 'f', -1, 64)})
			} else {
				return fail("could not compute %q (%v). Supported: arithmetic (+ - * / ^ %% sqrt), \"N unit in unit\", \"TIME CITY in CITY\", \"time in CITY\", \"days until DATE\", \"DATE + N days\", \"what day is DATE\"", in.Expr, err)
			}
		})

	add(s, "clip_copy", "Put text on the user's clipboard (it also joins the clipboard history).",
		func(ctx context.Context, in struct {
			Text string `json:"text" jsonschema:"the text to copy"`
		}) (*Result, any, error) {
			if strings.TrimSpace(in.Text) == "" {
				return fail("text must not be empty")
			}
			if err := s.UI.CopyText(in.Text); err != nil {
				return fail("could not copy: %v", err)
			}
			return textResult("copied", nil)
		})
}

func validFilter(f string) bool {
	for _, x := range apps.ValidFilters {
		if string(x) == f {
			return true
		}
	}
	return false
}

func (s *Server) openIDs() []string {
	var out []string
	for _, c := range s.Reg.All() {
		if c.Kind == capability.Open {
			out = append(out, c.ID)
		}
	}
	return out
}

// ---------- times from the model ----------

// parseWhen reads a due date or reminder time: ISO 8601 ("2026-11-11T16:00",
// "2026-11-11T16:00:00+08:00", "2026-11-11") or a phrase ("tomorrow 4pm").
func parseWhen(s string, now time.Time) (time.Time, bool, error) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t, true, nil
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", s, now.Location()); err == nil {
		return t, false, nil
	}
	if p, ok := apps.ParseDate(s, now); ok && p.Rest == "" {
		return p.At, p.HasTime, nil
	}
	return time.Time{}, false, fmt.Errorf("could not read time %q; use ISO 8601 local time as \"%s\" or a date as \"%s\"",
		s, now.Add(time.Hour).Format("2006-01-02T15:04"), now.Format("2006-01-02"))
}

// listItems turns todos into card items.
func todoItems(ts []apps.Todo, now time.Time) []card.Item {
	items := make([]card.Item, 0, len(ts))
	for _, t := range ts {
		items = append(items, card.Item{ID: t.ID, Title: t.Title, Meta: t.DueLabel(now)})
	}
	return items
}

// evalQuickCalcBatch evaluates semicolon- or newline-separated multi-expression
// calculations (including sequential variable assignments like
// "total = 95+80+110+70; avg = total/4; share = 110/total*100") without
// expanding CoreMCP tool schema bytes.
func evalQuickCalcBatch(raw string, now time.Time) (string, string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", false
	}
	// Only handle semicolon/newline batches or single variable assignments here.
	if !strings.ContainsAny(raw, ";；\n=") {
		return "", "", false
	}
	rawParts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ';' || r == '；' || r == '\n'
	})
	var parts []string
	for _, p := range rawParts {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		// Also split comma-separated top-level variable assignments like "P=2400000, r=0.0385/12, n=240".
		if subAssigns, ok := splitTopLevelCommaAssignments(p); ok {
			parts = append(parts, subAssigns...)
		} else {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 || len(parts) > 20 {
		return "", "", false
	}

	vars := map[string]string{}
	texts := make([]string, 0, len(parts))
	copies := make([]string, 0, len(parts))

	for _, stmt := range parts {
		varName, rhs, hasAssign := splitCalcAssignment(stmt)
		expr := stmt
		if hasAssign {
			expr = rhs
		}
		expr = strings.TrimRight(strings.TrimSpace(expr), " \t?？=")
		if expr == "" {
			return "", "", false
		}
		sub := substituteCalcVars(expr, vars)
		var outText, outCopy string
		var numVal float64
		var hasNum bool
		if a, ok := quick.Ask(sub, now); ok {
			outText, outCopy = a.Text, a.Copy
			if v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSuffix(a.Copy, "%"), ",", ""), 64); err == nil {
				numVal, hasNum = v, true
			}
		} else if v, err := quick.Eval(sub); err == nil {
			outText = quick.FormatNumber(v)
			outCopy = strconv.FormatFloat(v, 'f', -1, 64)
			numVal, hasNum = v, true
		} else {
			return "", "", false
		}

		if hasAssign {
			if hasNum {
				lit := strconv.FormatFloat(numVal, 'f', -1, 64)
				if numVal < 0 {
					lit = "(" + lit + ")"
				}
				vars[varName] = lit
			}
			texts = append(texts, varName+" = "+outText)
			copies = append(copies, outCopy)
		} else {
			texts = append(texts, outText)
			copies = append(copies, outCopy)
		}
	}
	return strings.Join(texts, "; "), strings.Join(copies, "; "), true
}

func splitTopLevelCommaAssignments(s string) ([]string, bool) {
	if !strings.Contains(s, ",") || !strings.Contains(s, "=") {
		return nil, false
	}
	var segs []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				segs = append(segs, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	segs = append(segs, strings.TrimSpace(s[start:]))
	if len(segs) < 2 {
		return nil, false
	}
	for _, seg := range segs {
		if _, _, ok := splitCalcAssignment(seg); !ok {
			return nil, false
		}
	}
	return segs, true
}

func splitCalcAssignment(stmt string) (name, rhs string, ok bool) {
	eq := strings.IndexByte(stmt, '=')
	if eq <= 0 || eq+1 >= len(stmt) {
		return "", "", false
	}
	// Reject ==, !=, <=, >=
	if stmt[eq+1] == '=' || stmt[eq-1] == '!' || stmt[eq-1] == '<' || stmt[eq-1] == '>' {
		return "", "", false
	}
	lhs := strings.TrimSpace(stmt[:eq])
	for _, kw := range []string{"let ", "const ", "var "} {
		if strings.HasPrefix(strings.ToLower(lhs), kw) {
			lhs = strings.TrimSpace(lhs[len(kw):])
			break
		}
	}
	if !isCalcIdent(lhs) {
		return "", "", false
	}
	rhs = strings.TrimSpace(stmt[eq+1:])
	if rhs == "" || rhs == "?" || rhs == "？" {
		return "", "", false
	}
	return lhs, rhs, true
}

func isCalcIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !unicode.IsLetter(r) && r != '_' {
				return false
			}
		} else if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

func substituteCalcVars(expr string, vars map[string]string) string {
	if len(vars) == 0 {
		return expr
	}
	var out strings.Builder
	rs := []rune(expr)
	for i := 0; i < len(rs); {
		if unicode.IsLetter(rs[i]) || rs[i] == '_' {
			j := i + 1
			for j < len(rs) && (unicode.IsLetter(rs[j]) || unicode.IsDigit(rs[j]) || rs[j] == '_') {
				j++
			}
			tok := string(rs[i:j])
			if val, ok := vars[tok]; ok {
				out.WriteString(val)
			} else {
				out.WriteString(tok)
			}
			i = j
			continue
		}
		out.WriteRune(rs[i])
		i++
	}
	return out.String()
}

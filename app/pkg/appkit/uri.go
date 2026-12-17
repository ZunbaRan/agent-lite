// Package appkit provides Agent Lite's Spring Boot-style unified application
// container contract, semantic URI router, isolated StateBag, namespaced pbhost
// storage facade, and 5-stage ActionBus pipeline with zero UI/*Shell dependencies.
package appkit

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Global semantic URI schemes:
//   App:     app://<app_id>
//   Surface: surface:<app_id>:<view_id>[?k=v]
//   Control: surface:control:<app_id>:<control_id>[?record=<id>]
//   Action:  action://<app_id>/<action_name>

// AppURI constructs canonical "app://<app_id>".
func AppURI(appID string) string {
	return "app://" + strings.TrimSpace(appID)
}

// ParseAppURI parses "app://<app_id>".
func ParseAppURI(raw string) (appID string, ok bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "app://") {
		return "", false
	}
	id := strings.Trim(strings.TrimPrefix(s, "app://"), "/")
	if id == "" || strings.ContainsAny(id, " /?:\t\n") {
		return "", false
	}
	return id, true
}

// SurfaceURI constructs canonical "surface:<app_id>:<view_id>[?k=v]".
func SurfaceURI(appID, viewID string, params map[string]string) string {
	base := fmt.Sprintf("surface:%s:%s", strings.TrimSpace(appID), strings.TrimSpace(viewID))
	return appendSortedQuery(base, params)
}

// ParseSurfaceURI parses "surface:<app_id>:<view_id>[?k=v]" (excluding control URIs).
func ParseSurfaceURI(raw string) (appID, viewID string, params map[string]string, ok bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "surface:") || strings.HasPrefix(s, "surface:control:") {
		return "", "", nil, false
	}
	body, query, _ := strings.Cut(strings.TrimPrefix(s, "surface:"), "?")
	a, v, hasColon := strings.Cut(body, ":")
	a = strings.TrimSpace(a)
	v = strings.TrimSpace(v)
	if !hasColon || a == "" || v == "" || a == "control" {
		return "", "", nil, false
	}
	return a, v, parseQueryMap(query), true
}

// ControlURI constructs canonical "surface:control:<app_id>:<control_id>[?k=v]".
func ControlURI(appID, controlID string, params map[string]string) string {
	base := fmt.Sprintf("surface:control:%s:%s", strings.TrimSpace(appID), strings.TrimSpace(controlID))
	return appendSortedQuery(base, params)
}

// ControlRecordURI constructs "surface:control:<app_id>:<control_id>?record=<record_id>".
func ControlRecordURI(appID, controlID, recordID string) string {
	if strings.TrimSpace(recordID) == "" {
		return ControlURI(appID, controlID, nil)
	}
	return ControlURI(appID, controlID, map[string]string{"record": strings.TrimSpace(recordID)})
}

// ParseControlURI parses canonical "surface:control:<app_id>:<control_id>[?k=v]".
func ParseControlURI(raw string) (appID, controlID string, params map[string]string, ok bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "surface:control:") {
		return "", "", nil, false
	}
	body, query, _ := strings.Cut(strings.TrimPrefix(s, "surface:control:"), "?")
	a, c, hasColon := strings.Cut(body, ":")
	a = strings.TrimSpace(a)
	c = strings.TrimSpace(c)
	if !hasColon || a == "" || c == "" {
		return "", "", nil, false
	}
	return a, c, parseQueryMap(query), true
}

// NormalizeControlURI resolves canonical "surface:control:<app>:<id>[?k=v]" as well as
// ergonomic CLI/MCP forms such as "control:<app>:<id>[?k=v]" or "<app>:<id>[?k=v]".
func NormalizeControlURI(raw string) (uri string, appID string, controlID string, params map[string]string, ok bool) {
	s := strings.TrimSpace(raw)
	if a, c, p, valid := ParseControlURI(s); valid {
		return ControlURI(a, c, p), a, c, p, true
	}
	s = strings.TrimPrefix(s, "surface:")
	s = strings.TrimPrefix(s, "control:")
	body, query, _ := strings.Cut(s, "?")
	a, c, hasColon := strings.Cut(body, ":")
	a = strings.TrimSpace(a)
	c = strings.TrimSpace(c)
	if !hasColon || a == "" || c == "" || strings.Contains(c, ":") {
		return "", "", "", nil, false
	}
	p := parseQueryMap(query)
	return ControlURI(a, c, p), a, c, p, true
}

// ActionURI constructs canonical "action://<app_id>/<action_name>".
func ActionURI(appID, actionName string) string {
	return fmt.Sprintf("action://%s/%s", strings.TrimSpace(appID), strings.TrimSpace(actionName))
}

// ParseActionURI parses canonical "action://<app_id>/<action_name>".
func ParseActionURI(raw string) (appID, actionName string, ok bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "action://") {
		return "", "", false
	}
	rest := strings.TrimPrefix(s, "action://")
	a, act, hasSlash := strings.Cut(rest, "/")
	a = strings.TrimSpace(a)
	act = strings.Trim(strings.TrimSpace(act), "/")
	if !hasSlash || a == "" || act == "" || strings.Contains(act, "/") {
		return "", "", false
	}
	return a, act, true
}

// ResolveActionURI resolves either canonical "action://<app>/<name>", "<app>/<name>",
// "<app>:<name>", or bare "<name>" (when defaultAppID != "").
func ResolveActionURI(defaultAppID, raw string) (appID, actionName, canonical string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", false
	}
	if a, act, valid := ParseActionURI(s); valid {
		return a, act, ActionURI(a, act), true
	}
	if a, act, hasSlash := strings.Cut(s, "/"); hasSlash && !strings.Contains(a, ":") {
		a = strings.TrimSpace(a)
		act = strings.TrimSpace(act)
		if a != "" && act != "" && !strings.Contains(act, "/") {
			return a, act, ActionURI(a, act), true
		}
	}
	if a, act, hasColon := strings.Cut(s, ":"); hasColon {
		a = strings.TrimSpace(a)
		act = strings.TrimSpace(act)
		if a != "" && act != "" && !strings.ContainsAny(act, ":/") {
			return a, act, ActionURI(a, act), true
		}
	}
	def := strings.TrimSpace(defaultAppID)
	if def != "" && !strings.ContainsAny(s, ":/ ") {
		return def, s, ActionURI(def, s), true
	}
	return "", "", "", false
}

func appendSortedQuery(base string, params map[string]string) string {
	if len(params) == 0 {
		return base
	}
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if strings.TrimSpace(k) != "" && v != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return base
	}
	sort.Strings(keys)
	vals := url.Values{}
	for _, k := range keys {
		vals.Set(k, params[k])
	}
	return base + "?" + vals.Encode()
}

func parseQueryMap(rawQuery string) map[string]string {
	rawQuery = strings.TrimSpace(rawQuery)
	if rawQuery == "" {
		return nil
	}
	parsed, err := url.ParseQuery(rawQuery)
	if err != nil || len(parsed) == 0 {
		return nil
	}
	out := make(map[string]string, len(parsed))
	for k, vals := range parsed {
		if len(vals) > 0 && k != "" {
			out[k] = vals[0]
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

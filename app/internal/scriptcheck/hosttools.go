package scriptcheck

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/sandbox"
)

// HostToolsConfig supplies the live app stores and optional web connectors used
// to build a read-only HostTools instance for a check script run.
type HostToolsConfig struct {
	Data            *apps.Data
	Memory          *memory.Store
	WorkspaceRoot   string
	MountedProjects []string
	ExtraRoots      []string
	WebFetch        func(ctx context.Context, rawURL string) (string, error)
	WebSearch       func(ctx context.Context, query string) (any, error)
	HTTPClient      *http.Client
}

// BuildHostTools constructs a strictly read-only HostTools binding from
// Agent Lite's personal-app Data and workspace Memory stores.
func BuildHostTools(cfg HostToolsConfig) HostTools {
	wsRoot := strings.TrimSpace(cfg.WorkspaceRoot)
	if wsRoot == "" && cfg.Memory != nil {
		wsRoot = cfg.Memory.Root()
	}

	var mountedRoots []string
	addRoot := func(r string) {
		r = strings.TrimSpace(r)
		if r != "" {
			mountedRoots = append(mountedRoots, r)
		}
	}
	for _, r := range cfg.ExtraRoots {
		addRoot(r)
	}
	if cfg.Memory != nil {
		addRoot(cfg.Memory.Root())
		for _, pid := range cfg.MountedProjects {
			slug := memory.SanitizeSlug(pid)
			if slug == "" {
				continue
			}
			addRoot(cfg.Memory.ProjectDir(slug))
			for _, ext := range cfg.Memory.ListExternalFolders(slug) {
				addRoot(ext.Path)
			}
		}
	}

	return HostTools{
		WorkspaceRoot: wsRoot,
		MountedRoots:  mountedRoots,
		WebFetch:      cfg.WebFetch,
		WebSearch:     cfg.WebSearch,
		HTTPClient:    cfg.HTTPClient,
		TodoList: func(context.Context) (any, error) {
			if cfg.Data == nil || cfg.Data.Todos == nil {
				return []map[string]any{}, nil
			}
			items := cfg.Data.Todos.List(apps.FilterAll)
			out := make([]map[string]any, 0, len(items))
			for _, td := range items {
				m := map[string]any{
					"id":        td.ID,
					"title":     td.Title,
					"done":      td.Done,
					"priority":  td.Priority,
					"projectId": td.ProjectID,
				}
				if td.Due != nil && !td.Due.IsZero() {
					m["due"] = td.Due.Format(time.RFC3339)
				} else {
					m["due"] = nil
				}
				out = append(out, m)
			}
			return out, nil
		},
		ReminderList: func(context.Context) (any, error) {
			if cfg.Data == nil || cfg.Data.Reminders == nil {
				return []map[string]any{}, nil
			}
			items := cfg.Data.Reminders.All()
			out := make([]map[string]any, 0, len(items))
			for _, rm := range items {
				out = append(out, map[string]any{
					"id":        rm.ID,
					"text":      rm.Text,
					"at":        rm.At.Format(time.RFC3339),
					"fired":     rm.Fired,
					"seen":      rm.Seen,
					"projectId": rm.ProjectID,
				})
			}
			return out, nil
		},
		CalendarList: func(context.Context) (any, error) {
			if cfg.Data == nil || cfg.Data.Calendar == nil {
				return []map[string]any{}, nil
			}
			items := cfg.Data.Calendar.List()
			out := make([]map[string]any, 0, len(items))
			for _, ev := range items {
				out = append(out, map[string]any{
					"id":        ev.ID,
					"title":     ev.Title,
					"startAt":   ev.StartAt.Format(time.RFC3339),
					"endAt":     ev.EndAt.Format(time.RFC3339),
					"allDay":    ev.AllDay,
					"category":  ev.Category,
					"location":  ev.Location,
					"projectId": ev.ProjectID,
				})
			}
			return out, nil
		},
		MemoryRead: func(_ context.Context, queryOrPath string) (any, error) {
			if cfg.Memory == nil {
				return "", nil
			}
			q := strings.TrimSpace(queryOrPath)
			switch strings.ToLower(q) {
			case "", "index", "index.md":
				txt, _, err := cfg.Memory.Read("index", "")
				return txt, err
			case "user", "user.md":
				txt, _, err := cfg.Memory.Read("user", "")
				return txt, err
			}
			if strings.HasPrefix(strings.ToLower(q), "wiki:") {
				slug := strings.TrimSpace(q[len("wiki:"):])
				if slug == "" {
					slug = "_index"
				}
				pg, err := cfg.Memory.PersonalWiki().ReadPage(slug)
				if err != nil {
					return "", err
				}
				return pg.Raw, nil
			}
			if scope, name, hasColon := strings.Cut(q, ":"); hasColon {
				sc := strings.ToLower(strings.TrimSpace(scope))
				switch sc {
				case "event", "project", "daily", "archive":
					txt, _, err := cfg.Memory.Read(sc, strings.TrimSpace(name))
					return txt, err
				}
			}
			// If queryOrPath resolves cleanly to a safe file inside memory.Root(), read it after sandbox validation.
			if resolved, err := sandbox.ValidateScriptReadPath(cfg.Memory.Root(), nil, q); err == nil {
				if raw, rerr := readBoundedFile(resolved, MaxReadBytes); rerr == nil {
					return raw, nil
				}
			}
			// Otherwise run read-only keyword search across workspace memory.
			hits := cfg.Memory.Search(q, 8)
			out := make([]map[string]any, 0, len(hits))
			for _, h := range hits {
				out = append(out, map[string]any{
					"tier":    h.Tier,
					"scope":   h.Scope,
					"name":    h.Name,
					"title":   h.Title,
					"snippet": h.Snippet,
				})
			}
			return out, nil
		},
	}
}

func readBoundedFile(path string, maxBytes int) (string, error) {
	raw, err := sandboxReadFile(path, maxBytes)
	if err != nil {
		return "", err
	}
	return raw, nil
}

// DeepSeekWebSearch performs a read-only web search against DeepSeek's
// /v1/tools/search endpoint for tools.web_search(query) inside check scripts.
func DeepSeekWebSearch(ctx context.Context, apiKey, baseURL string, client *http.Client, query string) (any, error) {
	key := strings.TrimSpace(apiKey)
	if key == "" {
		return nil, fmt.Errorf("DeepSeek API key is not configured for tools.web_search")
	}
	q := truncateRunes(strings.TrimSpace(query), 128)
	if q == "" {
		return nil, fmt.Errorf("tools.web_search: query is required")
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "https://api.deepseek.com"
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	payload, err := json.Marshal(map[string]any{
		"query": q,
		"count": 5,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/tools/search", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxWebFetchBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("tools.web_search HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Results []struct {
			Title    string `json:"title"`
			SiteName string `json:"site_name"`
			Date     string `json:"date"`
			URL      string `json:"url"`
			Summary  string `json:"summary"`
			Snippet  string `json:"snippet"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(parsed.Results))
	for _, r := range parsed.Results {
		snippet := strings.TrimSpace(r.Summary)
		if snippet == "" {
			snippet = strings.TrimSpace(r.Snippet)
		}
		out = append(out, map[string]any{
			"title":   strings.TrimSpace(r.Title),
			"url":     strings.TrimSpace(r.URL),
			"site":    strings.TrimSpace(r.SiteName),
			"date":    strings.TrimSpace(r.Date),
			"snippet": truncateRunes(snippet, 480),
		})
	}
	return out, nil
}

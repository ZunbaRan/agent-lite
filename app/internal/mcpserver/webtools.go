package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	defaultDeepSeekBaseURL = "https://api.deepseek.com"
	maxWebQueryRunes       = 128
	maxWebURLBytes         = 8192
	maxWebOutputRunes      = 14000
	defaultWebSearchCount  = 5
	maxWebSearchCount      = 20
)

// SetWebSearch configures the API key provider for DeepSeek's standalone
// /v1/tools/search and /v1/tools/fetch endpoints (zero pi-go changes required).
func (s *Server) SetWebSearch(apiKey func() string) {
	s.webAPIKey = apiKey
}

// SetWebSearchBaseURL overrides the DeepSeek API base URL (used in tests).
func (s *Server) SetWebSearchBaseURL(baseURL string) {
	s.webBaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
}

var webSearchSchema = json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"url":{"type":"string"},"count":{"type":"integer"},"need_content":{"type":"boolean"}}}`)

type webSearchIn struct {
	Query       string `json:"query,omitempty"`
	URL         string `json:"url,omitempty"`
	Count       int    `json:"count,omitempty"`
	OriQuestion string `json:"ori_question,omitempty"`
	NeedContent bool   `json:"need_content,omitempty"`
}

type dsSearchRequest struct {
	Query       string `json:"query"`
	Count       int    `json:"count,omitempty"`
	OriQuestion string `json:"ori_question,omitempty"`
	NeedContent bool   `json:"need_content,omitempty"`
}

type dsSearchResult struct {
	Title       string  `json:"title"`
	SiteName    string  `json:"site_name"`
	Authority   int     `json:"authority"`
	RerankScore float64 `json:"rerank_score"`
	Date        string  `json:"date"`
	URL         string  `json:"url"`
	Summary     string  `json:"summary"`
	Snippet     string  `json:"snippet"`
	Content     string  `json:"content"`
}

type dsSearchResponse struct {
	Results []dsSearchResult `json:"results"`
}

type dsFetchRequest struct {
	URL string `json:"url"`
}

type dsFetchResponse struct {
	Title   string `json:"title"`
	Content string `json:"content"`
}

func (s *Server) addWebTools() {
	desc := "Search the live web (pass query) or fetch a webpage as clean Markdown (pass url) via DeepSeek Search/Fetch API."
	addRawOn(s, "web_search", desc, webSearchSchema, func(ctx context.Context, raw json.RawMessage) (*Result, error) {
		var in webSearchIn
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &in); err != nil {
				res, _, _ := fail("invalid web_search arguments: %v", err)
				return res, nil
			}
		}
		q := strings.TrimSpace(in.Query)
		u := strings.TrimSpace(in.URL)
		if q == "" && u == "" {
			res, _, _ := fail("provide either query (to search the web) or url (to fetch a webpage)")
			return res, nil
		}
		key := s.resolveWebAPIKey()
		if key == "" {
			res, _, _ := fail("DeepSeek API key is not configured. Add your key in Settings (~/.agent_lite/setting.json) to enable web search.")
			return res, nil
		}
		if u != "" && q == "" {
			res, _, _ := s.runWebFetch(ctx, key, u)
			return res, nil
		}
		res, _, _ := s.runWebSearch(ctx, key, in, q)
		return res, nil
	}, s.srv, s.coreSrv, s.workerSrv)
}

func (s *Server) resolveWebAPIKey() string {
	if s.webAPIKey != nil {
		if k := strings.TrimSpace(s.webAPIKey()); k != "" {
			return k
		}
	}
	return strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
}

func (s *Server) webEndpoint(path string) string {
	base := s.webBaseURL
	if base == "" {
		base = defaultDeepSeekBaseURL
	}
	return base + path
}

func (s *Server) webHTTPClient() *http.Client {
	if s.webClient != nil {
		return s.webClient
	}
	return &http.Client{Timeout: 25 * time.Second}
}

func (s *Server) runWebSearch(ctx context.Context, apiKey string, in webSearchIn, query string) (*Result, any, error) {
	query = truncateRunes(query, maxWebQueryRunes)
	count := in.Count
	if count <= 0 {
		count = defaultWebSearchCount
	}
	if count > maxWebSearchCount {
		count = maxWebSearchCount
	}
	reqBody := dsSearchRequest{
		Query:       query,
		Count:       count,
		OriQuestion: truncateRunes(strings.TrimSpace(in.OriQuestion), maxWebQueryRunes),
		NeedContent: in.NeedContent,
	}
	rawResp, err := s.postDeepSeekTool(ctx, apiKey, "/v1/tools/search", reqBody)
	if err != nil {
		return fail("web search failed: %v", err)
	}
	var parsed dsSearchResponse
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return fail("could not decode web search response: %v", err)
	}
	if len(parsed.Results) == 0 {
		return textResult(fmt.Sprintf("No web results found for %q.", query), map[string]any{
			"mode":    "search",
			"query":   query,
			"count":   0,
			"results": []any{},
		})
	}

	perItemLimit := 1100
	if in.NeedContent {
		perItemLimit = 2400
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Web search results for %q (%d):\n", query, len(parsed.Results))
	compact := make([]map[string]any, 0, len(parsed.Results))
	for i, r := range parsed.Results {
		title := strings.TrimSpace(r.Title)
		if title == "" {
			title = r.URL
		}
		fmt.Fprintf(&sb, "\n[%d] %s\n", i+1, title)
		meta := make([]string, 0, 3)
		if r.URL != "" {
			meta = append(meta, r.URL)
		}
		if r.SiteName != "" {
			meta = append(meta, r.SiteName)
		}
		if d := shortISODate(r.Date); d != "" {
			meta = append(meta, d)
		}
		if len(meta) > 0 {
			sb.WriteString(strings.Join(meta, " | "))
			sb.WriteByte('\n')
		}
		body := ""
		if in.NeedContent && strings.TrimSpace(r.Content) != "" {
			body = strings.TrimSpace(r.Content)
		} else if strings.TrimSpace(r.Summary) != "" {
			body = strings.TrimSpace(r.Summary)
		} else if strings.TrimSpace(r.Snippet) != "" {
			body = strings.TrimSpace(r.Snippet)
		}
		if body != "" {
			body = truncateRunesWithEllipsis(body, perItemLimit)
			sb.WriteString(body)
			sb.WriteByte('\n')
		}
		compact = append(compact, map[string]any{
			"title": title,
			"url":   r.URL,
			"site":  r.SiteName,
			"date":  shortISODate(r.Date),
		})
	}
	out := truncateRunesWithEllipsis(strings.TrimSpace(sb.String()), maxWebOutputRunes)
	return textResult(out, map[string]any{
		"mode":    "search",
		"query":   query,
		"count":   len(parsed.Results),
		"results": compact,
	})
}

func (s *Server) runWebFetch(ctx context.Context, apiKey, rawURL string) (*Result, any, error) {
	if len(rawURL) > maxWebURLBytes {
		return fail("url exceeds maximum length of %d bytes", maxWebURLBytes)
	}
	parsedURL, err := url.Parse(rawURL)
	if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || parsedURL.Host == "" {
		return fail("url must be a valid http:// or https:// URL; got %q", rawURL)
	}
	if parsedURL.User != nil {
		return fail("url must not contain embedded credentials")
	}

	rawResp, err := s.postDeepSeekTool(ctx, apiKey, "/v1/tools/fetch", dsFetchRequest{URL: rawURL})
	if err != nil {
		return fail("web fetch failed: %v", err)
	}
	var parsed dsFetchResponse
	if err := json.Unmarshal(rawResp, &parsed); err != nil {
		return fail("could not decode web fetch response: %v", err)
	}
	title := strings.TrimSpace(parsed.Title)
	content := strings.TrimSpace(parsed.Content)
	if title == "" && content == "" {
		return fail("fetched page %q returned empty content", rawURL)
	}
	var sb strings.Builder
	if title != "" {
		fmt.Fprintf(&sb, "# %s\n", title)
	}
	fmt.Fprintf(&sb, "URL: %s\n\n", rawURL)
	sb.WriteString(content)
	out := truncateRunesWithEllipsis(strings.TrimSpace(sb.String()), maxWebOutputRunes)
	return textResult(out, map[string]any{
		"mode":  "fetch",
		"url":   rawURL,
		"title": title,
	})
}

func (s *Server) postDeepSeekTool(ctx context.Context, apiKey, path string, payload any) ([]byte, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.webEndpoint(path), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.webHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// Cap response read to 2 MiB to prevent unbounded memory use.
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := extractAPIError(respBytes)
		if msg == "" {
			msg = http.StatusText(resp.StatusCode)
		}
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
	}
	return respBytes, nil
}

func extractAPIError(body []byte) string {
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
	}
	if err := json.Unmarshal(body, &env); err == nil {
		for _, s := range []string{env.Error.Message, env.Message, env.Detail} {
			if t := strings.TrimSpace(s); t != "" {
				return truncateRunesWithEllipsis(t, 240)
			}
		}
	}
	t := strings.TrimSpace(string(body))
	return truncateRunesWithEllipsis(t, 240)
}

func shortISODate(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 10 && raw[4] == '-' && raw[7] == '-' {
		return raw[:10]
	}
	return raw
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func truncateRunesWithEllipsis(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…(truncated)"
}

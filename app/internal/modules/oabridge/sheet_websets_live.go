package oabridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"agentlite/internal/modules/oabridge/sheetscore"
)

// WebSearchFunc executes an optional live web search for Studio Sheets AI research columns
// and returns compact text snippets plus the top authoritative URL (if any).
type WebSearchFunc func(ctx context.Context, query string, count int) (snippets string, topURL string, err error)

// SetWebSearchFunc registers an optional live web search helper (for example
// mcpserver.Server.SearchWebSnippets) used by Studio Sheets Websets AI columns.
func (s *Server) SetWebSearchFunc(fn WebSearchFunc) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.webSearch = fn
	s.mu.Unlock()
}

type sheetAIEvalPayload struct {
	Value  string `json:"value"`
	Status string `json:"status"`
	Source string `json:"source"`
	Note   string `json:"note"`
}

// makeSheetAIEvaluator bridges Studio Sheets AI Research Columns ("Websets") to the
// host ModelBroker (real configured LLM) plus optional live web search snippets.
// When no ModelBroker is attached, it returns a clean error instead of fabricating values.
func (s *Server) makeSheetAIEvaluator(artID string) sheetscore.AICellEvaluator {
	return func(ctx context.Context, in sheetscore.AICellEvalInput) (sheetscore.AICellEvalResult, error) {
		s.mu.RLock()
		broker := s.broker
		webSearch := s.webSearch
		s.mu.RUnlock()

		if broker == nil {
			return sheetscore.AICellEvalResult{}, errors.New("未配置可用模型，请先在设置中配置模型")
		}

		entity := strings.TrimSpace(in.Entity)
		if entity == "" && len(in.RowCells) > 0 {
			entity = strings.TrimSpace(in.RowCells[0])
		}
		upperEntity := strings.ToUpper(entity)
		if entity == "" || upperEntity == "N/A" || upperEntity == "TBD" || entity == "?" || entity == "-" {
			return sheetscore.AICellEvalResult{
				Status: sheetscore.AICellNotFound,
				Source: "row-context",
				Note:   "缺少有效主体信息，查无此项",
			}, nil
		}

		var webSnippets, topURL string
		if webSearch != nil {
			q := buildSheetResearchQuery(entity, in.Header, in.Prompt)
			if q != "" {
				sctx, scancel := context.WithTimeout(ctx, 10*time.Second)
				snippets, url, err := webSearch(sctx, q, 3)
				scancel()
				if err == nil && strings.TrimSpace(snippets) != "" {
					webSnippets = truncateSheetResearchText(snippets, 1800)
					topURL = strings.TrimSpace(url)
				}
			}
		}

		rowJSON, _ := json.Marshal(in.RowValues)
		var userMsg strings.Builder
		fmt.Fprintf(&userMsg, "Entity: %s\n", entity)
		if strings.TrimSpace(in.Header) != "" {
			fmt.Fprintf(&userMsg, "Target Column: %s (%s)\n", strings.TrimSpace(in.Header), in.ColLetter)
		}
		fmt.Fprintf(&userMsg, "Research Instruction: %s\n", strings.TrimSpace(in.Prompt))
		fmt.Fprintf(&userMsg, "Row Context: %s\n", string(rowJSON))
		if webSnippets != "" {
			fmt.Fprintf(&userMsg, "\nLive Web Search Results:\n%s\n", webSnippets)
		}

		sysPrompt := `You are a factual spreadsheet research assistant filling a single cell in a table.
Return ONLY a strict JSON object with keys:
- "value": concise cell value (string; keep short and directly pasteable into a spreadsheet cell; empty string if not_found)
- "status": "found" or "not_found"
- "source": exact URL from the web results when available, otherwise concise provenance (e.g. "row-context" or "model-knowledge")
- "note": one short verification note in the same language as the research instruction

Never fabricate or guess unverified numbers, prices, dates, or URLs. If the answer cannot be verified from the row context, web results, or reliable knowledge, set status to "not_found" and value to "".`

		evalCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()

		caller := Caller{
			ModuleID:        BuiltinModuleID,
			InstanceID:      artID,
			CallerKind:      "sheets_websets",
			AllowedTiers:    []Tier{TierFast, TierDefault, TierQuality},
			MaxOutputTokens: 320,
		}
		resp, err := broker.Complete(evalCtx, caller, ChatRequest{
			Tier:            TierFast,
			System:          sysPrompt,
			Messages:        []Message{{Role: "user", Content: userMsg.String()}},
			MaxOutputTokens: 320,
			ResponseFormat:  &ResponseFormat{Type: "json_object"},
		})
		if err != nil {
			return sheetscore.AICellEvalResult{}, fmt.Errorf("AI research model call failed: %w", err)
		}

		parsed, parseErr := parseSheetAIEvalJSON(resp.Text)
		if parseErr != nil {
			return sheetscore.AICellEvalResult{}, parseErr
		}
		status := strings.ToLower(strings.TrimSpace(parsed.Status))
		val := strings.TrimSpace(parsed.Value)
		src := strings.TrimSpace(parsed.Source)
		note := strings.TrimSpace(parsed.Note)

		switch status {
		case sheetscore.AICellNotFound:
			if src == "" {
				if topURL != "" {
					src = topURL
				} else {
					src = "llm:unverified"
				}
			}
			if note == "" {
				note = "未检索到可核实数据"
			}
			return sheetscore.AICellEvalResult{
				Value:  "",
				Status: sheetscore.AICellNotFound,
				Source: src,
				Note:   note,
			}, nil

		case sheetscore.AICellFound:
			if val == "" {
				return sheetscore.AICellEvalResult{}, errors.New("AI 响应声明 found 但 value 为空")
			}
			if isUnverifiedSheetValue(val) {
				if src == "" {
					if topURL != "" {
						src = topURL
					} else {
						src = "llm:unverified"
					}
				}
				if note == "" {
					note = "未检索到可核实数据"
				}
				return sheetscore.AICellEvalResult{
					Value:  "",
					Status: sheetscore.AICellNotFound,
					Source: src,
					Note:   note,
				}, nil
			}
			if src == "" {
				if topURL != "" {
					src = topURL
				} else if resp.Model != "" {
					src = "llm:" + resp.Model
				} else {
					src = "llm:modelbroker"
				}
			}
			if note == "" {
				if topURL != "" {
					note = "已联网检索并核实"
				} else {
					note = "已由模型分析填充"
				}
			}
			return sheetscore.AICellEvalResult{
				Value:  val,
				Status: sheetscore.AICellFound,
				Source: src,
				Note:   note,
			}, nil

		default:
			return sheetscore.AICellEvalResult{}, fmt.Errorf("AI 响应包含无效状态 %q（期望 found 或 not_found）", parsed.Status)
		}
	}
}

func buildSheetResearchQuery(entity, header, prompt string) string {
	parts := make([]string, 0, 3)
	if e := strings.TrimSpace(entity); e != "" {
		parts = append(parts, e)
	}
	if h := strings.TrimSpace(header); h != "" && !strings.Contains(prompt, h) {
		parts = append(parts, h)
	}
	if p := strings.TrimSpace(prompt); p != "" {
		parts = append(parts, p)
	}
	return truncateSheetResearchText(strings.Join(parts, " "), 110)
}

func truncateSheetResearchText(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes]))
}

func parseSheetAIEvalJSON(raw string) (sheetAIEvalPayload, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		return sheetAIEvalPayload{}, errors.New("AI 返回空响应，无法解析 JSON")
	}
	if strings.HasPrefix(clean, "```") && strings.HasSuffix(clean, "```") {
		nl := strings.IndexByte(clean, '\n')
		end := strings.LastIndex(clean, "```")
		if nl < 0 || end <= nl {
			return sheetAIEvalPayload{}, errors.New("AI 返回的 JSON 代码块不完整")
		}
		clean = strings.TrimSpace(clean[nl+1 : end])
	}
	if !strings.HasPrefix(clean, "{") || !strings.HasSuffix(clean, "}") {
		return sheetAIEvalPayload{}, errors.New("AI 响应不是有效的 JSON 对象")
	}

	var rawFields map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader([]byte(clean)))
	if err := dec.Decode(&rawFields); err != nil || rawFields == nil {
		return sheetAIEvalPayload{}, errors.New("AI 响应 JSON 格式损坏或被截断")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return sheetAIEvalPayload{}, errors.New("AI 响应包含多余的非 JSON 尾随内容")
	}

	var out sheetAIEvalPayload
	if err := json.Unmarshal([]byte(clean), &out); err != nil {
		return sheetAIEvalPayload{}, fmt.Errorf("AI 响应字段类型无效: %w", err)
	}
	status := strings.ToLower(strings.TrimSpace(out.Status))
	if status != sheetscore.AICellFound && status != sheetscore.AICellNotFound {
		return sheetAIEvalPayload{}, fmt.Errorf("AI 响应缺少有效的 status 字段（收到 %q）", out.Status)
	}
	out.Status = status
	return out, nil
}

func isUnverifiedSheetValue(v string) bool {
	if v == "" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "n/a", "na", "none", "null", "unknown", "tbd", "-", "—", "?", "未知", "无", "暂无", "查无此项", "无法确认":
		return true
	default:
		return false
	}
}

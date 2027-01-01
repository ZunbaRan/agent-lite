package loop

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"agentlite/internal/modules"
)

const factExtractorVersion = 1

var (
	contractDocHintRE  = regexp.MustCompile(`(?i)(合同|协议|条款|采购|服务协议|保密|contract|agreement|msa|nda)`)
	liabilityCapRE     = regexp.MustCompile(`(?i)(责任上限|赔偿上限|最高赔偿|累计赔偿|责任限制|不超过合同总额|liability\s+cap|limitation\s+of\s+liability|aggregate\s+liability)`)
	renewalClauseRE    = regexp.MustCompile(`(?i)(自动续约|自动续期|自动顺延|书面通知终止|到期前\s*[0-9]+\s*(?:天|日)|auto[- ]?renew)`)
	isoDateRE          = regexp.MustCompile(`(20[2-3][0-9])[-/年](0?[1-9]|1[0-2])[-/月](0?[1-9]|[12][0-9]|3[01])日?`)
	noticeDaysRE       = regexp.MustCompile(`(?:提前|到期前)\s*([0-9]{1,3})\s*(?:天|日|个自然日|个工作日)`)
	commitmentLineRE   = regexp.MustCompile(`(?i)(承诺|待办|跟进|需在|约定|action\s*item|follow[- ]?up|todo)[:： ]+(.+)`)
	debtMarkerLineRE   = regexp.MustCompile(`(?i)\b(TODO|FIXME|HACK|XXX)\b[:： ]*(.*)`)
)

// RefreshFactRegister runs Phase 0.5 incremental schema-bound fact extraction
// over new or changed files in snap, preserving human confirmations when span
// hashes match and enforcing 3-state absence proof (present | absent | unknown).
func (s *Store) RefreshFactRegister(ctx context.Context, l Loop, snap WorkspaceSnapshot, llm LLMFunc) (tokens int, err error) {
	_ = ctx
	_ = llm
	now := snap.ScannedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}

	needLiability := l.Domain == "legal" || containsMetricFact(s, l.ID, "liability_cap_clause")
	needRenewal := l.Domain == "legal" || containsMetricFact(s, l.ID, "renewal_notice_clause")
	needCommitment := l.Domain == "sales" || containsMetricFact(s, l.ID, "client_commitment")
	needDebt := l.Domain == "code" || containsMetricFact(s, l.ID, "debt_marker")

	if !needLiability && !needRenewal && !needCommitment && !needDebt {
		return 0, nil
	}

	var extracted []Fact
	for _, f := range snap.Files {
		isContract := contractDocHintRE.MatchString(f.RelPath) || (f.Readable && contractDocHintRE.MatchString(firstChars(f.Content, 400)))

		if (needLiability || needRenewal) && isContract {
			if !f.Readable {
				if needLiability {
					extracted = append(extracted, Fact{
						ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
						ExtractorID: "contract_liability_cap", ExtractorVersion: factExtractorVersion,
						FactType: "liability_cap_clause", Presence: FactUnknown,
						Verification: VerifyAuto, UpdatedAt: now,
					})
				}
				continue
			}
			if needLiability {
				capLine := findMatchingLine(f.Lines, liabilityCapRE)
				if capLine != "" {
					extracted = append(extracted, Fact{
						ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
						ExtractorID: "contract_liability_cap", ExtractorVersion: factExtractorVersion,
						FactType: "liability_cap_clause", Presence: FactPresent,
						Fields: map[string]string{"clause_quote": capLine},
						EvidenceExcerpt: capLine, SpanHash: HashString(capLine),
						Verification: VerifyAuto, UpdatedAt: now,
					})
				} else {
					// Entire readable contract was scanned and contains no liability cap clause -> provably absent.
					anchor := firstNonEmptyLine(f.Lines)
					extracted = append(extracted, Fact{
						ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
						ExtractorID: "contract_liability_cap", ExtractorVersion: factExtractorVersion,
						FactType: "liability_cap_clause", Presence: FactAbsent,
						Fields: map[string]string{"scanned_lines": itoa(len(f.Lines))},
						EvidenceExcerpt: anchor, SpanHash: HashString("absent:" + f.RelPath),
						Verification: VerifyAuto, UpdatedAt: now,
					})
				}
			}
			if needRenewal {
				renLine := findMatchingLine(f.Lines, renewalClauseRE)
				if renLine != "" {
					fields := map[string]string{"clause_quote": renLine}
					if dm := isoDateRE.FindStringSubmatch(renLine); len(dm) == 4 {
						fields["expiry_date"] = fmt.Sprintf("%s-%02s-%02s", dm[1], pad2(dm[2]), pad2(dm[3]))
					} else if dm := isoDateRE.FindStringSubmatch(f.Content); len(dm) == 4 {
						fields["expiry_date"] = fmt.Sprintf("%s-%02s-%02s", dm[1], pad2(dm[2]), pad2(dm[3]))
					}
					if nm := noticeDaysRE.FindStringSubmatch(renLine); len(nm) == 2 {
						fields["notice_days"] = nm[1]
					}
					extracted = append(extracted, Fact{
						ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
						ExtractorID: "contract_renewal_window", ExtractorVersion: factExtractorVersion,
						FactType: "renewal_notice_clause", Presence: FactPresent,
						Fields: fields, EvidenceExcerpt: renLine, SpanHash: HashString(renLine),
						Verification: VerifyAuto, UpdatedAt: now,
					})
				}
			}
		}

		if needCommitment && f.Readable && (f.Ext == ".md" || f.Ext == ".txt") {
			for _, line := range f.Lines {
				clean := strings.TrimSpace(line)
				if strings.HasPrefix(clean, "- [x]") || strings.HasPrefix(clean, "* [x]") {
					continue
				}
				var itemText string
				if strings.HasPrefix(clean, "- [ ]") {
					itemText = strings.TrimSpace(strings.TrimPrefix(clean, "- [ ]"))
				} else if m := commitmentLineRE.FindStringSubmatch(clean); len(m) == 3 {
					itemText = strings.TrimSpace(m[2])
				}
				if itemText == "" {
					continue
				}
				status := "open"
				if containsAny(strings.ToLower(clean), "已完成", "已兑现", "已发送", "done", "completed") {
					status = "done"
				}
				fields := map[string]string{
					"commitment": itemText,
					"status":     status,
				}
				if dm := isoDateRE.FindStringSubmatch(clean); len(dm) == 4 {
					fields["due_date"] = fmt.Sprintf("%s-%02s-%02s", dm[1], pad2(dm[2]), pad2(dm[3]))
				}
				extracted = append(extracted, Fact{
					ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
					ExtractorID: "meeting_commitments", ExtractorVersion: factExtractorVersion,
					FactType: "client_commitment", Presence: FactPresent,
					Fields: fields, EvidenceExcerpt: clean, SpanHash: HashString(clean),
					Verification: VerifyAuto, UpdatedAt: now,
				})
			}
		}

		if needDebt && f.Readable && (f.Ext == ".go" || f.Ext == ".ts" || f.Ext == ".tsx" || f.Ext == ".js" || f.Ext == ".md") {
			for idx, line := range f.Lines {
				if m := debtMarkerLineRE.FindStringSubmatch(line); len(m) >= 2 {
					clean := strings.TrimSpace(line)
					extracted = append(extracted, Fact{
						ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
						ExtractorID: "code_debt_scanner", ExtractorVersion: factExtractorVersion,
						FactType: "debt_marker", Presence: FactPresent,
						Fields: map[string]string{"kind": strings.ToUpper(m[1]), "line": itoa(idx + 1)},
						EvidenceExcerpt: clean, SpanHash: HashString(fmt.Sprintf("%s:%d:%s", f.RelPath, idx+1, clean)),
						Verification: VerifyAuto, UpdatedAt: now,
					})
				}
			}
		}
	}

	err = s.write(func(tx *sql.Tx) error {
		for _, fc := range extracted {
			if fc.ID == "" {
				fc.ID = "fact_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
			}
			fieldsRaw, _ := json.Marshal(fc.Fields)
			// Preserve prior human confirmation/rejection when the quoted span hash is unchanged!
			var prevVerify string
			_ = tx.QueryRow(`SELECT verification FROM facts WHERE project_id=? AND doc_path=? AND extractor_id=? AND fact_type=? AND span_hash=?`,
				fc.ProjectID, fc.DocPath, fc.ExtractorID, fc.FactType, fc.SpanHash).Scan(&prevVerify)
			if prevVerify == VerifyConfirmed || prevVerify == VerifyRejected || prevVerify == VerifyCorrected {
				fc.Verification = prevVerify
			}
			_, e := tx.Exec(`INSERT INTO facts(
				id,project_id,doc_path,content_hash,extractor_id,extractor_version,
				fact_type,presence,fields_json,evidence_excerpt,span_hash,verification,updated_at
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(project_id,doc_path,extractor_id,fact_type,span_hash) DO UPDATE SET
				content_hash=excluded.content_hash,
				presence=excluded.presence,
				fields_json=CASE WHEN facts.verification='corrected' THEN facts.fields_json ELSE excluded.fields_json END,
				evidence_excerpt=excluded.evidence_excerpt,
				updated_at=excluded.updated_at`,
				fc.ID, fc.ProjectID, fc.DocPath, fc.ContentHash, fc.ExtractorID, fc.ExtractorVersion,
				fc.FactType, fc.Presence, string(fieldsRaw), fc.EvidenceExcerpt, fc.SpanHash, fc.Verification, now.Unix(),
			)
			if e != nil {
				return e
			}
		}
		return nil
	})
	return tokens, err
}

func containsMetricFact(s *Store, loopID, factType string) bool {
	specs, err := s.ListMetricSpecs(loopID)
	if err != nil {
		return false
	}
	for _, sp := range specs {
		if sp.Def.FactType == factType {
			return true
		}
	}
	return false
}

// EvaluateMetrics computes deterministic MetricResults for every MetricSpec of loopID.
func (s *Store) EvaluateMetrics(l Loop, specs []MetricSpec, snap WorkspaceSnapshot, runID string) ([]MetricResult, error) {
	now := snap.ScannedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	allFacts, _ := s.listScopedFacts(l)

	var results []MetricResult
	for _, sp := range specs {
		res := evaluateSingleMetric(sp, snap, allFacts, runID, now)
		if prev := sp.LatestRes; prev != nil && prev.SpecVersion == sp.Version && prev.State == "ok" && res.State == "ok" {
			res.Delta = res.Value - prev.Value
			res.HasDelta = math.Abs(res.Delta) > 1e-9
			if res.HasDelta {
				res.FormattedDelta = formatMetricDelta(res.Delta, sp.Def.Unit)
			}
		}
		results = append(results, res)
	}
	return results, nil
}

func (s *Store) listScopedFacts(l Loop) ([]Fact, error) {
	all, err := s.ListFacts("", "")
	if err != nil {
		return nil, err
	}
	var out []Fact
	for _, f := range all {
		if l.CoversProject(f.ProjectID) {
			out = append(out, f)
		}
	}
	return out, nil
}

func evaluateSingleMetric(sp MetricSpec, snap WorkspaceSnapshot, facts []Fact, runID string, now time.Time) MetricResult {
	def := sp.Def
	res := MetricResult{
		ID:           "mr_" + strings.ReplaceAll(uuid.NewString()[:12], "-", ""),
		SpecID:       sp.ID,
		LoopID:       sp.LoopID,
		RunID:        runID,
		SpecVersion:  sp.Version,
		State:        "ok",
		SnapshotHash: snap.SnapshotHash,
		AsOf:         now,
	}

	switch def.Op {
	case "conflict_pairs":
		res.Value = float64(len(snap.Conflicts))
		for _, cp := range snap.Conflicts {
			if len(res.SampleHits) < 4 {
				res.SampleHits = append(res.SampleHits, fmt.Sprintf("%s: %s (%s) vs %s (%s)",
					cp.Key, cp.Left.RawVal, cp.Left.RelPath, cp.Right.RawVal, cp.Right.RelPath))
			}
		}

	case "stale_files":
		thresholdDays := 30.0
		for _, flt := range def.Filters {
			if flt.Field == "age_days" && flt.Num > 0 {
				thresholdDays = flt.Num
			}
		}
		hits := 0
		for _, f := range snap.Files {
			if !f.Readable || f.Ext != ".md" {
				continue
			}
			ageDays := now.Sub(f.ModTime).Hours() / 24.0
			if ageDays > thresholdDays {
				hits++
				if len(res.SampleHits) < 4 {
					res.SampleHits = append(res.SampleHits, fmt.Sprintf("%s/%s (%.0f天未更新)", f.ProjectTitle, f.RelPath, ageDays))
				}
			}
		}
		res.Value = float64(hits)

	case "missing_fact":
		// Counts documents with FactAbsent (excluding rejected), tracking auto vs confirmed & unknown coverage.
		seenDocs := map[string]bool{}
		for _, fc := range facts {
			if fc.FactType != def.FactType || fc.Verification == VerifyRejected {
				continue
			}
			docKey := fc.ProjectID + "::" + fc.DocPath
			if !seenDocs[docKey] {
				seenDocs[docKey] = true
				res.ReadableTotal++
			}
			switch fc.Presence {
			case FactUnknown:
				res.UnknownCount++
			case FactAbsent:
				if fc.Verification == VerifyConfirmed || fc.Verification == VerifyCorrected {
					res.ConfirmedCount++
				} else {
					res.AutoCount++
				}
				if len(res.SampleHits) < 4 {
					res.SampleHits = append(res.SampleHits, fc.DocPath)
				}
			}
		}
		res.Value = float64(res.AutoCount + res.ConfirmedCount)

	case "count", "ratio", "sum", "avg":
		switch def.SourceKind {
		case "table_rows":
			numHits := 0
			denomHits := 0
			sumVal := 0.0
			for _, row := range snap.Rows {
				if len(def.Denom) == 0 || matchFilters(row.Fields, def.Denom, def.NullPolicy, now) {
					denomHits++
				}
				if matchFilters(row.Fields, def.Filters, def.NullPolicy, now) {
					numHits++
					if def.Field != "" {
						if v, err := parseAmount(row.Fields[canonicalCol(def.Field)]); err == nil {
							sumVal += v
						}
					}
					if len(res.SampleHits) < 4 {
						label := firstNonEmpty(row.Fields["client"], row.Fields["title"], row.Fields["issue"], row.RowKey)
						res.SampleHits = append(res.SampleHits, fmt.Sprintf("%s (%s)", label, row.RelPath))
					}
				}
			}
			switch def.Op {
			case "count":
				res.Value = float64(numHits)
			case "sum":
				res.Value = sumVal
			case "avg":
				if numHits > 0 {
					res.Value = sumVal / float64(numHits)
				}
			case "ratio":
				if denomHits == 0 {
					res.State = "insufficient_data"
				} else {
					res.Value = (float64(numHits) / float64(denomHits)) * 100.0
				}
			}

		case "facts":
			hits := 0
			for _, fc := range facts {
				if fc.FactType != def.FactType || fc.Verification == VerifyRejected {
					continue
				}
				res.ReadableTotal++
				if fc.Presence == FactUnknown {
					res.UnknownCount++
					continue
				}
				if fc.Presence != FactPresent {
					continue
				}
				if matchFilters(fc.Fields, def.Filters, def.NullPolicy, now) {
					hits++
					if fc.Verification == VerifyConfirmed || fc.Verification == VerifyCorrected {
						res.ConfirmedCount++
					} else {
						res.AutoCount++
					}
					if len(res.SampleHits) < 4 {
						res.SampleHits = append(res.SampleHits, fmt.Sprintf("%s: %s", fc.DocPath, firstChars(fc.EvidenceExcerpt, 36)))
					}
				}
			}
			res.Value = float64(hits)

		case "project_files":
			res.Value = float64(len(snap.Files))
		}
	}

	res.FormattedValue = formatMetricValue(res.Value, def.Op, def.Unit, res.State)
	return res
}

func matchFilters(fields map[string]string, filters []modules.LoopMetricFilter, nullPolicy string, now time.Time) bool {
	for _, flt := range filters {
		val := strings.TrimSpace(fields[flt.Field])
		if val == "" {
			val = strings.TrimSpace(fields[canonicalCol(flt.Field)])
		}
		// Fallback for date fields across last_contact / updated_at / expiry_date / due_date
		if val == "" && (flt.Field == "last_contact" || flt.Field == "updated_at") {
			val = firstNonEmpty(fields["last_contact"], fields["updated_at"])
		}
		if val == "" && (flt.Field == "expiry_date" || flt.Field == "due_date") {
			val = firstNonEmpty(fields["expiry_date"], fields["due_date"])
		}

		switch flt.Op {
		case "empty":
			if val != "" {
				return false
			}
		case "not_empty":
			if val == "" {
				return false
			}
		case "eq":
			if !strings.EqualFold(val, flt.Value) {
				return false
			}
		case "neq":
			if strings.EqualFold(val, flt.Value) {
				return false
			}
		case "contains":
			if !strings.Contains(strings.ToLower(val), strings.ToLower(flt.Value)) {
				return false
			}
		case "in":
			matched := false
			for _, candidate := range flt.Values {
				if strings.EqualFold(val, candidate) || strings.Contains(strings.ToLower(val), strings.ToLower(candidate)) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		case "older_than_days":
			if val == "" {
				if nullPolicy == "count_as_hit" {
					continue
				}
				return false
			}
			dt, ok := parseFlexibleDate(val)
			if !ok {
				return false
			}
			if now.Sub(dt).Hours()/24.0 <= float64(flt.Days) {
				return false
			}
		case "within_days":
			if val == "" {
				return false
			}
			dt, ok := parseFlexibleDate(val)
			if !ok {
				return false
			}
			diffDays := dt.Sub(now).Hours() / 24.0
			if diffDays < -7 || diffDays > float64(flt.Days) {
				return false
			}
		case "gt", "lt":
			num, err := parseAmount(val)
			if err != nil {
				return false
			}
			if flt.Op == "gt" && !(num > flt.Num) {
				return false
			}
			if flt.Op == "lt" && !(num < flt.Num) {
				return false
			}
		}
	}
	return true
}

func parseFlexibleDate(raw string) (time.Time, bool) {
	m := isoDateRE.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 4 {
		return time.Time{}, false
	}
	norm := fmt.Sprintf("%s-%s-%s", m[1], pad2(m[2]), pad2(m[3]))
	t, err := time.Parse("2006-01-02", norm)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func parseAmount(raw string) (float64, error) {
	clean := strings.NewReplacer(",", "", "¥", "", "￥", "", "$", "", "元", "", "%", "", " ", "").Replace(raw)
	return strconv.ParseFloat(clean, 64)
}

func formatMetricValue(v float64, op, unit, state string) string {
	if state == "insufficient_data" {
		return "暂无样本"
	}
	if state == "source_stale" {
		return "数据过期"
	}
	if op == "ratio" || unit == "%" {
		return fmt.Sprintf("%.1f%%", v)
	}
	if math.Abs(v-math.Round(v)) < 1e-6 {
		if unit != "" {
			return fmt.Sprintf("%.0f %s", v, unit)
		}
		return fmt.Sprintf("%.0f", v)
	}
	if unit != "" {
		return fmt.Sprintf("%.2f %s", v, unit)
	}
	return fmt.Sprintf("%.2f", v)
}

func formatMetricDelta(d float64, unit string) string {
	sign := "+"
	if d < 0 {
		sign = ""
	}
	if unit == "%" {
		return fmt.Sprintf("%s%.1f%%", sign, d)
	}
	if math.Abs(d-math.Round(d)) < 1e-6 {
		return fmt.Sprintf("%s%.0f", sign, d)
	}
	return fmt.Sprintf("%s%.2f", sign, d)
}

func findMatchingLine(lines []string, re *regexp.Regexp) string {
	for _, line := range lines {
		if re.MatchString(line) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func firstNonEmptyLine(lines []string) string {
	for _, line := range lines {
		if t := strings.TrimSpace(line); t != "" {
			return firstChars(t, 120)
		}
	}
	return "(空文档)"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func firstChars(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "…"
}

func pad2(s string) string {
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

func persistMetricResultsTx(tx *sql.Tx, results []MetricResult) error {
	for _, r := range results {
		samplesRaw, _ := json.Marshal(r.SampleHits)
		_, err := tx.Exec(`INSERT INTO metric_results(
			id,spec_id,loop_id,run_id,spec_version,val,formatted_val,delta,has_delta,formatted_delta,
			state,auto_count,confirmed_count,unknown_count,readable_total,samples_json,snapshot_hash,as_of
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			r.ID, r.SpecID, r.LoopID, r.RunID, r.SpecVersion, r.Value, r.FormattedValue,
			r.Delta, boolInt(r.HasDelta), r.FormattedDelta, r.State,
			r.AutoCount, r.ConfirmedCount, r.UnknownCount, r.ReadableTotal,
			string(samplesRaw), r.SnapshotHash, r.AsOf.Unix(),
		)
		if err != nil {
			return err
		}
	}
	return nil
}

var _ = slices.Contains[[]string, string]

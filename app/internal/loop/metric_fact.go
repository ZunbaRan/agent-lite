package loop

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"agentlite/internal/modules"
)

const factExtractorVersion = 2

var (
	contractFilenameRE = regexp.MustCompile(`(?i)(合同|协议|服务条款|采购协议|保密协议|补充协议|(?:^|[^A-Za-z])(?:contracts?|agreements?|msa|nda)(?:$|[^A-Za-z]))`)
	contractClauseMarkers = []*regexp.Regexp{
		regexp.MustCompile(`甲方.*乙方|乙方.*甲方|party\s+a.*party\s+b`),
		regexp.MustCompile(`(?i)(违约责任|赔偿责任|责任限制|breach\s+of\s+contract|indemnif)`),
		regexp.MustCompile(`(?i)(争议解决|仲裁委员会|管辖法院|governing\s+law|arbitration)`),
		regexp.MustCompile(`(?i)(合同期限|协议期限|有效期自|term\s+of\s+agreement)`),
		regexp.MustCompile(`(?i)(签章|盖章|授权代表签字|in\s+witness\s+whereof)`),
	}
	liabilityCapRE   = regexp.MustCompile(`(?i)(责任上限|赔偿上限|最高赔偿|累计赔偿|责任限制|不超过合同总额|赔偿责任总额不超过|liability\s+cap|limitation\s+of\s+liability|aggregate\s+liability)`)
	renewalClauseRE  = regexp.MustCompile(`(?i)(自动续约|自动续期|自动顺延|书面通知终止|到期前\s*[0-9]+\s*(?:天|日)|auto[- ]?renew)`)
	expiryLineHintRE = regexp.MustCompile(`(?i)(到期|有效期至|届满|截止|终止|续期|续约|至\s*20[2-3][0-9]|expire|expiry|valid\s+until|valid\s+through|renewal)`)
	// Put 30-31 and 10-29 BEFORE 0?[1-9] so two-digit days like 15 are never truncated to 1!
	isoDateRE        = regexp.MustCompile(`(20[2-3][0-9])[-/年](1[0-2]|0?[1-9])[-/月](3[01]|[12][0-9]|0?[1-9])日?`)
	noticeDaysRE     = regexp.MustCompile(`(?:提前|到期前)\s*([0-9]{1,3})\s*(?:天|日|个自然日|个工作日)`)
	meetingDocHintRE = regexp.MustCompile(`(?i)(纪要|会议|沟通|拜访|跟进|客户|访谈|周会|复盘|meeting|minutes|notes|sync|call|customer)`)
	commitmentLineRE = regexp.MustCompile(`(?i)(承诺客户|答应客户|承诺|客户待办|纪要待办|需向客户|约定交付|action\s*item|follow[- ]?up)[:： ]+(.+)`)
	debtMarkerLineRE = regexp.MustCompile(`(?i)\b(TODO|FIXME|HACK|XXX)\b[:： ]*(.*)`)
)

func isContractDocument(f ScannedFile) bool {
	if isMetaBoilerplateFile(f.RelPath) {
		return false
	}
	base := strings.ToLower(filepath.Base(f.RelPath))
	if base == "readme.md" || base == "changelog.md" {
		return false
	}
	if f.StudioKind == "sheets" || f.StudioKind == "slides" {
		return false
	}
	switch f.Ext {
	case ".xlsx", ".pptx", ".csv", ".tsv", ".json", ".yaml", ".yml", ".go", ".ts", ".tsx", ".js":
		return false
	}
	if contractFilenameRE.MatchString(f.RelPath) {
		return true
	}
	if !f.Readable {
		return false
	}
	// For prose files without an explicit contract filename, require >= 2 legal structural markers.
	sample := firstChars(f.Content, 2400)
	hits := 0
	for _, re := range contractClauseMarkers {
		if re.MatchString(sample) {
			hits++
			if hits >= 2 {
				return true
			}
		}
	}
	return false
}

func isCommitmentDocument(f ScannedFile) bool {
	if isMetaBoilerplateFile(f.RelPath) {
		return false
	}
	if f.Ext != ".md" && f.Ext != ".txt" && f.Ext != ".docx" && f.Ext != ".pdf" && f.StudioKind != "docs" {
		return false
	}
	if meetingDocHintRE.MatchString(f.RelPath) {
		return true
	}
	return f.Readable && meetingDocHintRE.MatchString(firstChars(f.Content, 300))
}

func extractISODateString(raw string) (string, bool) {
	loc := isoDateRE.FindStringSubmatchIndex(raw)
	if len(loc) < 8 {
		return "", false
	}
	// Guard against trailing digits right after the day group (e.g. "2026-12-159").
	dayEnd := loc[7]
	if dayEnd < len(raw) && raw[dayEnd] >= '0' && raw[dayEnd] <= '9' {
		return "", false
	}
	yr := raw[loc[2]:loc[3]]
	mo := pad2(raw[loc[4]:loc[5]])
	dy := pad2(raw[loc[6]:loc[7]])
	norm := yr + "-" + mo + "-" + dy
	if _, err := time.Parse("2006-01-02", norm); err != nil {
		return "", false
	}
	return norm, true
}

// RefreshFactRegister runs Phase 0.5 incremental schema-bound fact extraction
// over files in snap, retiring stale automatic facts when files are edited or
// deleted while preserving human confirmations/rejections and enforcing 3-state
// absence proof (present | absent | unknown).
func (s *Store) RefreshFactRegister(ctx context.Context, l Loop, snap WorkspaceSnapshot, llm LLMFunc) (tokens int, err error) {
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			return 0, cerr
		}
	}
	_ = llm
	now := snap.ScannedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}

	needLiability := l.Domain == "legal" || l.Domain == "custom" || containsMetricFact(s, l.ID, "liability_cap_clause")
	needRenewal := l.Domain == "legal" || l.Domain == "sales" || containsMetricFact(s, l.ID, "renewal_notice_clause")
	needCommitment := l.Domain == "sales" || containsMetricFact(s, l.ID, "client_commitment")
	needDebt := l.Domain == "code" || containsMetricFact(s, l.ID, "debt_marker")

	var activeExtractors []string
	if needLiability {
		activeExtractors = append(activeExtractors, "contract_liability_cap")
	}
	if needRenewal {
		activeExtractors = append(activeExtractors, "contract_renewal_window")
	}
	if needCommitment {
		activeExtractors = append(activeExtractors, "meeting_commitments")
	}
	if needDebt {
		activeExtractors = append(activeExtractors, "code_debt_scanner")
	}
	if len(activeExtractors) == 0 {
		return 0, nil
	}

	var extracted []Fact
	for _, f := range snap.Files {
		if (needLiability || needRenewal) && isContractDocument(f) {
			if !f.Readable {
				if needLiability {
					extracted = append(extracted, Fact{
						ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
						ExtractorID: "contract_liability_cap", ExtractorVersion: factExtractorVersion,
						FactType: "liability_cap_clause", Presence: FactUnknown,
						SpanHash:     HashString("unknown:" + f.ProjectID + ":" + f.RelPath),
						Verification: VerifyAuto, UpdatedAt: now,
					})
				}
			} else {
				if needLiability {
					capLine := findMatchingLine(f.Lines, liabilityCapRE)
					if capLine != "" {
						extracted = append(extracted, Fact{
							ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
							ExtractorID: "contract_liability_cap", ExtractorVersion: factExtractorVersion,
							FactType: "liability_cap_clause", Presence: FactPresent,
							Fields:          map[string]string{"clause_quote": capLine},
							EvidenceExcerpt: capLine, SpanHash: HashString(capLine),
							Verification: VerifyAuto, UpdatedAt: now,
						})
					} else {
						anchor := firstNonEmptyLine(f.Lines)
						extracted = append(extracted, Fact{
							ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
							ExtractorID: "contract_liability_cap", ExtractorVersion: factExtractorVersion,
							FactType: "liability_cap_clause", Presence: FactAbsent,
							Fields:          map[string]string{"scanned_lines": itoa(len(f.Lines))},
							EvidenceExcerpt: anchor, SpanHash: HashString("absent:" + f.RelPath),
							Verification: VerifyAuto, UpdatedAt: now,
						})
					}
				}
				if needRenewal {
					renLine := findMatchingLine(f.Lines, renewalClauseRE)
					if renLine != "" {
						fields := map[string]string{"clause_quote": renLine}
						if dtStr, ok := extractISODateString(renLine); ok {
							fields["expiry_date"] = dtStr
						} else {
							// Search ONLY lines explicitly mentioning expiry/termination, never the signing date!
							for _, ln := range f.Lines {
								if expiryLineHintRE.MatchString(ln) {
									if dtStr, ok := extractISODateString(ln); ok {
										fields["expiry_date"] = dtStr
										break
									}
								}
							}
						}
						if nm := noticeDaysRE.FindStringSubmatch(renLine); len(nm) == 2 {
							fields["notice_days"] = nm[1]
						}
						presence := FactPresent
						if fields["expiry_date"] == "" {
							presence = FactUnknown
						}
						extracted = append(extracted, Fact{
							ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
							ExtractorID: "contract_renewal_window", ExtractorVersion: factExtractorVersion,
							FactType: "renewal_notice_clause", Presence: presence,
							Fields: fields, EvidenceExcerpt: renLine, SpanHash: HashString(renLine),
							Verification: VerifyAuto, UpdatedAt: now,
						})
					}
				}
			}
		}

		if needCommitment && f.Readable && isCommitmentDocument(f) {
			for _, line := range f.Lines {
				clean := strings.TrimSpace(line)
				if strings.HasPrefix(clean, "- [x]") || strings.HasPrefix(clean, "* [x]") || strings.HasPrefix(clean, "- [X]") {
					continue
				}
				var itemText string
				if strings.HasPrefix(clean, "- [ ]") {
					itemText = strings.TrimSpace(strings.TrimPrefix(clean, "- [ ]"))
				} else if m := commitmentLineRE.FindStringSubmatch(clean); len(m) == 3 {
					itemText = strings.TrimSpace(m[2])
				}
				if itemText == "" || debtMarkerLineRE.MatchString(clean) {
					continue
				}
				status := "open"
				if containsAny(strings.ToLower(clean), "已完成", "已兑现", "已发送", "已闭环", "done", "completed") {
					status = "done"
				}
				fields := map[string]string{
					"commitment": itemText,
					"status":     status,
				}
				if dtStr, ok := extractISODateString(clean); ok {
					fields["due_date"] = dtStr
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

		if needDebt && f.Readable && (f.Ext == ".go" || f.Ext == ".ts" || f.Ext == ".tsx" || f.Ext == ".js" || (f.Ext == ".md" && !isMetaBoilerplateFile(f.RelPath))) {
			for idx, line := range f.Lines {
				if m := debtMarkerLineRE.FindStringSubmatch(line); len(m) >= 2 {
					clean := strings.TrimSpace(line)
					extracted = append(extracted, Fact{
						ProjectID: f.ProjectID, DocPath: f.RelPath, ContentHash: f.ContentHash,
						ExtractorID: "code_debt_scanner", ExtractorVersion: factExtractorVersion,
						FactType: "debt_marker", Presence: FactPresent,
						Fields:          map[string]string{"kind": strings.ToUpper(m[1]), "line": itoa(idx + 1)},
						EvidenceExcerpt: clean, SpanHash: HashString(fmt.Sprintf("%s:%d:%s", f.RelPath, idx+1, clean)),
						Verification: VerifyAuto, UpdatedAt: now,
					})
				}
			}
		}
	}

	liveDocsByProj := map[string]map[string]string{}
	for _, p := range snap.Projects {
		if !snap.OfflineProjectIDs[p.ID] {
			liveDocsByProj[p.ID] = map[string]string{}
		}
	}
	for _, f := range snap.Files {
		if m, ok := liveDocsByProj[f.ProjectID]; ok {
			m[f.RelPath] = f.ContentHash
		}
	}
	emittedKeys := map[string]bool{}
	for _, fc := range extracted {
		emittedKeys[fc.ProjectID+"::"+fc.DocPath+"::"+fc.ExtractorID+"::"+fc.FactType+"::"+fc.SpanHash] = true
	}

	err = s.write(func(tx *sql.Tx) error {
		// 1. Upsert all freshly extracted facts (preserving human decisions when span_hash matches).
		for _, fc := range extracted {
			if fc.ID == "" {
				fc.ID = "fact_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
			}
			fieldsRaw, _ := json.Marshal(fc.Fields)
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
				extractor_version=excluded.extractor_version,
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

		// 2. Retire stale facts for every online scanned project and active extractor!
		for pid, liveDocs := range liveDocsByProj {
			rows, qerr := tx.Query(`SELECT id, doc_path, extractor_id, fact_type, span_hash FROM facts WHERE project_id=?`, pid)
			if qerr != nil {
				return qerr
			}
			var staleIDs []string
			for rows.Next() {
				var fid, docPath, extID, fType, spHash string
				if rows.Scan(&fid, &docPath, &extID, &fType, &spHash) != nil {
					continue
				}
				if !slices.Contains(activeExtractors, extID) {
					continue
				}
				if _, existsOnDisk := liveDocs[docPath]; !existsOnDisk {
					staleIDs = append(staleIDs, fid)
					continue
				}
				key := pid + "::" + docPath + "::" + extID + "::" + fType + "::" + spHash
				if !emittedKeys[key] {
					staleIDs = append(staleIDs, fid)
				}
			}
			_ = rows.Close()
			for _, fid := range staleIDs {
				if _, derr := tx.Exec("DELETE FROM facts WHERE id=?", fid); derr != nil {
					return derr
				}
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
	allFacts, _ := s.listScopedFactsForSnapshot(l, snap)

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

func (s *Store) listScopedFactsForSnapshot(l Loop, snap WorkspaceSnapshot) ([]Fact, error) {
	all, err := s.ListFacts("", "")
	if err != nil {
		return nil, err
	}
	liveHashes := make(map[string]string, len(snap.Files))
	for _, f := range snap.Files {
		liveHashes[f.ProjectID+"::"+f.RelPath] = f.ContentHash
	}
	var out []Fact
	for _, f := range all {
		if !l.CoversProject(f.ProjectID) {
			continue
		}
		if curHash, ok := liveHashes[f.ProjectID+"::"+f.DocPath]; ok && curHash == f.ContentHash {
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
		if len(snap.Files) == 0 {
			res.State = "insufficient_data"
			break
		}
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
		mdDocs := 0
		for _, f := range snap.Files {
			if !f.Readable || f.Ext != ".md" || isMetaBoilerplateFile(f.RelPath) {
				continue
			}
			mdDocs++
			ageDays := now.Sub(f.ModTime).Hours() / 24.0
			if ageDays > thresholdDays {
				hits++
				if len(res.SampleHits) < 4 {
					res.SampleHits = append(res.SampleHits, fmt.Sprintf("%s/%s (%.0f天未更新)", f.ProjectTitle, f.RelPath, ageDays))
				}
			}
		}
		if mdDocs == 0 && len(snap.Files) == 0 {
			res.State = "insufficient_data"
		}
		res.Value = float64(hits)

	case "missing_fact":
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
			if len(snap.Rows) == 0 {
				res.State = "insufficient_data"
				break
			}
			numHits := 0
			denomHits := 0
			validNumHits := 0
			sumVal := 0.0
			for _, row := range snap.Rows {
				inDenom := len(def.Denom) == 0 || matchFilters(row.Fields, def.Denom, def.NullPolicy, now)
				if inDenom {
					denomHits++
				}
				// For ratio, numerator is strictly intersected with denominator so ratio stays in [0, 100%].
				if (!inDenom && def.Op == "ratio") || !matchFilters(row.Fields, def.Filters, def.NullPolicy, now) {
					continue
				}
				numHits++
				if def.Field != "" {
					if v, err := parseAmount(row.Fields[canonicalCol(def.Field)]); err == nil {
						sumVal += v
						validNumHits++
					}
				}
				if len(res.SampleHits) < 4 {
					label := firstNonEmpty(row.Fields["client"], row.Fields["title"], row.Fields["issue"], row.RowKey)
					res.SampleHits = append(res.SampleHits, fmt.Sprintf("%s (%s)", label, row.RelPath))
				}
			}
			switch def.Op {
			case "count":
				res.Value = float64(numHits)
			case "sum":
				res.Value = sumVal
			case "avg":
				if validNumHits == 0 {
					res.State = "insufficient_data"
				} else {
					res.Value = sumVal / float64(validNumHits)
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
		default:
			// Unknown filter operator must fail closed rather than matching everything!
			return false
		}
	}
	return true
}

func parseFlexibleDate(raw string) (time.Time, bool) {
	norm, ok := extractISODateString(strings.TrimSpace(raw))
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse("2006-01-02", norm)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func parseAmount(raw string) (float64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, ErrInvalid
	}
	mult := 1.0
	if strings.Contains(s, "亿") {
		mult = 1e8
	} else if strings.Contains(s, "万") {
		mult = 1e4
	}
	clean := strings.NewReplacer(
		",", "", "¥", "", "￥", "", "$", "",
		"亿元", "", "亿", "", "万元", "", "万", "",
		"元/年", "", "元/月", "", "元/席", "", "元", "", "美元", "", "%", "", " ", "",
	).Replace(s)
	v, err := strconv.ParseFloat(clean, 64)
	if err != nil {
		return 0, err
	}
	return v * mult, nil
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
	return ""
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

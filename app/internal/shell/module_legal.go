package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// ==================== LEGAL PRACTICE VERTICAL MODULE ====================
//
// Sample vertical business Agent Lite Module ("法律 / legal-practice"):
// Demonstrates every Harness extension surface end-to-end:
//   1. Isolated backend storage: <DataDir>/modules_data/legal-practice/cases.json
//      (protected by the tamper-proof sandbox; mutated only via module API/UI)
//   2. Project card grouping: "legal-case" ("法律案件") on the Projects page
//   3. Custom interactive Project Detail panel: 案号/当事人/法院/阶段切换 + 期限 + 证据
//   4. Dedicated Board page ("legal-hub" / "法律案件工作台"): KPIs, + 新建案件, upcoming deadlines, case cards
//   5. Declared native actions (7 actions) for autonomous Agent Lite control
//   6. Bundled Skill ("legal-practice") teaching Agent Lite to control the module safely

const (
	legalModuleID   = "legal-practice"
	legalCategoryID = "legal-case"
	legalHubPageID  = "legal-hub"
)

var (
	legalStages             = []string{"立案", "举证", "开庭", "调解", "结案"}
	legalDeadlineKinds      = []string{"开庭", "举证", "上诉", "保全"}
	legalEvidenceCategories = []string{"合同", "往来函件", "财务凭证", "公证书"}
	legalIDSeq              atomic.Int64
)

// LegalDeadline tracks a court hearing or statutory deadline for a case.
type LegalDeadline struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	DueDate string `json:"due_date"` // YYYY-MM-DD
	Kind    string `json:"kind"`     // 开庭 | 举证 | 上诉 | 保全
	Done    bool   `json:"done"`
}

// LegalEvidence tracks one evidence item and its verification state.
type LegalEvidence struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category"` // 合同 | 往来函件 | 财务凭证 | 公证书
	Verified bool   `json:"verified"`
}

// LegalCase represents a litigation or legal matter stored in isolated module storage.
type LegalCase struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"project_id"`
	CaseNo    string          `json:"case_no"`
	Title     string          `json:"title"`
	Client    string          `json:"client"`
	Court     string          `json:"court"`
	Stage     string          `json:"stage"` // 立案 | 举证 | 开庭 | 调解 | 结案
	Summary   string          `json:"summary"`
	Deadlines []LegalDeadline `json:"deadlines"`
	Evidences []LegalEvidence `json:"evidences"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// LegalUpcomingDeadline flattens a case deadline for cross-case scheduling views & API output.
type LegalUpcomingDeadline struct {
	CaseID    string        `json:"case_id"`
	ProjectID string        `json:"project_id"`
	CaseNo    string        `json:"case_no"`
	CaseTitle string        `json:"case_title"`
	Deadline  LegalDeadline `json:"deadline"`
	DaysLeft  int           `json:"days_left"`
}

type legalCasesDiskFile struct {
	Version int         `json:"version"`
	Cases   []LegalCase `json:"cases"`
}

// legalCaseStore manages persisted LegalCase records inside the tamper-proof
// modules_data/legal-practice/cases.json file.
type legalCaseStore struct {
	mu       sync.RWMutex
	path     string
	nowFn    func() time.Time
	autoSeed bool
	loaded   bool
	seeded   bool
	cases    []LegalCase
}

func newLegalCaseStore(path string, nowFn func() time.Time, autoSeed bool) *legalCaseStore {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &legalCaseStore{
		path:     path,
		nowFn:    nowFn,
		autoSeed: autoSeed,
	}
}

func (st *legalCaseStore) now() time.Time {
	if st.nowFn != nil {
		return st.nowFn()
	}
	return time.Now()
}

func legalNextID(prefix string) string {
	n := legalIDSeq.Add(1)
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixMilli()%1000000, n)
}

func cloneLegalCase(c LegalCase) LegalCase {
	out := c
	if len(c.Deadlines) > 0 {
		out.Deadlines = append([]LegalDeadline(nil), c.Deadlines...)
	} else {
		out.Deadlines = []LegalDeadline{}
	}
	if len(c.Evidences) > 0 {
		out.Evidences = append([]LegalEvidence(nil), c.Evidences...)
	} else {
		out.Evidences = []LegalEvidence{}
	}
	return out
}

func isValidLegalStage(stage string) bool {
	return slices.Contains(legalStages, stage)
}

func isValidLegalDeadlineKind(kind string) bool {
	return slices.Contains(legalDeadlineKinds, kind)
}

func isValidLegalEvidenceCategory(cat string) bool {
	return slices.Contains(legalEvidenceCategories, cat)
}

func legalDaysRemaining(dueDate string, now time.Time) (int, bool) {
	parsed, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(dueDate), now.Location())
	if err != nil {
		return 0, false
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return int(math.Round(parsed.Sub(today).Hours() / 24)), true
}

func (st *legalCaseStore) ensureSeedCasesLocked() []LegalCase {
	now := st.now()
	dayOffset := func(days int) string {
		return now.AddDate(0, 0, days).Format("2006-01-02")
	}
	return []LegalCase{
		{
			ID:        "case-2026-sh-1288",
			ProjectID: "legal-proj-sh1288",
			CaseNo:    "(2026)沪01民初1288号",
			Title:     "星澜科技诉云帆数据技术开发合同纠纷案",
			Client:    "星澜科技有限公司（原告）",
			Court:     "上海市第一中级人民法院",
			Stage:     "举证",
			Summary:   "标的额 680 万元。争议焦点为二期交付验收标准及逾期违约金计算，已完成诉前财产保全。",
			Deadlines: []LegalDeadline{
				{
					ID:      "dl-1288-1",
					Title:   "举证期限届满",
					DueDate: dayOffset(4),
					Kind:    "举证",
					Done:    false,
				},
				{
					ID:      "dl-1288-2",
					Title:   "一审庭前会议与证据交换",
					DueDate: dayOffset(11),
					Kind:    "开庭",
					Done:    false,
				},
				{
					ID:      "dl-1288-3",
					Title:   "诉前财产保全续封核查",
					DueDate: dayOffset(-2),
					Kind:    "保全",
					Done:    true,
				},
			},
			Evidences: []LegalEvidence{
				{ID: "ev-1288-1", Name: "《技术开发主协议及补充协议》原件", Category: "合同", Verified: true},
				{ID: "ev-1288-2", Name: "里程碑交付催告函及签收公证书", Category: "公证书", Verified: true},
				{ID: "ev-1288-3", Name: "首期款 320 万元银行回单", Category: "财务凭证", Verified: false},
			},
			UpdatedAt: now.Add(-15 * time.Minute),
		},
		{
			ID:        "case-2026-bj-0642",
			ProjectID: "legal-proj-bj0642",
			CaseNo:    "(2026)京0491民初642号",
			Title:     "青禾医疗商业秘密与竞业限制纠纷案",
			Client:    "青禾医疗器械股份有限公司（原告）",
			Court:     "北京互联网法院",
			Stage:     "开庭",
			Summary:   "核心算法人员离职违约，已固定电子取证公证并向法院申请不公开审理。",
			Deadlines: []LegalDeadline{
				{
					ID:      "dl-0642-1",
					Title:   "一审正式开庭审理",
					DueDate: dayOffset(2),
					Kind:    "开庭",
					Done:    false,
				},
				{
					ID:      "dl-0642-2",
					Title:   "补充代理词与损失核算表提交",
					DueDate: dayOffset(9),
					Kind:    "举证",
					Done:    false,
				},
			},
			Evidences: []LegalEvidence{
				{ID: "ev-0642-1", Name: "《保密及竞业限制协议》签署扫描件", Category: "合同", Verified: true},
				{ID: "ev-0642-2", Name: "代码仓库异常下载日志电子公证", Category: "公证书", Verified: true},
				{ID: "ev-0642-3", Name: "律师函及 EMS 妥投往来函件", Category: "往来函件", Verified: false},
			},
			UpdatedAt: now.Add(-5 * time.Minute),
		},
	}
}

func (st *legalCaseStore) ensureLoadedLocked() bool {
	if st.loaded {
		return false
	}
	st.loaded = true
	if strings.TrimSpace(st.path) == "" {
		if st.autoSeed {
			st.cases = st.ensureSeedCasesLocked()
			st.seeded = true
			return true
		}
		return false
	}
	raw, err := os.ReadFile(st.path)
	if err != nil {
		if os.IsNotExist(err) && st.autoSeed {
			st.cases = st.ensureSeedCasesLocked()
			st.seeded = true
			_ = st.saveLocked()
			return true
		}
		return false
	}
	var disk legalCasesDiskFile
	if err := json.Unmarshal(raw, &disk); err == nil {
		st.cases = disk.Cases
		return false
	}
	var legacy []LegalCase
	if err := json.Unmarshal(raw, &legacy); err == nil {
		st.cases = legacy
	}
	return false
}

func (st *legalCaseStore) saveLocked() error {
	if strings.TrimSpace(st.path) == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(st.path), 0o700); err != nil {
		return err
	}
	payload := legalCasesDiskFile{
		Version: 1,
		Cases:   st.cases,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, st.path)
}

func (st *legalCaseStore) EnsureSeeded() ([]LegalCase, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	freshlySeeded := st.ensureLoadedLocked()
	out := make([]LegalCase, 0, len(st.cases))
	for _, c := range st.cases {
		out = append(out, cloneLegalCase(c))
	}
	return out, freshlySeeded
}

func (st *legalCaseStore) List(stageFilter string) []LegalCase {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()
	stageFilter = strings.TrimSpace(stageFilter)
	out := make([]LegalCase, 0, len(st.cases))
	for _, c := range st.cases {
		if stageFilter != "" && stageFilter != "all" && stageFilter != "全部" && c.Stage != stageFilter {
			continue
		}
		out = append(out, cloneLegalCase(c))
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (st *legalCaseStore) findIndexLocked(caseID, caseNo, projectID string) int {
	caseID = strings.TrimSpace(caseID)
	caseNo = strings.TrimSpace(caseNo)
	projectID = strings.TrimSpace(projectID)
	for i, c := range st.cases {
		if caseID != "" && c.ID == caseID {
			return i
		}
		if projectID != "" && c.ProjectID == projectID {
			return i
		}
		if caseNo != "" && c.CaseNo == caseNo {
			return i
		}
	}
	return -1
}

func (st *legalCaseStore) Get(caseID, caseNo, projectID string) (LegalCase, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()
	idx := st.findIndexLocked(caseID, caseNo, projectID)
	if idx < 0 {
		return LegalCase{}, false
	}
	return cloneLegalCase(st.cases[idx]), true
}

func (st *legalCaseStore) Upsert(in LegalCase) (LegalCase, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()

	in.ID = strings.TrimSpace(in.ID)
	in.ProjectID = strings.TrimSpace(in.ProjectID)
	in.CaseNo = strings.TrimSpace(in.CaseNo)
	in.Title = strings.TrimSpace(in.Title)
	in.Client = strings.TrimSpace(in.Client)
	in.Court = strings.TrimSpace(in.Court)
	in.Stage = strings.TrimSpace(in.Stage)
	in.Summary = strings.TrimSpace(in.Summary)

	idx := st.findIndexLocked(in.ID, in.CaseNo, in.ProjectID)
	now := st.now()

	if idx >= 0 {
		cur := st.cases[idx]
		if in.Title != "" {
			cur.Title = in.Title
		}
		if in.CaseNo != "" {
			cur.CaseNo = in.CaseNo
		}
		if in.ProjectID != "" {
			cur.ProjectID = in.ProjectID
		}
		if in.Client != "" {
			cur.Client = in.Client
		}
		if in.Court != "" {
			cur.Court = in.Court
		}
		if in.Stage != "" {
			if !isValidLegalStage(in.Stage) {
				return LegalCase{}, false, fmt.Errorf("invalid stage %q (allowed: %s)", in.Stage, strings.Join(legalStages, "/"))
			}
			cur.Stage = in.Stage
		}
		if in.Summary != "" {
			cur.Summary = in.Summary
		}
		if in.Deadlines != nil {
			cur.Deadlines = append([]LegalDeadline(nil), in.Deadlines...)
		}
		if in.Evidences != nil {
			cur.Evidences = append([]LegalEvidence(nil), in.Evidences...)
		}
		cur.UpdatedAt = now
		st.cases[idx] = cur
		if err := st.saveLocked(); err != nil {
			return LegalCase{}, false, err
		}
		return cloneLegalCase(cur), false, nil
	}

	if in.Title == "" {
		return LegalCase{}, false, errors.New("title is required to create a legal case")
	}
	if in.Stage == "" {
		in.Stage = "立案"
	}
	if !isValidLegalStage(in.Stage) {
		return LegalCase{}, false, fmt.Errorf("invalid stage %q (allowed: %s)", in.Stage, strings.Join(legalStages, "/"))
	}
	if in.ID == "" {
		in.ID = legalNextID("case")
	}
	if in.Deadlines == nil {
		in.Deadlines = []LegalDeadline{}
	}
	if in.Evidences == nil {
		in.Evidences = []LegalEvidence{}
	}
	in.UpdatedAt = now
	st.cases = append(st.cases, in)
	if err := st.saveLocked(); err != nil {
		return LegalCase{}, false, err
	}
	return cloneLegalCase(in), true, nil
}

func (st *legalCaseStore) SetStage(caseID, stage string) (LegalCase, error) {
	stage = strings.TrimSpace(stage)
	if !isValidLegalStage(stage) {
		return LegalCase{}, fmt.Errorf("invalid stage %q (allowed: %s)", stage, strings.Join(legalStages, "/"))
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()
	idx := st.findIndexLocked(caseID, "", "")
	if idx < 0 {
		return LegalCase{}, fmt.Errorf("legal case %q not found", caseID)
	}
	st.cases[idx].Stage = stage
	st.cases[idx].UpdatedAt = st.now()
	if err := st.saveLocked(); err != nil {
		return LegalCase{}, err
	}
	return cloneLegalCase(st.cases[idx]), nil
}

func (st *legalCaseStore) AddDeadline(caseID, caseNo, projectID string, d LegalDeadline) (LegalCase, LegalDeadline, error) {
	d.Title = strings.TrimSpace(d.Title)
	d.DueDate = strings.TrimSpace(d.DueDate)
	d.Kind = strings.TrimSpace(d.Kind)
	if d.Title == "" {
		return LegalCase{}, LegalDeadline{}, errors.New("deadline title is required")
	}
	if d.DueDate == "" {
		return LegalCase{}, LegalDeadline{}, errors.New("due_date (YYYY-MM-DD) is required")
	}
	if _, err := time.Parse("2006-01-02", d.DueDate); err != nil {
		return LegalCase{}, LegalDeadline{}, fmt.Errorf("invalid due_date %q: expected YYYY-MM-DD", d.DueDate)
	}
	if d.Kind == "" {
		d.Kind = "举证"
	}
	if !isValidLegalDeadlineKind(d.Kind) {
		return LegalCase{}, LegalDeadline{}, fmt.Errorf("invalid deadline kind %q (allowed: %s)", d.Kind, strings.Join(legalDeadlineKinds, "/"))
	}
	if d.ID == "" {
		d.ID = legalNextID("dl")
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()
	idx := st.findIndexLocked(caseID, caseNo, projectID)
	if idx < 0 {
		return LegalCase{}, LegalDeadline{}, fmt.Errorf("legal case not found (case_id=%q case_no=%q project_id=%q)", caseID, caseNo, projectID)
	}
	st.cases[idx].Deadlines = append(st.cases[idx].Deadlines, d)
	sort.SliceStable(st.cases[idx].Deadlines, func(i, j int) bool {
		if st.cases[idx].Deadlines[i].DueDate != st.cases[idx].Deadlines[j].DueDate {
			return st.cases[idx].Deadlines[i].DueDate < st.cases[idx].Deadlines[j].DueDate
		}
		return st.cases[idx].Deadlines[i].ID < st.cases[idx].Deadlines[j].ID
	})
	st.cases[idx].UpdatedAt = st.now()
	if err := st.saveLocked(); err != nil {
		return LegalCase{}, LegalDeadline{}, err
	}
	return cloneLegalCase(st.cases[idx]), d, nil
}

func (st *legalCaseStore) SetDeadlineDone(caseID, deadlineID string, done bool) (LegalCase, LegalDeadline, error) {
	deadlineID = strings.TrimSpace(deadlineID)
	if deadlineID == "" {
		return LegalCase{}, LegalDeadline{}, errors.New("deadline_id is required")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()
	idx := st.findIndexLocked(caseID, "", "")
	if idx < 0 {
		// Fallback: locate deadline across all cases if caseID was omitted
		for i := range st.cases {
			for j := range st.cases[i].Deadlines {
				if st.cases[i].Deadlines[j].ID == deadlineID {
					idx = i
					break
				}
			}
			if idx >= 0 {
				break
			}
		}
	}
	if idx < 0 {
		return LegalCase{}, LegalDeadline{}, fmt.Errorf("legal case %q not found", caseID)
	}
	for j := range st.cases[idx].Deadlines {
		if st.cases[idx].Deadlines[j].ID == deadlineID {
			st.cases[idx].Deadlines[j].Done = done
			st.cases[idx].UpdatedAt = st.now()
			dl := st.cases[idx].Deadlines[j]
			if err := st.saveLocked(); err != nil {
				return LegalCase{}, LegalDeadline{}, err
			}
			return cloneLegalCase(st.cases[idx]), dl, nil
		}
	}
	return LegalCase{}, LegalDeadline{}, fmt.Errorf("deadline %q not found in case %q", deadlineID, st.cases[idx].ID)
}

func (st *legalCaseStore) AddEvidence(caseID, caseNo, projectID string, ev LegalEvidence) (LegalCase, LegalEvidence, error) {
	ev.Name = strings.TrimSpace(ev.Name)
	ev.Category = strings.TrimSpace(ev.Category)
	if ev.Name == "" {
		return LegalCase{}, LegalEvidence{}, errors.New("evidence name is required")
	}
	if ev.Category == "" {
		ev.Category = "合同"
	}
	if !isValidLegalEvidenceCategory(ev.Category) {
		return LegalCase{}, LegalEvidence{}, fmt.Errorf("invalid evidence category %q (allowed: %s)", ev.Category, strings.Join(legalEvidenceCategories, "/"))
	}
	if ev.ID == "" {
		ev.ID = legalNextID("ev")
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()
	idx := st.findIndexLocked(caseID, caseNo, projectID)
	if idx < 0 {
		return LegalCase{}, LegalEvidence{}, fmt.Errorf("legal case not found (case_id=%q case_no=%q project_id=%q)", caseID, caseNo, projectID)
	}
	st.cases[idx].Evidences = append(st.cases[idx].Evidences, ev)
	st.cases[idx].UpdatedAt = st.now()
	if err := st.saveLocked(); err != nil {
		return LegalCase{}, LegalEvidence{}, err
	}
	return cloneLegalCase(st.cases[idx]), ev, nil
}

func (st *legalCaseStore) SetEvidenceVerified(caseID, evidenceID string, verified bool) (LegalCase, LegalEvidence, error) {
	evidenceID = strings.TrimSpace(evidenceID)
	if evidenceID == "" {
		return LegalCase{}, LegalEvidence{}, errors.New("evidence_id is required")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()
	idx := st.findIndexLocked(caseID, "", "")
	if idx < 0 {
		return LegalCase{}, LegalEvidence{}, fmt.Errorf("legal case %q not found", caseID)
	}
	for j := range st.cases[idx].Evidences {
		if st.cases[idx].Evidences[j].ID == evidenceID {
			st.cases[idx].Evidences[j].Verified = verified
			st.cases[idx].UpdatedAt = st.now()
			ev := st.cases[idx].Evidences[j]
			if err := st.saveLocked(); err != nil {
				return LegalCase{}, LegalEvidence{}, err
			}
			return cloneLegalCase(st.cases[idx]), ev, nil
		}
	}
	return LegalCase{}, LegalEvidence{}, fmt.Errorf("evidence %q not found in case %q", evidenceID, st.cases[idx].ID)
}

func (st *legalCaseStore) UpcomingDeadlines(includeDone bool) []LegalUpcomingDeadline {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.ensureLoadedLocked()
	now := st.now()
	var out []LegalUpcomingDeadline
	for _, c := range st.cases {
		for _, dl := range c.Deadlines {
			if !includeDone && dl.Done {
				continue
			}
			days, _ := legalDaysRemaining(dl.DueDate, now)
			out = append(out, LegalUpcomingDeadline{
				CaseID:    c.ID,
				ProjectID: c.ProjectID,
				CaseNo:    c.CaseNo,
				CaseTitle: c.Title,
				Deadline:  dl,
				DaysLeft:  days,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Deadline.DueDate != out[j].Deadline.DueDate {
			return out[i].Deadline.DueDate < out[j].Deadline.DueDate
		}
		if out[i].CaseID != out[j].CaseID {
			return out[i].CaseID < out[j].CaseID
		}
		return out[i].Deadline.ID < out[j].Deadline.ID
	})
	return out
}

// ==================== PER-SHELL STATE & STORE BINDING ====================

type legalUIState struct {
	store     *legalCaseStore
	storePath string

	// Hub page state
	stageFilter    string
	newCaseOpen    bool
	newCaseTitle   string
	newCaseNo      string
	newCaseClient  string
	newCaseCourt   string
	newCaseSummary string
	newCaseStage   string

	// Project detail inline forms
	dlFormCaseID string
	dlDraftTitle string
	dlDraftDate  string
	dlDraftKind  string

	evFormCaseID string
	evDraftName  string
	evDraftCat   string
}

var (
	legalUIMu sync.Mutex
	legalUIs  = map[*Shell]*legalUIState{}
)

func legalUI(s *Shell) *legalUIState {
	legalUIMu.Lock()
	st, ok := legalUIs[s]
	legalUIMu.Unlock()
	if ok {
		return st
	}
	legalUIMu.Lock()
	defer legalUIMu.Unlock()
	if st, ok = legalUIs[s]; ok {
		return st
	}
	st = &legalUIState{
		stageFilter:  "all",
		newCaseStage: "立案",
		dlDraftKind:  "开庭",
		evDraftCat:   "合同",
	}
	legalUIs[s] = st
	return st
}

func (s *Shell) legalCasesPath() string {
	dir := s.moduleDataDir(legalModuleID)
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, "cases.json")
}

func (s *Shell) legalStore() *legalCaseStore {
	st := legalUI(s)
	path := s.legalCasesPath()
	legalUIMu.Lock()
	if st.store == nil || st.storePath != path {
		var nowFn func() time.Time
		if s.data != nil {
			nowFn = s.data.Now
		}
		st.store = newLegalCaseStore(path, nowFn, true)
		st.storePath = path
	}
	store := st.store
	legalUIMu.Unlock()

	// On first lazy load, if realistic sample cases were freshly seeded, also
	// create their linked legal-case project spaces so Projects & Hub stay in sync.
	if cases, seeded := store.EnsureSeeded(); seeded {
		s.syncLegalProjects(cases)
	}
	return store
}

func (s *Shell) ensureLegalProjectForCase(c *LegalCase) string {
	if s.mem == nil || c == nil {
		return c.ProjectID
	}
	existing := map[string]bool{}
	for _, p := range s.mem.ListProjects(true) {
		existing[p.ID] = true
	}
	pid := strings.TrimSpace(c.ProjectID)
	if pid != "" && existing[pid] {
		return pid
	}
	if pid == "" {
		pid = legalNextID("legal-proj")
	}
	desc := strings.TrimSpace(c.Summary)
	if c.CaseNo != "" || c.Court != "" {
		parts := []string{}
		if c.CaseNo != "" {
			parts = append(parts, c.CaseNo)
		}
		if c.Client != "" {
			parts = append(parts, c.Client)
		}
		if c.Court != "" {
			parts = append(parts, c.Court)
		}
		header := strings.Join(parts, " · ")
		if desc != "" {
			desc = header + " — " + desc
		} else {
			desc = header
		}
	}
	meta, err := s.mem.CreateProjectSpace(pid, c.Title, legalCategoryID, desc)
	if err == nil {
		c.ProjectID = meta.ID
		return meta.ID
	}
	return pid
}

func (s *Shell) syncLegalProjects(cases []LegalCase) {
	if s.mem == nil {
		return
	}
	for i := range cases {
		c := cases[i]
		s.ensureLegalProjectForCase(&c)
	}
}

func (s *Shell) openLegalCaseProject(c LegalCase) {
	store := s.legalStore()
	if s.mem != nil {
		pid := s.ensureLegalProjectForCase(&c)
		if pid != "" && pid != c.ProjectID {
			c.ProjectID = pid
			_, _, _ = store.Upsert(c)
		}
	}
	if strings.TrimSpace(c.ProjectID) == "" {
		s.viewsSetNotice(s.tr("该案件尚未关联项目空间", "Case has no linked project space"))
		return
	}
	s.console.activeProjectID = c.ProjectID
	s.console.projectDetailTab = "business"
	s.consoleSwitchView(cViewProjectDetail)
}

// ==================== MODULE REGISTRATION & BUNDLED SKILL ====================

const legalPracticeSkillMarkdown = `# 法律案件管理模块 (legal-practice)

本技能用于指导 Agent Lite 通过原生模块接口安全、准确地管理法律案件、开庭与法定期限以及证据清单。

## 核心规则（防篡改沙箱）
- **严禁直接读写或删除** ` + "`modules_data/legal-practice/cases.json`" + ` 或任何 ` + "`modules/`" + `、` + "`modules_data/`" + ` 下的文件。
- 所有查询与变更操作**必须**通过 ` + "`tool_search(\"module_control\")`" + ` 加载 ` + "`module_control`" + ` 工具并指定 ` + "`module_id: \"legal-practice\"`" + ` 完成。

## 原生业务接口 (` + "`module_control`" + ` / ` + "`action: \"call\"`" + `)
1. **list_cases**（只读）：列出全部案件，可按 ` + "`stage`" + `（` + "`立案|举证|开庭|调解|结案`" + `）筛选。
2. **get_case**（只读）：按 ` + "`case_id`" + `、` + "`case_no`" + `（案号）或 ` + "`project_id`" + ` 查询案件详情、期限与证据。
3. **upsert_case**：新建或更新案件（` + "`title`" + `、` + "`case_no`" + `、` + "`client`" + `、` + "`court`" + `、` + "`stage`" + `、` + "`summary`" + `）；新建时自动创建关联的 ` + "`legal-case`" + ` 项目空间。
4. **add_deadline**：新增开庭或法定期限（` + "`case_id`" + `、` + "`title`" + `、` + "`due_date`" + ` 格式 ` + "`YYYY-MM-DD`" + `、` + "`kind`" + `：` + "`开庭|举证|上诉|保全`" + `）。
5. **complete_deadline**：勾选或取消完成期限（` + "`case_id`" + `、` + "`deadline_id`" + `、` + "`done`" + `）。
6. **add_evidence**：添加案件证据条目（` + "`case_id`" + `、` + "`name`" + `、` + "`category`" + `：` + "`合同|往来函件|财务凭证|公证书`" + `、` + "`verified`" + `）。
7. **upcoming_deadlines**（只读）：按到期日升序返回全部未完成开庭与法定期限及剩余天数。

## 页面与项目联动
- 打开法律案件工作台：` + "`module_control(action: \"open_page\", module_id: \"legal-practice\", page_id: \"legal-hub\")`" + `
- 跳转至案件专属项目面板：` + "`module_control(action: \"open_project\", project_id: \"<project_id>\")`" + `

## English Quick Guide
- Always load ` + "`module_control`" + ` via ` + "`tool_search(\"module_control\")`" + ` and invoke operations on ` + "`module_id: \"legal-practice\"`" + `.
- Use ` + "`upcoming_deadlines`" + ` / ` + "`list_cases`" + ` / ` + "`get_case`" + ` for read-only lookups; use ` + "`upsert_case`" + `, ` + "`add_deadline`" + `, ` + "`complete_deadline`" + `, and ` + "`add_evidence`" + ` for mutations.
- Never touch ` + "`modules_data/legal-practice/cases.json`" + ` directly — the tamper-proof sandbox blocks direct file edits.
`

func init() {
	registerBuiltinModuleInstaller(installLegalPracticeModule)
}

func installLegalPracticeModule(s *Shell) {
	s.RegisterModule(AgentLiteModule{
		ID:          legalModuleID,
		Name:        "法律",
		Version:     "1.0.0",
		Description: "法律案件全流程工作台：案号与审理阶段管理、开庭/法定期限提醒、证据核验清单与关联案件项目空间。",
		Author:      "Agent Lite Legal Practice",
		Categories: []ModuleProjectCategory{
			{
				ID:          legalCategoryID,
				Label:       "法律案件",
				Description: "案号、审理阶段、开庭与法定期限管理",
				SortOrder:   1,
			},
		},
		Pages: []ModulePageSpec{
			{
				ID:       legalHubPageID,
				Title:    "法律案件工作台",
				Subtitle: "在办案件总览、开庭与法定期限追踪、快速立案与证据管理",
				Icon:     "briefcase",
				RenderPage: func(sh *Shell) {
					sh.renderLegalHubPage()
				},
			},
		},
		Actions: []ModuleActionSpec{
			{
				Name:        "list_cases",
				Description: "列出法律案件列表，可选按审理阶段筛选（立案|举证|开庭|调解|结案）",
				ParamsHint:  `{"stage":"举证"}`,
				ReadOnly:    true,
			},
			{
				Name:        "get_case",
				Description: "按 case_id、case_no（案号）或 project_id 获取案件完整详情（含期限与证据）",
				ParamsHint:  `{"case_id":"case-2026-sh-1288","case_no":"(2026)沪01民初1288号","project_id":"legal-proj-sh1288"}`,
				ReadOnly:    true,
			},
			{
				Name:        "upsert_case",
				Description: "创建或更新法律案件；新建时若未传 project_id 将自动创建关联的法律案件项目空间",
				ParamsHint:  `{"title":"...","case_no":"(2026)沪01民初...","client":"...","court":"...","stage":"立案","summary":"..."}`,
				ReadOnly:    false,
			},
			{
				Name:        "add_deadline",
				Description: "为指定案件新增开庭或法定期限（YYYY-MM-DD）",
				ParamsHint:  `{"case_id":"...","title":"一审开庭","due_date":"2026-12-20","kind":"开庭|举证|上诉|保全"}`,
				ReadOnly:    false,
			},
			{
				Name:        "complete_deadline",
				Description: "标记指定案件期限为已完成或未完成",
				ParamsHint:  `{"case_id":"...","deadline_id":"...","done":true}`,
				ReadOnly:    false,
			},
			{
				Name:        "add_evidence",
				Description: "为指定案件添加证据条目（合同|往来函件|财务凭证|公证书）",
				ParamsHint:  `{"case_id":"...","name":"...","category":"合同","verified":false}`,
				ReadOnly:    false,
			},
			{
				Name:        "upcoming_deadlines",
				Description: "按到期日升序返回全部未完成的开庭与法定期限及剩余天数",
				ParamsHint:  `{"limit":20}`,
				ReadOnly:    true,
			},
		},
		SkillName:          legalModuleID,
		SkillMarkdown:      legalPracticeSkillMarkdown,
		RenderProjectPanel: func(sh *Shell, p memory.ProjectMeta) { sh.renderLegalProjectPanel(p) },
		HandleAction: func(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return s.handleLegalAction(ctx, action, payload)
		},
	})
}

// ==================== NATIVE ACTION DISPATCH ====================

func legalStrArg(payload map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := payload[k]; ok && v != nil {
			if str, ok := v.(string); ok {
				if trimmed := strings.TrimSpace(str); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func legalBoolArg(payload map[string]any, key string, defaultVal bool) bool {
	if payload == nil {
		return defaultVal
	}
	v, ok := payload[key]
	if !ok || v == nil {
		return defaultVal
	}
	if b, ok := v.(bool); ok {
		return b
	}
	if str, ok := v.(string); ok {
		switch strings.ToLower(strings.TrimSpace(str)) {
		case "true", "1", "yes":
			return true
		case "false", "0", "no":
			return false
		}
	}
	return defaultVal
}

func legalIntArg(payload map[string]any, key string, defaultVal int) int {
	if payload == nil {
		return defaultVal
	}
	v, ok := payload[key]
	if !ok || v == nil {
		return defaultVal
	}
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return defaultVal
}

func (s *Shell) legalInvalidate() {
	if s.panel != nil {
		s.panel.Update(func() {
			s.invalidate()
			if s.console.win != nil && s.console.win.IsVisible() {
				s.console.win.Update(func() {})
			}
		})
		return
	}
	s.invalidate()
}

func (s *Shell) handleLegalAction(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
	store := s.legalStore()
	if payload == nil {
		payload = map[string]any{}
	}

	switch strings.TrimSpace(action) {
	case "list_cases":
		stage := legalStrArg(payload, "stage")
		if stage != "" && stage != "all" && stage != "全部" && !isValidLegalStage(stage) {
			return ModuleActionResult{}, fmt.Errorf("invalid stage %q (allowed: %s)", stage, strings.Join(legalStages, "/"))
		}
		cases := store.List(stage)
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("共找到 %d 件法律案件", len(cases)),
			Data: map[string]any{
				"cases": cases,
				"count": len(cases),
			},
		}, nil

	case "get_case":
		caseID := legalStrArg(payload, "case_id", "id")
		caseNo := legalStrArg(payload, "case_no")
		projectID := legalStrArg(payload, "project_id")
		if caseID == "" && caseNo == "" && projectID == "" {
			return ModuleActionResult{}, errors.New("case_id, case_no, or project_id is required")
		}
		c, ok := store.Get(caseID, caseNo, projectID)
		if !ok {
			return ModuleActionResult{}, fmt.Errorf("legal case not found")
		}
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已获取案件：%s（%s）", c.Title, c.CaseNo),
			Data: map[string]any{
				"case": c,
			},
		}, nil

	case "upsert_case":
		in := LegalCase{
			ID:        legalStrArg(payload, "case_id", "id"),
			ProjectID: legalStrArg(payload, "project_id"),
			CaseNo:    legalStrArg(payload, "case_no"),
			Title:     legalStrArg(payload, "title"),
			Client:    legalStrArg(payload, "client"),
			Court:     legalStrArg(payload, "court"),
			Stage:     legalStrArg(payload, "stage"),
			Summary:   legalStrArg(payload, "summary"),
		}
		c, created, err := store.Upsert(in)
		if err != nil {
			return ModuleActionResult{}, err
		}
		if strings.TrimSpace(c.ProjectID) == "" && s.mem != nil {
			if pid := s.ensureLegalProjectForCase(&c); pid != "" {
				c.ProjectID = pid
				c, _, _ = store.Upsert(c)
			}
		}
		s.legalInvalidate()
		verb := "已更新案件"
		if created {
			verb = "已新建案件"
		}
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("%s：%s（阶段：%s）", verb, c.Title, c.Stage),
			Data: map[string]any{
				"case":       c,
				"created":    created,
				"project_id": c.ProjectID,
			},
		}, nil

	case "add_deadline":
		caseID := legalStrArg(payload, "case_id", "id")
		caseNo := legalStrArg(payload, "case_no")
		projectID := legalStrArg(payload, "project_id")
		dl := LegalDeadline{
			Title:   legalStrArg(payload, "title"),
			DueDate: legalStrArg(payload, "due_date", "due"),
			Kind:    legalStrArg(payload, "kind"),
			Done:    legalBoolArg(payload, "done", false),
		}
		c, added, err := store.AddDeadline(caseID, caseNo, projectID, dl)
		if err != nil {
			return ModuleActionResult{}, err
		}
		s.legalInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已为「%s」添加期限：%s（%s · %s）", c.Title, added.Title, added.DueDate, added.Kind),
			Data: map[string]any{
				"case_id":  c.ID,
				"deadline": added,
				"case":     c,
			},
		}, nil

	case "complete_deadline":
		caseID := legalStrArg(payload, "case_id", "id")
		deadlineID := legalStrArg(payload, "deadline_id")
		done := legalBoolArg(payload, "done", true)
		c, updated, err := store.SetDeadlineDone(caseID, deadlineID, done)
		if err != nil {
			return ModuleActionResult{}, err
		}
		s.legalInvalidate()
		statusTxt := "已完成"
		if !updated.Done {
			statusTxt = "未完成"
		}
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已将期限「%s」标记为%s", updated.Title, statusTxt),
			Data: map[string]any{
				"case_id":  c.ID,
				"deadline": updated,
			},
		}, nil

	case "add_evidence":
		caseID := legalStrArg(payload, "case_id", "id")
		caseNo := legalStrArg(payload, "case_no")
		projectID := legalStrArg(payload, "project_id")
		ev := LegalEvidence{
			Name:     legalStrArg(payload, "name", "title"),
			Category: legalStrArg(payload, "category"),
			Verified: legalBoolArg(payload, "verified", false),
		}
		c, added, err := store.AddEvidence(caseID, caseNo, projectID, ev)
		if err != nil {
			return ModuleActionResult{}, err
		}
		s.legalInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已为「%s」添加证据：%s（%s）", c.Title, added.Name, added.Category),
			Data: map[string]any{
				"case_id":  c.ID,
				"evidence": added,
				"case":     c,
			},
		}, nil

	case "upcoming_deadlines":
		items := store.UpcomingDeadlines(false)
		if limit := legalIntArg(payload, "limit", 0); limit > 0 && len(items) > limit {
			items = items[:limit]
		}
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("共有 %d 项待办开庭与法定期限", len(items)),
			Data: map[string]any{
				"deadlines": items,
				"count":     len(items),
			},
		}, nil

	default:
		return ModuleActionResult{}, fmt.Errorf("unknown legal-practice action %q", action)
	}
}

// ==================== UI HELPERS ====================

func legalDeadlineKindColors(kind string, accent theme.SeedPalette) (style.Color, style.Color) {
	switch kind {
	case "开庭":
		return theme.ErrBg, theme.ErrFg
	case "上诉":
		return theme.WaitBg, theme.WaitFg
	case "保全":
		return theme.RunBg, theme.RunFg
	default: // 举证
		return accent.Container, accent.OnContainer
	}
}

func legalDaysBadge(dl LegalDeadline, now time.Time) (string, style.Color, style.Color) {
	if dl.Done {
		return "已完成", theme.OkBg, theme.OkFg
	}
	days, ok := legalDaysRemaining(dl.DueDate, now)
	if !ok {
		return dl.DueDate, theme.Paper2, theme.Ink2
	}
	switch {
	case days < 0:
		return fmt.Sprintf("已逾期 %d 天", -days), theme.ErrBg, theme.ErrFg
	case days == 0:
		return "今日到期", theme.ErrBg, theme.ErrFg
	case days <= 3:
		return fmt.Sprintf("剩 %d 天", days), theme.WaitBg, theme.WaitFg
	default:
		return fmt.Sprintf("剩 %d 天", days), theme.Paper2, theme.Ink2
	}
}

func (s *Shell) renderLegalStagePills(keyPrefix string, caseID, currentStage string, onSelect func(string)) {
	accent := s.consoleAccent()
	ui.Row().Key(keyPrefix+"-stages").Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
		for _, stage := range legalStages {
			stage := stage
			active := currentStage == stage
			bg, fg, fw := theme.SurfaceContainer, theme.Ink2, style.Weight(500)
			if active {
				if stage == "结案" {
					bg, fg, fw = theme.OkBg, theme.OkFg, style.Weight(600)
				} else {
					bg, fg, fw = accent.Container, accent.OnContainer, style.Weight(600)
				}
			}
			ui.Box().Key(keyPrefix+"-st-"+stage).Style(
				style.Padding(4, 11), style.Radius(999), style.Background(bg),
				style.Hover(style.Background(func() style.Color {
					if active {
						return bg
					}
					return theme.SurfaceHigh
				}())),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(stage).Children(func() {
				ui.Text(stage).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
			}).OnClick(func() {
				if stage == currentStage {
					return
				}
				onSelect(stage)
			})
		}
	})
}

// ==================== PROJECT DETAIL PANEL (RenderProjectPanel) ====================

func (s *Shell) renderLegalProjectPanel(p memory.ProjectMeta) {
	accent := s.consoleAccent()
	store := s.legalStore()
	st := legalUI(s)
	now := store.now()

	c, found := store.Get("", "", p.ID)
	if !found {
		// Automatically bind newly created legal-case projects to an isolated LegalCase record.
		created, _, err := store.Upsert(LegalCase{
			ProjectID: p.ID,
			Title:     p.Title,
			Stage:     "立案",
			Summary:   p.Description,
		})
		if err != nil {
			ui.Text(s.tr("案件数据初始化失败：", "Failed to initialize legal case: ")+err.Error()).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
			return
		}
		c = created
	}

	// 1. Header & Case Metadata Strip
	ui.Row().Key("lp-hd-"+c.ID).Style(style.Align(style.Center), style.Gap(8)).Children(func() {
		ui.Icon(lucide.Briefcase()).Style(style.FontSize(16), style.TextColor(accent.Primary), style.NoShrink(true))
		ui.Text(s.tr("法律案件档案", "Legal Case Dossier")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
		if c.CaseNo != "" {
			s.consolePill(c.CaseNo, accent.Container, accent.OnContainer)
		}
		ui.Spacer()
		s.consoleQuietBtn("lp-go-hub-"+c.ID, s.tr("法律案件工作台 →", "Legal Hub →"), func() {
			s.console.activeModuleID = legalModuleID
			s.console.activeModulePageID = legalHubPageID
			s.consoleSwitchView(cViewModulePage)
		})
	})

	// Metadata Strip (案号 / 当事人 / 管辖法院)
	ui.Row().Key("lp-meta-"+c.ID).Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
		metaCell := func(k, lbl, val string) {
			if strings.TrimSpace(val) == "" {
				val = s.tr("待补充", "TBD")
			}
			ui.Column().Key(k).Style(
				style.Grow(1), style.MinWidth(0), style.Padding(10, 12), style.Radius(12), style.Gap(3),
				style.Background(theme.Paper2),
			).Children(func() {
				ui.Text(lbl).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				ui.Text(val).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
			})
		}
		metaCell("lp-m-no-"+c.ID, s.tr("案号", "Case No."), c.CaseNo)
		metaCell("lp-m-cli-"+c.ID, s.tr("当事人 / 客户", "Client"), c.Client)
		metaCell("lp-m-crt-"+c.ID, s.tr("管辖法院", "Court"), c.Court)
	})

	if strings.TrimSpace(c.Summary) != "" {
		ui.Box().Key("lp-sum-"+c.ID).Style(style.Padding(10, 12), style.Radius(12), style.Background(theme.SurfaceLow)).Children(func() {
			ui.Text(c.Summary).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
		})
	}

	// Stage Pills (立案 → 举证 → 开庭 → 调解 → 结案)
	ui.Row().Key("lp-stage-bar-"+c.ID).Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
		ui.Text(s.tr("审理阶段：", "Stage:")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
		s.renderLegalStagePills("lp-"+c.ID, c.ID, c.Stage, func(nextStage string) {
			if _, err := store.SetStage(c.ID, nextStage); err != nil {
				s.viewsSetNotice(err.Error())
				return
			}
			s.viewsSetNotice(fmt.Sprintf(s.tr("审理阶段已切换为「%s」", "Stage updated to %s"), nextStage))
			s.invalidate()
		})
	})

	// 2. 开庭与法定期限 Section
	openDeadlines := 0
	for _, dl := range c.Deadlines {
		if !dl.Done {
			openDeadlines++
		}
	}
	ui.Column().Key("lp-dl-box-"+c.ID).Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(8),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Icon(lucide.CalendarClock()).Style(style.FontSize(14.5), style.TextColor(accent.Primary))
			ui.Text(fmt.Sprintf(s.tr("开庭与法定期限（待办 %d / 共 %d）", "Hearings & Deadlines (%d open / %d)"), openDeadlines, len(c.Deadlines))).Style(
				style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
			)
			ui.Spacer()
			dlOpen := st.dlFormCaseID == c.ID
			btnLbl := s.tr("+ 添加期限", "+ Add Deadline")
			if dlOpen {
				btnLbl = s.tr("收起", "Close")
			}
			s.consoleQuietBtn("lp-dl-toggle-"+c.ID, btnLbl, func() {
				if st.dlFormCaseID == c.ID {
					st.dlFormCaseID = ""
				} else {
					st.dlFormCaseID = c.ID
					if strings.TrimSpace(st.dlDraftDate) == "" {
						s.setStr("legal:dl:date", &st.dlDraftDate, now.AddDate(0, 0, 7).Format("2006-01-02"))
					}
					if st.dlDraftKind == "" {
						st.dlDraftKind = "开庭"
					}
				}
				s.invalidate()
			})
		})

		if st.dlFormCaseID == c.ID {
			submitDeadline := func() {
				title := strings.TrimSpace(s.strSig("legal:dl:title", &st.dlDraftTitle).Peek())
				due := strings.TrimSpace(s.strSig("legal:dl:date", &st.dlDraftDate).Peek())
				if due == "" {
					due = now.AddDate(0, 0, 7).Format("2006-01-02")
				}
				_, _, err := store.AddDeadline(c.ID, "", "", LegalDeadline{
					Title:   title,
					DueDate: due,
					Kind:    st.dlDraftKind,
				})
				if err != nil {
					s.viewsSetNotice(err.Error())
					return
				}
				s.setStr("legal:dl:title", &st.dlDraftTitle, "")
				st.dlFormCaseID = ""
				s.viewsSetNotice(s.tr("已添加法定期限", "Deadline added"))
				s.invalidate()
			}
			ui.Column().Key("lp-dl-form-"+c.ID).Style(
				style.Padding(10, 12), style.Radius(10), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Gap(8)).Children(func() {
					s.bindInput("legal:dl:title", &st.dlDraftTitle, nil).
						Placeholder(s.tr("期限名称（如：一审开庭 / 举证截止）", "Deadline title")).
						OnSubmit(submitDeadline).Key("lp-dl-in-title").Style(style.Grow(2), s.consoleInputStyle())
					s.bindInput("legal:dl:date", &st.dlDraftDate, nil).
						Placeholder("YYYY-MM-DD").
						OnSubmit(submitDeadline).Key("lp-dl-in-date").Style(style.Grow(1), s.consoleInputStyle())
				})
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("类型：", "Kind:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					for _, k := range legalDeadlineKinds {
						k := k
						active := st.dlDraftKind == k
						bg, fg := theme.SurfaceContainer, theme.Ink2
						if active {
							bg, fg = legalDeadlineKindColors(k, accent)
						}
						ui.Box().Key("lp-dlk-"+k).Style(
							style.Padding(3, 10), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(k).Children(func() {
							ui.Text(k).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg))
						}).OnClick(func() {
							st.dlDraftKind = k
							s.invalidate()
						})
					}
					ui.Spacer()
					s.consolePrimaryBtn("lp-dl-save-"+c.ID, s.tr("保存期限", "Save Deadline"), submitDeadline)
				})
			})
		}

		if len(c.Deadlines) == 0 {
			ui.Text(s.tr("暂无法定期限记录，点击右上角「+ 添加期限」录入。", "No deadlines yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		for _, dl := range c.Deadlines {
			dl := dl
			kBg, kFg := legalDeadlineKindColors(dl.Kind, accent)
			badgeTxt, bBg, bFg := legalDaysBadge(dl, now)
			ui.Row().Key("lp-dl-row-"+dl.ID).Style(
				style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Hover(style.Background(theme.SurfaceLow)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(dl.Title).Children(func() {
				chkBg := theme.Paper2
				if dl.Done {
					chkBg = accent.Primary
				}
				ui.Box().Style(style.Width(16), style.Height(16), style.Radius(5), style.Background(chkBg), style.BorderWidth(1), style.BorderColor(theme.Line), style.NoShrink(true)).Children(func() {
					if dl.Done {
						ui.Icon(iconCheck).Style(style.FontSize(10), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin))
					}
				})
				s.consolePill(dl.Kind, kBg, kFg)
				fg := theme.Ink
				if dl.Done {
					fg = theme.Ink3
				}
				ui.Text(dl.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(fg), style.Grow(1))
				ui.Text(dl.DueDate).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3), style.NoShrink(true))
				s.consolePill(badgeTxt, bBg, bFg)
			}).OnClick(func() {
				_, _, _ = store.SetDeadlineDone(c.ID, dl.ID, !dl.Done)
				s.invalidate()
			})
		}
	})

	// 3. 证据清单 Section
	verifiedCount := 0
	for _, ev := range c.Evidences {
		if ev.Verified {
			verifiedCount++
		}
	}
	ui.Column().Key("lp-ev-box-"+c.ID).Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(8),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Icon(lucide.ShieldCheck()).Style(style.FontSize(14.5), style.TextColor(accent.Primary))
			ui.Text(fmt.Sprintf(s.tr("证据清单（已核验 %d / 共 %d）", "Evidence List (%d verified / %d)"), verifiedCount, len(c.Evidences))).Style(
				style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
			)
			ui.Spacer()
			evOpen := st.evFormCaseID == c.ID
			btnLbl := s.tr("+ 添加证据", "+ Add Evidence")
			if evOpen {
				btnLbl = s.tr("收起", "Close")
			}
			s.consoleQuietBtn("lp-ev-toggle-"+c.ID, btnLbl, func() {
				if st.evFormCaseID == c.ID {
					st.evFormCaseID = ""
				} else {
					st.evFormCaseID = c.ID
					if st.evDraftCat == "" {
						st.evDraftCat = "合同"
					}
				}
				s.invalidate()
			})
		})

		if st.evFormCaseID == c.ID {
			submitEvidence := func() {
				name := strings.TrimSpace(s.strSig("legal:ev:name", &st.evDraftName).Peek())
				_, _, err := store.AddEvidence(c.ID, "", "", LegalEvidence{
					Name:     name,
					Category: st.evDraftCat,
					Verified: false,
				})
				if err != nil {
					s.viewsSetNotice(err.Error())
					return
				}
				s.setStr("legal:ev:name", &st.evDraftName, "")
				st.evFormCaseID = ""
				s.viewsSetNotice(s.tr("已添加证据条目", "Evidence added"))
				s.invalidate()
			}
			ui.Column().Key("lp-ev-form-"+c.ID).Style(
				style.Padding(10, 12), style.Radius(10), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				s.bindInput("legal:ev:name", &st.evDraftName, nil).
					Placeholder(s.tr("证据名称（如：《补充协议》原件、转账凭证）", "Evidence name")).
					OnSubmit(submitEvidence).Key("lp-ev-in-name").Style(style.Width(style.Fill), s.consoleInputStyle())
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("分类：", "Category:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					for _, cat := range legalEvidenceCategories {
						cat := cat
						active := st.evDraftCat == cat
						bg, fg := theme.SurfaceContainer, theme.Ink2
						if active {
							bg, fg = accent.Container, accent.OnContainer
						}
						ui.Box().Key("lp-evc-"+cat).Style(
							style.Padding(3, 10), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(cat).Children(func() {
							ui.Text(cat).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg))
						}).OnClick(func() {
							st.evDraftCat = cat
							s.invalidate()
						})
					}
					ui.Spacer()
					s.consolePrimaryBtn("lp-ev-save-"+c.ID, s.tr("保存证据", "Save Evidence"), submitEvidence)
				})
			})
		}

		if len(c.Evidences) == 0 {
			ui.Text(s.tr("暂无证据记录，点击右上角「+ 添加证据」录入。", "No evidence items yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		for _, ev := range c.Evidences {
			ev := ev
			ui.Row().Key("lp-ev-row-"+ev.ID).Style(
				style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Hover(style.Background(theme.SurfaceLow)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(ev.Name).Children(func() {
				s.consolePill(ev.Category, theme.SurfaceContainer, theme.Ink2)
				ui.Text(ev.Name).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.Grow(1))
				if ev.Verified {
					s.consolePill(s.tr("已核验", "Verified"), theme.OkBg, theme.OkFg)
				} else {
					s.consolePill(s.tr("待核验", "Unverified"), theme.Paper2, theme.Ink3)
				}
			}).OnClick(func() {
				_, _, _ = store.SetEvidenceVerified(c.ID, ev.ID, !ev.Verified)
				s.invalidate()
			})
		}
	})
}

// ==================== DEDICATED BOARD PAGE (legal-hub) ====================

func (s *Shell) renderLegalHubPage() {
	accent := s.consoleAccent()
	store := s.legalStore()
	st := legalUI(s)
	now := store.now()

	allCases := store.List("")
	upcoming := store.UpcomingDeadlines(false)

	// Compute KPI metrics
	activeCases, closedCases := 0, 0
	totalEvidences, verifiedEvidences := 0, 0
	dueWithin7Days := 0
	for _, c := range allCases {
		if c.Stage == "结案" {
			closedCases++
		} else {
			activeCases++
		}
		totalEvidences += len(c.Evidences)
		for _, ev := range c.Evidences {
			if ev.Verified {
				verifiedEvidences++
			}
		}
	}
	for _, item := range upcoming {
		if item.DaysLeft <= 7 {
			dueWithin7Days++
		}
	}

	// 1. Top KPI Strip
	ui.Row().Key("lh-kpis").Style(style.Gap(12), style.Width(style.Fill)).Children(func() {
		s.consoleKPITile(
			"lh-kpi-cases",
			s.tr("在办案件", "Active Cases"),
			fmt.Sprint(activeCases),
			fmt.Sprintf(s.tr("总计 %d 件 · 已结案 %d 件", "%d total · %d closed"), len(allCases), closedCases),
		)
		s.consoleKPITile(
			"lh-kpi-dl",
			s.tr("待办期限", "Open Deadlines"),
			fmt.Sprint(len(upcoming)),
			fmt.Sprintf(s.tr("7 日内到期 %d 项", "%d due within 7d"), dueWithin7Days),
		)
		s.consoleKPITile(
			"lh-kpi-ev",
			s.tr("已核验证据", "Verified Evidence"),
			fmt.Sprint(verifiedEvidences),
			fmt.Sprintf(s.tr("累计收录 %d 份证据", "%d total items"), totalEvidences),
		)
	})

	// 2. Filter Bar + Quick "+ 新建案件" Trigger
	ui.Row().Key("lh-toolbar").Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
		filterPill := func(id, lbl string) {
			active := st.stageFilter == id || (id == "all" && st.stageFilter == "")
			bg, fg, fw := theme.SurfaceContainer, theme.Ink2, style.Weight(500)
			if active {
				bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
			}
			ui.Box().Key("lh-flt-"+id).Style(
				style.Padding(5, 12), style.Radius(999), style.Background(bg),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(lbl).Children(func() {
				ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
			}).OnClick(func() {
				st.stageFilter = id
				s.invalidate()
			})
		}
		filterPill("all", fmt.Sprintf(s.tr("全部 (%d)", "All (%d)"), len(allCases)))
		for _, stage := range legalStages {
			filterPill(stage, stage)
		}
		ui.Spacer()
		s.consolePrimaryBtn("lh-new-case-btn", s.tr("+ 新建案件", "+ New Case"), func() {
			st.newCaseOpen = !st.newCaseOpen
			s.invalidate()
		})
	})

	// Inline "+ 新建案件" Form
	if st.newCaseOpen {
		s.consoleCard("lh-new-case-form", func() {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Text(s.tr("快速立案 · 新建法律案件", "New Legal Case")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Spacer()
				ui.Text(s.tr("自动同步创建「法律案件」项目空间", "Auto-links a Legal Case project space")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			ui.Row().Style(style.Gap(10)).Children(func() {
				s.bindInput("legal:new:title", &st.newCaseTitle, nil).
					Placeholder(s.tr("案件名称（必填，如：XX 买卖合同纠纷案）", "Case title (required)")).
					Key("lh-nc-title").Style(style.Grow(2), s.consoleInputStyle())
				s.bindInput("legal:new:caseno", &st.newCaseNo, nil).
					Placeholder(s.tr("案号（如：(2026)沪01民初...）", "Case No.")).
					Key("lh-nc-caseno").Style(style.Grow(1), s.consoleInputStyle())
			})
			ui.Row().Style(style.Gap(10)).Children(func() {
				s.bindInput("legal:new:client", &st.newCaseClient, nil).
					Placeholder(s.tr("当事人 / 客户", "Client")).
					Key("lh-nc-client").Style(style.Grow(1), s.consoleInputStyle())
				s.bindInput("legal:new:court", &st.newCaseCourt, nil).
					Placeholder(s.tr("管辖法院 / 仲裁委", "Court / Tribunal")).
					Key("lh-nc-court").Style(style.Grow(1), s.consoleInputStyle())
			})
			s.bindInput("legal:new:summary", &st.newCaseSummary, nil).
				Placeholder(s.tr("案情摘要、标的额或争议焦点（可选）", "Case summary (optional)")).
				Key("lh-nc-summary").Style(style.Width(style.Fill), s.consoleInputStyle())

			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Text(s.tr("初始阶段：", "Initial stage:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
				for _, stage := range legalStages {
					stage := stage
					active := st.newCaseStage == stage
					bg, fg := theme.Paper2, theme.Ink2
					if active {
						bg, fg = accent.Container, accent.OnContainer
					}
					ui.Box().Key("lh-ncs-"+stage).Style(
						style.Padding(4, 10), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(stage).Children(func() {
						ui.Text(stage).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
					}).OnClick(func() {
						st.newCaseStage = stage
						s.invalidate()
					})
				}
				ui.Spacer()
				s.consoleQuietBtn("lh-nc-cancel", s.tr("取消", "Cancel"), func() {
					st.newCaseOpen = false
					s.invalidate()
				})
				s.consolePrimaryBtn("lh-nc-submit", s.tr("创建案件", "Create Case"), func() {
					title := strings.TrimSpace(s.strSig("legal:new:title", &st.newCaseTitle).Peek())
					caseNo := strings.TrimSpace(s.strSig("legal:new:caseno", &st.newCaseNo).Peek())
					client := strings.TrimSpace(s.strSig("legal:new:client", &st.newCaseClient).Peek())
					court := strings.TrimSpace(s.strSig("legal:new:court", &st.newCaseCourt).Peek())
					summary := strings.TrimSpace(s.strSig("legal:new:summary", &st.newCaseSummary).Peek())
					if title == "" {
						s.viewsSetNotice(s.tr("请输入案件名称", "Please enter a case title"))
						return
					}
					_, err := s.handleLegalAction(context.Background(), "upsert_case", map[string]any{
						"title":   title,
						"case_no": caseNo,
						"client":  client,
						"court":   court,
						"stage":   st.newCaseStage,
						"summary": summary,
					})
					if err != nil {
						s.viewsSetNotice(err.Error())
						return
					}
					s.setStr("legal:new:title", &st.newCaseTitle, "")
					s.setStr("legal:new:caseno", &st.newCaseNo, "")
					s.setStr("legal:new:client", &st.newCaseClient, "")
					s.setStr("legal:new:court", &st.newCaseCourt, "")
					s.setStr("legal:new:summary", &st.newCaseSummary, "")
					st.newCaseStage = "立案"
					st.newCaseOpen = false
					s.viewsSetNotice(s.tr("已创建法律案件并关联项目空间", "Legal case & linked project created"))
					s.invalidate()
				})
			})
		})
	}

	// 3. Upcoming Court Hearings & Statutory Deadlines Across All Cases
	s.consoleCard("lh-upcoming-card", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Icon(lucide.CalendarClock()).Style(style.FontSize(15), style.TextColor(accent.Primary))
			ui.Text(s.tr("近期开庭与法定期限", "Upcoming Hearings & Deadlines")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
			s.consolePill(fmt.Sprint(len(upcoming)), accent.Container, accent.OnContainer)
			ui.Spacer()
			ui.Text(s.tr("按到期日升序 · 点击可勾选完成", "Sorted by due date · click to complete")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		})
		if len(upcoming) == 0 {
			ui.Text(s.tr("当前无待办开庭或法定期限。", "No open hearings or deadlines.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		for _, item := range upcoming {
			item := item
			kBg, kFg := legalDeadlineKindColors(item.Deadline.Kind, accent)
			badgeTxt, bBg, bFg := legalDaysBadge(item.Deadline, now)
			ui.Row().Key("lh-up-"+item.CaseID+"-"+item.Deadline.ID).Style(
				style.Padding(9, 12), style.Radius(11), style.Gap(8), style.Align(style.Center),
				style.Background(theme.Paper2), style.Hover(style.Background(theme.SurfaceHigh)),
			).Children(func() {
				ui.Box().Key("lh-up-chk-"+item.CaseID+"-"+item.Deadline.ID).Style(
					style.Width(16), style.Height(16), style.Radius(5), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Outline), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("完成 ", "Complete ") + item.Deadline.Title).OnClick(func() {
					_, _, _ = store.SetDeadlineDone(item.CaseID, item.Deadline.ID, true)
					s.invalidate()
				})
				s.consolePill(item.Deadline.Kind, kBg, kFg)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(item.Deadline.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					meta := item.CaseTitle
					if item.CaseNo != "" {
						meta = item.CaseNo + " · " + meta
					}
					ui.Text(meta).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				ui.Text(item.Deadline.DueDate).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink2), style.NoShrink(true))
				s.consolePill(badgeTxt, bBg, bFg)
				s.consoleQuietBtn("lh-up-go-"+item.CaseID+"-"+item.Deadline.ID, s.tr("案件", "Case"), func() {
					if c, ok := store.Get(item.CaseID, "", ""); ok {
						s.openLegalCaseProject(c)
					}
				})
			})
		}
	})

	// 4. Active Cases List
	filtered := store.List(st.stageFilter)
	s.consoleCard("lh-cases-card", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Icon(lucide.Briefcase()).Style(style.FontSize(15), style.TextColor(accent.Primary))
			ui.Text(fmt.Sprintf(s.tr("案件列表（%d）", "Cases (%d)"), len(filtered))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Text(s.tr("独立受保护存储 · modules_data/legal-practice/cases.json", "Tamper-proof isolated store")).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
		})
		if len(filtered) == 0 {
			ui.Text(s.tr("当前筛选条件下暂无案件。", "No cases match this stage filter.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		for _, c := range filtered {
			c := c
			openDL, verEv := 0, 0
			for _, dl := range c.Deadlines {
				if !dl.Done {
					openDL++
				}
			}
			for _, ev := range c.Evidences {
				if ev.Verified {
					verEv++
				}
			}
			ui.Column().Key("lh-case-"+c.ID).Style(
				style.Padding(14, 16), style.Radius(14), style.Gap(10),
				style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					if c.CaseNo != "" {
						s.consolePill(c.CaseNo, accent.Container, accent.OnContainer)
					}
					ui.Text(c.Title).Style(style.FontSize(14.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
					s.consoleQuietBtn("lh-enter-"+c.ID, s.tr("进入案件 →", "Open Case →"), func() {
						s.openLegalCaseProject(c)
					})
				})
				metaParts := []string{}
				if c.Client != "" {
					metaParts = append(metaParts, s.tr("当事人：", "Client: ")+c.Client)
				}
				if c.Court != "" {
					metaParts = append(metaParts, s.tr("管辖法院：", "Court: ")+c.Court)
				}
				if len(metaParts) > 0 {
					ui.Text(strings.Join(metaParts, "  ·  ")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
				}
				if c.Summary != "" {
					ui.Text(consoleExcerpt(c.Summary, 110)).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
				}
				ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
					s.renderLegalStagePills("lh-card-"+c.ID, c.ID, c.Stage, func(nextStage string) {
						if _, err := store.SetStage(c.ID, nextStage); err != nil {
							s.viewsSetNotice(err.Error())
							return
						}
						s.invalidate()
					})
					ui.Spacer()
					ui.Text(fmt.Sprintf(
						s.tr("待办期限 %d · 证据已核验 %d/%d", "%d open deadlines · %d/%d evidence verified"),
						openDL, verEv, len(c.Evidences),
					)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				})
			})
		}
	})
}

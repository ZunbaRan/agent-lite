package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/store"
	"agentlite/internal/theme"
)

const bizStoreFilename = "console_biz.json"

// ==================== PERSISTED BUSINESS SLOT DATA TYPES ====================

type bizPRItem struct {
	ID        string `json:"id"`
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Branch    string `json:"branch"`
	Author    string `json:"author"`
	Status    string `json:"status"` // "open" | "review" | "merged"
	DiffStat  string `json:"diff_stat"`
	UpdatedAt string `json:"updated_at"`
}

type bizMilestoneItem struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Owner   string `json:"owner"`
	DueDate string `json:"due_date"`
	Status  string `json:"status"` // "todo" | "in_progress" | "done" | "blocked"
}

type bizDeliverableItem struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Kind      string `json:"kind"`
	Status    string `json:"status"` // "draft" | "review" | "signed"
	UpdatedAt string `json:"updated_at"`
}

type bizKPIItem struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Value string `json:"value"`
	Delta string `json:"delta"`
}

type bizContentItem struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Channel string `json:"channel"`
	Owner   string `json:"owner"`
	Status  string `json:"status"` // "idea" | "writing" | "published"
}

type bizProjectData struct {
	DevPRs       []bizPRItem          `json:"dev_prs,omitempty"`
	Milestones   []bizMilestoneItem   `json:"milestones,omitempty"`
	Deliverables []bizDeliverableItem `json:"deliverables,omitempty"`
	GrowthKPIs   []bizKPIItem         `json:"growth_kpis,omitempty"`
	ContentRows  []bizContentItem     `json:"content_rows,omitempty"`
	Seeded       bool                 `json:"seeded,omitempty"`
}

type bizStoreDisk struct {
	Projects              map[string]*bizProjectData `json:"projects"`
	DomainEnabled         map[string]bool            `json:"domain_enabled,omitempty"`
	ProjectScopes         map[string]string          `json:"project_scopes,omitempty"`
	ProjectDomainOverride map[string]string          `json:"project_domain_override,omitempty"`
	ProjectMembers        map[string][]string        `json:"project_members,omitempty"`
	WorkbenchDirs         map[string]string          `json:"workbench_dirs,omitempty"`
}

// ==================== MERGE-SAFE PER-SHELL BIZ CACHE & FORM STATE ====================

type bizExtState struct {
	mu     sync.Mutex
	loaded bool
	disk   bizStoreDisk
	seq    int

	// ProductDev inline PR form
	prAddOpen bool
	prTitle   string
	prBranch  string
	prAuthor  string

	// ClientDelivery inline milestone & deliverable forms
	msAddOpen    bool
	msTitle      string
	msOwner      string
	msDueDate    string
	delivAddOpen bool
	delivTitle   string
	delivKind    string

	// GrowthCampaign inline content & KPI edit forms
	contentAddOpen bool
	contentTitle   string
	contentChannel string
	contentOwner   string
	kpiEditID      string
	kpiEditValue   string
	kpiEditDelta   string
}

var (
	bizStoreExtMu sync.Mutex
	bizStoreExt   = map[*Shell]*bizExtState{}
)

func bizExt(s *Shell) *bizExtState {
	bizStoreExtMu.Lock()
	defer bizStoreExtMu.Unlock()
	st, ok := bizStoreExt[s]
	if !ok {
		st = &bizExtState{
			disk: bizStoreDisk{Projects: map[string]*bizProjectData{}},
		}
		bizStoreExt[s] = st
	}
	return st
}

func (s *Shell) bizNow() time.Time {
	if s.data != nil {
		return s.data.Now()
	}
	return time.Now()
}

func (s *Shell) bizTimestamp() string {
	return s.bizNow().Format("01-02 15:04")
}

func (s *Shell) bizDiskPath() string {
	if s.dir != nil {
		return filepath.Join(s.dir.Path(), bizStoreFilename)
	}
	if strings.TrimSpace(s.agentDir) != "" {
		return filepath.Join(strings.TrimSpace(s.agentDir), bizStoreFilename)
	}
	return ""
}

func (s *Shell) bizLoadLocked(st *bizExtState) {
	if st.loaded {
		return
	}
	st.loaded = true
	if st.disk.Projects == nil {
		st.disk.Projects = map[string]*bizProjectData{}
	}
	var disk bizStoreDisk
	if s.dir != nil {
		if err := s.dir.Load(bizStoreFilename, &disk); err == nil {
			if disk.Projects == nil {
				disk.Projects = map[string]*bizProjectData{}
			}
			st.disk = disk
		}
		return
	}
	if p := s.bizDiskPath(); p != "" {
		b, err := os.ReadFile(p)
		if err == nil {
			if err := json.Unmarshal(b, &disk); err == nil {
				if disk.Projects == nil {
					disk.Projects = map[string]*bizProjectData{}
				}
				st.disk = disk
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return
		}
	}
}

// ==================== PERSISTED DOMAIN / PROJECT / WORKBENCH META ====================

func (s *Shell) bizLoadMetaMaps() (domainEnabled map[string]bool, scopes map[string]string, domainOverrides map[string]string, members map[string][]string) {
	st := bizExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.bizLoadLocked(st)

	domainEnabled = map[string]bool{
		"product-dev":     true,
		"client-delivery": true,
		"growth-campaign": true,
		"general":         true,
	}
	for k, v := range st.disk.DomainEnabled {
		if k != "general" {
			domainEnabled[k] = v
		}
	}
	scopes = map[string]string{}
	for k, v := range st.disk.ProjectScopes {
		scopes[k] = v
	}
	domainOverrides = map[string]string{}
	for k, v := range st.disk.ProjectDomainOverride {
		domainOverrides[k] = v
	}
	members = map[string][]string{}
	for k, v := range st.disk.ProjectMembers {
		members[k] = slices.Clone(v)
	}
	return domainEnabled, scopes, domainOverrides, members
}

func (s *Shell) bizSetDomainEnabled(domainID string, enabled bool) error {
	if domainID == "" || domainID == "general" {
		return nil
	}
	st := bizExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.bizLoadLocked(st)
	if st.disk.DomainEnabled == nil {
		st.disk.DomainEnabled = map[string]bool{}
	}
	st.disk.DomainEnabled[domainID] = enabled
	return s.bizSaveLocked(st)
}

func (s *Shell) bizSetProjectScope(projID, scope string) error {
	projID = strings.TrimSpace(projID)
	if projID == "" {
		return nil
	}
	st := bizExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.bizLoadLocked(st)
	if st.disk.ProjectScopes == nil {
		st.disk.ProjectScopes = map[string]string{}
	}
	st.disk.ProjectScopes[projID] = scope
	return s.bizSaveLocked(st)
}

func (s *Shell) bizSetProjectDomainOverride(projID, domainID string) error {
	projID = strings.TrimSpace(projID)
	if projID == "" {
		return nil
	}
	st := bizExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.bizLoadLocked(st)
	if st.disk.ProjectDomainOverride == nil {
		st.disk.ProjectDomainOverride = map[string]string{}
	}
	st.disk.ProjectDomainOverride[projID] = domainID
	return s.bizSaveLocked(st)
}

func (s *Shell) bizSetProjectMembers(projID string, list []string) error {
	projID = strings.TrimSpace(projID)
	if projID == "" {
		return nil
	}
	st := bizExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.bizLoadLocked(st)
	if st.disk.ProjectMembers == nil {
		st.disk.ProjectMembers = map[string][]string{}
	}
	st.disk.ProjectMembers[projID] = slices.Clone(list)
	return s.bizSaveLocked(st)
}

func (s *Shell) bizWorkbenchDir(sessID string) string {
	sessID = strings.TrimSpace(sessID)
	if sessID == "" {
		return ""
	}
	st := bizExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.bizLoadLocked(st)
	return strings.TrimSpace(st.disk.WorkbenchDirs[sessID])
}

func (s *Shell) bizSetWorkbenchDir(sessID, dir string) error {
	sessID = strings.TrimSpace(sessID)
	dir = strings.TrimSpace(dir)
	if sessID == "" {
		return nil
	}
	st := bizExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	s.bizLoadLocked(st)
	if st.disk.WorkbenchDirs == nil {
		st.disk.WorkbenchDirs = map[string]string{}
	}
	if dir == "" {
		delete(st.disk.WorkbenchDirs, sessID)
	} else {
		st.disk.WorkbenchDirs[sessID] = dir
	}
	return s.bizSaveLocked(st)
}

func (s *Shell) bizDeleteWorkbenchDir(sessID string) error {
	return s.bizSetWorkbenchDir(sessID, "")
}

func (s *Shell) bizSaveLocked(st *bizExtState) error {
	if st.disk.Projects == nil {
		st.disk.Projects = map[string]*bizProjectData{}
	}
	if s.dir != nil {
		return s.dir.Save(bizStoreFilename, st.disk)
	}
	if p := s.bizDiskPath(); p != "" {
		b, err := json.MarshalIndent(st.disk, "", "  ")
		if err != nil {
			return err
		}
		return store.WriteAtomic(p, b)
	}
	return nil
}

func (s *Shell) bizNextIDLocked(st *bizExtState, prefix string) string {
	st.seq++
	return fmt.Sprintf("%s-%d-%d", prefix, s.bizNow().UnixNano()%100000, st.seq)
}

func bizNormalizeSlug(slug string) string {
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return "default"
	}
	return slug
}

func (s *Shell) bizSeedProject(proj *bizProjectData) {
	nowStr := s.bizTimestamp()
	proj.DevPRs = []bizPRItem{
		{
			ID:        "pr-412",
			Number:    412,
			Title:     s.tr("计费字段迁移与权限边界检查", "Billing schema migration & ACL check"),
			Branch:    "feat/billing-acl",
			Author:    "林",
			Status:    "review",
			DiffStat:  "+184 / -42",
			UpdatedAt: nowStr,
		},
		{
			ID:        "pr-418",
			Number:    418,
			Title:     s.tr("控制台扩展槽渲染与状态隔离", "Console business slot isolation"),
			Branch:    "feat/console-slots",
			Author:    "陈",
			Status:    "merged",
			DiffStat:  "+96 / -18",
			UpdatedAt: nowStr,
		},
	}
	proj.Milestones = []bizMilestoneItem{
		{ID: "ms-1", Title: s.tr("1. 需求调研", "1. Discovery"), Owner: "林", DueDate: "04-10", Status: "done"},
		{ID: "ms-2", Title: s.tr("2. 方案设计", "2. Solution"), Owner: "陈", DueDate: "04-18", Status: "done"},
		{ID: "ms-3", Title: s.tr("3. 部署联调", "3. Deployment"), Owner: "周", DueDate: "04-28", Status: "in_progress"},
		{ID: "ms-4", Title: s.tr("4. 终验签字", "4. Sign-off"), Owner: "林", DueDate: "05-06", Status: "todo"},
	}
	proj.Deliverables = []bizDeliverableItem{
		{ID: "dl-1", Title: s.tr("实施范围说明书（SOW v1.2）", "Statement of Work (SOW v1.2)"), Kind: "SOW", Status: "signed", UpdatedAt: nowStr},
		{ID: "dl-2", Title: s.tr("私有化部署与安全核验报告", "On-Prem Deployment & Security Report"), Kind: s.tr("报告", "Report"), Status: "review", UpdatedAt: nowStr},
		{ID: "dl-3", Title: s.tr("客户终验签字单与 SLA 附件", "Final Acceptance & SLA Sign-off"), Kind: "SLA", Status: "draft", UpdatedAt: nowStr},
	}
	proj.GrowthKPIs = []bizKPIItem{
		{ID: "kpi-reach", Label: s.tr("曝光触达", "Reach"), Value: "48.2K", Delta: s.tr("较上周 +18%", "+18% WoW")},
		{ID: "kpi-conv", Label: s.tr("内容转化率", "Conversion"), Value: "4.6%", Delta: s.tr("落地页试用意向", "Trial signup")},
		{ID: "kpi-reuse", Label: s.tr("品牌素材复用", "Asset Reuse"), Value: "92%", Delta: s.tr("匹配 VI 规范", "VI compliant")},
	}
	proj.ContentRows = []bizContentItem{
		{ID: "cnt-1", Title: s.tr("Nova v2.0 桌面工作台发布长文", "Nova v2.0 Desktop Launch Post"), Channel: s.tr("公众号", "WeChat"), Owner: "林", Status: "published"},
		{ID: "cnt-2", Title: s.tr("安静高效的 AI 团队协作实录", "Quiet Team AI Workflow Reel"), Channel: s.tr("小红书", "RedNote"), Owner: "陈", Status: "writing"},
		{ID: "cnt-3", Title: s.tr("Q2 企业私有化场景案例更新", "Q2 Enterprise Case Study"), Channel: s.tr("官网落地页", "Landing"), Owner: "周", Status: "idea"},
	}
	proj.Seeded = true
}

func (s *Shell) bizProjectLocked(st *bizExtState, slug string) *bizProjectData {
	s.bizLoadLocked(st)
	slug = bizNormalizeSlug(slug)
	proj, ok := st.disk.Projects[slug]
	if !ok || proj == nil {
		proj = &bizProjectData{}
		st.disk.Projects[slug] = proj
	}
	if !proj.Seeded && len(proj.DevPRs) == 0 && len(proj.Milestones) == 0 && len(proj.Deliverables) == 0 && len(proj.GrowthKPIs) == 0 && len(proj.ContentRows) == 0 {
		s.bizSeedProject(proj)
		_ = s.bizSaveLocked(st)
	}
	return proj
}

// bizStateFor loads per-project persisted business slot data from console_biz.json,
// seeding starter items on first access for a slug and saving cleanly.
func (s *Shell) bizStateFor(slug string) *bizProjectData {
	st := bizExt(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	return s.bizProjectLocked(st, slug)
}

// ==================== CRUD METHODS (PERSIST + INVALIDATE) ====================

func (s *Shell) bizAddPR(slug, title, branch, author string) *bizPRItem {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		branch = "feat/update"
	}
	author = strings.TrimSpace(author)
	if author == "" {
		author = s.tr("我", "Me")
	}
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	maxNum := 418
	for _, pr := range proj.DevPRs {
		if pr.Number > maxNum {
			maxNum = pr.Number
		}
	}
	item := bizPRItem{
		ID:        s.bizNextIDLocked(st, "pr"),
		Number:    maxNum + 1,
		Title:     title,
		Branch:    branch,
		Author:    author,
		Status:    "open",
		DiffStat:  "+0 / -0",
		UpdatedAt: s.bizTimestamp(),
	}
	proj.DevPRs = append([]bizPRItem{item}, proj.DevPRs...)
	_ = s.bizSaveLocked(st)
	st.mu.Unlock()
	s.invalidate()
	cp := item
	return &cp
}

func (s *Shell) bizCyclePRStatus(slug, id string) bool {
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	changed := false
	for i := range proj.DevPRs {
		if proj.DevPRs[i].ID == id {
			switch proj.DevPRs[i].Status {
			case "open":
				proj.DevPRs[i].Status = "review"
			case "review":
				proj.DevPRs[i].Status = "merged"
			default:
				proj.DevPRs[i].Status = "open"
			}
			proj.DevPRs[i].UpdatedAt = s.bizTimestamp()
			changed = true
			break
		}
	}
	if changed {
		_ = s.bizSaveLocked(st)
	}
	st.mu.Unlock()
	if changed {
		s.invalidate()
	}
	return changed
}

func (s *Shell) bizDeletePR(slug, id string) bool {
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	idx := slices.IndexFunc(proj.DevPRs, func(it bizPRItem) bool { return it.ID == id })
	if idx < 0 {
		st.mu.Unlock()
		return false
	}
	proj.DevPRs = slices.Delete(proj.DevPRs, idx, idx+1)
	_ = s.bizSaveLocked(st)
	st.mu.Unlock()
	s.invalidate()
	return true
}

func (s *Shell) bizAddMilestone(slug, title, owner, dueDate string) *bizMilestoneItem {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = s.tr("我", "Me")
	}
	dueDate = strings.TrimSpace(dueDate)
	if dueDate == "" {
		dueDate = s.bizNow().AddDate(0, 0, 7).Format("01-02")
	}
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	item := bizMilestoneItem{
		ID:      s.bizNextIDLocked(st, "ms"),
		Title:   title,
		Owner:   owner,
		DueDate: dueDate,
		Status:  "todo",
	}
	proj.Milestones = append(proj.Milestones, item)
	_ = s.bizSaveLocked(st)
	st.mu.Unlock()
	s.invalidate()
	cp := item
	return &cp
}

func (s *Shell) bizCycleMilestoneStatus(slug, id string) bool {
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	changed := false
	for i := range proj.Milestones {
		if proj.Milestones[i].ID == id {
			switch proj.Milestones[i].Status {
			case "todo":
				proj.Milestones[i].Status = "in_progress"
			case "in_progress":
				proj.Milestones[i].Status = "done"
			case "done":
				proj.Milestones[i].Status = "blocked"
			default:
				proj.Milestones[i].Status = "todo"
			}
			changed = true
			break
		}
	}
	if changed {
		_ = s.bizSaveLocked(st)
	}
	st.mu.Unlock()
	if changed {
		s.invalidate()
	}
	return changed
}

func (s *Shell) bizDeleteMilestone(slug, id string) bool {
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	idx := slices.IndexFunc(proj.Milestones, func(it bizMilestoneItem) bool { return it.ID == id })
	if idx < 0 {
		st.mu.Unlock()
		return false
	}
	proj.Milestones = slices.Delete(proj.Milestones, idx, idx+1)
	_ = s.bizSaveLocked(st)
	st.mu.Unlock()
	s.invalidate()
	return true
}

func (s *Shell) bizAddDeliverable(slug, title, kind string) *bizDeliverableItem {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil
	}
	kind = strings.TrimSpace(kind)
	if kind == "" {
		kind = s.tr("文档", "Doc")
	}
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	item := bizDeliverableItem{
		ID:        s.bizNextIDLocked(st, "dl"),
		Title:     title,
		Kind:      kind,
		Status:    "draft",
		UpdatedAt: s.bizTimestamp(),
	}
	proj.Deliverables = append(proj.Deliverables, item)
	_ = s.bizSaveLocked(st)
	st.mu.Unlock()
	s.invalidate()
	cp := item
	return &cp
}

func (s *Shell) bizCycleDeliverableStatus(slug, id string) bool {
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	changed := false
	for i := range proj.Deliverables {
		if proj.Deliverables[i].ID == id {
			switch proj.Deliverables[i].Status {
			case "draft":
				proj.Deliverables[i].Status = "review"
			case "review":
				proj.Deliverables[i].Status = "signed"
			default:
				proj.Deliverables[i].Status = "draft"
			}
			proj.Deliverables[i].UpdatedAt = s.bizTimestamp()
			changed = true
			break
		}
	}
	if changed {
		_ = s.bizSaveLocked(st)
	}
	st.mu.Unlock()
	if changed {
		s.invalidate()
	}
	return changed
}

func (s *Shell) bizDeleteDeliverable(slug, id string) bool {
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	idx := slices.IndexFunc(proj.Deliverables, func(it bizDeliverableItem) bool { return it.ID == id })
	if idx < 0 {
		st.mu.Unlock()
		return false
	}
	proj.Deliverables = slices.Delete(proj.Deliverables, idx, idx+1)
	_ = s.bizSaveLocked(st)
	st.mu.Unlock()
	s.invalidate()
	return true
}

func (s *Shell) bizAddContentRow(slug, title, channel, owner string) *bizContentItem {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil
	}
	channel = strings.TrimSpace(channel)
	if channel == "" {
		channel = s.tr("公众号", "WeChat")
	}
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = s.tr("我", "Me")
	}
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	item := bizContentItem{
		ID:      s.bizNextIDLocked(st, "cnt"),
		Title:   title,
		Channel: channel,
		Owner:   owner,
		Status:  "idea",
	}
	proj.ContentRows = append([]bizContentItem{item}, proj.ContentRows...)
	_ = s.bizSaveLocked(st)
	st.mu.Unlock()
	s.invalidate()
	cp := item
	return &cp
}

func (s *Shell) bizCycleContentStatus(slug, id string) bool {
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	changed := false
	for i := range proj.ContentRows {
		if proj.ContentRows[i].ID == id {
			switch proj.ContentRows[i].Status {
			case "idea":
				proj.ContentRows[i].Status = "writing"
			case "writing":
				proj.ContentRows[i].Status = "published"
			default:
				proj.ContentRows[i].Status = "idea"
			}
			changed = true
			break
		}
	}
	if changed {
		_ = s.bizSaveLocked(st)
	}
	st.mu.Unlock()
	if changed {
		s.invalidate()
	}
	return changed
}

func (s *Shell) bizDeleteContentRow(slug, id string) bool {
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	idx := slices.IndexFunc(proj.ContentRows, func(it bizContentItem) bool { return it.ID == id })
	if idx < 0 {
		st.mu.Unlock()
		return false
	}
	proj.ContentRows = slices.Delete(proj.ContentRows, idx, idx+1)
	_ = s.bizSaveLocked(st)
	st.mu.Unlock()
	s.invalidate()
	return true
}

func (s *Shell) bizUpdateKPI(slug, id, value, delta string) bool {
	value = strings.TrimSpace(value)
	delta = strings.TrimSpace(delta)
	if value == "" {
		return false
	}
	st := bizExt(s)
	st.mu.Lock()
	proj := s.bizProjectLocked(st, slug)
	changed := false
	for i := range proj.GrowthKPIs {
		if proj.GrowthKPIs[i].ID == id {
			proj.GrowthKPIs[i].Value = value
			if delta != "" {
				proj.GrowthKPIs[i].Delta = delta
			}
			changed = true
			break
		}
	}
	if changed {
		_ = s.bizSaveLocked(st)
	}
	st.mu.Unlock()
	if changed {
		s.invalidate()
	}
	return changed
}

// ==================== QUIET M3E BRIGHT PERSISTED BUSINESS SLOTS ====================

func (s *Shell) bizSurfaceBlock(key string, body func()) {
	ui.Column().Key(key).Style(
		style.Width(style.Fill), style.Padding(14, 16), style.Radius(14), style.Gap(10),
		style.Background(theme.SurfaceLow),
	).Children(body)
}

func (s *Shell) bizItemRow(key string, body func()) {
	ui.Row().Key(key).Style(
		style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
	).Children(body)
}

func (s *Shell) bizStatusButton(key, label string, bg, fg style.Color, onClick func()) {
	ui.Box().Key(key).Style(
		style.Padding(3, 10), style.Radius(999), style.Background(bg),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

func (s *Shell) bizKPICard(key, lbl, val, delta string) {
	ui.Column().Key(key).Style(
		style.Grow(1), style.MinWidth(0), style.Padding(12, 14), style.Radius(12),
		style.Background(theme.SurfaceLow), style.Gap(3),
	).Children(func() {
		ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
		ui.Text(val).Style(style.Font(theme.Display), style.FontSize(22), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(delta).Style(style.FontSize(11), style.TextColor(theme.Ink2))
	})
}

func bizProjectSlug(p memory.ProjectMeta) string {
	if strings.TrimSpace(p.ID) != "" {
		return strings.TrimSpace(p.ID)
	}
	return bizNormalizeSlug(p.Title)
}

// consoleBizProductDevPersisted renders the Quiet M3E Bright Product Development
// slot backed by persisted console_biz.json PR items + real project todos.
func (s *Shell) consoleBizProductDevPersisted(p memory.ProjectMeta, projTodos []apps.Todo, openTodos, doneTodos int, addProjectTodo func(string)) {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	st := bizExt(s)
	slug := bizProjectSlug(p)
	data := s.bizStateFor(slug)

	var colTodo, colDoing, colDone []apps.Todo
	for _, td := range projTodos {
		switch {
		case td.Done:
			colDone = append(colDone, td)
		case td.Progress >= 50:
			colDoing = append(colDoing, td)
		default:
			colTodo = append(colTodo, td)
		}
	}

	mergedPRs := 0
	for _, pr := range data.DevPRs {
		if pr.Status == "merged" {
			mergedPRs++
		}
	}

	// 4 Quiet M3E Filled KPI tiles
	ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
		s.bizKPICard("pd-k1", s.tr("关联资料", "Sources"), fmt.Sprint(p.SourceCount), s.tr("架构契约与文档", "Indexed docs"))
		s.bizKPICard("pd-k2", s.tr("待开发 / 联调", "In Flight"), fmt.Sprint(openTodos), fmt.Sprintf(s.tr("开发中 %d 项", "%d in progress"), len(colDoing)))
		s.bizKPICard("pd-k3", s.tr("已验收完成", "Accepted"), fmt.Sprint(doneTodos), s.tr("本迭代达标", "Verified"))
		s.bizKPICard("pd-k4", s.tr("PR 台账", "Pull Requests"), fmt.Sprint(len(data.DevPRs)), fmt.Sprintf(s.tr("已合并 %d", "%d merged"), mergedPRs))
	})

	// Quick add dev task into Kanban
	submitTask := func() {
		if addProjectTodo != nil {
			addProjectTodo(s.strSig("console:proj:todo", &ve.projTodoDraft).Peek())
		}
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		s.bindInput("console:proj:todo", &ve.projTodoDraft, nil).
			Placeholder(s.tr("+ 添加研发需求到「待开发」看板，回车创建…", "+ Add dev task to backlog…")).
			OnSubmit(submitTask).Key("kb-add-in").Style(style.Grow(1), s.consoleInputStyle())
		s.consolePrimaryBtn("kb-add-btn", s.tr("加入看板", "Add Task"), submitTask)
	})

	// 3-Column Interactive Kanban
	ui.Row().Key("pd-kanban").Style(style.Gap(10), style.Width(style.Fill), style.Align(style.Start)).Children(func() {
		renderCol := func(key, title string, items []apps.Todo, stage int) {
			ui.Column().Key(key).Style(
				style.Grow(1), style.MinWidth(0), style.Padding(12, 12), style.Radius(14), style.Gap(8),
				style.Background(theme.SurfaceLow),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					s.consolePill(fmt.Sprint(len(items)), theme.SurfaceContainer, theme.Ink2)
				})
				if len(items) == 0 {
					ui.Text(s.tr("暂无事项", "Empty")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Padding(4, 0))
				}
				for _, td := range items {
					td := td
					ui.Column().Key("kbc-"+td.ID).Style(
						style.Padding(10, 11), style.Radius(12), style.Gap(6),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					).Children(func() {
						ui.Text(td.Title).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink))
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Spacer()
							if s.data != nil && s.data.Todos != nil {
								switch stage {
								case 0:
									s.consoleQuietBtn("kbm-"+td.ID, s.tr("进入联调 →", "Start →"), func() {
										p50 := 50
										_, _ = s.data.Todos.SetScheduleMeta(td.ID, nil, nil, p.ID, "", &p50)
										s.invalidate()
									})
								case 1:
									s.consoleQuietBtn("kbm-"+td.ID, s.tr("验收通过 ✓", "Accept ✓"), func() {
										p100 := 100
										_, _ = s.data.Todos.SetScheduleMeta(td.ID, nil, nil, p.ID, "", &p100)
										_, _, _ = s.data.Todos.SetDone([]string{td.ID}, true)
										s.invalidate()
									})
								default:
									s.consoleQuietBtn("kbm-"+td.ID, s.tr("重开", "Reopen"), func() {
										p0 := 0
										_, _, _ = s.data.Todos.SetDone([]string{td.ID}, false)
										_, _ = s.data.Todos.SetScheduleMeta(td.ID, nil, nil, p.ID, "", &p0)
										s.invalidate()
									})
								}
							}
						})
					})
				}
			})
		}
		renderCol("kb-0", s.tr("待开发", "Backlog"), colTodo, 0)
		renderCol("kb-1", s.tr("开发中 · 联调", "In Progress"), colDoing, 1)
		renderCol("kb-2", s.tr("已验收", "Accepted"), colDone, 2)
	})

	// Persisted PR & Auto-Review Table
	s.bizSurfaceBlock("pd-pr-table", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Text(s.tr("PR 与 Agent 自动预审台账", "PR & Agent Auto-Review")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("点击状态胶囊流转（待审 → 评审中 → 已合并），变更自动持久化", "Click status pill to cycle (Open → Review → Merged); persisted on disk")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
			s.consoleTintedBtn("pd-pr-toggle", s.tr("+ 新增 PR", "+ Add PR"), func() {
				st.prAddOpen = !st.prAddOpen
				s.invalidate()
			})
		})

		if st.prAddOpen {
			submitPR := func() {
				title := s.strSig("biz:pr:title", &st.prTitle).Peek()
				branch := s.strSig("biz:pr:branch", &st.prBranch).Peek()
				author := s.strSig("biz:pr:author", &st.prAuthor).Peek()
				if s.bizAddPR(slug, title, branch, author) != nil {
					s.setStr("biz:pr:title", &st.prTitle, "")
					s.setStr("biz:pr:branch", &st.prBranch, "")
					s.setStr("biz:pr:author", &st.prAuthor, "")
					st.prAddOpen = false
				}
			}
			ui.Column().Key("pd-pr-form").Style(
				style.Padding(12, 14), style.Radius(12), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Gap(8)).Children(func() {
					s.bindInput("biz:pr:title", &st.prTitle, nil).
						Placeholder(s.tr("PR 标题（如：重构权限中间件）", "PR title")).
						OnSubmit(submitPR).Key("biz-pr-in-title").Style(style.Grow(1), s.consoleInputStyle())
					s.bindInput("biz:pr:branch", &st.prBranch, nil).
						Placeholder(s.tr("分支（如 feat/auth）", "Branch")).
						OnSubmit(submitPR).Key("biz-pr-in-branch").Style(style.Width(170), s.consoleInputStyle())
					s.bindInput("biz:pr:author", &st.prAuthor, nil).
						Placeholder(s.tr("作者", "Author")).
						OnSubmit(submitPR).Key("biz-pr-in-author").Style(style.Width(96), s.consoleInputStyle())
				})
				ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
					s.consoleQuietBtn("biz-pr-cancel", s.tr("取消", "Cancel"), func() {
						st.prAddOpen = false
						s.invalidate()
					})
					s.consolePrimaryBtn("biz-pr-save", s.tr("保存 PR", "Save PR"), submitPR)
				})
			})
		}

		if len(data.DevPRs) == 0 {
			ui.Text(s.tr("暂无 PR 记录，点击右上角「+ 新增 PR」添加。", "No pull requests yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		for _, pr := range data.DevPRs {
			pr := pr
			stLbl, stBg, stFg := s.tr("待审", "Open"), theme.SecContainer, theme.OnSecContainer
			switch pr.Status {
			case "review":
				stLbl, stBg, stFg = s.tr("评审中", "In Review"), theme.WaitBg, theme.WaitFg
			case "merged":
				stLbl, stBg, stFg = s.tr("已合并", "Merged"), theme.OkBg, theme.OkFg
			}
			s.bizItemRow("pr-"+pr.ID, func() {
				ui.Text(fmt.Sprintf("PR #%d", pr.Number)).Style(
					style.Font(mono), style.FontSize(11.5), style.FontWeight(600),
					style.TextColor(accent.Primary), style.NoShrink(true),
				)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(pr.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					meta := fmt.Sprintf("%s · %s · %s", pr.Branch, pr.Author, pr.DiffStat)
					if pr.UpdatedAt != "" {
						meta += " · " + pr.UpdatedAt
					}
					ui.Text(meta).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
				})
				s.bizStatusButton("pr-st-"+pr.ID, stLbl, stBg, stFg, func() {
					s.bizCyclePRStatus(slug, pr.ID)
				})
				s.consoleQuietBtn("pr-wb-"+pr.ID, s.tr("工作台深审", "Deep Review"), func() {
					rec := s.StartWorkbenchSession(fmt.Sprintf("PR #%d · %s", pr.Number, p.Title))
					_ = s.MountProject(rec.ID, p.ID)
					s.console.wbRightOpen = true
					s.console.wbRightTab = "diff"
					s.refreshWorkbenchDiff()
					s.invalidate()
				})
				s.consoleGhostBtn("pr-del-"+pr.ID, s.tr("删除", "Delete"), func() {
					s.bizDeletePR(slug, pr.ID)
				})
			})
		}
	})
}

// consoleBizClientDeliveryPersisted renders the Quiet M3E Bright Client Delivery
// slot backed by persisted console_biz.json milestones and deliverables.
func (s *Shell) consoleBizClientDeliveryPersisted(p memory.ProjectMeta) {
	st := bizExt(s)
	slug := bizProjectSlug(p)
	data := s.bizStateFor(slug)

	doneMs := 0
	for _, m := range data.Milestones {
		if m.Status == "done" {
			doneMs++
		}
	}

	// Milestones Section
	s.bizSurfaceBlock("cd-milestones", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Text(s.tr("交付里程碑推进", "Delivery Milestones")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("点击状态胶囊切换（待办 → 进行中 → 已完成 → 阻塞）", "Click status pill to cycle milestone state")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
			s.consolePill(fmt.Sprintf("%d / %d %s", doneMs, len(data.Milestones), s.tr("已完成", "Done")), theme.SecContainer, theme.OnSecContainer)
			s.consoleTintedBtn("cd-ms-toggle", s.tr("+ 新增里程碑", "+ Add Milestone"), func() {
				st.msAddOpen = !st.msAddOpen
				s.invalidate()
			})
		})

		if st.msAddOpen {
			submitMS := func() {
				title := s.strSig("biz:ms:title", &st.msTitle).Peek()
				owner := s.strSig("biz:ms:owner", &st.msOwner).Peek()
				due := s.strSig("biz:ms:due", &st.msDueDate).Peek()
				if s.bizAddMilestone(slug, title, owner, due) != nil {
					s.setStr("biz:ms:title", &st.msTitle, "")
					s.setStr("biz:ms:owner", &st.msOwner, "")
					s.setStr("biz:ms:due", &st.msDueDate, "")
					st.msAddOpen = false
				}
			}
			ui.Column().Key("cd-ms-form").Style(
				style.Padding(12, 14), style.Radius(12), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Gap(8)).Children(func() {
					s.bindInput("biz:ms:title", &st.msTitle, nil).
						Placeholder(s.tr("里程碑名称（如：安全渗透验收）", "Milestone title")).
						OnSubmit(submitMS).Key("biz-ms-in-title").Style(style.Grow(1), s.consoleInputStyle())
					s.bindInput("biz:ms:owner", &st.msOwner, nil).
						Placeholder(s.tr("负责人", "Owner")).
						OnSubmit(submitMS).Key("biz-ms-in-owner").Style(style.Width(100), s.consoleInputStyle())
					s.bindInput("biz:ms:due", &st.msDueDate, nil).
						Placeholder(s.tr("截止日期 05-15", "Due date")).
						OnSubmit(submitMS).Key("biz-ms-in-due").Style(style.Width(120), s.consoleInputStyle())
				})
				ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
					s.consoleQuietBtn("biz-ms-cancel", s.tr("取消", "Cancel"), func() {
						st.msAddOpen = false
						s.invalidate()
					})
					s.consolePrimaryBtn("biz-ms-save", s.tr("保存里程碑", "Save Milestone"), submitMS)
				})
			})
		}

		if len(data.Milestones) == 0 {
			ui.Text(s.tr("暂无里程碑，点击右上角「+ 新增里程碑」创建。", "No milestones yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		for _, m := range data.Milestones {
			m := m
			stLbl, stBg, stFg := s.tr("待办", "To Do"), theme.SurfaceContainer, theme.Ink2
			switch m.Status {
			case "in_progress":
				stLbl, stBg, stFg = s.tr("进行中", "In Progress"), theme.SecContainer, theme.OnSecContainer
			case "done":
				stLbl, stBg, stFg = s.tr("已完成", "Done"), theme.OkBg, theme.OkFg
			case "blocked":
				stLbl, stBg, stFg = s.tr("已阻塞", "Blocked"), theme.ErrBg, theme.ErrFg
			}
			s.bizItemRow("ms-"+m.ID, func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(m.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(fmt.Sprintf("%s %s · %s %s", s.tr("负责人", "Owner"), m.Owner, s.tr("目标", "Due"), m.DueDate)).Style(
						style.FontSize(11), style.TextColor(theme.Ink3),
					)
				})
				s.bizStatusButton("ms-st-"+m.ID, stLbl, stBg, stFg, func() {
					s.bizCycleMilestoneStatus(slug, m.ID)
				})
				s.consoleGhostBtn("ms-del-"+m.ID, s.tr("删除", "Delete"), func() {
					s.bizDeleteMilestone(slug, m.ID)
				})
			})
		}
	})

	// Deliverables & Sign-off Checklist
	s.bizSurfaceBlock("cd-delivs", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(s.tr("交付物与客户签收台账", "Deliverables & Sign-off Checklist")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
			s.consoleTintedBtn("cd-dl-toggle", s.tr("+ 新增交付物", "+ Add Deliverable"), func() {
				st.delivAddOpen = !st.delivAddOpen
				s.invalidate()
			})
		})

		if st.delivAddOpen {
			submitDeliv := func() {
				title := s.strSig("biz:dl:title", &st.delivTitle).Peek()
				kind := s.strSig("biz:dl:kind", &st.delivKind).Peek()
				if s.bizAddDeliverable(slug, title, kind) != nil {
					s.setStr("biz:dl:title", &st.delivTitle, "")
					s.setStr("biz:dl:kind", &st.delivKind, "")
					st.delivAddOpen = false
				}
			}
			ui.Column().Key("cd-dl-form").Style(
				style.Padding(12, 14), style.Radius(12), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Gap(8)).Children(func() {
					s.bindInput("biz:dl:title", &st.delivTitle, nil).
						Placeholder(s.tr("交付物名称（如：运维培训手册）", "Deliverable title")).
						OnSubmit(submitDeliv).Key("biz-dl-in-title").Style(style.Grow(1), s.consoleInputStyle())
					s.bindInput("biz:dl:kind", &st.delivKind, nil).
						Placeholder(s.tr("类型（SOW / 报告 / SLA）", "Kind")).
						OnSubmit(submitDeliv).Key("biz-dl-in-kind").Style(style.Width(160), s.consoleInputStyle())
				})
				ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
					s.consoleQuietBtn("biz-dl-cancel", s.tr("取消", "Cancel"), func() {
						st.delivAddOpen = false
						s.invalidate()
					})
					s.consolePrimaryBtn("biz-dl-save", s.tr("保存交付物", "Save Deliverable"), submitDeliv)
				})
			})
		}

		if len(data.Deliverables) == 0 {
			ui.Text(s.tr("暂无交付物，点击右上角「+ 新增交付物」创建。", "No deliverables yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		for _, d := range data.Deliverables {
			d := d
			stLbl, stBg, stFg := s.tr("草稿", "Draft"), theme.SurfaceContainer, theme.Ink2
			switch d.Status {
			case "review":
				stLbl, stBg, stFg = s.tr("待签收", "In Review"), theme.WaitBg, theme.WaitFg
			case "signed":
				stLbl, stBg, stFg = s.tr("已签收", "Signed"), theme.OkBg, theme.OkFg
			}
			s.bizItemRow("dl-"+d.ID, func() {
				s.consolePill(d.Kind, theme.SurfaceContainer, theme.Ink2)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(d.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
					if d.UpdatedAt != "" {
						ui.Text(s.tr("更新于 ", "Updated ")+d.UpdatedAt).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					}
				})
				s.bizStatusButton("dl-st-"+d.ID, stLbl, stBg, stFg, func() {
					s.bizCycleDeliverableStatus(slug, d.ID)
				})
				s.consoleQuietBtn("dl-nudge-"+d.ID, s.tr("起草催签", "Draft Sign-off"), func() {
					prompt := fmt.Sprintf(s.tr("请基于项目「%s」的标准验收模板，为交付物《%s》起草一封礼貌、清晰的客户签字确认催签邮件。", "Draft a polite sign-off reminder for deliverable %q in project %q."), p.Title, d.Title)
					s.switchSession(mainSessionID)
					s.setConsoleDraftFor(mainSessionID, prompt)
					s.consoleSwitchView(cViewChat)
				})
				s.consoleGhostBtn("dl-del-"+d.ID, s.tr("删除", "Delete"), func() {
					s.bizDeleteDeliverable(slug, d.ID)
				})
			})
		}
	})
}

// consoleBizGrowthCampaignPersisted renders the Quiet M3E Bright Growth Campaign
// slot backed by persisted console_biz.json KPIs and content schedule rows.
func (s *Shell) consoleBizGrowthCampaignPersisted(p memory.ProjectMeta) {
	st := bizExt(s)
	slug := bizProjectSlug(p)
	data := s.bizStateFor(slug)

	pubCnt := 0
	for _, r := range data.ContentRows {
		if r.Status == "published" {
			pubCnt++
		}
	}

	// Persisted Growth KPIs + live published count
	ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
		for _, kpi := range data.GrowthKPIs {
			kpi := kpi
			ui.Column().Key("gc-kpi-"+kpi.ID).Style(
				style.Grow(1), style.MinWidth(0), style.Padding(12, 14), style.Radius(12),
				style.Background(theme.SurfaceLow), style.Gap(3), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(kpi.Label).Children(func() {
				ui.Text(kpi.Label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
				ui.Text(kpi.Value).Style(style.Font(theme.Display), style.FontSize(22), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(kpi.Delta).Style(style.FontSize(11), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				if st.kpiEditID == kpi.ID {
					st.kpiEditID = ""
				} else {
					st.kpiEditID = kpi.ID
					s.setStr("biz:kpi:val", &st.kpiEditValue, kpi.Value)
					s.setStr("biz:kpi:delta", &st.kpiEditDelta, kpi.Delta)
				}
				s.invalidate()
			})
		}
		s.bizKPICard("gc-k-pub", s.tr("已发布内容", "Published"), fmt.Sprintf("%d / %d", pubCnt, len(data.ContentRows)), s.tr("多渠道协同发布", "Multi-channel"))
	})

	if st.kpiEditID != "" {
		saveKPI := func() {
			val := s.strSig("biz:kpi:val", &st.kpiEditValue).Peek()
			delta := s.strSig("biz:kpi:delta", &st.kpiEditDelta).Peek()
			if s.bizUpdateKPI(slug, st.kpiEditID, val, delta) {
				st.kpiEditID = ""
			}
		}
		ui.Row().Key("gc-kpi-edit").Style(
			style.Padding(10, 12), style.Radius(12), style.Gap(8), style.Align(style.Center),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
		).Children(func() {
			ui.Text(s.tr("更新指标：", "Update KPI:")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
			s.bindInput("biz:kpi:val", &st.kpiEditValue, nil).
				Placeholder(s.tr("指标值", "Value")).
				OnSubmit(saveKPI).Key("biz-kpi-in-val").Style(style.Width(130), s.consoleInputStyle())
			s.bindInput("biz:kpi:delta", &st.kpiEditDelta, nil).
				Placeholder(s.tr("变化说明", "Delta")).
				OnSubmit(saveKPI).Key("biz-kpi-in-delta").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleQuietBtn("biz-kpi-cancel", s.tr("取消", "Cancel"), func() {
				st.kpiEditID = ""
				s.invalidate()
			})
			s.consolePrimaryBtn("biz-kpi-save", s.tr("更新", "Save"), saveKPI)
		})
	}

	// Content Schedule Matrix
	s.bizSurfaceBlock("gc-matrix", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Column().Style(style.Gap(2), style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Text(s.tr("多渠道内容排期矩阵", "Multi-Channel Content Schedule")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("点击状态胶囊切换（构思 → 撰写中 → 已发布），点击上方指标卡片可编辑数值", "Click status pill to cycle (Idea → Writing → Published)")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
			s.consoleQuietBtn("gc-jump-brand", s.tr("品牌素材 →", "Brand Assets →"), func() {
				s.console.fileSpaceScope = "team"
				s.console.fileSpaceFolder = "bm-brand"
				s.consoleSwitchView(cViewFiles)
			})
			s.consoleTintedBtn("gc-add-toggle", s.tr("+ 新增内容", "+ Add Content"), func() {
				st.contentAddOpen = !st.contentAddOpen
				s.invalidate()
			})
		})

		if st.contentAddOpen {
			submitContent := func() {
				title := s.strSig("biz:cnt:title", &st.contentTitle).Peek()
				channel := s.strSig("biz:cnt:channel", &st.contentChannel).Peek()
				owner := s.strSig("biz:cnt:owner", &st.contentOwner).Peek()
				if s.bizAddContentRow(slug, title, channel, owner) != nil {
					s.setStr("biz:cnt:title", &st.contentTitle, "")
					s.setStr("biz:cnt:channel", &st.contentChannel, "")
					s.setStr("biz:cnt:owner", &st.contentOwner, "")
					st.contentAddOpen = false
				}
			}
			ui.Column().Key("gc-add-form").Style(
				style.Padding(12, 14), style.Radius(12), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Gap(8)).Children(func() {
					s.bindInput("biz:cnt:title", &st.contentTitle, nil).
						Placeholder(s.tr("内容标题（如：Agent Lite 场景拆解）", "Content title")).
						OnSubmit(submitContent).Key("biz-cnt-in-title").Style(style.Grow(1), s.consoleInputStyle())
					s.bindInput("biz:cnt:channel", &st.contentChannel, nil).
						Placeholder(s.tr("渠道（公众号 / 小红书）", "Channel")).
						OnSubmit(submitContent).Key("biz-cnt-in-channel").Style(style.Width(140), s.consoleInputStyle())
					s.bindInput("biz:cnt:owner", &st.contentOwner, nil).
						Placeholder(s.tr("负责人", "Owner")).
						OnSubmit(submitContent).Key("biz-cnt-in-owner").Style(style.Width(96), s.consoleInputStyle())
				})
				ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
					s.consoleQuietBtn("biz-cnt-cancel", s.tr("取消", "Cancel"), func() {
						st.contentAddOpen = false
						s.invalidate()
					})
					s.consolePrimaryBtn("biz-cnt-save", s.tr("保存内容", "Save Content"), submitContent)
				})
			})
		}

		if len(data.ContentRows) == 0 {
			ui.Text(s.tr("暂无内容排期，点击右上角「+ 新增内容」添加。", "No content items yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		for _, r := range data.ContentRows {
			r := r
			stLbl, stBg, stFg := s.tr("构思", "Idea"), theme.SurfaceContainer, theme.Ink2
			switch r.Status {
			case "writing":
				stLbl, stBg, stFg = s.tr("撰写中", "Writing"), theme.WaitBg, theme.WaitFg
			case "published":
				stLbl, stBg, stFg = s.tr("已发布", "Published"), theme.OkBg, theme.OkFg
			}
			s.bizItemRow("cnt-"+r.ID, func() {
				s.consolePill(r.Channel, theme.SecContainer, theme.OnSecContainer)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(r.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("负责人：", "Owner: ")+r.Owner).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				s.bizStatusButton("cnt-st-"+r.ID, stLbl, stBg, stFg, func() {
					s.bizCycleContentStatus(slug, r.ID)
				})
				s.consoleGhostBtn("cnt-del-"+r.ID, s.tr("删除", "Delete"), func() {
					s.bizDeleteContentRow(slug, r.ID)
				})
			})
		}
	})
}

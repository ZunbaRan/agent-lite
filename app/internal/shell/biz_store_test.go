package shell

import (
	"os"
	"path/filepath"
	"testing"

	"agentlite/internal/store"
)

func newBizTestShell(t *testing.T, dir *store.Dir) *Shell {
	t.Helper()
	return &Shell{
		dir:       dir,
		uiChinese: true,
	}
}

func TestBizStoreSeedAndPersistAcrossRestart(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	s1 := newBizTestShell(t, dir)
	slug := "proj-nova"
	proj := s1.bizStateFor(slug)
	// New user projects must start clean (zero fake demo PRs/milestones/deliverables/content)
	// while preserving neutral placeholder KPI slots ("—") for inline editing.
	if len(proj.DevPRs) != 0 || len(proj.Milestones) != 0 || len(proj.Deliverables) != 0 || len(proj.ContentRows) != 0 {
		t.Fatalf("expected clean empty lists on first access (no fake demo seeding), got %+v", proj)
	}
	if len(proj.GrowthKPIs) != 3 || proj.GrowthKPIs[0].Value != "—" {
		t.Fatalf("expected neutral placeholder KPI slots, got %+v", proj.GrowthKPIs)
	}

	// Perform mutations across all 3 business domains
	pr := s1.bizAddPR(slug, "引入 M3E 持久化层", "feat/biz-store", "路")
	if pr == nil || pr.Status != "open" {
		t.Fatalf("bizAddPR failed: %+v", pr)
	}
	// Verify console_biz.json written to disk after first mutation
	if _, err := os.Stat(filepath.Join(dir.Path(), bizStoreFilename)); err != nil {
		t.Fatalf("expected %s on disk: %v", bizStoreFilename, err)
	}
	if !s1.bizCyclePRStatus(slug, pr.ID) {
		t.Fatalf("bizCyclePRStatus open->review failed")
	}
	if !s1.bizCyclePRStatus(slug, pr.ID) {
		t.Fatalf("bizCyclePRStatus review->merged failed")
	}

	ms := s1.bizAddMilestone(slug, "安全审计签收", "赵", "05-20")
	if ms == nil || ms.Status != "todo" {
		t.Fatalf("bizAddMilestone failed: %+v", ms)
	}
	if !s1.bizCycleMilestoneStatus(slug, ms.ID) {
		t.Fatalf("bizCycleMilestoneStatus todo->in_progress failed")
	}

	dl := s1.bizAddDeliverable(slug, "运维移交手册", "手册")
	if dl == nil || dl.Status != "draft" {
		t.Fatalf("bizAddDeliverable failed: %+v", dl)
	}
	if !s1.bizCycleDeliverableStatus(slug, dl.ID) {
		t.Fatalf("bizCycleDeliverableStatus draft->review failed")
	}
	if !s1.bizCycleDeliverableStatus(slug, dl.ID) {
		t.Fatalf("bizCycleDeliverableStatus review->signed failed")
	}

	cnt := s1.bizAddContentRow(slug, "Quiet M3E 设计手记", "知乎", "林")
	if cnt == nil || cnt.Status != "idea" {
		t.Fatalf("bizAddContentRow failed: %+v", cnt)
	}
	if !s1.bizCycleContentStatus(slug, cnt.ID) {
		t.Fatalf("bizCycleContentStatus idea->writing failed")
	}

	if !s1.bizUpdateKPI(slug, "kpi-reach", "64.8K", "+34% WoW") {
		t.Fatalf("bizUpdateKPI failed")
	}

	// Simulate full process restart with a brand new Shell instance on the same store.Dir
	s2 := newBizTestShell(t, dir)
	reloaded := s2.bizStateFor(slug)

	foundPR := false
	for _, item := range reloaded.DevPRs {
		if item.ID == pr.ID && item.Title == "引入 M3E 持久化层" && item.Status == "merged" && item.Branch == "feat/biz-store" {
			foundPR = true
		}
	}
	if !foundPR {
		t.Fatalf("PR did not persist across restart: %+v", reloaded.DevPRs)
	}

	foundMS := false
	for _, item := range reloaded.Milestones {
		if item.ID == ms.ID && item.Title == "安全审计签收" && item.Status == "in_progress" && item.DueDate == "05-20" {
			foundMS = true
		}
	}
	if !foundMS {
		t.Fatalf("Milestone did not persist across restart: %+v", reloaded.Milestones)
	}

	foundDL := false
	for _, item := range reloaded.Deliverables {
		if item.ID == dl.ID && item.Title == "运维移交手册" && item.Status == "signed" {
			foundDL = true
		}
	}
	if !foundDL {
		t.Fatalf("Deliverable did not persist across restart: %+v", reloaded.Deliverables)
	}

	foundCnt := false
	for _, item := range reloaded.ContentRows {
		if item.ID == cnt.ID && item.Title == "Quiet M3E 设计手记" && item.Status == "writing" {
			foundCnt = true
		}
	}
	if !foundCnt {
		t.Fatalf("ContentRow did not persist across restart: %+v", reloaded.ContentRows)
	}

	foundKPI := false
	for _, k := range reloaded.GrowthKPIs {
		if k.ID == "kpi-reach" && k.Value == "64.8K" && k.Delta == "+34% WoW" {
			foundKPI = true
		}
	}
	if !foundKPI {
		t.Fatalf("KPI update did not persist across restart: %+v", reloaded.GrowthKPIs)
	}
}

func TestBizStoreFullCRUDAndDeletePersistence(t *testing.T) {
	// Test agentDir fallback path (when dir == nil)
	agentDir := t.TempDir()
	s := &Shell{agentDir: agentDir, uiChinese: true}
	slug := "proj-crud"

	data := s.bizStateFor(slug)
	initialPRs := len(data.DevPRs)
	initialMS := len(data.Milestones)
	initialDL := len(data.Deliverables)
	initialCnt := len(data.ContentRows)

	// Add & Delete PR
	pr := s.bizAddPR(slug, "临时 PR", "", "")
	if len(s.bizStateFor(slug).DevPRs) != initialPRs+1 {
		t.Fatalf("expected PR count %d", initialPRs+1)
	}
	if !s.bizDeletePR(slug, pr.ID) {
		t.Fatalf("bizDeletePR failed")
	}
	if len(s.bizStateFor(slug).DevPRs) != initialPRs {
		t.Fatalf("expected PR count restored to %d", initialPRs)
	}

	// Cycle milestone through all 4 states: todo -> in_progress -> done -> blocked -> todo
	ms := s.bizAddMilestone(slug, "测试里程碑", "测试员", "06-01")
	expectedMS := []string{"in_progress", "done", "blocked", "todo"}
	for _, want := range expectedMS {
		s.bizCycleMilestoneStatus(slug, ms.ID)
		var got string
		for _, it := range s.bizStateFor(slug).Milestones {
			if it.ID == ms.ID {
				got = it.Status
			}
		}
		if got != want {
			t.Fatalf("milestone cycle got %q, want %q", got, want)
		}
	}
	if !s.bizDeleteMilestone(slug, ms.ID) || len(s.bizStateFor(slug).Milestones) != initialMS {
		t.Fatalf("bizDeleteMilestone failed")
	}

	// Add & Delete Deliverable
	dl := s.bizAddDeliverable(slug, "临时交付物", "PDF")
	if len(s.bizStateFor(slug).Deliverables) != initialDL+1 {
		t.Fatalf("expected deliverable count %d", initialDL+1)
	}
	if !s.bizDeleteDeliverable(slug, dl.ID) || len(s.bizStateFor(slug).Deliverables) != initialDL {
		t.Fatalf("bizDeleteDeliverable failed")
	}

	// Add, Cycle & Delete Content Row (idea -> writing -> published -> idea)
	cnt := s.bizAddContentRow(slug, "临时稿件", "B站", "陈")
	for _, want := range []string{"writing", "published", "idea"} {
		s.bizCycleContentStatus(slug, cnt.ID)
		var got string
		for _, it := range s.bizStateFor(slug).ContentRows {
			if it.ID == cnt.ID {
				got = it.Status
			}
		}
		if got != want {
			t.Fatalf("content cycle got %q, want %q", got, want)
		}
	}
	if !s.bizDeleteContentRow(slug, cnt.ID) || len(s.bizStateFor(slug).ContentRows) != initialCnt {
		t.Fatalf("bizDeleteContentRow failed")
	}

	// Delete ALL PRs and verify reload does NOT re-seed them
	for _, existing := range append([]bizPRItem(nil), s.bizStateFor(slug).DevPRs...) {
		s.bizDeletePR(slug, existing.ID)
	}
	s2 := &Shell{agentDir: agentDir, uiChinese: true}
	if len(s2.bizStateFor(slug).DevPRs) != 0 {
		t.Fatalf("expected 0 PRs after reload (must not re-seed), got %d", len(s2.bizStateFor(slug).DevPRs))
	}
}

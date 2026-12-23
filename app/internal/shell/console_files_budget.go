package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"agentlite/internal/memory"
	"agentlite/internal/project"
)

// filesBudget is what the project Files tab shows about the frozen project
// block: how much of the 24K-token budget the in-context files use, which
// files those are, and how many more are read on demand.
type filesBudget struct {
	Tokens    int
	InContext map[string]bool // slash paths relative to the project, e.g. "sources/a.md"
	OnDemand  int
	OK        bool
}

// computeFilesBudget previews the project's prefix block. It builds the block
// without storing a revision, so looking at the tab never cuts one.
func computeFilesBudget(dir string, meta memory.ProjectMeta) filesBudget {
	block, err := project.BuildPrefix(dir, meta)
	if err != nil {
		return filesBudget{}
	}
	// ManifestCount already counts only the files listed but not inlined.
	b := filesBudget{Tokens: block.InContextTokens, InContext: map[string]bool{}, OnDemand: block.ManifestCount, OK: true}
	for _, f := range block.InContextFiles {
		b.InContext[f] = true
	}
	return b
}

// filesBudgetText is the budget summary line in both languages.
func filesBudgetText(b filesBudget) (zh, en string) {
	k := float64(b.Tokens) / 1000
	limit := project.PrefixTokenBudget / 1000
	zh = fmt.Sprintf("上下文内资料 %.1fK / %dK tokens · 其余 %d 个文件按需读取", k, limit, b.OnDemand)
	en = fmt.Sprintf("In context %.1fK / %dK tokens · %d other files read on demand", k, limit, b.OnDemand)
	return zh, en
}

type filesBudgetEntry struct {
	sig    string
	budget filesBudget
}

var (
	filesBudgetMu    sync.Mutex
	filesBudgetCache = map[string]filesBudgetEntry{}
)

// projectFilesBudget returns the cached budget preview of p, recomputing it
// only when the project's header or file set changed. sources is the tab's
// already loaded source set and is part of the cache signature.
func (s *Shell) projectFilesBudget(p memory.ProjectMeta, sources map[string]string) filesBudget {
	if strings.TrimSpace(p.Dir) == "" {
		return filesBudget{}
	}
	names := make([]string, 0, len(sources))
	for name, body := range sources {
		names = append(names, fmt.Sprintf("%s:%d", name, len(body)))
	}
	sort.Strings(names)
	var sb strings.Builder
	sb.WriteString(p.Title + "|" + p.Kind + "|" + p.Scope + "|" + p.Description + "|" + p.UpdatedAt.String())
	for _, sub := range []string{"sources", "deliverables"} {
		if fi, err := os.Stat(filepath.Join(p.Dir, sub)); err == nil {
			sb.WriteString("|" + sub + "@" + fi.ModTime().String())
		}
	}
	sb.WriteString("|" + strings.Join(names, ","))
	sig := sb.String()

	filesBudgetMu.Lock()
	defer filesBudgetMu.Unlock()
	if e, ok := filesBudgetCache[p.Dir]; ok && e.sig == sig {
		return e.budget
	}
	b := computeFilesBudget(p.Dir, p)
	filesBudgetCache[p.Dir] = filesBudgetEntry{sig: sig, budget: b}
	return b
}

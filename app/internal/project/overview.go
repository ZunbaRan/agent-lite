package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"agentlite/internal/memory"
)

// EnforcedScope is the scope that changes behaviour (vault prompt layout,
// vault mount rule, memory routing). It is EffectiveScope with one exception:
// the Kind fallback, which shows a local "general" project that never had a
// scope set as isolated, is a label only. v0.10.1 never isolated such a
// project (memory.Store.IsProjectIsolated reads the stored scope), and
// projects the agent creates are exactly that kind, so they are enforced as
// personal projects. A scope set explicitly, in the project or in
// console_biz.json, and a replica's scope are enforced as they are.
func EnforcedScope(meta memory.ProjectMeta, bizScope string) Scope {
	scope, _ := EffectiveScope(meta, bizScope)
	if scope == ScopeIsolated && meta.Origin == nil && strings.TrimSpace(meta.Scope) == "" && strings.TrimSpace(bizScope) == "" {
		return ScopePersonal
	}
	return scope
}

// EnforcedInfo is Info with EffScope replaced by the enforced scope. Callers
// that decide behaviour from the scope use it; callers that show the scope
// use Info.
func (l *Local) EnforcedInfo(ctx context.Context, id string) (Info, error) {
	inf, err := l.Info(ctx, id)
	if err != nil {
		return Info{}, err
	}
	inf.EffScope = EnforcedScope(inf.ProjectMeta, l.bizScope(inf.ID))
	return inf, nil
}

// EnforcedInfoOf returns the project's view with the enforced scope when the
// store can tell a label from an explicit scope, and the plain view otherwise.
func EnforcedInfoOf(ctx context.Context, st Store, id string) (Info, error) {
	if st == nil {
		return Info{}, ErrNotFound
	}
	if e, ok := st.(interface {
		EnforcedInfo(context.Context, string) (Info, error)
	}); ok {
		return e.EnforcedInfo(ctx, id)
	}
	return st.Info(ctx, id)
}

// EnforcedMemoryTargetFor is MemoryTargetFor deciding from enforced scopes.
func EnforcedMemoryTargetFor(reg Registry, anchor string, mounts []string, dec memory.ProjectRoutingDecision) MemoryTarget {
	in := MemoryRouteInput{Anchor: anchor, Mounts: mounts, Decision: dec}
	if reg != nil {
		in.Lookup = func(id string) (Info, bool) {
			inf, err := EnforcedInfoOf(context.Background(), reg.For(id), id)
			return inf, err == nil
		}
	}
	return ResolveMemoryTarget(in)
}

// ReadOverview returns OVERVIEW.md of the project in dir together with the
// hash memory.Store.UpdateProjectOverview expects as expectedHash. Both are ""
// when the file does not exist yet, which makes the update unconditional.
func ReadOverview(dir string) (text, hash string) {
	if strings.TrimSpace(dir) == "" {
		return "", ""
	}
	b, err := os.ReadFile(filepath.Join(dir, "OVERVIEW.md"))
	if err != nil {
		return "", ""
	}
	return string(b), hashBytes(b)
}

// NotesTail returns the end of the project's notes.md, at most maxRunes runes,
// cut at a line start. It is the "recent notes" index handed to a distiller.
func NotesTail(dir string, maxRunes int) string {
	if strings.TrimSpace(dir) == "" || maxRunes <= 0 {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, "notes.md"))
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(b), ""))
	rs := []rune(text)
	if len(rs) <= maxRunes {
		return text
	}
	tail := string(rs[len(rs)-maxRunes:])
	if i := strings.IndexByte(tail, '\n'); i >= 0 && i+1 < len(tail) {
		tail = tail[i+1:]
	}
	return strings.TrimSpace(tail)
}

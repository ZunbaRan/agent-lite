package project

import (
	"context"
	"errors"

	"agentlite/internal/memory"
)

// Memory target modes.
const (
	MemoryPersonal = "personal" // v0.10.1 behaviour: USER.md, events, daily, personal wiki
	MemoryProject  = "project"  // durable knowledge goes to the project
	MemoryAsk      = "ask"      // several projects could be meant: ask the user first
)

// MemoryTarget says where durable knowledge from one turn is written.
type MemoryTarget struct {
	Mode    string // "personal" | "project" | "ask"
	Project string // set when Mode == "project"
	Role    Role   // the member's role in Project; decides direct write vs proposal
}

// MemoryRouteInput is one thread's state for one turn.
type MemoryRouteInput struct {
	// Anchor is the project the thread was created for ("" for none).
	Anchor string
	// Mounts are the projects mounted on the thread. The anchor may or may not be listed.
	Mounts []string
	// Decision is this turn's routing decision from memory.AnalyzeProjectRouting.
	Decision memory.ProjectRoutingDecision
	// Lookup returns a project's scope and the member's role. A nil Lookup, or
	// ok == false, means the project is unknown.
	Lookup func(id string) (Info, bool)
}

var (
	// ErrProjectFact refuses a USER.md write that carries project knowledge.
	ErrProjectFact = errors.New("project facts belong in the project; use `project_space`")
	// ErrVaultMemory refuses any personal memory write from a vault project thread.
	ErrVaultMemory = errors.New("project: a vault project thread cannot write personal memory")
)

// ResolveMemoryTarget decides, for a thread and a turn, where durable
// knowledge is written (spec 10.1):
//
//   - No anchor, no mounts: personal.
//   - Anchor project: the anchor. An off-topic turn goes to personal memory,
//     and a turn that explicitly targets another mounted project goes there.
//   - No anchor, one mount: the project when it is a vault or a published Team
//     Project (same off-topic exception); personal otherwise, which keeps
//     v0.10.1 behaviour for personal projects and for Team Drafts (labelled
//     shared, never published), since a draft behaves as a personal project.
//   - Several mounts: the project a targeted decision names; "ask" on
//     ambiguity; personal otherwise.
//
// A vault (isolated) project never falls back to personal memory, even on an
// off-topic turn: its thread may not write personal memory at all.
func ResolveMemoryTarget(in MemoryRouteInput) MemoryTarget {
	lookup := func(id string) (Info, bool) {
		if in.Lookup == nil || id == "" {
			return Info{}, false
		}
		return in.Lookup(id)
	}
	personal := MemoryTarget{Mode: MemoryPersonal}
	project := func(id string) MemoryTarget {
		role := RoleOwner
		if inf, ok := lookup(id); ok && inf.MyRole != "" {
			role = inf.MyRole
		}
		return MemoryTarget{Mode: MemoryProject, Project: id, Role: role}
	}
	isVault := func(id string) bool {
		inf, ok := lookup(id)
		return ok && inf.EffScope == ScopeIsolated
	}

	anchor := memory.SanitizeSlug(in.Anchor)
	var mounts []string
	mounted := map[string]bool{}
	for _, raw := range in.Mounts {
		id := memory.SanitizeSlug(raw)
		if id == "" || mounted[id] {
			continue
		}
		mounted[id] = true
		if id != anchor {
			mounts = append(mounts, id)
		}
	}
	if anchor != "" {
		mounted[anchor] = true
	}
	// targeted is the mounted project a targeted decision names, or "".
	targeted := func() string {
		if in.Decision.Kind != memory.RouteMountedTargeted {
			return ""
		}
		for _, m := range in.Decision.MatchedProjects {
			if id := memory.SanitizeSlug(m.ID); mounted[id] {
				return id
			}
		}
		return ""
	}
	offTopic := in.Decision.Kind == memory.RouteOffTopic

	if anchor != "" {
		if isVault(anchor) {
			return project(anchor)
		}
		if t := targeted(); t != "" && t != anchor {
			return project(t)
		}
		if offTopic {
			return personal
		}
		return project(anchor)
	}

	switch len(mounts) {
	case 0:
		return personal
	case 1:
		id := mounts[0]
		inf, ok := lookup(id)
		if !ok {
			return personal
		}
		switch {
		case inf.EffScope == ScopeIsolated:
			return project(id)
		case inf.EffScope == ScopeShared && inf.Published:
			if offTopic {
				return personal
			}
			return project(id)
		}
		return personal
	}

	if t := targeted(); t != "" {
		return project(t)
	}
	if in.Decision.Kind == memory.RouteAmbiguity {
		return MemoryTarget{Mode: MemoryAsk}
	}
	return personal
}

// MemoryTargetFor resolves the target using a registry for scope and role.
func MemoryTargetFor(reg Registry, anchor string, mounts []string, dec memory.ProjectRoutingDecision) MemoryTarget {
	in := MemoryRouteInput{Anchor: anchor, Mounts: mounts, Decision: dec}
	if reg != nil {
		in.Lookup = func(id string) (Info, bool) {
			st := reg.For(id)
			if st == nil {
				return Info{}, false
			}
			inf, err := st.Info(context.Background(), id)
			return inf, err == nil
		}
	}
	return ResolveMemoryTarget(in)
}

// ContainsProjectFact reports whether text names the project by slug or
// title. It is the guard at the USER.md door, and uses the same matcher
// PurgeProject uses to scrub a project's references from personal memory.
func ContainsProjectFact(text string, meta memory.ProjectMeta) bool {
	return memory.TextMentionsProject(text, meta.ID, meta.Title)
}

// CheckUserMemoryWrite applies the rule for memory(scope: user) while the
// turn's target is a project (spec 10.2): a vault project always refuses;
// any other project refuses text that carries the project's slug or title and
// lets genuine personal preferences through.
func CheckUserMemoryWrite(text string, inf Info) error {
	if inf.EffScope == ScopeIsolated {
		return ErrVaultMemory
	}
	if ContainsProjectFact(text, inf.ProjectMeta) {
		return ErrProjectFact
	}
	return nil
}

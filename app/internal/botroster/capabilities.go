package botroster

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// UsePackTimeout guards dynamic capability pack loading from stalling a turn.
	UsePackTimeout = 15 * time.Second
)

var (
	ErrSharedCapabilityProtected = errors.New("shared capability definition is write-protected: only Main Chief Bot may modify shared MCP/Skill definitions")
	ErrPackOff                   = errors.New("capability pack is disabled (off) for this bot")
	ErrPackNotFound              = errors.New("capability pack not found")
)

// TEAM_RULES is the byte-identical global static prefix placed BEFORE all dynamic
// capability catalogs and per-bot identity tails so every Bot shares the exact
// same initial prompt prefix bytes (maximizing KV-Cache prefix hits).
const TEAM_RULES = `# Multi-Bot Distributed Context Protocol
You operate inside Agent Lite's Actor-based Multi-Bot network where context is sharded by specialist responsibility:
1. Never assume teammates share your private transcript. Discover active teammates on demand via list_bots() — teammate rosters are never hardcoded in prompts.
2. Exchange high-signal conclusions across bots:
   - message_bot(target, goal): delegate or consult a specialist Bot (returns concise result_summary + optional result_ref file handle).
   - note_bot(target, note): record zero-wake asynchronous notes (0 immediate tokens; delivered on target's next natural turn).
   - post_to_group / delegate_work: collaborate in multi-bot rooms without echo loops. Writing @Name in normal visible room replies is UI highlight only and never wakes anyone.
   - read_own_chat / read_group_chat: pull deeper historical context across archived segments or group ledgers via FTS5 search.
3. Capability packs marked "catalog" can be loaded on demand with use_pack(name) and released via drop_pack(name) (deferred cleanly to turn end for zero KV-Cache prefix mutation).`

// MAIN_RULES is appended exclusively inside the static identity block of "main"
// (Chief / amphibious coordinator across Muse, Thread, and Bot modes).
const MAIN_RULES = `## Chief Coordinator Privileges (team-admin)
As the Main Agent (Chief), you bridge Muse floating chat, Workbench parent-child threads (chat_session), background workers (bg_task_dispatch), and the entire specialist Bot & Group network (bot_admin, message_bot, note_bot, post_to_group, delegate_work). Keep responses concise and synthesize multi-bot results cleanly for the user.`

// CapabilityPackSpec describes one available MCP server or Skill pack.
type CapabilityPackSpec struct {
	Name        string          `json:"name"`
	Kind        string          `json:"kind"` // "mcp" | "skill"
	Summary     string          `json:"summary"`
	FullContent string          `json:"full_content,omitempty"` // full schema/playbook loaded when Always or via use_pack
	State       CapabilityState `json:"state"`
}

// PackLoader dynamically loads a Catalog pack's full playbook/schema when use_pack(name) is called.
type PackLoader func(ctx context.Context, name string) (string, error)

// BuildBotSystemPrompt constructs a strictly deterministic, zero-prefix-jitter
// System Prompt for bot:
//  1. Fixed TEAM_RULES prefix (identical across all bots)
//  2. Deterministic sorted Always packs + 1-line Catalog feature-packs
//  3. Bot's own `# Your identity` tail (NEVER includes dynamic teammate lists!)
func BuildBotSystemPrompt(bot BotProfile, packs []CapabilityPackSpec) string {
	var sb strings.Builder
	sb.WriteString(TEAM_RULES)
	sb.WriteString("\n\n")

	sorted := make([]CapabilityPackSpec, len(packs))
	copy(sorted, packs)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Kind != sorted[j].Kind {
			return sorted[i].Kind < sorted[j].Kind
		}
		return sorted[i].Name < sorted[j].Name
	})

	var alwaysPacks []CapabilityPackSpec
	var catalogPacks []CapabilityPackSpec
	for _, p := range sorted {
		st := effectivePackState(bot, p)
		switch st {
		case StateAlways:
			alwaysPacks = append(alwaysPacks, p)
		case StateCatalog:
			catalogPacks = append(catalogPacks, p)
		case StateOff:
			// Omitted completely.
		}
	}

	if len(alwaysPacks) > 0 {
		sb.WriteString("<always-capabilities>\n")
		for _, p := range alwaysPacks {
			body := strings.TrimSpace(p.FullContent)
			if body == "" {
				body = strings.TrimSpace(p.Summary)
			}
			fmt.Fprintf(&sb, "## [%s] %s\n%s\n\n", p.Kind, p.Name, body)
		}
		sb.WriteString("</always-capabilities>\n\n")
	}

	if len(catalogPacks) > 0 {
		sb.WriteString("<feature-packs>\n")
		for _, p := range catalogPacks {
			sum := strings.Join(strings.Fields(strings.TrimSpace(p.Summary)), " ")
			if rs := []rune(sum); len(rs) > 96 {
				sum = string(rs[:96]) + "…"
			}
			fmt.Fprintf(&sb, "- %s (%s): %s\n", p.Name, p.Kind, sum)
		}
		sb.WriteString("</feature-packs>\n\n")
	}

	sb.WriteString("# Your identity\n")
	name := strings.TrimSpace(bot.Name)
	if name == "" {
		name = ResolveMachineAgentName()
	}
	handle := strings.TrimSpace(bot.Handle)
	if handle == "" {
		handle = NormalizeHandle(name)
	}
	fmt.Fprintf(&sb, "- Name: %s\n", name)
	fmt.Fprintf(&sb, "- Handle: @%s\n", handle)
	if role := strings.TrimSpace(bot.Role); role != "" {
		fmt.Fprintf(&sb, "- Role: %s\n", role)
	}
	if wd := strings.TrimSpace(bot.WorkDir); wd != "" {
		fmt.Fprintf(&sb, "- Workspace: %s\n", wd)
	}
	if inst := strings.TrimSpace(bot.SystemPrompt); inst != "" {
		sb.WriteString("\n## Instructions\n")
		sb.WriteString(inst)
		sb.WriteByte('\n')
	}
	if bot.IsMain {
		sb.WriteByte('\n')
		sb.WriteString(MAIN_RULES)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func effectivePackState(bot BotProfile, p CapabilityPackSpec) CapabilityState {
	switch strings.ToLower(strings.TrimSpace(p.Kind)) {
	case "mcp":
		if st, ok := bot.MCPStates[p.Name]; ok && st != "" {
			return ParseCapabilityState(string(st))
		}
	case "skill":
		if st, ok := bot.SkillStates[p.Name]; ok && st != "" {
			return ParseCapabilityState(string(st))
		}
	}
	if p.State != "" {
		return ParseCapabilityState(string(p.State))
	}
	return StateCatalog
}

// TurnCapabilitySession manages turn-boundary capability freezing so calling
// use_pack / drop_pack inside a multi-step tool loop NEVER mutates the active
// turn's system prompt or active tool schema prefix (PrefixMutations() == 0).
type TurnCapabilitySession struct {
	mu              sync.Mutex
	bot             BotProfile
	catalog         map[string]CapabilityPackSpec
	frozenPacks     []CapabilityPackSpec
	frozenPrompt    string
	frozenHash      string
	inTurn          bool
	loadedPacks     map[string]string // dynamically activated packs (available next turn or via tool output)
	pendingDrops    map[string]bool   // queued drops deferred strictly until OnTurnEnd
	prefixMutations int
	loader          PackLoader
}

// NewTurnCapabilitySession constructs a capability freeze controller for bot.
func NewTurnCapabilitySession(bot BotProfile, available []CapabilityPackSpec, loader PackLoader) *TurnCapabilitySession {
	cat := make(map[string]CapabilityPackSpec, len(available))
	for _, p := range available {
		cat[p.Name] = p
	}
	s := &TurnCapabilitySession{
		bot:          bot.Clone(),
		catalog:      cat,
		loadedPacks:  map[string]string{},
		pendingDrops: map[string]bool{},
		loader:       loader,
	}
	s.rebuildFrozenLocked()
	return s
}

func (s *TurnCapabilitySession) rebuildFrozenLocked() {
	packs := make([]CapabilityPackSpec, 0, len(s.catalog))
	for _, p := range s.catalog {
		cp := p
		if content, loaded := s.loadedPacks[p.Name]; loaded && effectivePackState(s.bot, p) != StateOff {
			cp.State = StateAlways
			if content != "" {
				cp.FullContent = content
			}
			// Keep bot's override map view consistent only for promoted active packs between turns.
			if cp.Kind == "mcp" {
				if s.bot.MCPStates == nil {
					s.bot.MCPStates = map[string]CapabilityState{}
				}
				if s.bot.MCPStates[p.Name] != StateOff {
					// Keep original state in catalog; mark cp directly by temporarily overriding map copy
				}
			}
		}
		packs = append(packs, cp)
	}
	botView := s.bot.Clone()
	for name := range s.loadedPacks {
		if p, ok := s.catalog[name]; ok {
			if p.Kind == "mcp" && botView.MCPStates[name] != StateOff {
				botView.MCPStates[name] = StateAlways
			} else if p.Kind == "skill" && botView.SkillStates[name] != StateOff {
				botView.SkillStates[name] = StateAlways
			}
		}
	}
	s.frozenPacks = packs
	s.frozenPrompt = BuildBotSystemPrompt(botView, packs)
	sum := sha256.Sum256([]byte(s.frozenPrompt))
	s.frozenHash = hex.EncodeToString(sum[:])
}

// OnTurnStart snapshots and freezes the capability catalog and prompt prefix
// for the entire duration of the turn's multi-step tool loop.
func (s *TurnCapabilitySession) OnTurnStart() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.inTurn {
		s.rebuildFrozenLocked()
		s.inTurn = true
	}
	return s.frozenPrompt
}

// CurrentSystemPrompt returns the active prompt; while inside a turn it verifies
// byte-level prefix immutability against the turn-start snapshot.
func (s *TurnCapabilitySession) CurrentSystemPrompt() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inTurn {
		sum := sha256.Sum256([]byte(s.frozenPrompt))
		if hex.EncodeToString(sum[:]) != s.frozenHash {
			s.prefixMutations++
		}
	}
	return s.frozenPrompt
}

// UsePack loads a "catalog" (or "always") pack on demand with a strict 15s
// timeout guard. Within the current turn, it returns the pack instructions as a
// tool result WITHOUT mutating frozenPrompt (keeping PrefixMutations() == 0).
func (s *TurnCapabilitySession) UsePack(ctx context.Context, name string) (string, error) {
	packName := strings.TrimSpace(name)
	s.mu.Lock()
	spec, ok := s.catalog[packName]
	if !ok {
		s.mu.Unlock()
		return "", fmt.Errorf("%w: %q", ErrPackNotFound, packName)
	}
	st := effectivePackState(s.bot, spec)
	if st == StateOff {
		s.mu.Unlock()
		return "", fmt.Errorf("%w: %q", ErrPackOff, packName)
	}
	delete(s.pendingDrops, packName)
	loader := s.loader
	fallback := spec.FullContent
	if fallback == "" {
		fallback = spec.Summary
	}
	s.mu.Unlock()

	loadCtx, cancel := context.WithTimeout(ctx, UsePackTimeout)
	defer cancel()

	content := fallback
	if loader != nil {
		loaded, err := loader(loadCtx, packName)
		if err != nil {
			return "", fmt.Errorf("use_pack(%q) failed: %w", packName, err)
		}
		if strings.TrimSpace(loaded) != "" {
			content = loaded
		}
	}

	s.mu.Lock()
	s.loadedPacks[packName] = content
	// NOTE: We intentionally DO NOT call rebuildFrozenLocked() while s.inTurn == true
	// so the active turn's system prompt prefix remains 100% byte-frozen!
	if !s.inTurn {
		s.rebuildFrozenLocked()
	}
	s.mu.Unlock()
	return content, nil
}

// DropPack queues packName into pendingDrops without unloading mid-turn,
// deferring actual removal strictly until OnTurnEnd() so PrefixMutations() == 0.
func (s *TurnCapabilitySession) DropPack(name string) (deferred bool, err error) {
	packName := strings.TrimSpace(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.catalog[packName]; !ok {
		return false, fmt.Errorf("%w: %q", ErrPackNotFound, packName)
	}
	if s.inTurn {
		s.pendingDrops[packName] = true
		return true, nil
	}
	delete(s.loadedPacks, packName)
	s.rebuildFrozenLocked()
	return false, nil
}

// PendingDrops returns the list of packs currently queued for turn-end unload.
func (s *TurnCapabilitySession) PendingDrops() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.pendingDrops))
	for k := range s.pendingDrops {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// OnTurnEnd drains pendingDrops and updates the next turn's capability snapshot.
func (s *TurnCapabilitySession) OnTurnEnd() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var dropped []string
	for name := range s.pendingDrops {
		delete(s.loadedPacks, name)
		dropped = append(dropped, name)
	}
	sort.Strings(dropped)
	s.pendingDrops = map[string]bool{}
	s.inTurn = false
	s.rebuildFrozenLocked()
	return dropped
}

// PrefixMutations returns the count of mid-turn prompt prefix mutations observed
// (must always remain 0).
func (s *TurnCapabilitySession) PrefixMutations() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prefixMutations
}

// CheckSharedCapabilityWrite enforces DS-Bot's capabilityEditBlocker rule:
// if a global Skill or MCP pack is shared across multiple Bots (referenced as
// non-Off by >= 2 bots, or globally shared), non-Main specialist Bots are
// blocked from editing or mutating its definition.
func (r *Roster) CheckSharedCapabilityWrite(callerBotID, capKind, capName string) error {
	cid := strings.TrimSpace(callerBotID)
	if cid == MainBotID {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	caller, ok := r.bots[cid]
	if !ok || caller == nil {
		return ErrBotNotFound
	}
	if caller.IsMain {
		return nil
	}

	kind := strings.ToLower(strings.TrimSpace(capKind))
	name := strings.TrimSpace(capName)
	refs := 0
	for _, b := range r.bots {
		switch kind {
		case "mcp":
			st, exists := b.MCPStates[name]
			if !exists || st != StateOff {
				refs++
			}
		case "skill":
			st, exists := b.SkillStates[name]
			if !exists || st != StateOff {
				refs++
			}
		default:
			refs++
		}
	}
	if refs > 1 {
		return fmt.Errorf("%w (capability %s:%s is shared by %d bots)", ErrSharedCapabilityProtected, kind, name, refs)
	}
	return nil
}

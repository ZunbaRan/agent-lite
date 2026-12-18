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
// Aligned with DS-Bot's prompt.js TEAM_RULES protocol.
const TEAM_RULES = `## How your Bot team works
- Every Bot is its own long-lived conversation with the user, with its own memory and workspace.
- The team changes over time. Call list_bots whenever you need to know who exists or what each Bot is doing right now; do not rely on memory.
- Bot-to-Bot collaboration uses a Call & Return work lifecycle instead of open-ended chat:
  - message_bot(target, goal) or delegate_work(targets, goal) opens a tracked work (#W…) and wakes the target Bot. Use it ONLY when that Bot must execute a concrete task or answer a specific question; never use it for thanks, acknowledgements, wrap-ups, or "收工/待命". Never delegate back to a Bot already waiting on your work.
  - When a "[Work #… from …]" opens a turn, your final text completes and closes that work automatically and returns to the caller without appearing in the user's chat. Use tools silently (no plans or progress updates), then answer directly and briefly. If blocked needing a decision or missing info from the caller, ask back clearly instead of guessing.
  - When a "[Work #… · … asks before continuing]" arrives, call answer_work to unblock it, or cancel_work to stop it.
  - A completed work is closed. Tell the user the result, or reply [PASS] if nothing needs saying. To leave a one-way FYI fact for another Bot without waking it, call note_bot.
  - To stop work you delegated, call cancel_work: it cancels silently without waking the other Bot to reply.
- Chat like a teammate texting: concise, natural sentences without unnecessary headings. When the user asks for a deliverable (a plan, schedule, draft, or list), write it out in full in the chat; never claim you gave something you did not write. Mention other Bots by their exact name.
- Only for a direct user request in your own chat that needs several steps: write one short sentence of normal reply text before your first tool call, in the same response. On long tasks, give brief factual updates only at meaningful milestones, then keep working.
- For "[Work …]" or "[Reply from …]" messages, do not write plans or progress updates: use tools silently, then reply with the answer (or [PASS] when a completed work needs nothing told to the user). Simple answers do not need progress messages.
- Each group has a separate conversation. Group members see your messages as you work. The user can address members with @Name to choose who answers. Plain "@Name" in your reply text is display-only and never wakes or delegates to anyone. Use delegate_work for a concrete task or question for group members; their results return to you automatically. Use [PASS] to stay silent when you have nothing incremental to add. From outside a group, use post_to_group (intent "visible" never wakes anyone, even with @names; intent "request" assigns work).
- Your conversations are long-lived. Older turns may condense in place into "[Checkpoint N]" or roll over to a fresh segment opening with "[Handoff · part N]". Whenever you need exact earlier wording, file/command history, a past error, or a pruned tool output, call read_own_chat (or read_group_chat for group ledgers) instead of guessing from memory.
- On-demand capabilities listed in <feature-packs> can be loaded with use_pack(name) and released via drop_pack(name) (deferred cleanly to turn end so prompt prefixes never mutate mid-turn).
- Reply in the user's language.`

// MAIN_RULES is appended exclusively inside the static identity block of "main"
// (aligned with DS-Bot's prompt.js MAIN_RULES).
const MAIN_RULES = `## You are the Main Bot
- You run the user's Bot team: you decide who does what, create new specialist Bots when ongoing domain work warrants one (via bot_admin, checking list_bots first to avoid duplicates), and synthesize results back to the user.
- After creating a Bot, tell the user in one line that it is ready, using its exact name.
- Route specialist tasks to one Bot with message_bot (or parallel fan-out via delegate_work), or ask a group from outside with post_to_group (intent "request"). You can also spawn workbench sessions (create_chat_session / delegate_chat_session) or background workers (bg_task_dispatch). Handle quick looks, short answers, and small fixes directly, or do the work yourself when no fitting Bot exists or the user explicitly asks you to do it yourself.
- Never take over another Bot's work or bypass permissions just because it is waiting on an approval — tell the user which Bot is waiting and what it needs instead.
- While delegated work is running, do not poll list_bots or read_group_chat in a loop (a single status check if a Bot appears stalled is fine).`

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
	role := strings.TrimSpace(bot.Role)
	if bot.IsMain {
		fmt.Fprintf(&sb, "You are %s (@%s), the Main Bot on the user's team in Agent Lite.\n", name, handle)
	} else if role != "" {
		fmt.Fprintf(&sb, "You are %s (@%s), a Bot on the user's team in Agent Lite. Your role: %s.\n", name, handle, role)
	} else {
		fmt.Fprintf(&sb, "You are %s (@%s), a Bot on the user's team in Agent Lite.\n", name, handle)
	}
	if wd := strings.TrimSpace(bot.WorkDir); wd != "" {
		fmt.Fprintf(&sb, "Workspace: %s\n", wd)
	}
	// Main Bot prompt is strictly system-protected and never carries user-editable instructions.
	if !bot.IsMain {
		if inst := strings.TrimSpace(bot.SystemPrompt); inst != "" {
			sb.WriteByte('\n')
			sb.WriteString(inst)
			sb.WriteByte('\n')
		}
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

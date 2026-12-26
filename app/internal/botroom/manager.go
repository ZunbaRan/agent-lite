package botroom

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"agentlite/internal/botcoord"
	"agentlite/internal/botroster"
)

// mentionTokenAtRe matches one @handle token starting exactly at a marker.
// It is the fallback when no member label is a prefix of the text after the
// marker (e.g. a handle the roster normalizes differently).
var mentionTokenAtRe = regexp.MustCompile(`^[@＠]([\p{L}\p{N}_-]+)`)

type groupsDisk struct {
	Groups []GroupProfile `json:"groups"`
}

// CreateGroupRequest specifies parameters for creating a Multi-Bot group.
type CreateGroupRequest struct {
	ID                 string
	Name               string
	Mode               RoomMode
	AdminBotID         string
	MemberIDs          []string
	ScopeKey           string
	BridgePrivateBrief bool
}

// Manager orchestrates Multi-Bot groups, append-only JSONL ledgers, 3-way
// zero-echo routing, unseen cursor windows, and FTS5 cross-vault retrieval.
type Manager struct {
	mu        sync.Mutex
	stateDir  string
	filePath  string
	ledgerDir string
	roster    *botroster.Roster
	coord     *botcoord.Coordinator
	fts       *VaultFTS
	groups    map[string]*GroupProfile
}

// Options configures a room Manager.
type Options struct {
	StateDir string
	Roster   *botroster.Roster
	Coord    *botcoord.Coordinator
}

// Open loads or initializes the Multi-Bot Group Manager and FTS5 cross-vault bridge.
func Open(opts Options) (*Manager, error) {
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		return nil, errors.New("botroom: StateDir is required")
	}
	if opts.Roster == nil {
		return nil, errors.New("botroom: Roster is required")
	}
	ledgerDir := filepath.Join(stateDir, "ledger")
	if err := os.MkdirAll(ledgerDir, 0o700); err != nil {
		return nil, err
	}
	fts, err := OpenVaultFTS(filepath.Join(stateDir, "bots_vault_fts.sqlite"))
	if err != nil {
		return nil, fmt.Errorf("botroom: open vault fts: %w", err)
	}

	m := &Manager{
		stateDir:  stateDir,
		filePath:  filepath.Join(stateDir, "bot_groups.json"),
		ledgerDir: ledgerDir,
		roster:    opts.Roster,
		coord:     opts.Coord,
		fts:       fts,
		groups:    map[string]*GroupProfile{},
	}
	if raw, err := os.ReadFile(m.filePath); err == nil && len(raw) > 0 {
		var disk groupsDisk
		if json.Unmarshal(raw, &disk) == nil {
			for i := range disk.Groups {
				gp := disk.Groups[i].Clone()
				m.groups[gp.ID] = &gp
			}
		}
	}

	// Bind RoomChecker into Roster so room:<roomId>:<botId> strictly returns ("", false)
	// when a bot leaves a room or a room is dissolved.
	opts.Roster.SetRoomChecker(m.IsActiveMember)
	return m, nil
}

// Close closes the underlying FTS5 database.
func (m *Manager) Close() error {
	if m == nil || m.fts == nil {
		return nil
	}
	return m.fts.Close()
}

// FTS exposes the cross-vault FTS5 index for recording own-chat messages.
func (m *Manager) FTS() *VaultFTS { return m.fts }

// IsActiveMember reports whether groupID exists, is not dissolved, and currently
// contains botID.
func (m *Manager) IsActiveMember(groupID, botID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.groups[strings.TrimSpace(groupID)]
	if !ok || g == nil || g.Dissolved {
		return false
	}
	return slices.Contains(g.MemberIDs, strings.TrimSpace(botID))
}

func (m *Manager) saveLocked() error {
	ids := make([]string, 0, len(m.groups))
	for id := range m.groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	disk := groupsDisk{Groups: make([]GroupProfile, 0, len(ids))}
	for _, id := range ids {
		disk.Groups = append(disk.Groups, m.groups[id].Clone())
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.filePath)
}

func (m *Manager) ledgerPath(groupID string) string {
	return filepath.Join(m.ledgerDir, "group-"+filepath.Base(strings.TrimSpace(groupID))+".jsonl")
}

func (m *Manager) appendLedgerLocked(g *GroupProfile, entry LedgerEntry) (LedgerEntry, error) {
	g.LatestSeq++
	entry.Seq = g.LatestSeq
	entry.RoomID = g.ID
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = time.Now().UTC()
	}
	g.UpdatedAt = entry.CreatedAt

	f, err := os.OpenFile(m.ledgerPath(g.ID), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return LedgerEntry{}, err
	}
	line, err := json.Marshal(entry)
	if err != nil {
		_ = f.Close()
		return LedgerEntry{}, err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		_ = f.Close()
		return LedgerEntry{}, err
	}
	_ = f.Close()

	// Sender has naturally seen up to their own entry.
	if entry.SenderKind == "bot" && entry.SenderID != "" {
		if g.SeenSeq == nil {
			g.SeenSeq = map[string]int64{}
		}
		if entry.Seq > g.SeenSeq[entry.SenderID] {
			g.SeenSeq[entry.SenderID] = entry.Seq
		}
	}
	_ = m.saveLocked()
	_ = m.fts.RecordGroupEntry(entry)
	return entry, nil
}

// ReadLedger reads all persisted entries (optionally excluding SuppressedPass)
// directly from ledger/group-<id>.jsonl without instantiating any Bot runtime.
func (m *Manager) ReadLedger(groupID string, includeSuppressedPass bool) ([]LedgerEntry, error) {
	p := m.ledgerPath(groupID)
	f, err := os.Open(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []LedgerEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e LedgerEntry
		if json.Unmarshal([]byte(line), &e) == nil {
			if !includeSuppressedPass && e.SuppressedPass {
				continue
			}
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

// CreateGroup creates a Multi-Bot room, rejecting any Private Bot member.
func (m *Manager) CreateGroup(req CreateGroupRequest) (GroupProfile, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return GroupProfile{}, errors.New("group name is required")
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = NewGroupID()
	}

	var members []string
	seen := map[string]bool{}
	addMember := func(rawID string) error {
		q := strings.TrimSpace(rawID)
		if q == "" {
			return nil
		}
		bp, ok := m.roster.Get(q, true)
		if !ok {
			return fmt.Errorf("member bot %q not found", q)
		}
		if bp.Private {
			return fmt.Errorf("%w: %s", ErrPrivateBotForbiddenInRoom, bp.ID)
		}
		if !seen[bp.ID] {
			seen[bp.ID] = true
			members = append(members, bp.ID)
		}
		return nil
	}

	adminID := strings.TrimSpace(req.AdminBotID)
	if adminID != "" {
		if err := addMember(adminID); err != nil {
			return GroupProfile{}, err
		}
		if bp, ok := m.roster.Get(adminID, true); ok {
			adminID = bp.ID
		}
	}
	for _, mid := range req.MemberIDs {
		if err := addMember(mid); err != nil {
			return GroupProfile{}, err
		}
	}
	if len(members) == 0 {
		_ = addMember(botroster.MainBotID)
	}
	if adminID == "" && len(members) > 0 {
		adminID = members[0]
	}

	now := time.Now().UTC()
	scope := strings.TrimSpace(req.ScopeKey)
	if scope == "" {
		if adminBot, ok := m.roster.Get(adminID, false); ok && adminBot.ScopeKey != "" {
			scope = adminBot.ScopeKey
		} else {
			scope = "default"
		}
	}

	m.mu.Lock()
	if _, exists := m.groups[id]; exists {
		m.mu.Unlock()
		return GroupProfile{}, fmt.Errorf("group %q already exists", id)
	}
	gp := &GroupProfile{
		ID:                 id,
		Name:               name,
		Mode:               ParseRoomMode(string(req.Mode)),
		AdminBotID:         adminID,
		MemberIDs:          members,
		SeenSeq:            map[string]int64{},
		AnchoredSeen:       map[string]bool{},
		ScopeKey:           scope,
		BridgePrivateBrief: req.BridgePrivateBrief,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	m.groups[id] = gp
	if err := m.saveLocked(); err != nil {
		delete(m.groups, id)
		m.mu.Unlock()
		return GroupProfile{}, err
	}
	cp := gp.Clone()
	m.mu.Unlock()

	for _, mid := range cp.MemberIDs {
		m.roster.RegisterRoomThread(cp.ID, mid, "")
	}
	return cp, nil
}

// ListGroups returns all active (non-dissolved) groups.
func (m *Manager) ListGroups() []GroupProfile {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]GroupProfile, 0, len(m.groups))
	for _, g := range m.groups {
		if !g.Dissolved {
			out = append(out, g.Clone())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// GetGroup looks up a group by ID or Name.
func (m *Manager) GetGroup(idOrName string) (GroupProfile, bool) {
	q := strings.TrimSpace(idOrName)
	m.mu.Lock()
	defer m.mu.Unlock()
	if g, ok := m.groups[q]; ok && g != nil && !g.Dissolved {
		return g.Clone(), true
	}
	for _, g := range m.groups {
		if !g.Dissolved && strings.EqualFold(g.Name, q) {
			return g.Clone(), true
		}
	}
	return GroupProfile{}, false
}

// SetGroupMode updates a group's un-mentioned invite mode ("admin" | "everyone").
func (m *Manager) SetGroupMode(groupID string, mode RoomMode) (GroupProfile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.groups[strings.TrimSpace(groupID)]
	if !ok || g == nil || g.Dissolved {
		return GroupProfile{}, ErrGroupNotFound
	}
	g.Mode = ParseRoomMode(string(mode))
	g.UpdatedAt = time.Now().UTC()
	if err := m.saveLocked(); err != nil {
		return GroupProfile{}, err
	}
	return g.Clone(), nil
}

// InviteMember adds a non-private Bot to groupID.
func (m *Manager) InviteMember(groupID, botIDOrHandle string) (GroupProfile, error) {
	bp, ok := m.roster.Get(botIDOrHandle, true)
	if !ok {
		return GroupProfile{}, botroster.ErrBotNotFound
	}
	if bp.Private {
		return GroupProfile{}, fmt.Errorf("%w: %s", ErrPrivateBotForbiddenInRoom, bp.ID)
	}

	m.mu.Lock()
	g, exists := m.groups[strings.TrimSpace(groupID)]
	if !exists || g == nil || g.Dissolved {
		m.mu.Unlock()
		return GroupProfile{}, ErrGroupNotFound
	}
	if !slices.Contains(g.MemberIDs, bp.ID) {
		g.MemberIDs = append(g.MemberIDs, bp.ID)
		g.UpdatedAt = time.Now().UTC()
		if err := m.saveLocked(); err != nil {
			m.mu.Unlock()
			return GroupProfile{}, err
		}
	}
	cp := g.Clone()
	m.mu.Unlock()

	m.roster.RegisterRoomThread(cp.ID, bp.ID, "")
	return cp, nil
}

// RemoveMember removes a Bot from groupID and invalidates its room:<groupID>:<botID>
// logical session so any late async receipts drop cleanly (0 private chat fallback).
func (m *Manager) RemoveMember(groupID, botIDOrHandle string) (GroupProfile, error) {
	targetID := strings.TrimSpace(botIDOrHandle)
	if bp, ok := m.roster.Get(targetID, true); ok {
		targetID = bp.ID
	}

	m.mu.Lock()
	g, exists := m.groups[strings.TrimSpace(groupID)]
	if !exists || g == nil || g.Dissolved {
		m.mu.Unlock()
		return GroupProfile{}, ErrGroupNotFound
	}
	idx := slices.Index(g.MemberIDs, targetID)
	if idx >= 0 {
		g.MemberIDs = append(g.MemberIDs[:idx], g.MemberIDs[idx+1:]...)
		if g.AdminBotID == targetID && len(g.MemberIDs) > 0 {
			g.AdminBotID = g.MemberIDs[0]
		}
		g.UpdatedAt = time.Now().UTC()
		_ = m.saveLocked()
	}
	cp := g.Clone()
	m.mu.Unlock()

	m.roster.RemoveRoomThread(cp.ID, targetID)
	return cp, nil
}

// DissolveGroup dissolves a group and invalidates all room:<groupID>:* sessions.
func (m *Manager) DissolveGroup(groupID string) error {
	gid := strings.TrimSpace(groupID)
	m.mu.Lock()
	g, exists := m.groups[gid]
	if !exists || g == nil {
		m.mu.Unlock()
		return ErrGroupNotFound
	}
	g.Dissolved = true
	g.UpdatedAt = time.Now().UTC()
	err := m.saveLocked()
	m.mu.Unlock()

	m.roster.DissolveRoomThreads(gid)
	return err
}

// mentionCandidate is one label (name, handle or ID) a member answers to.
type mentionCandidate struct {
	label string
	botID string
	runes int
}

// roomMentionCandidates lists every label of g's active, mentionable members,
// longest first, so "@磐石二号" prefers 磐石二号 over 磐石 (PM-454).
func (m *Manager) roomMentionCandidates(g *GroupProfile) []mentionCandidate {
	var cands []mentionCandidate
	for _, mid := range g.MemberIDs {
		bp, ok := m.roster.Get(mid, false)
		if !ok || bp.Stopped {
			continue
		}
		seen := map[string]bool{}
		for _, label := range []string{bp.Name, bp.Handle, bp.ID} {
			label = strings.TrimSpace(strings.TrimLeft(label, "@＠"))
			key := strings.ToLower(label)
			if label == "" || seen[key] {
				continue
			}
			seen[key] = true
			cands = append(cands, mentionCandidate{label: label, botID: bp.ID, runes: utf8.RuneCountInString(label)})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].runes != cands[j].runes {
			return cands[i].runes > cands[j].runes
		}
		return cands[i].label < cands[j].label
	})
	return cands
}

// foldPrefixLen reports whether s starts with prefix under Unicode simple case
// folding, and how many bytes of s the prefix covers.
func foldPrefixLen(s, prefix string) (int, bool) {
	i := 0
	for _, pr := range prefix {
		if i >= len(s) {
			return 0, false
		}
		sr, size := utf8.DecodeRuneInString(s[i:])
		if sr != pr && !equalFoldRune(sr, pr) {
			return 0, false
		}
		i += size
	}
	return i, true
}

func equalFoldRune(a, b rune) bool {
	for r := unicode.SimpleFold(a); r != a; r = unicode.SimpleFold(r) {
		if r == b {
			return true
		}
	}
	return false
}

func isASCIIWordRune(r rune) bool {
	return r < utf8.RuneSelf && (r == '_' || r == '-' || ('0' <= r && r <= '9') || ('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z'))
}

// mentionBoundaryOK rejects a label match that cuts an ASCII word in half
// ("@fe" must not match inside "@feature"). CJK text needs no separator, so
// "@磐石你看下" still resolves to 磐石.
func mentionBoundaryOK(label, after string) bool {
	if after == "" {
		return true
	}
	next, _ := utf8.DecodeRuneInString(after)
	last, _ := utf8.DecodeLastRuneInString(label)
	return !(isASCIIWordRune(last) && isASCIIWordRune(next))
}

// extractRoomMentions resolves @Name / @handle mentions against active members
// of g. At each marker the longest member label that prefixes the following
// text wins, so a mention needs no trailing space or punctuation (PM-454).
func (m *Manager) extractRoomMentions(g *GroupProfile, text string) []string {
	if !strings.ContainsAny(text, "@＠") {
		return nil
	}
	cands := m.roomMentionCandidates(g)
	var out []string
	seen := map[string]bool{}
	add := func(botID string) {
		if !seen[botID] {
			seen[botID] = true
			out = append(out, botID)
		}
	}
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if r != '@' && r != '＠' {
			i += size
			continue
		}
		rest := text[i+size:]
		matched := false
		for _, c := range cands {
			n, ok := foldPrefixLen(rest, c.label)
			if !ok || !mentionBoundaryOK(c.label, rest[n:]) {
				continue
			}
			add(c.botID)
			i += size + n
			matched = true
			break
		}
		if matched {
			continue
		}
		loc := mentionTokenAtRe.FindStringSubmatchIndex(text[i:])
		if loc == nil {
			i += size
			continue
		}
		tok := text[i+loc[2] : i+loc[3]]
		if bp, ok := m.roster.Get(tok, false); ok && !bp.Stopped && slices.Contains(g.MemberIDs, bp.ID) {
			add(bp.ID)
		}
		i += loc[1]
	}
	return out
}

// PostUserInvite appends a human `invite` message to the group ledger and returns
// the entry with computed WakeTargets:
//   - Explicit @A @B -> parallel WakeTargets [A, B]
//   - Un-mentioned + ModeAdmin -> [AdminBotID]
//   - Un-mentioned + ModeEveryone -> all active members (AdminBotID first)
func (m *Manager) PostUserInvite(groupID, userName, text string) (LedgerEntry, error) {
	msg := strings.TrimSpace(text)
	if msg == "" {
		return LedgerEntry{}, errors.New("message text is required")
	}
	if strings.TrimSpace(userName) == "" {
		userName = "User"
	}

	m.mu.Lock()
	g, ok := m.groups[strings.TrimSpace(groupID)]
	if !ok || g == nil {
		m.mu.Unlock()
		return LedgerEntry{}, ErrGroupNotFound
	}
	if g.Dissolved {
		m.mu.Unlock()
		return LedgerEntry{}, ErrGroupDissolved
	}

	mentions := m.extractRoomMentions(g, msg)
	var wakeTargets []string
	if len(mentions) > 0 {
		wakeTargets = slices.Clone(mentions)
	} else if g.Mode == ModeEveryone {
		if g.AdminBotID != "" && slices.Contains(g.MemberIDs, g.AdminBotID) {
			if bp, ok := m.roster.Get(g.AdminBotID, false); ok && !bp.Stopped {
				wakeTargets = append(wakeTargets, g.AdminBotID)
			}
		}
		for _, mid := range g.MemberIDs {
			if mid == g.AdminBotID {
				continue
			}
			if bp, ok := m.roster.Get(mid, false); ok && !bp.Stopped {
				wakeTargets = append(wakeTargets, mid)
			}
		}
	} else {
		if g.AdminBotID != "" && slices.Contains(g.MemberIDs, g.AdminBotID) {
			if bp, ok := m.roster.Get(g.AdminBotID, false); ok && !bp.Stopped {
				wakeTargets = []string{g.AdminBotID}
			}
		}
	}

	entry, err := m.appendLedgerLocked(g, LedgerEntry{
		Kind:        KindInvite,
		SenderKind:  "user",
		SenderID:    "user",
		SenderName:  userName,
		Text:        msg,
		Mentions:    mentions,
		WakeTargets: wakeTargets,
	})
	m.mu.Unlock()
	return entry, err
}

// PostBotVisible appends a Bot's `visible` public statement (or [PASS] silent skip)
// to the group ledger.
//
// ZERO-ECHO INVARIANT:
// Any @Name written inside a `visible` message is extracted ONLY into entry.Mentions
// for UI highlight rendering. WakeTargets is ALWAYS nil (0 wakeups, 0 calls, 0 waits)!
func (m *Manager) PostBotVisible(groupID, botID, text string) (LedgerEntry, error) {
	bp, ok := m.roster.Get(botID, false)
	if !ok {
		return LedgerEntry{}, botroster.ErrBotNotFound
	}
	msg := strings.TrimSpace(text)
	if msg == "" {
		return LedgerEntry{}, errors.New("message text is required")
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	g, exists := m.groups[strings.TrimSpace(groupID)]
	if !exists || g == nil {
		return LedgerEntry{}, ErrGroupNotFound
	}
	if g.Dissolved {
		return LedgerEntry{}, ErrGroupDissolved
	}
	if !slices.Contains(g.MemberIDs, bp.ID) {
		return LedgerEntry{}, ErrNotGroupMember
	}

	isPass := IsSilentPass(msg)
	var highlightMentions []string
	if !isPass {
		highlightMentions = m.extractRoomMentions(g, msg)
	}

	return m.appendLedgerLocked(g, LedgerEntry{
		Kind:           KindVisible,
		SenderKind:     "bot",
		SenderID:       bp.ID,
		SenderName:     bp.Name,
		Text:           msg,
		Mentions:       highlightMentions,
		WakeTargets:    nil, // 100% ZERO WAKE ON VISIBLE MESSAGES!
		SuppressedPass: isPass,
	})
}

// DelegateInGroup creates a structured `call` envelope in the group ledger and
// establishes BFS-protected `calls + waits` in botcoord across targetMemberIDs.
func (m *Manager) DelegateInGroup(groupID, callerBotID string, targetMemberIDs []string, goal, parentWorkID string) (LedgerEntry, []botcoord.DispatchResult, error) {
	return m.DelegateInGroupFrom(groupID, callerBotID, targetMemberIDs, goal, parentWorkID, "")
}

// DelegateInGroupFrom is DelegateInGroup for a caller that spoke in
// originSession, where a late receipt has to go.
func (m *Manager) DelegateInGroupFrom(groupID, callerBotID string, targetMemberIDs []string, goal, parentWorkID, originSession string) (LedgerEntry, []botcoord.DispatchResult, error) {
	if m.coord == nil {
		return LedgerEntry{}, nil, errors.New("botroom: coordinator not attached")
	}
	caller, ok := m.roster.Get(callerBotID, false)
	if !ok {
		return LedgerEntry{}, nil, botroster.ErrBotNotFound
	}
	if len(targetMemberIDs) == 0 {
		return LedgerEntry{}, nil, errors.New("at least one target member is required for delegate_work")
	}

	m.mu.Lock()
	g, exists := m.groups[strings.TrimSpace(groupID)]
	if !exists || g == nil {
		m.mu.Unlock()
		return LedgerEntry{}, nil, ErrGroupNotFound
	}
	if g.Dissolved {
		m.mu.Unlock()
		return LedgerEntry{}, nil, ErrGroupDissolved
	}
	if !caller.IsMain && !slices.Contains(g.MemberIDs, caller.ID) {
		m.mu.Unlock()
		return LedgerEntry{}, nil, ErrNotGroupMember
	}
	gp := g.Clone()
	m.mu.Unlock()

	returnAddr := botroster.FormatRoomAddr(gp.ID, caller.ID)
	if !slices.Contains(gp.MemberIDs, caller.ID) {
		// e.g. Main Chief calling post_to_group(intent='request') from private chat
		returnAddr = botroster.FormatForegroundAddr(caller.ID)
	}

	var reqs []botcoord.DispatchRequest
	var resolvedTargets []string
	for _, rawT := range targetMemberIDs {
		tb, ok := m.roster.Get(rawT, false)
		if !ok {
			return LedgerEntry{}, nil, fmt.Errorf("target bot %q not found", rawT)
		}
		if !slices.Contains(gp.MemberIDs, tb.ID) {
			return LedgerEntry{}, nil, fmt.Errorf("%w: %s", ErrNotGroupMember, tb.ID)
		}
		resolvedTargets = append(resolvedTargets, tb.ID)
		reqs = append(reqs, botcoord.DispatchRequest{
			ParentWorkID:      parentWorkID,
			CallerBotID:       caller.ID,
			CallerReturnAddr:  returnAddr,
			CalleeBotID:       tb.ID,
			CalleeLogicalAddr: botroster.FormatRoomAddr(gp.ID, tb.ID),
			RoomID:            gp.ID,
			Goal:              goal,
			BlockingWait:      true,
			OriginSession:     originSession,
		})
	}

	dispatched, err := m.coord.DispatchFanOut(reqs)
	if err != nil {
		return LedgerEntry{}, nil, err
	}

	var callIDs []string
	actualParent := parentWorkID
	for _, d := range dispatched {
		if d.CallID != "" {
			callIDs = append(callIDs, d.CallID)
		}
		if actualParent == "" {
			actualParent = d.ParentWorkID
		}
	}

	m.mu.Lock()
	gLive := m.groups[gp.ID]
	entry, err := m.appendLedgerLocked(gLive, LedgerEntry{
		Kind:         KindCall,
		SenderKind:   "bot",
		SenderID:     caller.ID,
		SenderName:   caller.Name,
		Text:         goal,
		Mentions:     resolvedTargets,
		WakeTargets:  resolvedTargets,
		CallIDs:      callIDs,
		ParentWorkID: actualParent,
	})
	m.mu.Unlock()
	return entry, dispatched, err
}

// SettleGroupCall settles one delegated call inside a group, appends a `result`
// card entry to the group ledger, and wakes ONLY the original delegator ONCE when
// all required fan-out waits complete.
func (m *Manager) SettleGroupCall(groupID, calleeBotID, callID, delegatorBotID, resultText string) (LedgerEntry, botcoord.SettleResult, error) {
	if m.coord == nil {
		return LedgerEntry{}, botcoord.SettleResult{}, errors.New("botroom: coordinator not attached")
	}
	callee, ok := m.roster.Get(calleeBotID, false)
	if !ok {
		return LedgerEntry{}, botcoord.SettleResult{}, botroster.ErrBotNotFound
	}
	sr, err := m.coord.SettleCall(botcoord.SettleRequest{
		CallID:     callID,
		Status:     "done",
		ResultText: resultText,
	})
	if err != nil {
		return LedgerEntry{}, botcoord.SettleResult{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	g, exists := m.groups[strings.TrimSpace(groupID)]
	if !exists || g == nil || g.Dissolved {
		return LedgerEntry{}, sr, nil
	}

	var wakeTargets []string
	if sr.WokeParent && sr.DeliveryStatus == "delivered" && strings.TrimSpace(delegatorBotID) != "" {
		// FIXED SINGLE-WAKE CLOSING: wake ONLY the original delegator once to post a visible summary!
		wakeTargets = []string{strings.TrimSpace(delegatorBotID)}
	}
	entry, err := m.appendLedgerLocked(g, LedgerEntry{
		Kind:         KindResult,
		SenderKind:   "bot",
		SenderID:     callee.ID,
		SenderName:   callee.Name,
		Text:         sr.ResultSummary,
		WakeTargets:  wakeTargets,
		CallIDs:      []string{callID},
		ParentWorkID: sr.ParentWorkID,
		ResultRef:    sr.ResultRef,
	})
	return entry, sr, err
}

// BuildMemberTurnFeed constructs the unseen incremental ledger slice for botID's
// isolated room:<groupID>:<botID> session (capped at 12 on first look, 24 on delta),
// enforcing the ScopeKey anti-contamination gate before injecting ownChatBrief.
func (m *Manager) BuildMemberTurnFeed(groupID, botID, ownChatBrief string) (MemberTurnFeed, error) {
	bp, ok := m.roster.Get(botID, false)
	if !ok {
		return MemberTurnFeed{}, botroster.ErrBotNotFound
	}
	if bp.Private {
		return MemberTurnFeed{}, ErrPrivateBotForbiddenInRoom
	}

	m.mu.Lock()
	g, exists := m.groups[strings.TrimSpace(groupID)]
	if !exists || g == nil {
		m.mu.Unlock()
		return MemberTurnFeed{}, ErrGroupNotFound
	}
	if g.Dissolved {
		m.mu.Unlock()
		return MemberTurnFeed{}, ErrGroupDissolved
	}
	if !slices.Contains(g.MemberIDs, bp.ID) {
		m.mu.Unlock()
		return MemberTurnFeed{}, ErrNotGroupMember
	}
	prevSeen := g.SeenSeq[bp.ID]
	hadAnchored := g.AnchoredSeen[bp.ID]
	groupScope := g.ScopeKey
	bridgeBrief := g.BridgePrivateBrief
	groupMode := g.Mode
	groupName := g.Name
	adminBotID := g.AdminBotID
	m.mu.Unlock()

	allEntries, err := m.ReadLedger(groupID, false)
	if err != nil {
		return MemberTurnFeed{}, err
	}

	var unseen []LedgerEntry
	var maxSeq int64 = prevSeen
	for _, e := range allEntries {
		if e.Seq > prevSeen {
			unseen = append(unseen, e)
			if e.Seq > maxSeq {
				maxSeq = e.Seq
			}
		}
	}

	capWindow := RoomDeltaMax
	if !hadAnchored {
		capWindow = RoomFirstLook
	}
	skipped := 0
	if len(unseen) > capWindow {
		skipped = len(unseen) - capWindow
		unseen = unseen[len(unseen)-capWindow:]
	}

	// ScopeKey Anti-Contamination Gate (fixing DS-Bot groups.js#L3855/#L7381):
	// Only auto-inject ownChatBrief on first anchor if ScopeKey matches or BridgePrivateBrief is true!
	injectBrief := false
	if !hadAnchored && strings.TrimSpace(ownChatBrief) != "" {
		if bridgeBrief || (groupScope != "" && groupScope == bp.ScopeKey) {
			injectBrief = true
		}
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "[Group post from %s (%s) · mode=%s]\n", groupName, groupID, groupMode)
	if bp.ID == adminBotID {
		if groupMode == ModeAdmin {
			sb.WriteString("You are this group's admin. Plain messages come to you first: answer them, or assign tasks to members with delegate_work.\n")
		} else {
			sb.WriteString("You are this group's admin.\n")
		}
	}
	if injectBrief {
		sb.WriteString("[Own Chat Brief (same-scope context)]\n")
		sb.WriteString(strings.TrimSpace(ownChatBrief))
		sb.WriteString("\n[/Own Chat Brief]\n")
	}
	if skipped > 0 {
		fmt.Fprintf(&sb, "[Note: %d earlier unread messages omitted; call read_group_chat(group_id=%q, mode=\"recent\"|\"query\") if needed.]\n", skipped, groupID)
	}
	for _, e := range unseen {
		fmt.Fprintf(&sb, "[#%d %s · %s (%s)]: %s\n", e.Seq, e.Kind, e.SenderName, e.SenderID, e.Text)
	}
	sb.WriteString("Use delegate_work to assign tasks to group members; their results return to you automatically once finished. Plain \"@Name\" in your message text is display-only and never wakes or delegates to other members.\n")
	sb.WriteString("Reply for the group (no name prefix; [PASS] to stay silent).\n")
	allowPass := groupMode == ModeEveryone

	m.mu.Lock()
	if gLive, ok := m.groups[strings.TrimSpace(groupID)]; ok && gLive != nil {
		if gLive.SeenSeq == nil {
			gLive.SeenSeq = map[string]int64{}
		}
		if gLive.AnchoredSeen == nil {
			gLive.AnchoredSeen = map[string]bool{}
		}
		if maxSeq > gLive.SeenSeq[bp.ID] {
			gLive.SeenSeq[bp.ID] = maxSeq
		}
		gLive.AnchoredSeen[bp.ID] = true
		_ = m.saveLocked()
	}
	m.mu.Unlock()

	return MemberTurnFeed{
		RoomID:               groupID,
		BotID:                bp.ID,
		LogicalAddress:       botroster.FormatRoomAddr(groupID, bp.ID),
		PreviousSeenSeq:      prevSeen,
		NewSeenSeq:           maxSeq,
		SkippedCount:         skipped,
		InjectedOwnChatBrief: injectBrief,
		Entries:              unseen,
		FormattedPrompt:      strings.TrimSpace(sb.String()),
		AllowSilentPass:      allowPass,
	}, nil
}

// ReadOwnChat performs FTS5 retrieval over callerBotID's own private chat segments.
func (m *Manager) ReadOwnChat(req ReadOwnChatRequest) (OwnChatOverview, error) {
	return m.fts.ReadOwnChat(req)
}

// ReadGroupChat performs FTS5 retrieval over a group ledger after verifying access
// (Private Bots blocked; caller must be Main Chief, UI/empty, or an active member).
func (m *Manager) ReadGroupChat(callerBotID string, req ReadGroupChatRequest) (GroupChatOverview, error) {
	cid := strings.TrimSpace(callerBotID)
	if cid != "" && cid != "user" {
		bp, ok := m.roster.Get(cid, true)
		if !ok {
			return GroupChatOverview{}, botroster.ErrBotNotFound
		}
		if bp.Private {
			return GroupChatOverview{}, ErrPrivateBotForbiddenInRoom
		}
		if !bp.IsMain && !m.IsActiveMember(req.GroupID, bp.ID) {
			return GroupChatOverview{}, ErrNotGroupMember
		}
	}
	return m.fts.ReadGroupChat(req)
}

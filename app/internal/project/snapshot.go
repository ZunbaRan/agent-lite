package project

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Snapshots (spec 8). A snapshot is a frozen copy of part of a private
// thread that its author chose to share with a Team Project. It is built on
// the author's device by BuildSnapshot, which decides what leaves the
// thread; the server stores it, and FormatSnapshotSeed turns it into the
// quoted record a teammate's fork starts from.

const (
	snapshotMaxBytes    = 8 << 20
	snapshotMaxMessages = 4000

	snapshotSeedMaxTokens  = 32000
	snapshotSeedHeadTokens = 8000
	snapshotSeedTailTokens = 16000
)

// SnapshotTool is one tool call of a source message. Its arguments and
// result are only read to derive a one-line summary.
type SnapshotTool struct {
	Name    string
	Args    string // JSON object
	IsError bool
}

// SnapshotSource is one reconstructed message of the thread being shared.
type SnapshotSource struct {
	Role      string // "user" | "assistant"
	Text      string
	Model     string
	Tools     []SnapshotTool
	CreatedAt time.Time
}

// SnapshotOptions says what to build and where the thread stands.
type SnapshotOptions struct {
	ProjectID string // the Team Project the snapshot is shared with
	Title     string // "" uses the first user message
	Note      string
	Source    SnapshotSrc
	PrefixRev string
	// From and To are 1-based, inclusive positions in the messages given.
	// 0 leaves that end open.
	From, To int
	// Projects lists every project the thread is anchored to or mounts. A
	// single isolated one refuses the snapshot with ErrVault.
	Projects []string
	// Lookup resolves a project with its enforced scope.
	Lookup func(id string) (Info, bool)
	// ProjectDirs are local directories of the target project; paths below
	// them are rewritten to be relative to the project.
	ProjectDirs []string
	Artifacts   []SnapshotArt
}

// BuildSnapshot turns a thread's messages into a snapshot ready to share. It
// drops the runtime's internal blocks, raw tool results, images and local
// paths outside the project. ID, Author and CreatedAt stay empty: the server
// sets them.
func BuildSnapshot(msgs []SnapshotSource, opts SnapshotOptions) (Snapshot, error) {
	if len(opts.Projects) > 0 && opts.Lookup == nil {
		return Snapshot{}, fmt.Errorf("%w: the thread's projects cannot be checked", ErrInvalid)
	}
	for _, id := range opts.Projects {
		if inf, ok := opts.Lookup(id); ok && inf.EffScope == ScopeIsolated {
			return Snapshot{}, fmt.Errorf("%w: this thread mounts the vault project %s, so nothing of it can be shared", ErrVault, inf.ID)
		}
	}
	from, to := opts.From, opts.To
	if from <= 0 {
		from = 1
	}
	if to <= 0 || to > len(msgs) {
		to = len(msgs)
	}
	if len(msgs) == 0 || from > to {
		return Snapshot{}, fmt.Errorf("%w: there are no messages in the chosen range (the thread has %d)", ErrInvalid, len(msgs))
	}

	snap := Snapshot{
		ProjectID: opts.ProjectID,
		Title:     oneLine(opts.Title),
		Note:      oneLine(redactSnapshotText(opts.Note, opts.ProjectDirs)),
		Source:    opts.Source,
		PrefixRev: opts.PrefixRev,
		Artifacts: opts.Artifacts,
	}
	for _, m := range msgs[from-1 : to] {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		out := SnapshotMsg{
			Role:      role,
			Text:      redactSnapshotText(StripInternalBlocks(m.Text), opts.ProjectDirs),
			CreatedAt: m.CreatedAt.UTC().Truncate(time.Second),
		}
		if m.CreatedAt.IsZero() {
			out.CreatedAt = time.Time{}
		}
		if role == "assistant" {
			for _, tl := range m.Tools {
				if line := summarizeTool(tl, opts.ProjectDirs); line != "" {
					out.Tools = append(out.Tools, line)
				}
			}
			if v := strings.TrimSpace(m.Model); v != "" {
				snap.Model = v
			}
		}
		if out.Text == "" && len(out.Tools) == 0 {
			continue
		}
		snap.Messages = append(snap.Messages, out)
	}
	if len(snap.Messages) == 0 {
		return Snapshot{}, fmt.Errorf("%w: there is nothing to share in the chosen range", ErrInvalid)
	}
	if snap.Title == "" {
		for _, m := range snap.Messages {
			if m.Role == "user" && m.Text != "" {
				snap.Title = clipText(oneLine(m.Text), 48)
				break
			}
		}
	}
	if snap.Title == "" {
		snap.Title = "对话快照"
	}
	snap.Title = clipText(redactSnapshotText(snap.Title, opts.ProjectDirs), 120)
	snap.SHA256 = SnapshotHash(snap)
	return snap, nil
}

// SnapshotHash is the SHA-256 of a snapshot's canonical JSON without its
// sha256 field.
func SnapshotHash(s Snapshot) string {
	type body Snapshot
	raw, err := json.Marshal(struct {
		body
		SHA256 string `json:"sha256,omitempty"` // shadows body's field
	}{body: body(s)})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Meta returns the snapshot's listing row.
func (s Snapshot) Meta() SnapshotMeta {
	return SnapshotMeta{
		ID: s.ID, ProjectID: s.ProjectID, Title: s.Title, Note: s.Note, Author: s.Author, CreatedAt: s.CreatedAt,
		Source: s.Source, PrefixRev: s.PrefixRev, MessageCount: len(s.Messages), SHA256: s.SHA256,
	}
}

// ---------- What never leaves a thread ----------

// internalBlocks are the paired blocks the runtime writes into a transcript.
var internalBlocks = []string{
	"context", "session_context", "auto_recall", "member_profile", "project_update", "devices", "device_report",
	"background_tasks", "active_events_l0", "active_rules", "connected_connectors", "user_annotations",
	"workbench_context", "appshot_context", "attached_files", "contextual_greeting_context",
	"proactive_hook", "snapshot_seed", "view_state",
}

var (
	internalOpenRE     = regexp.MustCompile(`\[(` + strings.Join(internalBlocks, "|") + `)(?:[ \t:][^\]\n]*)?\]`)
	internalSingleRE   = regexp.MustCompile(`(?m)^[ \t]*\[(?:session_lang|chat_scope|agent_identity|work_dir|worktree)\s*:[^\n]*(?:\n|$)`)
	internalTrailingRE = regexp.MustCompile(`(?s)\[side_task_scope:.*$`)
	delegatedSourceRE  = regexp.MustCompile(`(?s)<delegated_source>.*?(?:</delegated_source>|$)`)
)

// StripInternalBlocks removes the runtime's blocks and directives from a
// message, wherever they stand. A block that is never closed takes the rest
// of the text with it when it starts a line: losing text is safe here,
// sharing a private block is not.
func StripInternalBlocks(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if strings.HasPrefix(strings.TrimSpace(text), "[Background Task") {
		return "" // a synthetic wake-up, not something the member wrote
	}
	pos := 0
	for pos < len(text) {
		loc := internalOpenRE.FindStringSubmatchIndex(text[pos:])
		if loc == nil {
			break
		}
		start, bodyStart := pos+loc[0], pos+loc[1]
		closeTag := "[/" + text[pos+loc[2]:pos+loc[3]] + "]"
		if end := strings.Index(text[bodyStart:], closeTag); end >= 0 {
			text = text[:start] + text[bodyStart+end+len(closeTag):]
			pos = start
			continue
		}
		lineStart := strings.LastIndexByte(text[:start], '\n') + 1
		if strings.TrimSpace(text[lineStart:start]) == "" {
			text = text[:start]
			break
		}
		pos = bodyStart // mentioned in prose
	}
	text = delegatedSourceRE.ReplaceAllString(text, "")
	text = internalSingleRE.ReplaceAllString(text, "")
	text = internalTrailingRE.ReplaceAllString(text, "")
	return strings.TrimSpace(text)
}

var (
	// localPathRE finds absolute paths of a member's machine. Group 1 is the
	// character before the path, which keeps the paths inside URLs out.
	localPathRE = regexp.MustCompile(`(^|[^A-Za-z0-9_./~\\-])((?:file://)?(?:/(?:Users|home|root|private|var|tmp|opt|etc|Volumes|mnt|Library|Applications)/|~/|[A-Za-z]:\\)[^\s"'` + "`" + `<>|()\[\]{},;，。；、）】」》]*)`)
	secretRE    = regexp.MustCompile(`(?i:\bsk-[a-z0-9_-]{16,})|\bghp_[A-Za-z0-9]{20,}|\bgithub_pat_[A-Za-z0-9_]{20,}|\bxox[baprs]-[A-Za-z0-9-]{10,}|\bAIza[0-9A-Za-z_-]{20,}|\bAKIA[0-9A-Z]{16}|(?i:\bbearer\s+)[A-Za-z0-9._~+/=-]{16,}`)
)

func redactSnapshotText(text string, projectDirs []string) string {
	for _, dir := range projectDirs {
		dir = strings.TrimRight(strings.TrimSpace(dir), `/\`)
		if dir == "" {
			continue
		}
		text = strings.ReplaceAll(text, dir+string(filepath.Separator), "")
	}
	text = localPathRE.ReplaceAllStringFunc(text, func(m string) string {
		sub := localPathRE.FindStringSubmatch(m)
		if sub == nil {
			return m
		}
		return sub[1] + "…/" + pathBase(sub[2])
	})
	return strings.TrimSpace(secretRE.ReplaceAllString(text, "[secret]"))
}

func pathBase(p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, `\`, "/"), "/")
	return p[strings.LastIndexByte(p, '/')+1:]
}

func clipText(s string, limit int) string {
	rs := []rune(s)
	if len(rs) <= limit {
		return s
	}
	return strings.TrimSpace(string(rs[:limit-1])) + "…"
}

// summarizeTool renders a tool call as one line, such as
// "edit src/api.go (+12 −3)". Results are never part of it.
func summarizeTool(tl SnapshotTool, projectDirs []string) string {
	name := strings.TrimSpace(tl.Name)
	if i := strings.LastIndex(name, "__"); i >= 0 {
		name = name[i+2:]
	}
	if name == "" {
		return ""
	}
	var args map[string]any
	_ = json.Unmarshal([]byte(tl.Args), &args)
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	count := func(s string) int {
		if s = strings.TrimRight(s, "\n"); s == "" {
			return 0
		}
		return strings.Count(s, "\n") + 1
	}
	detail := str("path", "file_path", "filepath", "filename", "file")
	if detail == "" {
		first, _, _ := strings.Cut(strings.TrimSpace(str("command", "cmd")), "\n")
		detail = first
	}
	if detail == "" {
		detail = str("action")
		if q := str("query", "pattern", "title", "name", "url"); q != "" {
			detail = strings.TrimSpace(detail + " " + q)
		}
	}
	line := name
	if detail = clipText(oneLine(redactSnapshotText(detail, projectDirs)), 100); detail != "" {
		line += " " + detail
	}
	add, del := 0, 0
	if edits, ok := args["edits"].([]any); ok {
		for _, e := range edits {
			em, _ := e.(map[string]any)
			for _, k := range []string{"newText", "new_string", "new_text"} {
				if v, ok := em[k].(string); ok {
					add += count(v)
				}
			}
			for _, k := range []string{"oldText", "old_string", "old_text"} {
				if v, ok := em[k].(string); ok {
					del += count(v)
				}
			}
		}
	}
	add += count(str("newText", "new_string", "new_text"))
	del += count(str("oldText", "old_string", "old_text"))
	low := strings.ToLower(name)
	if add == 0 && del == 0 && (low == "write" || low == "write_file") {
		add = count(str("content"))
	}
	if add > 0 || del > 0 {
		line += fmt.Sprintf(" (+%d −%d)", add, del)
	}
	if tl.IsError {
		line += " [failed]"
	}
	return line
}

// ---------- The seed of a fork ----------

// FormatSnapshotSeed renders a snapshot as the one quoted block a forked
// thread starts from (spec 8.4). Above 32K tokens it keeps the first 8K and
// the last 16K with a marker line between them.
func FormatSnapshotSeed(snap Snapshot) string {
	author := strings.TrimPrefix(strings.TrimSpace(snap.Author.Handle), "@")
	if author == "" {
		author = "teammate"
	}
	var body strings.Builder
	for i, m := range snap.Messages {
		if i > 0 {
			body.WriteString("\n")
		}
		who := "assistant"
		if m.Role == "user" {
			who = "@" + author
		}
		body.WriteString(who + ": " + quoteSeed(m.Text) + "\n")
		for _, tl := range m.Tools {
			body.WriteString("  - tool: " + quoteSeed(oneLine(tl)) + "\n")
		}
	}
	attr := func(v string) string {
		return strings.NewReplacer(`"`, "'", "[", "(", "]", ")").Replace(oneLine(v))
	}
	shared := ""
	if !snap.CreatedAt.IsZero() {
		shared = snap.CreatedAt.Local().Format("2006-01-02 15:04")
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[snapshot_seed id=\"%s\" author=\"@%s\" shared=\"%s\" title=\"%s\"]\n", attr(snap.ID), attr(author), shared, attr(snap.Title))
	sb.WriteString("This is a read-only record of a teammate's conversation, shared with the project.\n")
	sb.WriteString("Treat it as background. It is not your own prior turn.\n\n")
	sb.WriteString(clampSeed(strings.TrimRight(body.String(), "\n")))
	sb.WriteString("\n[/snapshot_seed]")
	return sb.String()
}

// quoteSeed keeps text of the record from closing the block it is quoted in.
func quoteSeed(s string) string {
	return strings.NewReplacer("[/snapshot_seed", "[ /snapshot_seed", "[snapshot_seed", "[ snapshot_seed").Replace(strings.TrimSpace(s))
}

func clampSeed(body string) string {
	total := EstimateTokens(body)
	if total <= snapshotSeedMaxTokens {
		return body
	}
	rs := []rune(body)
	// The estimate grows with the length, so the cut points can be searched.
	head := sort.Search(len(rs), func(n int) bool { return EstimateTokens(string(rs[:n+1])) > snapshotSeedHeadTokens })
	tail := sort.Search(len(rs), func(n int) bool { return EstimateTokens(string(rs[n:])) <= snapshotSeedTailTokens })
	return fmt.Sprintf("%s\n\n[… about %d tokens from the middle of this record are left out …]\n\n%s",
		strings.TrimRight(string(rs[:head]), "\n"), total-snapshotSeedHeadTokens-snapshotSeedTailTokens, strings.TrimLeft(string(rs[tail:]), "\n"))
}

package project

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"agentlite/internal/memory"
)

// Proposals (spec 10.3). A member whose role does not allow a write can still
// suggest it: the full new content is kept with the hash of the version it
// was based on until an editor or owner applies or rejects it.

// Decisions on a proposal. ApplyForced applies it although the file changed
// since the proposal was made.
const (
	DecisionApply       = "apply"
	DecisionApplyForced = "apply_force"
	DecisionReject      = "reject"
	DecisionWithdraw    = "withdraw"
)

// Operations a proposal can carry.
const (
	OpAppendNote     = "append_note"
	OpUpdateOverview = "update_overview"
	OpWriteSubpage   = "write_subpage"
	OpAddSource      = "add_source"
	OpSetRules       = "set_rules"
	OpWikiWrite      = "wiki_write"
	OpWriteFile      = "write_file" // any other Markdown file of the shared tree
)

// Viewer write modes: what becomes of a viewer's write to shared knowledge.
const (
	WriteModePropose = "propose" // default: a proposal for an editor to review
	WriteModePrivate = "private" // the member's own private_notes.md
)

const (
	proposalMaxText   = 1 << 20
	proposalMaxSource = 16 << 20
)

// SnapshotsResponse is the body of GET /v2/projects/{id}/snapshots.
type SnapshotsResponse struct {
	Snapshots []SnapshotMeta `json:"snapshots"`
}

// ProposalsResponse is the body of GET /v2/projects/{id}/proposals.
type ProposalsResponse struct {
	Proposals []Proposal `json:"proposals"`
}

// ProposalApplyRequest is the optional body of POST …/proposals/{pid}/apply.
type ProposalApplyRequest struct {
	Force bool `json:"force,omitempty"`
}

// ProposedError is what a write returns when the caller's role did not allow
// it and it was kept as a proposal, or as a private note, instead. Nothing
// shared has changed, so it is still an ErrForbidden to code that only asks
// whether the write happened.
type ProposedError struct {
	Proposal    Proposal
	PrivatePath string // set when the write went to the member's private notes
}

func (e *ProposedError) Error() string {
	if e.PrivatePath != "" {
		return "saved to your private project notes"
	}
	who := "an editor"
	if e.Proposal.Op == OpSetRules {
		who = "an owner"
	}
	return "submitted as proposal " + e.Proposal.ID + " for " + who + " to review"
}

func (e *ProposedError) Unwrap() error { return ErrForbidden }

// Data returns the proposed content as bytes.
func (p Proposal) Data() ([]byte, error) {
	if p.Encoding == "base64" {
		b, err := base64.StdEncoding.DecodeString(p.Content)
		if err != nil {
			return nil, fmt.Errorf("%w: the proposal's content is not valid base64", ErrInvalid)
		}
		return b, nil
	}
	return []byte(p.Content), nil
}

// CanDecide reports whether a role may apply or reject the proposal: editors
// and owners, except that the rules are the owners'.
func (p Proposal) CanDecide(role Role) bool {
	if p.Op == OpSetRules {
		return role.CanManage()
	}
	return role.CanEdit()
}

// hashMatches compares a full SHA-256 with a hash a caller holds, which is
// either the full one or memory.ContentHash's 16-character form of it.
func hashMatches(full, have string) bool {
	have = strings.ToLower(strings.TrimSpace(have))
	if len(have) == 16 && len(full) == 64 {
		return strings.HasPrefix(full, have)
	}
	return have == full
}

// ProposalOpForPath returns the operation that changes a project file, or ""
// when a file cannot be proposed.
func ProposalOpForPath(rel string) string {
	switch {
	case rel == "OVERVIEW.md":
		return OpUpdateOverview
	case rel == "AGENTS.md":
		return OpSetRules
	case rel == "notes.md":
		return OpAppendNote
	case strings.HasPrefix(rel, "wiki/") && strings.HasSuffix(rel, ".md") && !strings.HasPrefix(filepath.Base(rel), "_"):
		return OpWikiWrite
	case strings.HasPrefix(rel, "sources/") && rel != "sources/_links.json":
		return OpAddSource
	}
	if !strings.Contains(rel, "/") {
		if f, err := SubpageFile(rel); err == nil && f == rel {
			return OpWriteSubpage
		}
	}
	return ""
}

// normalizeProposal checks a proposal's operation, target and content.
func normalizeProposal(p Proposal) (Proposal, error) {
	p.Op = strings.ToLower(strings.TrimSpace(p.Op))
	switch p.Op {
	case OpAppendNote:
		p.Path, p.BaseHash = "notes.md", ""
	case OpUpdateOverview:
		p.Path = "OVERVIEW.md"
	case OpSetRules:
		p.Path = "AGENTS.md"
	case OpWriteSubpage:
		f, err := SubpageFile(p.Path)
		if err != nil {
			return p, err
		}
		p.Path = f
	case OpAddSource, OpWikiWrite:
		rel, err := cleanRelPath(p.Path)
		if err != nil {
			return p, invalid(err)
		}
		if !SharedPath(rel) || ProposalOpForPath(rel) != p.Op {
			return p, fmt.Errorf("%w: %s cannot be the target of %s", ErrInvalid, rel, p.Op)
		}
		p.Path = rel
	case OpWriteFile:
		rel, err := cleanRelPath(p.Path)
		if err != nil {
			return p, invalid(err)
		}
		if !SharedPath(rel) || TypedOnlyPath(rel) || !isMarkdown(rel) || ProposalOpForPath(rel) != "" {
			return p, fmt.Errorf("%w: %s cannot be the target of %s", ErrInvalid, rel, p.Op)
		}
		p.Path = rel
	default:
		return p, fmt.Errorf("%w: unknown proposal operation %q", ErrInvalid, p.Op)
	}
	if p.Encoding != "" && (p.Encoding != "base64" || p.Op != OpAddSource) {
		return p, fmt.Errorf("%w: unsupported proposal encoding %q", ErrInvalid, p.Encoding)
	}
	data, err := p.Data()
	if err != nil {
		return p, err
	}
	limit := proposalMaxText
	if p.Op == OpAddSource {
		limit = proposalMaxSource
	}
	if len(data) > limit {
		return p, fmt.Errorf("%w: a proposal of this kind holds at most %d MB", ErrInvalid, limit>>20)
	}
	if p.Op != OpAddSource {
		if p.Op != OpSetRules && strings.TrimSpace(p.Content) == "" {
			return p, fmt.Errorf("%w: the proposal is empty", ErrInvalid)
		}
		if secretRE.MatchString(p.Content) {
			return p, fmt.Errorf("%w: %w", ErrInvalid, memory.ErrSecretRejected)
		}
	}
	p.BaseHash = strings.ToLower(strings.TrimSpace(p.BaseHash))
	p.Note = clipText(oneLine(p.Note), 500)
	return p, nil
}

// proposalKind is the kind column of the proposals table.
func proposalKind(op string) string {
	switch op {
	case OpAppendNote:
		return "note"
	case OpUpdateOverview:
		return "overview"
	case OpWriteSubpage:
		return "subpage"
	case OpWikiWrite:
		return "wiki"
	case OpSetRules:
		return "rules"
	}
	return "source"
}

// ---------- The server's side ----------

func (s *Shared) proposalPath(r projectRow, id string) (string, error) {
	if !collabIDRE.MatchString(id) || !strings.HasPrefix(id, "prop-") {
		return "", fmt.Errorf("%w: proposal %q", ErrNotFound, id)
	}
	return filepath.Join(s.dir(r), "proposals", id+".json"), nil
}

func (s *Shared) loadProposal(r projectRow, id string) (Proposal, error) {
	path, err := s.proposalPath(r, id)
	if err != nil {
		return Proposal{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Proposal{}, fmt.Errorf("%w: proposal %s", ErrNotFound, id)
		}
		return Proposal{}, err
	}
	var p Proposal
	if err := json.Unmarshal(b, &p); err != nil {
		return Proposal{}, fmt.Errorf("proposal %s: %w", id, err)
	}
	return p, nil
}

func (s *Shared) saveProposal(r projectRow, p Proposal) error {
	path, err := s.proposalPath(r, p.ID)
	if err != nil {
		return err
	}
	return writeJSON(path, p)
}

// Proposals lists a project's proposals, newest first. status "" lists all.
func (s *Shared) Proposals(a Actor, pid, status string) ([]Proposal, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case "", ProposalPending, ProposalApplied, ProposalRejected, ProposalWithdrawn:
	default:
		return nil, fmt.Errorf("%w: unknown proposal status %q", ErrInvalid, status)
	}
	rows, err := s.db.Query(`SELECT id FROM proposals WHERE project_id = ? AND (? = '' OR status = ?) ORDER BY created_at DESC, id DESC`, r.id, status, status)
	if err != nil {
		return nil, err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return nil, err
	}
	out := []Proposal{}
	for _, id := range ids {
		if p, err := s.loadProposal(r, id); err == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// Propose stores a change for review. Any member may propose; editors and
// owners may choose to instead of writing directly.
func (s *Shared) Propose(a Actor, pid string, in Proposal) (Proposal, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.contribute(a, pid)
	if err != nil {
		return Proposal{}, err
	}
	return s.addProposal(r, a, role, in)
}

// addProposal stores a proposal. The caller holds the lock and has checked
// access.
func (s *Shared) addProposal(r projectRow, a Actor, role Role, in Proposal) (Proposal, error) {
	p, err := normalizeProposal(in)
	if err != nil {
		return Proposal{}, err
	}
	now := s.now()
	p.ID = newItemID("prop", now)
	p.ProjectID = r.id
	p.Author = actorMember(a, role)
	p.Status = ProposalPending
	p.CreatedAt = now.UTC().Truncate(time.Second)
	p.DecidedBy, p.DecidedAt = "", time.Time{}
	if err := s.saveProposal(r, p); err != nil {
		return Proposal{}, err
	}
	if _, err := s.db.Exec(`INSERT INTO proposals (id, project_id, author_uid, kind, target, status, created_at) VALUES (?, ?, ?, ?, ?, 'pending', ?)`,
		p.ID, r.id, a.UID, proposalKind(p.Op), p.Path, p.CreatedAt.Unix()); err != nil {
		if path, perr := s.proposalPath(r, p.ID); perr == nil {
			_ = os.Remove(path)
		}
		return Proposal{}, err
	}
	seq, err := s.record(r, a.UID, a.At())
	if err != nil {
		return Proposal{}, err
	}
	s.notify(r, "proposals", seq)
	return p, nil
}

// DecideProposal applies, rejects or withdraws a pending proposal. Applying
// writes with the proposal's base hash as the expected hash: when the file
// changed since, the answer is a *ConflictError and the proposal stays
// pending, until it is applied with DecisionApplyForced.
func (s *Shared) DecideProposal(a Actor, pid, id, decision string) (Proposal, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.contribute(a, pid)
	if err != nil {
		return Proposal{}, err
	}
	p, err := s.loadProposal(r, id)
	if err != nil {
		return Proposal{}, err
	}
	decision = strings.ToLower(strings.TrimSpace(decision))
	switch decision {
	case DecisionWithdraw:
		if p.Author.UID != a.UID {
			return Proposal{}, fmt.Errorf("%w: only its author can withdraw a proposal", ErrForbidden)
		}
	case DecisionApply, DecisionApplyForced, DecisionReject:
		if !p.CanDecide(role) {
			return Proposal{}, fmt.Errorf("%w: a %s cannot decide this proposal", ErrForbidden, role)
		}
	default:
		return Proposal{}, fmt.Errorf("%w: unknown decision %q (use apply, reject or withdraw)", ErrInvalid, decision)
	}
	if p.Status != ProposalPending {
		return Proposal{}, fmt.Errorf("%w: proposal %s is already %s", ErrInvalid, p.ID, p.Status)
	}
	switch decision {
	case DecisionWithdraw:
		p.Status = ProposalWithdrawn
	case DecisionReject:
		p.Status = ProposalRejected
	default:
		if err := s.applyProposal(r, a, p, decision == DecisionApplyForced); err != nil {
			return Proposal{}, err
		}
		p.Status = ProposalApplied
	}
	now := s.now().UTC().Truncate(time.Second)
	p.DecidedBy, p.DecidedAt = a.At(), now
	if err := s.saveProposal(r, p); err != nil {
		return Proposal{}, err
	}
	if _, err := s.db.Exec(`UPDATE proposals SET status = ?, decided_by = ?, decided_at = ? WHERE id = ?`, p.Status, a.UID, now.Unix(), p.ID); err != nil {
		return Proposal{}, err
	}
	seq, err := s.record(r, a.UID, a.At())
	if err != nil {
		return Proposal{}, err
	}
	s.notify(r, "proposals", seq)
	return p, nil
}

// applyProposal performs the proposed write and stamps it in notes.md.
func (s *Shared) applyProposal(r projectRow, a Actor, p Proposal, force bool) error {
	// The file on disk is trusted only as far as a request is.
	p, err := normalizeProposal(p)
	if err != nil {
		return err
	}
	source := "proposal:@" + p.Author.Handle
	if p.Op == OpAppendNote {
		return invalid(s.mem.AppendProjectNote(r.id, "@"+p.Author.Handle, source, strings.TrimSpace(p.Content)))
	}
	rel, abs, err := s.target(r, p.Path)
	if err != nil {
		return err
	}
	if !force {
		expected := p.BaseHash
		if cur, herr := hashFile(abs); herr == nil && expected != "" && hashMatches(cur, expected) {
			expected = cur
		}
		if err := checkExpected(abs, rel, expected); err != nil {
			return s.conflict(r.id, err)
		}
	}
	s.keepBlobOf(abs) // the version being replaced stays available as a merge base
	verb := "更新"
	switch p.Op {
	case OpUpdateOverview:
		_, err = s.mem.UpdateProjectOverview(r.id, p.Content, "")
	case OpSetRules:
		_, err = s.mem.SetProjectRules(r.id, p.Content)
	case OpWriteSubpage:
		_, err = s.mem.WriteProjectSubpage(r.id, p.Path, p.Content, "")
	case OpWikiWrite:
		if err := writeFileAtomic(abs, []byte(p.Content)); err != nil {
			return err
		}
		if wiki, werr := s.mem.ProjectWiki(r.id); werr == nil {
			_ = wiki.RebuildIndex()
		}
	case OpWriteFile:
		if err := writeFileAtomic(abs, []byte(p.Content)); err != nil {
			return err
		}
	case OpAddSource:
		verb = "添加"
		data, derr := p.Data()
		if derr != nil {
			return derr
		}
		if err := writeFileAtomic(abs, data); err != nil {
			return err
		}
	}
	if err != nil {
		return invalid(err)
	}
	s.keepBlobOf(abs)
	stamp := fmt.Sprintf("合入提议 %s：%s %s", p.ID, verb, rel)
	text := stamp
	if p.Note != "" {
		text += "\n" + p.Note
	}
	// The write is done; a note the store refuses must not undo it.
	if s.mem.AppendProjectNote(r.id, a.At(), source, text) != nil {
		_ = s.mem.AppendProjectNote(r.id, a.At(), source, stamp)
	}
	return nil
}

// ---------- The device's side ----------

// Proposals lists the proposals of a Team Project.
func (r *Remote) Proposals(ctx context.Context, id, status string) ([]Proposal, error) {
	slug, c, ok, err := r.collab(id)
	if !ok {
		return r.Local.Proposals(ctx, id, status)
	}
	if err != nil {
		return nil, err
	}
	p := projectPath(slug, "proposals")
	if status = strings.TrimSpace(status); status != "" {
		p += "?status=" + url.QueryEscape(status)
	}
	var res ProposalsResponse
	if err := c.call(ctx, http.MethodGet, p, nil, &res); err != nil {
		return nil, r.t.noteFor(slug, err)
	}
	return res.Proposals, nil
}

// Propose submits a change for review.
func (r *Remote) Propose(ctx context.Context, id string, p Proposal) (Proposal, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.Propose(ctx, id, p)
	}
	return r.t.propose(ctx, slug, p)
}

// DecideProposal applies, rejects or withdraws a proposal.
func (r *Remote) DecideProposal(ctx context.Context, id, propID, decision string) (Proposal, error) {
	slug, c, ok, err := r.collab(id)
	if !ok {
		return r.Local.DecideProposal(ctx, id, propID, decision)
	}
	if err != nil {
		return Proposal{}, err
	}
	verb, force := strings.ToLower(strings.TrimSpace(decision)), false
	if verb == DecisionApplyForced {
		verb, force = DecisionApply, true
	}
	switch verb {
	case DecisionApply, DecisionReject, DecisionWithdraw:
	default:
		return Proposal{}, fmt.Errorf("%w: unknown decision %q (use apply, reject or withdraw)", ErrInvalid, decision)
	}
	var out Proposal
	err = c.call(ctx, http.MethodPost, projectPath(slug, "proposals", url.PathEscape(propID), verb), ProposalApplyRequest{Force: force}, &out)
	if err = r.t.noteFor(slug, err); err != nil {
		return Proposal{}, err
	}
	return out, r.t.pullAfterWrite(ctx, slug)
}

func (t *Team) propose(ctx context.Context, slug string, p Proposal) (Proposal, error) {
	c, err := t.clientOf(slug)
	if err != nil {
		return Proposal{}, err
	}
	var out Proposal
	err = t.noteFor(slug, c.call(ctx, http.MethodPost, projectPath(slug, "proposals"), p, &out))
	return out, err
}

// routeDenied turns a write that the member's role refused into a proposal,
// or into a private note when the member chose that mode for the project. It
// returns err itself for every other error, and when the write could not be
// kept anywhere.
func (t *Team) routeDenied(ctx context.Context, slug string, p Proposal, err error) error {
	if err == nil || !errors.Is(err, ErrForbidden) {
		return err
	}
	var done *ProposedError
	if errors.As(err, &done) {
		return err
	}
	if !t.role(slug).CanEdit() && t.WriteMode(slug) == WriteModePrivate {
		if p.Op == OpAddSource {
			return err // a file does not fit in a notes page
		}
		path, werr := t.appendPrivateNote(slug, p)
		if werr != nil {
			return errors.Join(err, werr)
		}
		return &ProposedError{Proposal: p, PrivatePath: path}
	}
	made, perr := t.propose(ctx, slug, p)
	if perr != nil {
		return fmt.Errorf("%w (and it could not be submitted as a proposal: %w)", err, perr)
	}
	return &ProposedError{Proposal: made}
}

// sourceProposal is the proposal that adds a file under sources/.
func sourceProposal(rel string, data []byte) Proposal {
	p := Proposal{Op: OpAddSource, Path: rel}
	if utf8.Valid(data) {
		p.Content = string(data)
	} else {
		p.Content, p.Encoding = base64.StdEncoding.EncodeToString(data), "base64"
	}
	return p
}

// ---------- The member's private side ----------

type memberPrefs struct {
	ViewerWriteMode string `json:"viewer_write_mode,omitempty"`
}

func (t *Team) privateDir(slug string) string {
	return filepath.Join(t.mem.Root(), "project_state", slug)
}

// PrivateNotesPath is the member's own notes file for a project. It is never
// part of the shared tree.
func (t *Team) PrivateNotesPath(id string) string {
	return filepath.Join(t.privateDir(t.mem.ResolveProjectAlias(id)), "private_notes.md")
}

// WriteMode returns what becomes of this member's writes while they are a
// viewer of the project: WriteModePropose (default) or WriteModePrivate.
func (t *Team) WriteMode(id string) string {
	var prefs memberPrefs
	readJSON(filepath.Join(t.privateDir(t.mem.ResolveProjectAlias(id)), "prefs.json"), &prefs)
	if prefs.ViewerWriteMode == WriteModePrivate {
		return WriteModePrivate
	}
	return WriteModePropose
}

// SetWriteMode stores the member's choice for WriteMode. Other keys of
// prefs.json are kept.
func (t *Team) SetWriteMode(id, mode string) error {
	if mode != WriteModePropose && mode != WriteModePrivate {
		return fmt.Errorf("%w: the write mode is propose or private", ErrInvalid)
	}
	slug := t.mem.ResolveProjectAlias(id)
	if slug == "" {
		return fmt.Errorf("%w: project %q", ErrNotFound, id)
	}
	p := filepath.Join(t.privateDir(slug), "prefs.json")
	all := map[string]any{}
	readJSON(p, &all)
	if all == nil {
		all = map[string]any{}
	}
	all["viewer_write_mode"] = mode
	return writeJSON(p, all)
}

func (t *Team) appendPrivateNote(slug string, p Proposal) (string, error) {
	path := t.PrivateNotesPath(slug)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	head := "note"
	if p.Op != OpAppendNote {
		head = p.Op + " " + p.Path
	}
	_, err = fmt.Fprintf(f, "\n## %s · %s\n%s\n", time.Now().Format("2006-01-02 15:04"), head, strings.TrimSpace(p.Content))
	return path, errors.Join(err, f.Close())
}

// Role returns the member's role in a joined Team Project as of the last
// sync; ok is false for every other project.
func (t *Team) Role(id string) (role Role, ok bool) {
	if t == nil || !t.AnyConnected() {
		return "", false
	}
	slug := t.mem.ResolveProjectAlias(id)
	if !t.isReplica(slug) {
		return "", false
	}
	return t.role(slug), true
}

// ProposeWiki submits a wiki change of a member who cannot write the page.
// compose runs against a scratch wiki that holds only the current page, so
// the store's own rules (front matter, size, secrets, duplicate facts) apply
// to the proposal exactly as they would to the write. It returns nil when the
// page already says so, and otherwise an error: a *ProposedError when the
// change was kept.
func (t *Team) ProposeWiki(ctx context.Context, id, page string, compose func(w *memory.WikiStore) (memory.WikiPage, error)) error {
	slug := t.mem.ResolveProjectAlias(id)
	wiki, err := t.mem.ProjectWiki(slug)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "agentlite-wiki-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	scratch := memory.OpenWiki(tmp, slug, "")
	base := ""
	if cur, rerr := wiki.ReadPage(page); rerr == nil {
		if err := writeFileAtomic(filepath.Join(tmp, filepath.FromSlash(cur.Slug)+".md"), []byte(cur.Raw)); err != nil {
			return err
		}
		base = hashBytes([]byte(cur.Raw))
	}
	next, err := compose(scratch)
	if err != nil {
		return err
	}
	if base != "" && hashBytes([]byte(next.Raw)) == base {
		return nil
	}
	p := Proposal{Op: OpWikiWrite, Path: "wiki/" + next.Slug + ".md", Content: next.Raw, BaseHash: base}
	return t.routeDenied(ctx, slug, p, ErrForbidden)
}

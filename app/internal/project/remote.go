package project

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"agentlite/internal/memory"
	"agentlite/internal/passport"
)

// ErrUnauthorized is returned when the server no longer accepts this device's
// token (revoked device, disabled user).
var ErrUnauthorized = errors.New("project: the team server rejected this device's token")

// ServerConn is a device's connection to a team server.
type ServerConn struct {
	URL         string // "http://host:19880"
	ResolveURL  func() string
	HTTPClient  *http.Client
	Token       string
	ServerID    string
	ServerName  string
	UID         string
	Handle      string
	DisplayName string
	// TLSFingerprint is the pin of the server's self-signed certificate
	// ("sha256:<hex>", passport.CertFingerprint). With it set, an https://
	// URL is accepted only from that certificate; without it, https:// needs
	// a certificate the system trusts. It plays no part for http:// and
	// when HTTPClient is given.
	TLSFingerprint string
}

// Client speaks /v2/projects/* for one signed-in device. It lives in this
// package, with its own few lines of HTTP, because package control imports
// project and so cannot be imported from here.
type Client struct {
	conn ServerConn
	http *http.Client
	// v1Work is set once the server turned out not to have the claim board
	// and the memory log under /v2/projects (see workCall).
	v1Work atomic.Bool
}

// NewClient returns a client for conn.
func NewClient(conn ServerConn) *Client {
	conn.URL = strings.TrimRight(strings.TrimSpace(conn.URL), "/")
	hc := conn.HTTPClient
	if hc == nil {
		tr := &http.Transport{
			DialContext:           (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   8 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			MaxIdleConns:          4,
			IdleConnTimeout:       60 * time.Second,
		}
		if fp := strings.TrimSpace(conn.TLSFingerprint); fp != "" {
			// A pin that cannot be read refuses every certificate.
			tr.TLSClientConfig = passport.PinnedTLSConfig(fp)
		}
		hc = &http.Client{Transport: tr, Timeout: 60 * time.Second}
	}
	return &Client{conn: conn, http: hc}
}

func (c *Client) baseURL() string {
	if c.conn.ResolveURL != nil {
		if u := strings.TrimRight(strings.TrimSpace(c.conn.ResolveURL()), "/"); u != "" {
			return u
		}
	}
	return c.conn.URL
}

type wireEnvelope struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type wireConflict struct {
	Path        string `json:"path"`
	CurrentHash string `json:"current_hash"`
	CurrentBy   string `json:"current_by"`
	CurrentAt   int64  `json:"current_at"`
	ProposalID  string `json:"proposal_id"`
}

// keptProposalRE finds the proposal ID in the message of a ConflictError,
// for a server whose 409 body does not carry it as a field.
var keptProposalRE = regexp.MustCompile(`kept as proposal (prop-[a-z0-9-]+)`)

// serverError turns a failed answer back into the errors of this package, so
// a caller cannot tell a Remote from a Local by the errors it gets.
func serverError(status int, body []byte) error {
	var env wireEnvelope
	_ = json.Unmarshal(body, &env)
	msg := strings.TrimSpace(http.StatusText(status))
	if env.Error != nil && strings.TrimSpace(env.Error.Message) != "" {
		msg = env.Error.Message
	}
	switch status {
	case http.StatusConflict:
		var d wireConflict
		if len(env.Data) > 0 && json.Unmarshal(env.Data, &d) == nil && d.Path != "" {
			ce := &ConflictError{Path: d.Path, CurrentHash: d.CurrentHash, CurrentBy: d.CurrentBy, ProposalID: d.ProposalID}
			if m := keptProposalRE.FindStringSubmatch(msg); ce.ProposalID == "" && m != nil {
				ce.ProposalID = m[1]
			}
			if d.CurrentAt > 0 {
				ce.CurrentAt = time.Unix(d.CurrentAt, 0)
			}
			return ce
		}
		return fmt.Errorf("%w: %s", memory.ErrVersionConflict, msg)
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", ErrUnauthorized, msg)
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", ErrForbidden, msg)
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, msg)
	case http.StatusGone:
		if redir, ok := movedFrom(body); ok {
			return &MovedError{Redirect: redir}
		}
		return fmt.Errorf("%w: %s", ErrGone, msg)
	case http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %s", ErrInvalid, msg)
	}
	return fmt.Errorf("project: team server answered %d: %s", status, msg)
}

// send performs one request. A transport failure is ErrOffline.
func (c *Client) send(ctx context.Context, method, path string, header map[string]string, body io.Reader) (int, http.Header, []byte, error) {
	base := ""
	if c != nil {
		base = c.baseURL()
	}
	if base == "" {
		return 0, nil, nil, ErrOffline
	}
	if ctx == nil {
		ctx = context.Background()
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.conn.Token)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w (%v)", ErrOffline, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%w (%v)", ErrOffline, err)
	}
	return res.StatusCode, res.Header, b, nil
}

// call performs a JSON request and decodes the envelope's data into out.
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	header := map[string]string{}
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
		header["Content-Type"] = "application/json"
	}
	status, _, b, err := c.send(ctx, method, path, header, body)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return serverError(status, b)
	}
	var env wireEnvelope
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("project: unreadable answer from the team server: %v", err)
	}
	if out != nil && len(env.Data) > 0 {
		return json.Unmarshal(env.Data, out)
	}
	return nil
}

func projectPath(id string, rest ...string) string {
	p := "/v2/projects/" + url.PathEscape(id)
	for _, r := range rest {
		p += "/" + r
	}
	return p
}

func escapeRel(rel string) string {
	parts := strings.Split(rel, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

// List returns the caller's Team Projects.
func (c *Client) List(ctx context.Context, includeArchived bool) ([]Info, error) {
	var out struct {
		Projects []Info `json:"projects"`
	}
	p := "/v2/projects"
	if includeArchived {
		p += "?archived=1"
	}
	err := c.call(ctx, http.MethodGet, p, nil, &out)
	return out.Projects, err
}

// Info returns one Team Project with its members.
func (c *Client) Info(ctx context.Context, id string) (Info, error) {
	var out Info
	err := c.call(ctx, http.MethodGet, projectPath(id), nil, &out)
	return out, err
}

// Create makes an empty Team Project.
func (c *Client) Create(ctx context.Context, in CreateInput) (Info, error) {
	var out Info
	err := c.call(ctx, http.MethodPost, "/v2/projects", in, &out)
	return out, err
}

// Import uploads a local project as a new Team Project.
func (c *Client) Import(ctx context.Context, meta ImportMeta, files []ImportFile) (Info, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	raw, err := json.Marshal(meta)
	if err != nil {
		return Info{}, err
	}
	if err := mw.WriteField("meta", string(raw)); err != nil {
		return Info{}, err
	}
	for _, f := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", `form-data; name="file"; filename="file"`)
		h.Set("Content-Type", "application/octet-stream")
		h.Set("X-Project-Path", escapeRel(f.Path))
		part, err := mw.CreatePart(h)
		if err != nil {
			return Info{}, err
		}
		if _, err := part.Write(f.Data); err != nil {
			return Info{}, err
		}
	}
	if err := mw.Close(); err != nil {
		return Info{}, err
	}
	status, _, b, err := c.send(ctx, http.MethodPost, "/v2/projects/import",
		map[string]string{"Content-Type": mw.FormDataContentType()}, &buf)
	if err != nil {
		return Info{}, err
	}
	if status < 200 || status > 299 {
		return Info{}, serverError(status, b)
	}
	var env wireEnvelope
	var out Info
	if err := json.Unmarshal(b, &env); err != nil {
		return Info{}, err
	}
	err = json.Unmarshal(env.Data, &out)
	return out, err
}

// Manifest returns the manifest rows changed after since.
func (c *Client) Manifest(ctx context.Context, id string, since uint64) (ManifestResponse, error) {
	var out ManifestResponse
	err := c.call(ctx, http.MethodGet, projectPath(id, "manifest")+"?since="+strconv.FormatUint(since, 10), nil, &out)
	return out, err
}

// GetFile fetches a file. have is the hash of the local copy ("" for none);
// notModified reports that the server's copy has that same hash.
func (c *Client) GetFile(ctx context.Context, id, rel, have string) (data []byte, sum string, notModified bool, err error) {
	header := map[string]string{}
	if have != "" {
		header["If-None-Match"] = `"` + have + `"`
	}
	status, h, b, err := c.send(ctx, http.MethodGet, projectPath(id, "files", escapeRel(rel)), header, nil)
	if err != nil {
		return nil, "", false, err
	}
	if status == http.StatusNotModified {
		return nil, have, true, nil
	}
	if status != http.StatusOK {
		return nil, "", false, serverError(status, b)
	}
	sum = strings.Trim(h.Get("ETag"), `"`)
	if got := hashBytes(b); sum == "" || !strings.EqualFold(sum, got) {
		sum = got
	}
	return b, sum, false, nil
}

// PutFile writes a file, conditional on expected ("" = must not exist).
func (c *Client) PutFile(ctx context.Context, id, rel string, data []byte, expected string) (WriteResult, error) {
	header := map[string]string{"Content-Type": "application/octet-stream"}
	if expected != "" {
		header["If-Match"] = `"` + expected + `"`
	}
	return c.fileWrite(ctx, http.MethodPut, id, rel, header, bytes.NewReader(data))
}

// DeleteFile deletes a file whose current hash is expected.
func (c *Client) DeleteFile(ctx context.Context, id, rel, expected string) (WriteResult, error) {
	return c.fileWrite(ctx, http.MethodDelete, id, rel, map[string]string{"If-Match": `"` + expected + `"`}, nil)
}

func (c *Client) fileWrite(ctx context.Context, method, id, rel string, header map[string]string, body io.Reader) (WriteResult, error) {
	status, _, b, err := c.send(ctx, method, projectPath(id, "files", escapeRel(rel)), header, body)
	if err != nil {
		return WriteResult{}, err
	}
	if status < 200 || status > 299 {
		return WriteResult{}, serverError(status, b)
	}
	var env wireEnvelope
	var out WriteResult
	if err := json.Unmarshal(b, &env); err != nil {
		return WriteResult{}, err
	}
	err = json.Unmarshal(env.Data, &out)
	return out, err
}

// ---------- Remote ----------

// Remote is the Store of a device that is connected to a team server. For a
// Team Project replica it sends every write to the server and then pulls, so
// the replica shows the change before the call returns; reads come from the
// replica. For every other project it is the Local store.
//
// It embeds *Local, whose backend is the memory.Store: the read methods of
// memory.ProjectBackend are inherited, and each mutating one is overridden
// here. That is also what memory.Store reaches through the ReplicaOverlay
// when older code calls it directly.
type Remote struct {
	*Local
	t *Team
}

var (
	_ Store                 = (*Remote)(nil)
	_ memory.ProjectBackend = (*Remote)(nil)
)

func bg() context.Context { return context.Background() }

// replica resolves id to the slug of a Team Project replica.
func (r *Remote) replica(id string) (string, bool) {
	slug := r.t.mem.ResolveProjectAlias(id)
	return slug, r.t.isReplica(slug)
}

// write runs a server write for a replica and then pulls the result.
func (r *Remote) write(ctx context.Context, slug string, need string, fn func(c *Client) error) error {
	c, err := r.t.writer(slug, need)
	if err != nil {
		return err
	}
	if err := fn(c); err != nil {
		return r.t.noteFor(slug, err)
	}
	r.t.noteFor(slug, nil)
	return r.t.pullAfterWrite(ctx, slug)
}

// localSHA returns the SHA-256 of a replica file, or "" when it is absent.
func (r *Remote) localSHA(slug, rel string) string {
	sum, err := hashFile(filepath.Join(r.t.dir(slug), filepath.FromSlash(rel)))
	if err != nil {
		return ""
	}
	return sum
}

// SetProjectScope: a Team Project is shared and stays so.
func (r *Remote) SetProjectScope(projectID, scope string) error {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.SetProjectScope(projectID, scope)
	}
	if strings.EqualFold(strings.TrimSpace(scope), string(ScopeShared)) {
		return nil
	}
	return fmt.Errorf("%w: %s is a Team Project; leave it instead of changing its scope", ErrInvalid, slug)
}

// ArchiveProjectSpace archives the Team Project for everyone. Owner only.
func (r *Remote) ArchiveProjectSpace(id string) error {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.ArchiveProjectSpace(id)
	}
	return r.t.Archive(bg(), slug)
}

// AddProjectSource uploads a source file and returns its path in the replica.
func (r *Remote) AddProjectSource(projectID, filename string, data []byte) (string, error) {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.AddProjectSource(projectID, filename, data)
	}
	base := filepath.Base(strings.TrimSpace(filename))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "", errors.New("invalid source filename")
	}
	rel := "sources/" + base
	if _, known := r.t.manifestSHA(slug, rel); known {
		// As locally: an existing source is never silently overwritten.
		ext := filepath.Ext(base)
		rel = fmt.Sprintf("sources/%s_%d%s", strings.TrimSuffix(base, ext), time.Now().Unix(), ext)
	}
	err := r.write(bg(), slug, needEdit, func(c *Client) error {
		_, err := c.PutFile(bg(), slug, rel, data, "")
		return err
	})
	if err != nil {
		return "", r.t.routeDenied(bg(), slug, sourceProposal(rel, data), err)
	}
	abs := filepath.Join(r.t.dir(slug), filepath.FromSlash(rel))
	if _, serr := os.Stat(abs); serr != nil {
		// Sources are hydrated on demand; the caller was just handed this one.
		if werr := r.t.hydrateOne(bg(), slug, rel); werr != nil {
			return "", werr
		}
	}
	return abs, nil
}

// UpdateProjectOverview replaces OVERVIEW.md on the server. expectedHash is
// the hash callers hold of the text they edited, short (memory.ContentHash) or
// full (ReadOverview); it is checked against
// the replica, and the server then checks the replica's version against its
// own, so an edit based on a stale replica is a conflict too.
func (r *Remote) UpdateProjectOverview(projectID, content, expectedHash string) (string, error) {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.UpdateProjectOverview(projectID, content, expectedHash)
	}
	abs := filepath.Join(r.t.dir(slug), "OVERVIEW.md")
	if expectedHash = strings.TrimSpace(expectedHash); expectedHash != "" {
		cur, _ := os.ReadFile(abs)
		if !hashMatches(hashBytes(cur), expectedHash) {
			return "", &ConflictError{Path: "OVERVIEW.md", CurrentHash: memory.ContentHash(string(cur))}
		}
	}
	base := r.localSHA(slug, "OVERVIEW.md")
	err := r.write(bg(), slug, needEdit, func(c *Client) error {
		return c.call(bg(), http.MethodPut, projectPath(slug, "overview"),
			ContentRequest{Content: content, ExpectedHash: base}, nil)
	})
	if err != nil {
		return "", r.t.routeDenied(bg(), slug, Proposal{Op: OpUpdateOverview, Path: "OVERVIEW.md", Content: content, BaseHash: base}, err)
	}
	cur, _ := os.ReadFile(abs)
	return memory.ContentHash(string(cur)), nil
}

// AppendProjectNote appends a note. The server stamps the author; author is
// ignored. Offline, the note is kept in the outbox and shown from the replica.
func (r *Remote) AppendProjectNote(projectID, author, source, note string) error {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.AppendProjectNote(projectID, author, source, note)
	}
	return r.t.AppendNote(bg(), slug, source, note)
}

// SetProjectRules replaces AGENTS.md. Owner only.
func (r *Remote) SetProjectRules(projectID, content string) (string, error) {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.SetProjectRules(projectID, content)
	}
	return r.putRules(bg(), slug, content, r.localSHA(slug, "AGENTS.md"))
}

func (r *Remote) putRules(ctx context.Context, slug, content, expected string) (string, error) {
	var res WriteResult
	err := r.write(ctx, slug, needManage, func(c *Client) error {
		return c.call(ctx, http.MethodPut, projectPath(slug, "rules"), ContentRequest{Content: content, ExpectedHash: expected}, &res)
	})
	err = r.t.routeDenied(ctx, slug, Proposal{Op: OpSetRules, Path: "AGENTS.md", Content: content, BaseHash: expected}, err)
	return res.SHA256, err
}

// WriteProjectSubpage creates or replaces a topic subpage.
func (r *Remote) WriteProjectSubpage(projectID, name, content, expectedHash string) (string, error) {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.WriteProjectSubpage(projectID, name, content, expectedHash)
	}
	fname, err := SubpageFile(name)
	if err != nil {
		return "", err
	}
	abs := filepath.Join(r.t.dir(slug), fname)
	if expectedHash = strings.TrimSpace(expectedHash); expectedHash != "" {
		cur, _ := os.ReadFile(abs)
		if !hashMatches(hashBytes(cur), expectedHash) {
			return "", &ConflictError{Path: fname, CurrentHash: memory.ContentHash(string(cur))}
		}
	}
	base := r.localSHA(slug, fname)
	err = r.write(bg(), slug, needEdit, func(c *Client) error {
		return c.call(bg(), http.MethodPut, projectPath(slug, "subpages", url.PathEscape(name)),
			ContentRequest{Content: content, ExpectedHash: base}, nil)
	})
	if err != nil {
		return "", r.t.routeDenied(bg(), slug, Proposal{Op: OpWriteSubpage, Path: fname, Content: content, BaseHash: base}, err)
	}
	cur, _ := os.ReadFile(abs)
	return memory.ContentHash(string(cur)), nil
}

// WriteProjectDeliverable writes deliverables/<rel> locally and syncs it to the
// Team Project server (routing viewer writes to proposals).
func (r *Remote) WriteProjectDeliverable(projectID, rel string, data []byte, expectedHash string) (string, error) {
	slug, ok := r.replica(projectID)
	if !ok {
		_, h, err := r.t.mem.WriteProjectDeliverable(projectID, rel, data, expectedHash)
		return h, err
	}
	norm, err := memory.NormalizeDeliverablePath(rel)
	if err != nil {
		return "", err
	}
	abs := filepath.Join(r.t.dir(slug), filepath.FromSlash(norm))
	if expectedHash = strings.TrimSpace(expectedHash); expectedHash != "" {
		cur, _ := os.ReadFile(abs)
		if !hashMatches(hashBytes(cur), expectedHash) {
			return "", &ConflictError{Path: norm, CurrentHash: memory.ContentHash(string(cur))}
		}
	}
	base := r.localSHA(slug, norm)
	sha, err := r.PutFile(bg(), slug, norm, data, base)
	if err != nil {
		return "", r.t.routeDenied(bg(), slug, Proposal{Op: OpWriteFile, Path: norm, Content: string(data), BaseHash: base}, err)
	}
	return sha, nil
}

// RemoveProjectDeliverable deletes deliverables/<rel> from a joined Team Project.
func (r *Remote) RemoveProjectDeliverable(projectID, rel, expectedHash string) error {
	slug, ok := r.replica(projectID)
	if !ok {
		_, err := r.t.mem.RemoveProjectDeliverable(projectID, rel, expectedHash)
		return err
	}
	norm, err := memory.NormalizeDeliverablePath(rel)
	if err != nil {
		return err
	}
	base := r.localSHA(slug, norm)
	if expectedHash = strings.TrimSpace(expectedHash); expectedHash != "" {
		base = expectedHash
	}
	return r.DeleteFile(bg(), slug, norm, base)
}

// BindExternalFolder: external folders are this device's, never the team's.
func (r *Remote) BindExternalFolder(projectID, absPath, label string) (out []memory.ExternalMount, err error) {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.BindExternalFolder(projectID, absPath, label)
	}
	r.t.localOnly(slug, func() { out, err = r.t.mem.BindExternalFolder(slug, absPath, label) })
	return out, err
}

// UnbindExternalFolder removes a device-local folder mount.
func (r *Remote) UnbindExternalFolder(projectID, absPath string) (out []memory.ExternalMount, err error) {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.UnbindExternalFolder(projectID, absPath)
	}
	r.t.localOnly(slug, func() { out, err = r.t.mem.UnbindExternalFolder(slug, absPath) })
	return out, err
}

// LinkProjectSource links a file of another Team Project of the same server.
func (r *Remote) LinkProjectSource(dstProjectID, srcProjectID, relPath, label string) ([]memory.SourceLink, error) {
	slug, ok := r.replica(dstProjectID)
	if !ok {
		if src, srcReplica := r.replica(srcProjectID); srcReplica {
			return nil, fmt.Errorf("%w: %s is a Team Project; a local project cannot link to its files", ErrInvalid, src)
		}
		return r.Local.LinkProjectSource(dstProjectID, srcProjectID, relPath, label)
	}
	src, srcReplica := r.replica(srcProjectID)
	if !srcReplica {
		return nil, fmt.Errorf("%w: a Team Project links only to Team Projects of the same server", ErrInvalid)
	}
	links := r.t.mem.ListSourceLinks(slug)
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return nil, err
	}
	for _, ln := range links {
		if ln.FromProject == src && ln.RelPath == rel {
			return links, nil
		}
	}
	links = append(links, memory.SourceLink{FromProject: src, RelPath: rel, Label: strings.TrimSpace(label), AddedAt: time.Now()})
	if _, err := r.PutLinks(bg(), slug, links, r.localSHA(slug, "sources/_links.json")); err != nil {
		return nil, err
	}
	return r.t.mem.ListSourceLinks(slug), nil
}

// PurgeProject: the owner of a Team Project purges it for everyone; any other
// member leaves it. Either way this device's replica is removed.
func (r *Remote) PurgeProject(projectID string, sdb *memory.SessionDB) (memory.PurgeReceipt, error) {
	slug, ok := r.replica(projectID)
	if !ok {
		return r.Local.PurgeProject(projectID, sdb)
	}
	if r.t.role(slug).CanManage() {
		c, err := r.t.writer(slug, needManage)
		if err != nil {
			return memory.PurgeReceipt{}, err
		}
		if err := c.call(bg(), http.MethodPost, projectPath(slug, "purge"), nil, nil); err != nil && !errors.Is(err, ErrGone) {
			return memory.PurgeReceipt{}, r.t.noteFor(slug, err)
		}
	}
	return r.t.dropIfPresent(slug, sdb, true)
}

// ---------- Store methods ----------

// Info returns the project; for a replica, with the members as of the last
// sync and Stale set while the server cannot be reached.
func (r *Remote) Info(ctx context.Context, id string) (Info, error) {
	inf, err := r.Local.Info(ctx, id)
	if err != nil || inf.Origin == nil {
		return inf, err
	}
	return r.t.decorate(inf), nil
}

// List returns every project of the workspace, replicas included.
func (r *Remote) List(ctx context.Context, includeArchived bool) ([]Info, error) {
	list, err := r.Local.List(ctx, includeArchived)
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].Origin != nil {
			list[i] = r.t.decorate(list[i])
		}
	}
	return list, nil
}

// Members returns the members as of the last sync.
func (r *Remote) Members(ctx context.Context, id string) ([]Member, error) {
	inf, err := r.Info(ctx, id)
	return inf.Members, err
}

// SetMember adds a member or changes a role. Owner only.
func (r *Remote) SetMember(ctx context.Context, id, uid string, role Role) error {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.SetMember(ctx, id, uid, role)
	}
	_, err := r.t.SetMember(ctx, slug, uid, role)
	return err
}

// RemoveMember removes a member.
func (r *Remote) RemoveMember(ctx context.Context, id, uid string) error {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.RemoveMember(ctx, id, uid)
	}
	_, err := r.t.RemoveMember(ctx, slug, uid)
	return err
}

// Manifest returns the replica's copy of the server manifest.
func (r *Remote) Manifest(ctx context.Context, id string, since uint64) ([]FileEntry, uint64, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.Manifest(ctx, id, since)
	}
	st := r.t.loadState(slug)
	out := make([]FileEntry, 0, len(st.Files))
	for p, f := range st.Files {
		if f.Seq > since {
			out = append(out, FileEntry{Path: p, SHA256: f.SHA, Size: f.Size, Type: f.Type, Summary: f.Summary,
				UpdatedBy: f.UpdatedBy, UpdatedAt: f.UpdatedAt, Seq: f.Seq})
		}
	}
	sortEntries(out)
	return out, r.t.origin(slug).Seq, nil
}

// ReadFile returns a file from the replica, fetching it first when it has
// not been hydrated yet.
func (r *Remote) ReadFile(ctx context.Context, id, relPath string) ([]byte, string, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.ReadFile(ctx, id, relPath)
	}
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return nil, "", err
	}
	abs, err := safeJoin(r.t.dir(slug), rel)
	if err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(abs)
	if os.IsNotExist(err) {
		if _, known := r.t.manifestSHA(slug, rel); !known {
			return nil, "", fmt.Errorf("%w: %s", ErrNotFound, rel)
		}
		if herr := r.t.hydrateOne(ctx, slug, rel); herr != nil {
			return nil, "", herr
		}
		b, err = os.ReadFile(abs)
	}
	if err != nil {
		return nil, "", err
	}
	return b, hashBytes(b), nil
}

// PutFile writes a file of the shared tree through the server.
func (r *Remote) PutFile(ctx context.Context, id, relPath string, data []byte, expected string) (string, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.PutFile(ctx, id, relPath, data, expected)
	}
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return "", err
	}
	need := needEdit
	if rel == "AGENTS.md" {
		need = needManage
	}
	var res WriteResult
	err = r.write(ctx, slug, need, func(c *Client) error {
		var werr error
		res, werr = c.PutFile(ctx, slug, rel, data, strings.TrimSpace(expected))
		return werr
	})
	if errors.Is(err, ErrForbidden) {
		expected = strings.TrimSpace(expected)
		switch op := ProposalOpForPath(rel); {
		case op == OpAddSource && expected == "":
			err = r.t.routeDenied(ctx, slug, sourceProposal(rel, data), err)
		case op != "" && op != OpAddSource && op != OpAppendNote:
			err = r.t.routeDenied(ctx, slug, Proposal{Op: op, Path: rel, Content: string(data), BaseHash: expected}, err)
		}
	}
	return res.SHA256, err
}

// DeleteFile deletes a file of the shared tree through the server.
func (r *Remote) DeleteFile(ctx context.Context, id, relPath, expected string) error {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.DeleteFile(ctx, id, relPath, expected)
	}
	rel, err := cleanRelPath(relPath)
	if err != nil {
		return err
	}
	return r.write(ctx, slug, needEdit, func(c *Client) error {
		_, werr := c.DeleteFile(ctx, slug, rel, strings.TrimSpace(expected))
		return werr
	})
}

// PutRules replaces AGENTS.md with an explicit expected hash.
func (r *Remote) PutRules(ctx context.Context, id, content, expected string) (string, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.PutRules(ctx, id, content, expected)
	}
	return r.putRules(ctx, slug, content, strings.TrimSpace(expected))
}

// PutLinks replaces sources/_links.json.
func (r *Remote) PutLinks(ctx context.Context, id string, links []memory.SourceLink, expected string) (string, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.PutLinks(ctx, id, links, expected)
	}
	raw, err := json.Marshal(links)
	if err != nil {
		return "", err
	}
	var res WriteResult
	err = r.write(ctx, slug, needEdit, func(c *Client) error {
		return c.call(ctx, http.MethodPut, projectPath(slug, "links"), LinksRequest{Links: raw, ExpectedHash: strings.TrimSpace(expected)}, &res)
	})
	return res.SHA256, err
}

// Todos returns the shared todos of a Team Project from the replica.
func (r *Remote) Todos(ctx context.Context, id string) ([]Todo, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.Todos(ctx, id)
	}
	b, _ := os.ReadFile(filepath.Join(r.t.dir(slug), "todos.json"))
	return ParseTodos(b)
}

// ApplyTodoOp applies one change to the shared todos.
func (r *Remote) ApplyTodoOp(ctx context.Context, id string, op TodoOp) (Todo, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.ApplyTodoOp(ctx, id, op)
	}
	return r.t.ApplyTodoOp(ctx, slug, op)
}

// Biz returns the business slot data of a Team Project from the replica.
func (r *Remote) Biz(ctx context.Context, id string) (BizData, string, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.Biz(ctx, id)
	}
	b, err := os.ReadFile(filepath.Join(r.t.dir(slug), "biz.json"))
	if err != nil || len(b) == 0 {
		return nil, "", nil
	}
	return b, hashBytes(b), nil
}

// ApplyBizOp applies one typed operation on the server.
func (r *Remote) ApplyBizOp(ctx context.Context, id string, op BizOp) (BizData, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.ApplyBizOp(ctx, id, op)
	}
	if strings.TrimSpace(op.Key) == "" {
		op.Key = newItemID("biz", time.Now())
	}
	var res BizResponse
	err := r.write(ctx, slug, needEdit, func(c *Client) error {
		return c.call(ctx, http.MethodPost, projectPath(slug, "biz", "ops"), op, &res)
	})
	return res.Data, err
}

// ModuleData returns a module's project-wide blob from the server.
func (r *Remote) ModuleData(ctx context.Context, id, moduleID string) ([]byte, string, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.ModuleData(ctx, id, moduleID)
	}
	if rel, err := sharedModulePath(moduleID); err == nil {
		if b, rerr := os.ReadFile(filepath.Join(r.t.dir(slug), filepath.FromSlash(rel))); rerr == nil && len(b) > 0 {
			return b, hashBytes(b), nil
		}
	}
	c, err := r.t.clientOf(slug)
	if err != nil {
		return nil, "", err
	}
	var res ModuleDataResponse
	if err := c.call(ctx, http.MethodGet, projectPath(slug, "modules", url.PathEscape(moduleID)), nil, &res); err != nil {
		return nil, "", r.t.noteFor(slug, err)
	}
	return res.Data, res.SHA256, nil
}

// PutModuleData replaces a module's project-wide blob.
func (r *Remote) PutModuleData(ctx context.Context, id, moduleID string, data []byte, expected string) (string, error) {
	slug, ok := r.replica(id)
	if !ok {
		return r.Local.PutModuleData(ctx, id, moduleID, data, expected)
	}
	var res WriteResult
	err := r.write(ctx, slug, needEdit, func(c *Client) error {
		return c.call(ctx, http.MethodPut, projectPath(slug, "modules", url.PathEscape(moduleID)),
			ModuleDataRequest{Data: data, ExpectedHash: strings.TrimSpace(expected)}, &res)
	})
	return res.SHA256, err
}

// ---------- The claim board and the memory log ----------
//
// The server answers these under /v2/projects/{id}/, straight from the
// project, and older servers only from the caller's own tenant, under
// /v1/projects/{id}/, next to the rest of the control contract. They are
// server state: nothing is claimed or recorded while it cannot be reached.

var _ WorkLog = (*Team)(nil)

func workPath(slug string, rest ...string) string {
	return "/v1/projects/" + url.PathEscape(slug) + "/" + strings.Join(rest, "/")
}

// routeMissing reports whether err is a server saying it has no such route,
// as opposed to no such project or item, which are 404 as well.
func routeMissing(err error) bool {
	if !errors.Is(err, ErrNotFound) {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "no such route") || strings.Contains(msg, "unknown endpoint")
}

// workCall performs one request of the claim board or the memory log of the
// project slug: under /v2/projects first, and under /v1/projects when the
// server does not have the route there. A route that is missing ran nothing,
// so asking again elsewhere repeats nothing. The client remembers a server
// without the /v2 routes.
func (c *Client) workCall(ctx context.Context, method, slug string, in, out any, rest ...string) error {
	if !c.v1Work.Load() {
		err := c.call(ctx, method, projectPath(slug, rest...), in, out)
		if !routeMissing(err) {
			return err
		}
		c.v1Work.Store(true)
	}
	return c.call(ctx, method, workPath(slug, rest...), in, out)
}

// WorkItems returns the claim board of the project slug.
func (c *Client) WorkItems(ctx context.Context, slug string) ([]WorkItem, error) {
	var res WorkItemsResponse
	err := c.workCall(ctx, http.MethodGet, slug, nil, &res, "claims")
	return res.Items, err
}

// UpsertWorkItem creates or changes an item of the board.
func (c *Client) UpsertWorkItem(ctx context.Context, slug string, in WorkItemInput) (WorkItem, error) {
	var out WorkItem
	err := c.workCall(ctx, http.MethodPut, slug, in, &out, "claims")
	return out, err
}

// ClaimWorkItem claims an item; ClaimResult.Conflict says somebody else
// holds it.
func (c *Client) ClaimWorkItem(ctx context.Context, slug string, req WorkClaimRequest) (ClaimResult, error) {
	var out ClaimResult
	err := c.workCall(ctx, http.MethodPost, slug, req, &out, "claims")
	return out, err
}

// ReleaseWorkItem ends a claim.
func (c *Client) ReleaseWorkItem(ctx context.Context, slug, itemID string, req WorkReleaseRequest) (WorkItem, error) {
	itemID, err := cleanWorkID(itemID)
	if err != nil {
		return WorkItem{}, err
	}
	var out WorkItem
	err = c.workCall(ctx, http.MethodPost, slug, req, &out, "claims", url.PathEscape(itemID), "release")
	return out, err
}

// MemoryLog returns the memory entries after afterSeq and the compaction.
func (c *Client) MemoryLog(ctx context.Context, slug string, afterSeq uint64) (MemoryLogResponse, error) {
	var out MemoryLogResponse
	err := c.workCall(ctx, http.MethodGet, slug, nil, &out, "memory?after="+strconv.FormatUint(afterSeq, 10))
	return out, err
}

// AppendMemory records a memory entry.
func (c *Client) AppendMemory(ctx context.Context, slug string, in MemoryEntryInput) (MemoryEntry, error) {
	var out MemoryEntry
	err := c.workCall(ctx, http.MethodPost, slug, in, &out, "memory")
	return out, err
}

// CompactMemory replaces the entries up to req.ThroughSeq with a summary.
func (c *Client) CompactMemory(ctx context.Context, slug string, req MemoryCompactRequest) error {
	return c.workCall(ctx, http.MethodPost, slug, req, nil, "memory", "compact")
}

func (t *Team) workCall(ctx context.Context, id, method string, in, out any, rest ...string) (string, error) {
	slug := t.mem.ResolveProjectAlias(id)
	if !TeamProjectID(slug) {
		return "", fmt.Errorf("%w: %s", ErrLocalOnly, id)
	}
	c, err := t.clientOf(slug)
	if err != nil {
		return "", err
	}
	err = c.workCall(ctx, method, slug, in, out, rest...)
	if errors.Is(err, ErrNotFound) && strings.Contains(err.Error(), "unknown endpoint") {
		err = errors.New("project: the team server does not support work claims and the shared memory log yet; it needs a newer agent-lite")
	}
	return slug, t.noteFor(slug, err)
}

// WorkItems returns the claim board of a Team Project.
func (t *Team) WorkItems(ctx context.Context, id string) ([]WorkItem, error) {
	var res WorkItemsResponse
	_, err := t.workCall(ctx, id, http.MethodGet, nil, &res, "claims")
	return res.Items, err
}

// UpsertWorkItem creates or changes an item of the board.
func (t *Team) UpsertWorkItem(ctx context.Context, id string, in WorkItemInput) (WorkItem, error) {
	var out WorkItem
	_, err := t.workCall(ctx, id, http.MethodPut, in, &out, "claims")
	return out, err
}

// ClaimWorkItem claims an item; ClaimResult.Conflict says somebody else
// holds it.
func (t *Team) ClaimWorkItem(ctx context.Context, id string, req WorkClaimRequest) (ClaimResult, error) {
	var out ClaimResult
	_, err := t.workCall(ctx, id, http.MethodPost, req, &out, "claims")
	return out, err
}

// ReleaseWorkItem ends a claim.
func (t *Team) ReleaseWorkItem(ctx context.Context, id, itemID string, req WorkReleaseRequest) (WorkItem, error) {
	itemID, err := cleanWorkID(itemID)
	if err != nil {
		return WorkItem{}, err
	}
	var out WorkItem
	_, err = t.workCall(ctx, id, http.MethodPost, req, &out, "claims", url.PathEscape(itemID), "release")
	return out, err
}

// MemoryLog returns the memory entries after afterSeq and the compaction.
func (t *Team) MemoryLog(ctx context.Context, id string, afterSeq uint64) (MemoryLogResponse, error) {
	var out MemoryLogResponse
	_, err := t.workCall(ctx, id, http.MethodGet, nil, &out, "memory?after="+strconv.FormatUint(afterSeq, 10))
	return out, err
}

// AppendMemory records a memory entry and pulls the rendered MEMORY.md.
func (t *Team) AppendMemory(ctx context.Context, id string, in MemoryEntryInput) (MemoryEntry, error) {
	var out MemoryEntry
	slug, err := t.workCall(ctx, id, http.MethodPost, in, &out, "memory")
	if err == nil && t.isReplica(slug) {
		err = t.pullAfterWrite(ctx, slug)
	}
	return out, err
}

// CompactMemory replaces the entries up to req.ThroughSeq in MEMORY.md with a
// summary.
func (t *Team) CompactMemory(ctx context.Context, id string, req MemoryCompactRequest) error {
	slug, err := t.workCall(ctx, id, http.MethodPost, req, nil, "memory", "compact")
	if err == nil && t.isReplica(slug) {
		err = t.pullAfterWrite(ctx, slug)
	}
	return err
}

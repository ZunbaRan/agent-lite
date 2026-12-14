package sysmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultGitHubBaseURL is the public GitHub REST API v3 endpoint.
	DefaultGitHubBaseURL = "https://api.github.com"

	githubMaxRespBytes = 4 << 20 // 4 MiB
)

// GitHubConnectorConfig configures the pure-Go GitHub REST API v3 connector.
type GitHubConnectorConfig struct {
	Enabled      bool   `json:"enabled"`
	Token        string `json:"token,omitempty"`
	BaseURL      string `json:"base_url,omitempty"`
	DefaultOwner string `json:"default_owner,omitempty"`
	ReadOnly     bool   `json:"read_only"`
}

// GitHubUser describes an authenticated GitHub account returned by GET /user.
type GitHubUser struct {
	ID      int64  `json:"id"`
	Login   string `json:"login"`
	Name    string `json:"name,omitempty"`
	Email   string `json:"email,omitempty"`
	HTMLURL string `json:"html_url,omitempty"`
}

// GitHubRepo describes a GitHub repository summary.
type GitHubRepo struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	FullName      string `json:"full_name"`
	Private       bool   `json:"private"`
	Description   string `json:"description,omitempty"`
	HTMLURL       string `json:"html_url,omitempty"`
	Language      string `json:"language,omitempty"`
	DefaultBranch string `json:"default_branch,omitempty"`
	Stars         int    `json:"stargazers_count"`
	OpenIssues    int    `json:"open_issues_count"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// GitHubIssue describes a GitHub issue.
type GitHubIssue struct {
	ID        int64    `json:"id"`
	Number    int      `json:"number"`
	Title     string   `json:"title"`
	State     string   `json:"state"`
	Body      string   `json:"body,omitempty"`
	HTMLURL   string   `json:"html_url,omitempty"`
	Author    string   `json:"author,omitempty"`
	Labels    []string `json:"labels,omitempty"`
	Comments  int      `json:"comments"`
	CreatedAt string   `json:"created_at,omitempty"`
	UpdatedAt string   `json:"updated_at,omitempty"`
}

// GitHubPullRequest describes a GitHub pull request summary.
type GitHubPullRequest struct {
	ID        int64  `json:"id"`
	Number    int    `json:"number"`
	Title     string `json:"title"`
	State     string `json:"state"`
	Draft     bool   `json:"draft"`
	HTMLURL   string `json:"html_url,omitempty"`
	Author    string `json:"author,omitempty"`
	HeadRef   string `json:"head_ref,omitempty"`
	BaseRef   string `json:"base_ref,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// GitHubCodeMatch describes one item returned by GitHub code search.
type GitHubCodeMatch struct {
	Name       string `json:"name"`
	Path       string `json:"path"`
	Repository string `json:"repository"`
	HTMLURL    string `json:"html_url,omitempty"`
	SHA        string `json:"sha,omitempty"`
}

// GitHubClient is a pure-Go REST API v3 client for GitHub & GitHub Enterprise.
type GitHubClient struct {
	cfg        GitHubConnectorConfig
	httpClient *http.Client
}

// NewGitHubClient constructs a GitHubClient with defaults applied.
func NewGitHubClient(cfg GitHubConnectorConfig) *GitHubClient {
	cfg.Token = strings.TrimSpace(cfg.Token)
	cfg.DefaultOwner = strings.TrimSpace(cfg.DefaultOwner)
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultGitHubBaseURL
	}
	return &GitHubClient{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

// Config returns a normalized copy of the client's configuration.
func (c *GitHubClient) Config() GitHubConnectorConfig {
	return c.cfg
}

// TestConnection verifies the Personal Access Token via GET /user and returns
// the authenticated user's login and display name.
func (c *GitHubClient) TestConnection(ctx context.Context) (GitHubUser, error) {
	if c.cfg.Token == "" {
		return GitHubUser{}, errors.New("github personal access token is required")
	}
	var user GitHubUser
	if err := c.doJSON(ctx, http.MethodGet, "/user", nil, &user); err != nil {
		return GitHubUser{}, err
	}
	if strings.TrimSpace(user.Login) == "" {
		return GitHubUser{}, errors.New("github /user response missing login")
	}
	return user, nil
}

// ListRepos returns repositories for owner (or the authenticated user's repos when owner is empty).
func (c *GitHubClient) ListRepos(ctx context.Context, owner string, limit int) ([]GitHubRepo, error) {
	limit = clampGitHubLimit(limit, 20, 100)
	owner = strings.TrimSpace(owner)
	if owner == "" {
		owner = c.cfg.DefaultOwner
	}
	var path string
	if owner == "" {
		path = fmt.Sprintf("/user/repos?sort=updated&per_page=%d", limit)
	} else {
		path = fmt.Sprintf("/users/%s/repos?sort=updated&per_page=%d", url.PathEscape(owner), limit)
	}
	var repos []GitHubRepo
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &repos); err != nil {
		return nil, err
	}
	return repos, nil
}

// ListIssues returns issues (excluding pull requests) for owner/repo.
func (c *GitHubClient) ListIssues(ctx context.Context, owner, repo, state string, limit int) ([]GitHubIssue, error) {
	owner, repo, err := c.resolveOwnerRepo(owner, repo)
	if err != nil {
		return nil, err
	}
	limit = clampGitHubLimit(limit, 20, 100)
	state = normalizeGitHubState(state)
	path := fmt.Sprintf("/repos/%s/%s/issues?state=%s&per_page=%d",
		url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(state), limit)

	var raw []ghIssueWire
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]GitHubIssue, 0, len(raw))
	for _, item := range raw {
		if item.PullRequest != nil {
			continue
		}
		out = append(out, item.toIssue())
	}
	return out, nil
}

// ListPullRequests returns pull requests for owner/repo.
func (c *GitHubClient) ListPullRequests(ctx context.Context, owner, repo, state string, limit int) ([]GitHubPullRequest, error) {
	owner, repo, err := c.resolveOwnerRepo(owner, repo)
	if err != nil {
		return nil, err
	}
	limit = clampGitHubLimit(limit, 20, 100)
	state = normalizeGitHubState(state)
	path := fmt.Sprintf("/repos/%s/%s/pulls?state=%s&per_page=%d",
		url.PathEscape(owner), url.PathEscape(repo), url.QueryEscape(state), limit)

	var raw []ghPRWire
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	out := make([]GitHubPullRequest, 0, len(raw))
	for _, item := range raw {
		out = append(out, GitHubPullRequest{
			ID:        item.ID,
			Number:    item.Number,
			Title:     item.Title,
			State:     item.State,
			Draft:     item.Draft,
			HTMLURL:   item.HTMLURL,
			Author:    item.User.Login,
			HeadRef:   item.Head.Ref,
			BaseRef:   item.Base.Ref,
			CreatedAt: item.CreatedAt,
			UpdatedAt: item.UpdatedAt,
		})
	}
	return out, nil
}

// GetIssue fetches a single issue by number.
func (c *GitHubClient) GetIssue(ctx context.Context, owner, repo string, number int) (GitHubIssue, error) {
	owner, repo, err := c.resolveOwnerRepo(owner, repo)
	if err != nil {
		return GitHubIssue{}, err
	}
	if number <= 0 {
		return GitHubIssue{}, errors.New("github issue number must be > 0")
	}
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", url.PathEscape(owner), url.PathEscape(repo), number)
	var raw ghIssueWire
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return GitHubIssue{}, err
	}
	return raw.toIssue(), nil
}

// CreateIssue opens a new GitHub issue. Blocked whenever ReadOnly is true.
func (c *GitHubClient) CreateIssue(ctx context.Context, owner, repo, title, body string, labels []string) (GitHubIssue, error) {
	if c.cfg.ReadOnly {
		return GitHubIssue{}, errors.New("github connector is in read-only mode (create_issue blocked)")
	}
	owner, repo, err := c.resolveOwnerRepo(owner, repo)
	if err != nil {
		return GitHubIssue{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return GitHubIssue{}, errors.New("github issue title is required")
	}
	payload := map[string]any{
		"title": title,
	}
	if strings.TrimSpace(body) != "" {
		payload["body"] = body
	}
	if len(labels) > 0 {
		clean := make([]string, 0, len(labels))
		for _, l := range labels {
			if l = strings.TrimSpace(l); l != "" {
				clean = append(clean, l)
			}
		}
		if len(clean) > 0 {
			payload["labels"] = clean
		}
	}
	path := fmt.Sprintf("/repos/%s/%s/issues", url.PathEscape(owner), url.PathEscape(repo))
	var raw ghIssueWire
	if err := c.doJSON(ctx, http.MethodPost, path, payload, &raw); err != nil {
		return GitHubIssue{}, err
	}
	return raw.toIssue(), nil
}

// SearchCode searches code across GitHub using GET /search/code.
func (c *GitHubClient) SearchCode(ctx context.Context, query string, limit int) ([]GitHubCodeMatch, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("github search query is required")
	}
	limit = clampGitHubLimit(limit, 15, 50)
	path := fmt.Sprintf("/search/code?q=%s&per_page=%d", url.QueryEscape(query), limit)
	var resp struct {
		Items []struct {
			Name       string `json:"name"`
			Path       string `json:"path"`
			HTMLURL    string `json:"html_url"`
			SHA        string `json:"sha"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		} `json:"items"`
	}
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, err
	}
	out := make([]GitHubCodeMatch, 0, len(resp.Items))
	for _, it := range resp.Items {
		out = append(out, GitHubCodeMatch{
			Name:       it.Name,
			Path:       it.Path,
			Repository: it.Repository.FullName,
			HTMLURL:    it.HTMLURL,
			SHA:        it.SHA,
		})
	}
	return out, nil
}

func (c *GitHubClient) resolveOwnerRepo(owner, repo string) (string, string, error) {
	owner = strings.TrimSpace(owner)
	repo = strings.TrimSpace(repo)
	if owner == "" && strings.Contains(repo, "/") {
		parts := strings.SplitN(repo, "/", 2)
		owner = strings.TrimSpace(parts[0])
		repo = strings.TrimSpace(parts[1])
	}
	if owner == "" {
		owner = c.cfg.DefaultOwner
	}
	if owner == "" {
		return "", "", errors.New("github owner is required (pass owner or configure default_owner)")
	}
	if repo == "" {
		return "", "", errors.New("github repo is required")
	}
	return owner, repo, nil
}

func (c *GitHubClient) doJSON(ctx context.Context, method, path string, reqBody any, dst any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("marshal github request: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}
	endpoint := c.cfg.BaseURL + path
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return fmt.Errorf("build github request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "Agent-Lite")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("github %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, githubMaxRespBytes))
	if err != nil {
		return fmt.Errorf("read github response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errBody struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &errBody) == nil && strings.TrimSpace(errBody.Message) != "" {
			return fmt.Errorf("github API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(errBody.Message))
		}
		return fmt.Errorf("github API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if dst != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, dst); err != nil {
			return fmt.Errorf("decode github response: %w", err)
		}
	}
	return nil
}

func clampGitHubLimit(limit, def, max int) int {
	if limit <= 0 {
		return def
	}
	if limit > max {
		return max
	}
	return limit
}

func normalizeGitHubState(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "closed":
		return "closed"
	case "all":
		return "all"
	default:
		return "open"
	}
}

type ghIssueWire struct {
	ID      int64  `json:"id"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Body    string `json:"body"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Comments    int             `json:"comments"`
	CreatedAt   string          `json:"created_at"`
	UpdatedAt   string          `json:"updated_at"`
	PullRequest json.RawMessage `json:"pull_request,omitempty"`
}

func (w ghIssueWire) toIssue() GitHubIssue {
	labels := make([]string, 0, len(w.Labels))
	for _, l := range w.Labels {
		if name := strings.TrimSpace(l.Name); name != "" {
			labels = append(labels, name)
		}
	}
	return GitHubIssue{
		ID:        w.ID,
		Number:    w.Number,
		Title:     w.Title,
		State:     w.State,
		Body:      w.Body,
		HTMLURL:   w.HTMLURL,
		Author:    w.User.Login,
		Labels:    labels,
		Comments:  w.Comments,
		CreatedAt: w.CreatedAt,
		UpdatedAt: w.UpdatedAt,
	}
}

type ghPRWire struct {
	ID      int64  `json:"id"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
	HTMLURL string `json:"html_url"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
	Head struct {
		Ref string `json:"ref"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// ParseGitHubIssueNumber parses an issue number string safely.
func ParseGitHubIssueNumber(s string) (int, error) {
	n, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(s, "#")))
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid issue number %q", s)
	}
	return n, nil
}

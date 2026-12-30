package project

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// A web share lets people without the app, and without an account, into one
// Team Project from a browser: the project's owner makes a link, and whoever
// opens it sees the project's portal on the server (/collab/<project id>).
// The link carries a token of its own that is good for that project only,
// for a limited time, as a viewer or an editor. It is never a member's token.

// Web share bounds.
const (
	WebShareDefaultTTL = 24 * time.Hour
	WebShareMaxTTL     = 30 * 24 * time.Hour
)

// WebShareRequest asks for a web share. Role is "viewer" (the default: the
// guests read) or "editor" (the guests also write to the room, which
// includes asking the project's agents for work, and change todos).
// TTLSeconds is how long the link lives; 0 is a day, the most is 30 days.
type WebShareRequest struct {
	Role       string `json:"role,omitempty"`
	TTLSeconds int64  `json:"ttl_seconds,omitempty"`
}

// WebShareInfo describes a project's web share. Token, and the URLs that
// carry it, are filled only in the answer to creating the share: the server
// keeps a hash, so a link cannot be shown again, only replaced.
type WebShareInfo struct {
	Enabled   bool      `json:"enabled"`
	ProjectID string    `json:"project_id"`
	Role      string    `json:"role,omitempty"`
	Token     string    `json:"token,omitempty"`
	Path      string    `json:"path,omitempty"`     // "/collab/<id>?token=…"
	URL       string    `json:"url,omitempty"`      // the link to hand out
	LANURLs   []string  `json:"lan_urls,omitempty"` // the same link at every LAN address of the server
	ExpiresAt time.Time `json:"expires_at"`
}

// CreateWebShare makes the project's web share, replacing the one it had:
// the old link stops working. Owner only.
func (c *Client) CreateWebShare(ctx context.Context, projectID string, req WebShareRequest) (WebShareInfo, error) {
	var out WebShareInfo
	err := c.call(ctx, http.MethodPost, projectPath(projectID, "web-share"), req, &out)
	return out, err
}

// RevokeWebShare ends the project's web share: its link stops working at
// once. Owner only.
func (c *Client) RevokeWebShare(ctx context.Context, projectID string) error {
	return c.call(ctx, http.MethodDelete, projectPath(projectID, "web-share"), nil, nil)
}

// WebShare returns the project's web share without its token. Owner only.
func (c *Client) WebShare(ctx context.Context, projectID string) (WebShareInfo, error) {
	var out WebShareInfo
	err := c.call(ctx, http.MethodGet, projectPath(projectID, "web-share"), nil, &out)
	return out, err
}

func (t *Team) webShareClient(projectID string) (string, *Client, error) {
	slug := t.mem.ResolveProjectAlias(projectID)
	if !t.isReplica(slug) {
		return "", nil, fmt.Errorf("%w: %s", ErrLocalOnly, projectID)
	}
	c, err := t.writer(slug, needManage)
	return slug, c, err
}

// CreateWebShare makes the web share of a joined Team Project on the server
// it lives on. Owner only.
func (t *Team) CreateWebShare(ctx context.Context, projectID string, req WebShareRequest) (WebShareInfo, error) {
	slug, c, err := t.webShareClient(projectID)
	if err != nil {
		return WebShareInfo{}, err
	}
	out, err := c.CreateWebShare(ctx, slug, req)
	return out, t.noteFor(slug, err)
}

// RevokeWebShare ends the web share of a joined Team Project. Owner only.
func (t *Team) RevokeWebShare(ctx context.Context, projectID string) error {
	slug, c, err := t.webShareClient(projectID)
	if err != nil {
		return err
	}
	return t.noteFor(slug, c.RevokeWebShare(ctx, slug))
}

// WebShare returns the web share of a joined Team Project without its token.
func (t *Team) WebShare(ctx context.Context, projectID string) (WebShareInfo, error) {
	slug, c, err := t.webShareClient(projectID)
	if err != nil {
		return WebShareInfo{}, err
	}
	out, err := c.WebShare(ctx, slug)
	return out, t.noteFor(slug, err)
}

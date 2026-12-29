package control

import (
	"net/url"
	"strings"

	"agentlite/internal/passport"
)

// InviteLinkParams describes a parsed `agentlite://join?...` deep link (Pi Roam
// "Links everywhere": carries multi-endpoint addresses, ServerID, pinned TLS
// fingerprint, one-time invite code, and direct landing ProjectID / ThingID).
type InviteLinkParams struct {
	URL            string   `json:"url"`
	AlternateURLs  []string `json:"alternate_urls,omitempty"`
	ServerID       string   `json:"server_id,omitempty"`
	ServerName     string   `json:"server_name,omitempty"`
	TLSFingerprint string   `json:"tls_fingerprint,omitempty"`
	Code           string   `json:"code,omitempty"`
	ProjectID      string   `json:"project_id,omitempty"`
	ThingID        string   `json:"thing_id,omitempty"`
	AsPeer         bool     `json:"as_peer,omitempty"`
}

// FormatInviteLink encodes InviteLinkParams into a canonical `agentlite://join?...` URI.
func FormatInviteLink(p InviteLinkParams) string {
	q := url.Values{}
	if u := strings.TrimSpace(p.URL); u != "" {
		q.Set("url", u)
	}
	for _, alt := range p.AlternateURLs {
		if a := strings.TrimSpace(alt); a != "" {
			q.Add("alt", a)
		}
	}
	if sid := strings.TrimSpace(p.ServerID); sid != "" {
		q.Set("sid", sid)
	}
	if sn := strings.TrimSpace(p.ServerName); sn != "" {
		q.Set("name", sn)
	}
	if fp, ok := passport.NormalizeFingerprint(p.TLSFingerprint); ok {
		q.Set("fp", fp)
	}
	if code := strings.TrimSpace(p.Code); code != "" {
		q.Set("code", code)
	}
	if pid := strings.TrimSpace(p.ProjectID); pid != "" {
		q.Set("pid", pid)
	}
	if tid := strings.TrimSpace(p.ThingID); tid != "" {
		q.Set("thing", tid)
	}
	if p.AsPeer {
		q.Set("peer", "1")
	}
	return "agentlite://join?" + q.Encode()
}

// ParseInviteLink parses `agentlite://join?...` or `agentlite://project/<pid>/thing/<tid>`
// deep links. It returns ok == false if raw is not a valid Agent Lite link.
func ParseInviteLink(raw string) (InviteLinkParams, bool) {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(strings.ToLower(s), "agentlite://") {
		return InviteLinkParams{}, false
	}
	u, err := url.Parse(s)
	if err != nil {
		return InviteLinkParams{}, false
	}
	host := strings.ToLower(strings.TrimSpace(u.Host))
	switch host {
	case "join":
		q := u.Query()
		primary, err := NormalizeServerURL(q.Get("url"))
		if err != nil {
			return InviteLinkParams{}, false
		}
		alts, _ := NormalizeAlternateURLs(q["alt"], primary)
		fp, _ := passport.NormalizeFingerprint(q.Get("fp"))
		return InviteLinkParams{
			URL:            primary,
			AlternateURLs:  alts,
			ServerID:       strings.TrimSpace(q.Get("sid")),
			ServerName:     strings.TrimSpace(q.Get("name")),
			TLSFingerprint: fp,
			Code:           strings.TrimSpace(q.Get("code")),
			ProjectID:      strings.TrimSpace(q.Get("pid")),
			ThingID:        strings.TrimSpace(q.Get("thing")),
			AsPeer:         q.Get("peer") == "1" || strings.EqualFold(q.Get("peer"), "true"),
		}, true

	case "project":
		// agentlite://project/<pid>/thing/<tid>
		segs := strings.Split(strings.Trim(u.Path, "/"), "/")
		if len(segs) == 0 || segs[0] == "" {
			return InviteLinkParams{}, false
		}
		out := InviteLinkParams{ProjectID: segs[0]}
		if len(segs) >= 3 && segs[1] == "thing" {
			out.ThingID = segs[2]
		}
		return out, true

	case "thing":
		tid := strings.Trim(u.Path, "/")
		if tid == "" {
			return InviteLinkParams{}, false
		}
		return InviteLinkParams{ThingID: tid}, true

	default:
		return InviteLinkParams{}, false
	}
}

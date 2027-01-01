package modules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	StatusNotInstalled    = "not_installed"
	StatusInstalled       = "installed"
	StatusUpdateAvailable = "update_available"
	StatusHostTooOld      = "host_too_old"
	maxIndexBytes         = 4 << 20
	marketplaceTimeout    = 15 * time.Second
)

type RegistryIndex struct {
	SchemaVersion int                 `json:"schema_version,omitempty"`
	Name          string              `json:"name,omitempty"`
	PublicKey     string              `json:"public_key,omitempty"`
	Modules       []MarketplaceModule `json:"modules"`
}

type MarketplaceModule struct {
	ID                string        `json:"id"`
	Name              string        `json:"name"`
	Description       string        `json:"description,omitempty"`
	Author            string        `json:"author,omitempty"`
	PublisherID       string        `json:"publisher_id,omitempty"`
	VerifiedPublisher bool          `json:"verified_publisher,omitempty"`
	Category          string        `json:"category,omitempty"`
	License           string        `json:"license,omitempty"`
	Homepage          string        `json:"homepage,omitempty"`
	Highlights        []string      `json:"highlights,omitempty"`
	Readme            string        `json:"readme,omitempty"`
	PublicKey         string        `json:"public_key,omitempty"`
	Icon              string        `json:"icon,omitempty"`
	Tags              []string      `json:"tags,omitempty"`
	MinHostVersion    string        `json:"min_host_version,omitempty"`
	LatestVersion     string        `json:"latest_version,omitempty"`
	Releases          []ReleaseSpec `json:"releases"`
	SourceID          string        `json:"-"`
	SourceBuiltin     bool          `json:"-"`
	SourcePublicKey   string        `json:"-"`
	SourceRequireSig  bool          `json:"-"`
	TrustLevel        string        `json:"-"`
	Status            string        `json:"-"`
	InstalledVersion  string        `json:"-"`
}

type ReleaseSpec struct {
	Version        string   `json:"version"`
	PublishedAt    string   `json:"published_at,omitempty"`
	URL            string   `json:"url,omitempty"`
	DownloadURL    string   `json:"download_url,omitempty"`
	FallbackURLs   []string `json:"fallback_urls,omitempty"`
	SHA256         string   `json:"sha256"`
	Signature      string   `json:"signature,omitempty"`
	PublicKey      string   `json:"public_key,omitempty"`
	MinHostVersion string   `json:"min_host_version,omitempty"`
	SizeBytes      int64    `json:"size_bytes,omitempty"`
	Changelog      string   `json:"changelog,omitempty"`
}

func (r ReleaseSpec) location() string {
	if r.DownloadURL != "" {
		return r.DownloadURL
	}
	return r.URL
}

// CandidateURLs returns the primary download URL followed by deduplicated
// fallback mirror URLs.
func (r ReleaseSpec) CandidateURLs() []string {
	var out []string
	seen := map[string]bool{}
	add := func(u string) {
		u = strings.TrimSpace(u)
		if u != "" && !seen[u] {
			seen[u] = true
			out = append(out, u)
		}
	}
	add(r.location())
	for _, fb := range r.FallbackURLs {
		add(fb)
	}
	return out
}

func (m MarketplaceModule) LatestRelease() (ReleaseSpec, bool) {
	var best ReleaseSpec
	for _, r := range m.Releases {
		if m.LatestVersion != "" && r.Version == m.LatestVersion {
			return r, true
		}
		if d, ok := compareVersions(r.Version, best.Version); best.Version == "" || (ok && d > 0) {
			best = r
		}
	}
	return best, best.Version != ""
}

func DefaultMarketplaceSource() MarketplaceSource {
	location := strings.TrimSpace(os.Getenv("AGENT_LITE_MARKETPLACE_URL"))
	pubKey := ""
	requireSig := false
	if location == "" {
		location = OfficialMarketplaceURL
		pubKey = OfficialMarketplacePublicKeyHex
		requireSig = true
	}
	return MarketplaceSource{
		ID:               "official",
		Name:             "Agent Lite",
		URL:              location,
		PublicKey:        pubKey,
		RequireSignature: requireSig,
		Enabled:          true,
		Builtin:          true,
		AddedAt:          time.Now().UTC(),
	}
}

type MarketplaceClient struct {
	Installer  *Installer
	HTTPClient *http.Client
}

func NewMarketplaceClient(installer *Installer) *MarketplaceClient {
	return &MarketplaceClient{Installer: installer, HTTPClient: &http.Client{Timeout: marketplaceTimeout}}
}

func (c *MarketplaceClient) open(ctx context.Context, location string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	u, err := url.Parse(location)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "file":
		if u.User != nil || (u.Host != "" && u.Host != "localhost") || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
			return nil, fmt.Errorf("expected a local file URL")
		}
		path := filepath.FromSlash(u.Path)
		if len(path) > 3 && path[2] == ':' && filepath.VolumeName(path[1:]) != "" {
			path = path[1:]
		}
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("expected an absolute file URL")
		}
		st, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("not a regular marketplace file")
		}
		return os.Open(path)
	case "https", "http":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
		if err != nil {
			return nil, err
		}
		client := c.HTTPClient
		if client == nil {
			client = http.DefaultClient
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("marketplace: %s", resp.Status)
		}
		return resp.Body, nil
	default:
		return nil, fmt.Errorf("unsupported marketplace scheme %q", u.Scheme)
	}
}

func (c *MarketplaceClient) FetchIndex(ctx context.Context, location string) (RegistryIndex, error) {
	ctx, cancel := context.WithTimeout(ctx, marketplaceTimeout)
	defer cancel()
	var index RegistryIndex
	reader, err := c.open(ctx, location)
	if err != nil {
		return index, err
	}
	defer reader.Close()
	b, err := io.ReadAll(io.LimitReader(reader, maxIndexBytes+1))
	if err != nil {
		return index, err
	}
	if len(b) > maxIndexBytes {
		return index, fmt.Errorf("marketplace index exceeds 4 MiB")
	}
	if err = json.Unmarshal(b, &index); err != nil {
		return RegistryIndex{}, err
	}
	base, err := url.Parse(location)
	if err != nil {
		return RegistryIndex{}, err
	}
	for j := range index.Modules {
		m := &index.Modules[j]
		if err := checkID(m.ID, nil); err != nil {
			return RegistryIndex{}, err
		}
		if m.PublicKey == "" && index.PublicKey != "" {
			m.PublicKey = index.PublicKey
		}
		for k := range m.Releases {
			rel := &m.Releases[k]
			if rel.location() == "" || !validVersionDir(rel.Version) {
				return RegistryIndex{}, fmt.Errorf("invalid release for %s", m.ID)
			}
			resolveLink := func(raw string) (string, error) {
				link, err := base.Parse(raw)
				if err != nil {
					return "", err
				}
				if link.Scheme != "http" && link.Scheme != "https" && !(link.Scheme == "file" && base.Scheme == "file") {
					return "", fmt.Errorf("invalid release scheme %q", link.Scheme)
				}
				return link.String(), nil
			}
			resolvedPrimary, err := resolveLink(rel.location())
			if err != nil {
				return RegistryIndex{}, err
			}
			rel.URL = resolvedPrimary
			if rel.DownloadURL != "" {
				rel.DownloadURL = rel.URL
			}
			if len(rel.FallbackURLs) > 0 {
				resolvedFallbacks := make([]string, 0, len(rel.FallbackURLs))
				for _, fb := range rel.FallbackURLs {
					fb = strings.TrimSpace(fb)
					if fb == "" {
						continue
					}
					u, ferr := resolveLink(fb)
					if ferr != nil {
						return RegistryIndex{}, ferr
					}
					resolvedFallbacks = append(resolvedFallbacks, u)
				}
				rel.FallbackURLs = resolvedFallbacks
			}
			if rel.PublicKey == "" && m.PublicKey != "" {
				rel.PublicKey = m.PublicKey
			}
		}
	}
	return index, nil
}

func (m MarketplaceModule) matches(q string) bool {
	fields := []string{m.ID, m.Name, m.Author, m.Category, m.Description, strings.Join(m.Tags, " ")}
	return strings.Contains(strings.ToLower(strings.Join(fields, " ")), q)
}

func (m MarketplaceModule) compatible(host string, rel ReleaseSpec) bool {
	return HostVersionSatisfies(host, m.MinHostVersion) && HostVersionSatisfies(host, rel.MinHostVersion)
}

func (m MarketplaceModule) StatusFor(host, installed string) string {
	rel, _ := m.LatestRelease()
	if !m.compatible(host, rel) {
		return StatusHostTooOld
	}
	if installed == "" {
		return StatusNotInstalled
	}
	if d, ok := compareVersions(rel.Version, installed); ok && d > 0 {
		return StatusUpdateAvailable
	}
	return StatusInstalled
}

// Search uses source order as trust priority. Never graft releases from
// another publisher onto an existing entry. Partial results accompany errors.
func (c *MarketplaceClient) Search(ctx context.Context, sources []MarketplaceSource, query string) ([]MarketplaceModule, error) {
	if c.Installer == nil {
		return nil, fmt.Errorf("missing installer")
	}
	var errs []error
	installed, err := c.Installer.LoadInstalled()
	if err != nil {
		errs = append(errs, err)
	}
	versions := map[string]string{}
	for _, m := range installed {
		versions[m.Manifest.ID] = m.Manifest.Version
	}
	if sources == nil {
		sources, err = c.Installer.state.ListSources()
		if err != nil {
			return nil, err
		}
	}
	query = strings.ToLower(strings.TrimSpace(query))
	seen := map[string]bool{}
	var results []MarketplaceModule
	for _, source := range sources {
		if !source.Enabled {
			continue
		}
		index, err := c.FetchIndex(ctx, source.URL)
		if err != nil && source.Builtin && IsOfficialMarketplaceURL(source.URL) {
			if source.URL != OfficialMarketplaceFallbackURL {
				index, err = c.FetchIndex(ctx, OfficialMarketplaceFallbackURL)
			}
			if err != nil {
				if fallbackURL, ferr := MaterializeEmbeddedCatalog(c.Installer.modulesDir); ferr == nil {
					index, err = c.FetchIndex(ctx, fallbackURL)
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("source %s: %w", source.ID, err))
			continue
		}
		for _, m := range index.Modules {
			if seen[m.ID] || c.Installer.builtinIDs[m.ID] {
				continue
			}
			seen[m.ID] = true
			if !m.matches(query) {
				continue
			}
			m.SourceID = source.ID
			m.SourceBuiltin = source.Builtin
			m.SourcePublicKey = source.PublicKey
			m.SourceRequireSig = source.RequireSignature
			m.InstalledVersion = versions[m.ID]
			m.Status = m.StatusFor(c.Installer.hostVersion, m.InstalledVersion)
			if rel, ok := m.LatestRelease(); ok {
				m.LatestVersion = rel.Version
				if trust, verr := VerifyReleaseSignature(m, rel); verr == nil {
					m.TrustLevel = trust
				} else {
					m.TrustLevel = TrustInvalid
				}
			}
			results = append(results, m)
		}
	}
	slices.SortFunc(results, func(a, b MarketplaceModule) int { return strings.Compare(a.ID, b.ID) })
	return results, errors.Join(errs...)
}

// OpenRelease opens the first reachable stream among rel.CandidateURLs(),
// returning the stream and the resolved URL that served it.
func (c *MarketplaceClient) OpenRelease(ctx context.Context, rel ReleaseSpec) (io.ReadCloser, string, error) {
	candidates := rel.CandidateURLs()
	if len(candidates) == 0 {
		return nil, "", fmt.Errorf("missing release download URL")
	}
	var errs []error
	for _, loc := range candidates {
		rc, err := c.open(ctx, loc)
		if err == nil {
			return rc, loc, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", loc, err))
	}
	return nil, "", errors.Join(errs...)
}

func (c *MarketplaceClient) DownloadAndInstall(ctx context.Context, mod MarketplaceModule, rel ReleaseSpec, opts InstallOptions) (InstalledRecord, error) {
	var zero InstalledRecord
	if c.Installer == nil {
		return zero, fmt.Errorf("missing installer")
	}
	if err := checkID(mod.ID, c.Installer.builtinIDs); err != nil {
		return zero, err
	}
	if !validVersionDir(rel.Version) || !mod.compatible(c.Installer.hostVersion, rel) {
		return zero, fmt.Errorf("invalid or incompatible release %s", rel.Version)
	}
	if hash, err := hex.DecodeString(rel.SHA256); err != nil || len(hash) != sha256.Size {
		return zero, fmt.Errorf("missing or invalid release SHA256")
	}
	trust, sigErr := VerifyReleaseSignature(mod, rel)
	if sigErr != nil {
		return zero, sigErr
	}
	if opts.ExpectedSHA256 != "" && !strings.EqualFold(opts.ExpectedSHA256, rel.SHA256) {
		return zero, fmt.Errorf("conflicting SHA256")
	}
	if (opts.ExpectedID != "" && opts.ExpectedID != mod.ID) || (opts.ExpectedVersion != "" && opts.ExpectedVersion != rel.Version) {
		return zero, fmt.Errorf("unexpected marketplace release")
	}
	ctx, cancel := context.WithTimeout(ctx, marketplaceTimeout)
	defer cancel()
	reader, usedURL, err := c.OpenRelease(ctx, rel)
	if err != nil {
		return zero, err
	}
	defer reader.Close()
	opts.ExpectedSHA256 = rel.SHA256
	opts.ExpectedID = mod.ID
	opts.ExpectedVersion = rel.Version
	opts.SourceKind = SourceMarketplace
	opts.SourceURL = usedURL
	opts.TrustLevel = trust
	opts.Signature = rel.Signature
	opts.Publisher = mod.Author
	return c.Installer.installArchive(ctx, reader, rel.SizeBytes, opts)
}

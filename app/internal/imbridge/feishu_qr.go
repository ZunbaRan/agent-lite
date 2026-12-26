package imbridge

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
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
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Creating a Feishu/Lark bot by scanning a QR code, without copying an App ID
// and Secret out of the developer console.
//
// Register speaks the app registration protocol itself. It is what
// `lark-cli config init --new` does (github.com/larksuite/cli, MIT License,
// Copyright (c) 2026 Lark Technologies Pte. Ltd.) and hands back the secret
// and who scanned.
//
// RegisterWithCLI runs lark-cli, as Alma does (server-go/internal/feishu,
// MIT License, Copyright (c) 2025-2026 yetone). Recent versions encrypt the
// new secret under the OS keychain, where only lark-cli reads it; then the
// app's id comes back with ErrFeishuSecretInKeychain.

// FeishuQR is what to show for scanning.
type FeishuQR struct {
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// FeishuApp is a bot created by scanning.
type FeishuApp struct {
	AppID       string `json:"app_id"`
	AppSecret   string `json:"app_secret"`
	Domain      string `json:"domain"`                  // "feishu" or "lark"
	OwnerOpenID string `json:"owner_open_id,omitempty"` // who scanned
}

// Config is the app as a bridge configuration that answers its creator only.
func (a FeishuApp) Config() FeishuConfig {
	return FeishuConfig{Enabled: true, Domain: a.Domain, TransportMode: "ws", AppID: a.AppID, AppSecret: a.AppSecret,
		AllowedOpenIDs: cleanIDs([]string{a.OwnerOpenID})}
}

var (
	// ErrFeishuQRExpired: nobody scanned in time; start over.
	ErrFeishuQRExpired = errors.New("the QR code expired; try again")
	// ErrFeishuQRDenied: the scan was refused on the phone.
	ErrFeishuQRDenied = errors.New("creating the app was declined")
	// ErrFeishuSecretInKeychain: lark-cli made the app but keeps its secret.
	ErrFeishuSecretInKeychain = errors.New("lark-cli keeps the new app's secret in the system keychain; use the built-in QR setup, or copy the secret from the developer console")
	// ErrLarkCLIMissing: lark-cli is not installed.
	ErrLarkCLIMissing = errors.New("lark-cli is not installed")
)

const larkCLIVersion = "1.0.51"

// FeishuOnboarding creates apps. The zero value works for Feishu.
type FeishuOnboarding struct {
	Domain string // "feishu" (default) or "lark"

	// CLIDir is where a downloaded lark-cli lives, needed for Download.
	CLIDir string
	// Download allows fetching the pinned lark-cli when none is installed.
	Download bool

	// For tests.
	client       *http.Client
	accounts     map[string]string // by domain
	open         map[string]string
	pollEvery    time.Duration
	cliPath      string
	releaseBase  string
	releaseHash  string
	releaseAsset string
}

func (o *FeishuOnboarding) domain() string {
	if strings.EqualFold(strings.TrimSpace(o.Domain), "lark") {
		return "lark"
	}
	return "feishu"
}

func (o *FeishuOnboarding) accountsBase(domain string) string {
	def := "https://accounts.feishu.cn"
	if domain == "lark" {
		def = "https://accounts.larksuite.com"
	}
	return cmp.Or(o.accounts[domain], def)
}

func (o *FeishuOnboarding) openBase(domain string) string {
	def := DefaultFeishuAPIBase
	if domain == "lark" {
		def = DefaultLarkAPIBase
	}
	return cmp.Or(o.open[domain], def)
}

func (o *FeishuOnboarding) hc() *http.Client {
	if o.client != nil {
		return o.client
	}
	return &http.Client{Timeout: 20 * time.Second}
}

type feishuRegistration struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`

	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	ExpiresIn  int    `json:"expires_in"`
	Interval   int    `json:"interval"`

	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	UserInfo     struct {
		OpenID      string `json:"open_id"`
		TenantBrand string `json:"tenant_brand"`
	} `json:"user_info"`
}

func (o *FeishuOnboarding) registration(ctx context.Context, domain string, form url.Values) (feishuRegistration, error) {
	var out feishuRegistration
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.accountsBase(domain)+"/oauth/v1/app/registration",
		strings.NewReader(form.Encode()))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := o.hc().Do(req)
	if err != nil {
		return out, stripURL(err)
	}
	defer resp.Body.Close()
	raw, err := readLimited(resp.Body, 1<<20)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("feishu app registration: HTTP %d, unreadable answer", resp.StatusCode)
	}
	if resp.StatusCode >= 400 && out.Error == "" {
		out.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return out, nil
}

// Register creates a bot. onQR gets the address to show as a QR code; the
// call then waits for the scan, until it is refused or expires.
func (o *FeishuOnboarding) Register(ctx context.Context, onQR func(FeishuQR)) (FeishuApp, error) {
	// Registration always begins at Feishu; a Lark tenant is found out later.
	begin, err := o.registration(ctx, "feishu", url.Values{
		"action": {"begin"}, "archetype": {"PersonalAgent"}, "auth_method": {"client_secret"},
		"request_user_info": {"open_id tenant_brand"},
	})
	if err != nil {
		return FeishuApp{}, fmt.Errorf("start feishu setup: %w", err)
	}
	if begin.Error != "" || begin.DeviceCode == "" || begin.UserCode == "" {
		return FeishuApp{}, fmt.Errorf("start feishu setup: %s", cmp.Or(begin.ErrorDescription, begin.Error, "no device code"))
	}
	life := time.Duration(cmp.Or(begin.ExpiresIn, 300)) * time.Second
	ctx, cancel := context.WithTimeoutCause(ctx, life, ErrFeishuQRExpired)
	defer cancel()
	v := url.QueryEscape(larkCLIVersion)
	onQR(FeishuQR{ExpiresAt: time.Now().Add(life),
		URL: o.openBase(o.domain()) + "/page/cli?user_code=" + url.QueryEscape(begin.UserCode) + "&lpv=" + v + "&ocv=" + v + "&from=cli"})

	every := cmp.Or(o.pollEvery, time.Duration(cmp.Or(begin.Interval, 5))*time.Second)
	domain := "feishu"
	form := url.Values{"action": {"poll"}, "device_code": {begin.DeviceCode}}
	for {
		if !sleepContext(ctx, every) {
			return FeishuApp{}, context.Cause(ctx)
		}
		r, err := o.registration(ctx, domain, form)
		if err != nil {
			continue // the network may come back before the code expires
		}
		switch r.Error {
		case "":
		case "authorization_pending":
			continue
		case "slow_down":
			every = min(every+5*time.Second, time.Minute)
			continue
		case "access_denied":
			return FeishuApp{}, ErrFeishuQRDenied
		case "expired_token", "invalid_grant":
			return FeishuApp{}, ErrFeishuQRExpired
		default:
			return FeishuApp{}, fmt.Errorf("feishu setup: %s", cmp.Or(r.ErrorDescription, r.Error))
		}
		if r.ClientID == "" {
			continue
		}
		if r.ClientSecret == "" {
			if r.UserInfo.TenantBrand == "lark" && domain != "lark" {
				domain = "lark" // the secret is handed out over there
				continue
			}
			return FeishuApp{}, errors.New("feishu setup: the app was created without a secret")
		}
		return FeishuApp{AppID: r.ClientID, AppSecret: r.ClientSecret, OwnerOpenID: r.UserInfo.OpenID,
			Domain: cmp.Or(r.UserInfo.TenantBrand, domain)}, nil
	}
}

// ---------- lark-cli ----------

var larkQRURL = regexp.MustCompile(`https?://[^\s'"]+/page/cli\?[^\s'"]+`)

// larkCLIHashes are the SHA-256 sums of the v1.0.51 release, from its
// checksums.txt.
var larkCLIHashes = map[string]string{
	"darwin-amd64.tar.gz": "1026741418164589e0e1b7db42cb8eb920ad5ac275b17e9631eddb33a8f5dbd9",
	"darwin-arm64.tar.gz": "8ec0d3422ea54c81e36044b135714dadd7be2b8846d69e44cc99b9523082f03c",
	"linux-amd64.tar.gz":  "307c5f0b03185da976911d9cf8ca7ccb0854eebc6ead6ae49f5293217161e70c",
	"linux-arm64.tar.gz":  "3011997357c0c2101dbcaf2ccc13ac4aa2f2b5c748e1d8570c1fa6571690df60",
	"windows-amd64.zip":   "8836410697d5e196bfa8470dbf82d0ff7573ac409f3e986e735720245a725738",
	"windows-arm64.zip":   "2ac920c87bfe9b2523c20fc06f9a717ef5716d9f5b16557c5f76be1251441937",
}

func larkCLIName() string {
	if runtime.GOOS == "windows" {
		return "lark-cli.exe"
	}
	return "lark-cli"
}

// EnsureCLI returns the path of lark-cli: the installed one, or the pinned
// version in CLIDir, downloaded when Download is set.
func (o *FeishuOnboarding) EnsureCLI(ctx context.Context) (string, error) {
	if o.cliPath != "" {
		return o.cliPath, nil
	}
	if p, err := exec.LookPath(larkCLIName()); err == nil && filepath.IsAbs(p) {
		return p, nil
	}
	if o.CLIDir == "" {
		return "", ErrLarkCLIMissing
	}
	path := filepath.Join(o.CLIDir, "lark-cli-"+larkCLIVersion, larkCLIName())
	if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
		return path, nil
	}
	if !o.Download {
		return "", ErrLarkCLIMissing
	}
	asset := cmp.Or(o.releaseAsset, runtime.GOOS+"-"+runtime.GOARCH+".tar.gz")
	if runtime.GOOS == "windows" && o.releaseAsset == "" {
		asset = "windows-" + runtime.GOARCH + ".zip"
	}
	want := cmp.Or(o.releaseHash, larkCLIHashes[asset])
	if want == "" {
		return "", fmt.Errorf("no lark-cli build for %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	base := cmp.Or(o.releaseBase, "https://github.com/larksuite/cli/releases/download/v"+larkCLIVersion)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/lark-cli-"+larkCLIVersion+"-"+asset, nil)
	if err != nil {
		return "", err
	}
	resp, err := (&http.Client{Transport: o.hc().Transport}).Do(req)
	if err != nil {
		return "", fmt.Errorf("download lark-cli: %w", stripURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download lark-cli: HTTP %d", resp.StatusCode)
	}
	archive, err := readLimited(resp.Body, 100<<20)
	if err != nil {
		return "", fmt.Errorf("download lark-cli: %w", err)
	}
	if sum := sha256.Sum256(archive); hex.EncodeToString(sum[:]) != want {
		return "", errors.New("download lark-cli: the checksum does not match; nothing was installed")
	}
	bin, err := extractFile(archive, asset, larkCLIName())
	if err != nil {
		return "", fmt.Errorf("unpack lark-cli: %w", err)
	}
	if err := writeFileAtomic(path, bin); err != nil {
		return "", err
	}
	return path, os.Chmod(path, 0o700)
}

// extractFile reads the one file called name out of an archive.
func extractFile(archive []byte, asset, name string) ([]byte, error) {
	const limit = 300 << 20
	if strings.HasSuffix(asset, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if filepath.Base(f.Name) == name && f.Mode().IsRegular() {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return readLimited(rc, limit)
			}
		}
		return nil, errors.New("no " + name + " inside")
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	for tr := tar.NewReader(gz); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, errors.New("no " + name + " inside")
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && filepath.Base(h.Name) == name {
			return readLimited(tr, limit)
		}
	}
}

// RegisterWithCLI creates a bot through `lark-cli config init --new`.
func (o *FeishuOnboarding) RegisterWithCLI(ctx context.Context, onQR func(FeishuQR)) (FeishuApp, error) {
	cli, err := o.EnsureCLI(ctx)
	if err != nil {
		return FeishuApp{}, err
	}
	// Its own config folder: the user's lark-cli profiles stay as they are,
	// and the new app is the only one inside.
	dir, err := os.MkdirTemp(o.CLIDir, "lark-config-")
	if err != nil {
		return FeishuApp{}, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeoutCause(ctx, 10*time.Minute, ErrFeishuQRExpired)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "config", "init", "--new", "--brand", o.domain(), "--name", "agent-lite")
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		// These make lark-cli bind to another agent's workspace.
		return k == "OPENCLAW_HOME" || k == "HERMES_HOME" || k == "LARKSUITE_CLI_CONFIG_DIR"
	}), "LARKSUITE_CLI_CONFIG_DIR="+dir)
	cmd.WaitDelay = 2 * time.Second
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	if err := cmd.Start(); err != nil {
		return FeishuApp{}, fmt.Errorf("run lark-cli: %w", err)
	}
	last := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(nil, 1<<20)
		shown, line := false, ""
		for sc.Scan() {
			if u := larkQRURL.FindString(sc.Text()); u != "" && !shown {
				shown = true
				onQR(FeishuQR{URL: u, ExpiresAt: time.Now().Add(5 * time.Minute)})
			}
			if t := strings.TrimSpace(sc.Text()); t != "" {
				line = t
			}
		}
		_, _ = io.Copy(io.Discard, pr) // never leave the program blocked on its output
		last <- line
	}()
	err = cmd.Wait()
	pw.Close()
	line := <-last
	if ctx.Err() != nil {
		return FeishuApp{}, context.Cause(ctx)
	}
	if err != nil {
		return FeishuApp{}, fmt.Errorf("lark-cli: %w: %s", err, cutRunes(line, 200))
	}
	return readLarkCLIConfig(filepath.Join(dir, "config.json"), o.domain())
}

func readLarkCLIConfig(path, domain string) (FeishuApp, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return FeishuApp{}, errors.New("lark-cli finished without creating an app")
	}
	var cfg struct {
		Apps []struct {
			AppID     string          `json:"appId"`
			AppSecret json.RawMessage `json:"appSecret"`
			Brand     string          `json:"brand"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil || len(cfg.Apps) == 0 || cfg.Apps[0].AppID == "" {
		return FeishuApp{}, errors.New("lark-cli finished without creating an app")
	}
	a := cfg.Apps[len(cfg.Apps)-1]
	app := FeishuApp{AppID: a.AppID, Domain: cmp.Or(a.Brand, domain)}
	// A plain string, or a {source, id} reference into the keychain.
	if json.Unmarshal(a.AppSecret, &app.AppSecret) != nil || app.AppSecret == "" || strings.Trim(app.AppSecret, "*") == "" {
		app.AppSecret = ""
		return app, ErrFeishuSecretInKeychain
	}
	return app, nil
}

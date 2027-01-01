package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
)

// In-place app updater supporting:
//  1. Signed Ed25519 manifests via mygo.Updater when configured in mygo.json.
//  2. GitHub Releases fallback (ZunbaRan/agent-lite) with automatic version
//     check and upgrade popup card (`builtin:update`). On macOS the DMG is
//     applied in place via `ditto` (preserving macOS TCC permissions); on
//     Windows the installer is downloaded and run as the app quits.

const (
	githubLatestReleaseAPI = "https://api.github.com/repos/ZunbaRan/agent-lite/releases/latest"
	githubLatestReleaseWeb = "https://github.com/ZunbaRan/agent-lite/releases/latest"
	githubDownloadBase     = "https://github.com/ZunbaRan/agent-lite/releases/download"
)

type updateStatus string

const (
	updIdle        updateStatus = "idle"
	updChecking    updateStatus = "checking"
	updUpToDate    updateStatus = "up_to_date"
	updAvailable   updateStatus = "available"
	updDownloading updateStatus = "downloading"
	updReady       updateStatus = "ready"
	updError       updateStatus = "error"
)

type updateState struct {
	status            updateStatus
	pending           *mygo.Update
	version           string
	notes             string
	releaseURL        string
	assetURL          string
	downloaded        int64
	total             int64
	errMsg            string
	checkedAt         time.Time
	popupShownVersion string
	// downloadPath is the Windows installer or archive waiting to be opened.
	downloadPath string

	// Optional hooks for unit tests.
	enabledFn  func() bool
	checkFn    func(ctx context.Context) (*mygo.Update, error)
	installFn  func(ctx context.Context, up *mygo.Update, progress func(downloaded, total int64)) error
	relaunchFn func()
}

func (s *Shell) appVersion() string {
	if v := mygo.App.Version(); v != "" && v != "0.0.0" {
		return v
	}
	return "0.1.0-dev"
}

func (s *Shell) updaterEnabled() bool {
	if s.upd.enabledFn != nil {
		return s.upd.enabledFn()
	}
	if mygo.Updater.Enabled() {
		return true
	}
	// GitHub Releases has a DMG for macOS and an installer for Windows.
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

// updatesInPlace reports whether an update replaces the app where it is, as
// against downloading an installer for the user to run.
func (s *Shell) updatesInPlace() bool {
	return runtime.GOOS != "windows" || s.upd.pending != nil || mygo.Updater.Enabled()
}

func (s *Shell) startAutoUpdateCheck() {
	if s.panel == nil || !s.updaterEnabled() {
		return
	}
	go func() {
		time.Sleep(4 * time.Second)
		if s.quitting {
			return
		}
		s.onMain(func() {
			if s.settings != nil && s.settings.get().EffectiveUpdateAlerts() {
				s.checkUpdates(false)
			}
		})
		// Re-check every 30 minutes while the app stays open on the desktop.
		tk := time.NewTicker(30 * time.Minute)
		defer tk.Stop()
		for range tk.C {
			if s.quitting {
				return
			}
			s.onMain(func() {
				if s.settings != nil && s.settings.get().EffectiveUpdateAlerts() {
					s.checkUpdates(false)
				}
			})
		}
	}()
}

type releaseCheckResult struct {
	mygoUp     *mygo.Update
	version    string
	notes      string
	releaseURL string
	assetURL   string
}

func (s *Shell) checkUpdates(manual bool) {
	if s.upd.status == updChecking || s.upd.status == updDownloading {
		return
	}
	if !s.updaterEnabled() {
		if manual {
			s.upd.status = updError
			s.upd.errMsg = s.tr("当前开发环境未启用原地更新。", "Updates activate in packaged builds.")
			s.upd.checkedAt = time.Now()
			s.invalidate()
		}
		return
	}
	s.upd.status = updChecking
	s.upd.errMsg = ""
	s.invalidate()

	curVer := s.appVersion()
	customCheck := s.upd.checkFn
	useMyGo := customCheck != nil || mygo.Updater.Enabled()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		var res *releaseCheckResult
		var err error
		if useMyGo {
			fn := customCheck
			if fn == nil {
				fn = mygo.Updater.Check
			}
			var up *mygo.Update
			up, err = fn(ctx)
			if err == nil && up != nil {
				res = &releaseCheckResult{
					mygoUp:  up,
					version: strings.TrimPrefix(strings.TrimSpace(up.Version), "v"),
					notes:   strings.TrimSpace(up.Notes),
				}
			}
		} else {
			res, err = checkGitHubLatestRelease(ctx, curVer)
		}

		s.onMain(func() {
			s.upd.checkedAt = time.Now()
			if err != nil {
				if errors.Is(err, mygo.ErrUpdatesDisabled) {
					s.upd.status = updIdle
					s.upd.errMsg = s.tr("当前构建未启用更新", "Updates disabled in this build")
				} else if manual {
					s.upd.status = updError
					s.upd.errMsg = err.Error()
				} else {
					s.upd.status = updIdle
				}
				s.invalidate()
				return
			}
			if res == nil || res.version == "" {
				s.upd.pending = nil
				s.upd.version = ""
				s.upd.notes = ""
				s.upd.releaseURL = ""
				s.upd.assetURL = ""
				s.upd.status = updUpToDate
				if manual {
					s.toast(s.tr("当前已是最新版本 v"+curVer, "Agent Lite is up to date (v"+curVer+")"))
				}
				s.invalidate()
				return
			}
			s.upd.pending = res.mygoUp
			s.upd.version = res.version
			s.upd.notes = res.notes
			s.upd.releaseURL = res.releaseURL
			s.upd.assetURL = res.assetURL
			s.upd.status = updAvailable
			s.toast(fmt.Sprintf(s.tr("发现新版本 v%s", "Update v%s available"), res.version))

			// Pop the dedicated upgrade card automatically when alerts are on
			// (or whenever the user manually triggered a check).
			alertsOn := s.settings == nil || s.settings.get().EffectiveUpdateAlerts()
			skipped := ""
			if s.settings != nil {
				skipped = strings.TrimPrefix(strings.TrimSpace(s.settings.get().SkippedUpdateVersion), "v")
			}
			shouldPop := manual || (alertsOn && skipped != res.version && s.upd.popupShownVersion != res.version)
			if shouldPop {
				s.upd.popupShownVersion = res.version
				s.openFragment("builtin:update", nil, "update")
				s.sendLinkedNotification(hitlNotice{
					ID:         "upd-" + res.version,
					Title:      fmt.Sprintf(s.tr("发现新版本 v%s", "Update v%s Available"), res.version),
					Body:       s.tr("点击在 Chat 模式打开升级卡片，一键原地更新", "Click to open Upgrade card in Chat mode"),
					Group:      "hitl-update",
					TargetCard: "builtin:update",
				})
			}
			s.invalidate()
		})
	}()
}

func checkGitHubLatestRelease(ctx context.Context, currentVersion string) (*releaseCheckResult, error) {
	res, err := checkGitHubLatestReleaseAPI(ctx, currentVersion)
	if err == nil {
		return res, nil
	}
	// Corporate shared-NAT IPs frequently hit GitHub's 60 req/hr unauthenticated
	// API rate limit (HTTP 403). Fall back to github.com /releases/latest 302
	// redirect which has no API rate limit!
	if fb, fbErr := checkGitHubLatestReleaseRedirect(ctx, currentVersion); fbErr == nil {
		return fb, nil
	}
	return nil, err
}

func checkGitHubLatestReleaseAPI(ctx context.Context, currentVersion string) (*releaseCheckResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, githubLatestReleaseAPI, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Agent-Lite/"+currentVersion)

	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("release check returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
		HTMLURL string `json:"html_url"`
		Assets  []struct {
			Name               string `json:"name"`
			BrowserDownloadURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&payload); err != nil {
		return nil, err
	}
	latest := strings.TrimPrefix(strings.TrimSpace(payload.TagName), "v")
	if latest == "" || !isNewerSemver(latest, currentVersion) {
		return nil, nil
	}
	names := make([]string, len(payload.Assets))
	for i, a := range payload.Assets {
		names[i] = a.Name
	}
	assetURL := ""
	if i := pickReleaseAsset(runtime.GOOS, runtime.GOARCH, names); i >= 0 {
		assetURL = payload.Assets[i].BrowserDownloadURL
	}
	return &releaseCheckResult{
		version:    latest,
		notes:      strings.TrimSpace(payload.Body),
		releaseURL: payload.HTMLURL,
		assetURL:   assetURL,
	}, nil
}

// pickReleaseAsset returns the index of the release file that installs the
// app on goos, or -1: a DMG on macOS, preferably goarch's; on Windows an
// installer, or else a windows zip, neither made for another architecture.
func pickReleaseAsset(goos, goarch string, names []string) int {
	best, bestScore := -1, 0
	for i, name := range names {
		low := strings.ToLower(name)
		arch := assetArch(low)
		score := 0
		switch {
		case goos == "darwin" && strings.HasSuffix(low, ".dmg"):
			score = 1
		case goos == "windows" && arch != "" && arch != goarch:
		case goos == "windows" && strings.HasSuffix(low, ".exe"):
			score = 3
		case goos == "windows" && strings.HasSuffix(low, ".zip") && strings.Contains(low, "windows"):
			score = 1
		}
		if score > 0 && arch == goarch {
			score++
		}
		if score > bestScore {
			best, bestScore = i, score
		}
	}
	return best
}

// assetArch is the GOARCH a release file's lower-case name says it is for,
// or "".
func assetArch(low string) string {
	switch {
	case strings.Contains(low, "arm64"), strings.Contains(low, "aarch64"):
		return "arm64"
	case strings.Contains(low, "amd64"), strings.Contains(low, "x86_64"), strings.Contains(low, "x64"):
		return "amd64"
	}
	return ""
}

func checkGitHubLatestReleaseRedirect(ctx context.Context, currentVersion string) (*releaseCheckResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, githubLatestReleaseWeb, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Agent-Lite/"+currentVersion)
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	loc := strings.TrimSpace(resp.Header.Get("Location"))
	if loc == "" {
		return nil, fmt.Errorf("redirect check returned HTTP %d without Location", resp.StatusCode)
	}
	idx := strings.LastIndex(loc, "/tag/")
	if idx < 0 {
		return nil, fmt.Errorf("unexpected release redirect %q", loc)
	}
	tag := strings.TrimSpace(loc[idx+len("/tag/"):])
	latest := strings.TrimPrefix(tag, "v")
	if latest == "" || !isNewerSemver(latest, currentVersion) {
		return nil, nil
	}
	res := &releaseCheckResult{version: latest, releaseURL: loc}
	// The redirect lists no files. The DMG's name is known; elsewhere the
	// update opens the release's page.
	if runtime.GOOS == "darwin" {
		res.assetURL = fmt.Sprintf("%s/%s/agent-lite-%s-%s.dmg", githubDownloadBase, tag, latest, runtime.GOARCH)
	}
	return res, nil
}

// isNewerSemver compares major.minor.patch tuples (ignoring leading "v" and
// pre-release suffixes like "-dev", where a clean release beats a "-dev" suffix
// of the same number).
func isNewerSemver(latest, current string) bool {
	lm, ln, lp, lPre := parseSemver(latest)
	cm, cn, cp, cPre := parseSemver(current)
	if lm != cm {
		return lm > cm
	}
	if ln != cn {
		return ln > cn
	}
	if lp != cp {
		return lp > cp
	}
	return lPre == "" && cPre != ""
}

func parseSemver(raw string) (maj, min, pat int, pre string) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if base, rest, ok := strings.Cut(s, "-"); ok {
		s = base
		pre = rest
	}
	parts := strings.Split(s, ".")
	if len(parts) >= 1 {
		maj, _ = strconv.Atoi(parts[0])
	}
	if len(parts) >= 2 {
		min, _ = strconv.Atoi(parts[1])
	}
	if len(parts) >= 3 {
		pat, _ = strconv.Atoi(parts[2])
	}
	return maj, min, pat, pre
}

func (s *Shell) installUpdate() {
	if s.upd.status == updDownloading {
		return
	}
	if s.upd.pending == nil && s.upd.assetURL == "" {
		if s.upd.releaseURL != "" {
			_ = openExternalURL(s.upd.releaseURL)
		}
		return
	}
	up := s.upd.pending
	assetURL := s.upd.assetURL
	ver := s.upd.version
	s.upd.status = updDownloading
	s.upd.downloaded = 0
	s.upd.total = 0
	s.upd.errMsg = ""
	s.upd.downloadPath = ""
	s.invalidate()

	installFn := s.upd.installFn
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		prog := func(downloaded, total int64) {
			s.onMain(func() {
				s.upd.downloaded = downloaded
				s.upd.total = total
				s.invalidate()
			})
		}
		var err error
		downloaded := ""
		switch {
		case installFn != nil:
			err = installFn(ctx, up, prog)
		case up != nil:
			err = up.Install(ctx, prog)
		case runtime.GOOS == "windows":
			downloaded, err = downloadUpdatePackage(ctx, assetURL, updateDownloadDir(), prog)
		default:
			err = installInPlaceFromDMG(ctx, assetURL, prog)
		}
		s.onMain(func() {
			if err != nil {
				s.upd.status = updError
				s.upd.errMsg = err.Error()
				s.invalidate()
				return
			}
			s.upd.status = updReady
			s.upd.downloadPath = downloaded
			if downloaded != "" {
				s.toast(fmt.Sprintf(s.tr("v%s 已下载：%s", "v%s downloaded: %s"), ver, downloaded))
			} else {
				s.toast(fmt.Sprintf(s.tr("v%s 已原地安装完成，重启即可切换", "v%s installed in-place — restart to finish"), ver))
			}
			s.invalidate()
		})
	}()
}

// downloadFile saves what link gives at dst.
func downloadFile(ctx context.Context, link, dst string, progress func(downloaded, total int64)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 4 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: HTTP %d", resp.StatusCode)
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	total := resp.ContentLength
	var got int64
	buf := make([]byte, 32*1024)
	lastTick := time.Now()
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := out.Write(buf[:n]); werr != nil {
				out.Close()
				return werr
			}
			got += int64(n)
			if progress != nil && (time.Since(lastTick) >= 120*time.Millisecond || rerr == io.EOF) {
				progress(got, total)
				lastTick = time.Now()
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			out.Close()
			return rerr
		}
	}
	return out.Close()
}

// updateDownloadDir is where a Windows update is saved: the user may have to
// find it again.
func updateDownloadDir() string {
	if home, err := os.UserHomeDir(); err == nil {
		dir := filepath.Join(home, "Downloads")
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return dir
		}
	}
	return os.TempDir()
}

// downloadUpdatePackage saves the release file at link in dir and returns
// its path. A partial download never has the file's name.
func downloadUpdatePackage(ctx context.Context, link, dir string, progress func(downloaded, total int64)) (string, error) {
	u, err := url.Parse(link)
	if err != nil {
		return "", err
	}
	name := path.Base(u.Path)
	if ext := strings.ToLower(path.Ext(name)); (ext != ".exe" && ext != ".zip") || strings.ContainsAny(name, `\/:*?"<>|`) {
		return "", fmt.Errorf("unexpected update file %q", name)
	}
	dst := filepath.Join(dir, name)
	part := dst + ".part"
	defer os.Remove(part)
	if err := downloadFile(ctx, link, part, progress); err != nil {
		return "", err
	}
	if err := os.Rename(part, dst); err != nil {
		return "", err
	}
	return dst, nil
}

// installInPlaceFromDMG downloads the release DMG, mounts it read-only, and
// applies an in-place `ditto` update over the running .app bundle (never
// deleting the bundle directory so macOS TCC permissions stay intact).
func installInPlaceFromDMG(ctx context.Context, dmgURL string, progress func(downloaded, total int64)) error {
	if runtime.GOOS != "darwin" {
		return errors.New("in-place DMG upgrade is supported on macOS only")
	}
	targetBundle, err := runningAppBundlePath()
	if err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp("", "agentlite-update-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	dmgPath := filepath.Join(tmpDir, "update.dmg")
	if err := downloadFile(ctx, dmgURL, dmgPath, progress); err != nil {
		return err
	}

	mountDir := filepath.Join(tmpDir, "mnt")
	if err := os.MkdirAll(mountDir, 0o700); err != nil {
		return err
	}
	if outBytes, err := exec.CommandContext(ctx, "hdiutil", "attach", "-nobrowse", "-readonly", "-mountpoint", mountDir, dmgPath).CombinedOutput(); err != nil {
		return fmt.Errorf("mount dmg failed: %w (%s)", err, strings.TrimSpace(string(outBytes)))
	}
	defer func() {
		_ = exec.Command("hdiutil", "detach", mountDir, "-quiet").Run()
	}()

	srcBundle := filepath.Join(mountDir, "Agent Lite.app")
	if _, err := os.Stat(srcBundle); err != nil {
		// Fall back to first .app inside mounted volume.
		entries, _ := os.ReadDir(mountDir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".app") {
				srcBundle = filepath.Join(mountDir, e.Name())
				break
			}
		}
	}
	if _, err := os.Stat(srcBundle); err != nil {
		return errors.New("Agent Lite.app not found inside DMG")
	}
	if outBytes, err := exec.CommandContext(ctx, "ditto", srcBundle, targetBundle).CombinedOutput(); err != nil {
		return fmt.Errorf("in-place ditto update failed: %w (%s)", err, strings.TrimSpace(string(outBytes)))
	}
	return nil
}

func runningAppBundlePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	// Expect .../Agent Lite.app/Contents/MacOS/<binary>
	cur := exe
	for i := 0; i < 6; i++ {
		if strings.HasSuffix(cur, ".app") {
			return cur, nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	if _, err := os.Stat("/Applications/Agent Lite.app"); err == nil {
		return "/Applications/Agent Lite.app", nil
	}
	return "", errors.New("unable to locate installed Agent Lite.app bundle for in-place update")
}

func (s *Shell) relaunchForUpdate() {
	if s.upd.relaunchFn != nil {
		s.upd.relaunchFn()
		return
	}
	if file := s.upd.downloadPath; file != "" {
		s.openDownloadedUpdate(file)
		return
	}
	mygo.App.Relaunch()
}

// openDownloadedUpdate runs a downloaded installer and quits, so that it can
// replace the app's files. An archive is the user's to unpack.
func (s *Shell) openDownloadedUpdate(file string) {
	installer := strings.EqualFold(filepath.Ext(file), ".exe")
	open := revealInFileManager
	if installer {
		open = openLocalPath // through Explorer, which asks for elevation if needed
	}
	if err := open(file); err != nil {
		s.upd.status = updError
		s.upd.errMsg = err.Error()
		s.invalidate()
		return
	}
	if installer {
		mygo.App.Quit()
	}
}

// updateReadyAction names what relaunchForUpdate does.
func (s *Shell) updateReadyAction() string {
	switch strings.ToLower(filepath.Ext(s.upd.downloadPath)) {
	case "":
		return s.tr("重启以完成更新", "Restart to Update")
	case ".exe":
		return s.tr("退出并安装", "Quit and Install")
	default:
		return s.tr("查看更新包", "Show Download")
	}
}

func (s *Shell) updateSummaryText() string {
	switch s.upd.status {
	case updChecking:
		return s.tr("正在检查新版本…", "Checking for updates…")
	case updUpToDate:
		return s.tr("已是最新版本 · v", "Up to date · v") + s.appVersion()
	case updAvailable:
		return fmt.Sprintf(s.tr("发现新版本 v%s（当前 v%s）", "v%s is ready to download (current v%s)"), s.upd.version, s.appVersion())
	case updDownloading:
		if s.upd.total > 0 {
			pct := int(s.upd.downloaded * 100 / s.upd.total)
			return fmt.Sprintf(s.tr("正在下载 v%s… %d%%", "Downloading v%s… %d%%"), s.upd.version, pct)
		}
		return fmt.Sprintf(s.tr("正在下载 v%s…", "Downloading v%s…"), s.upd.version)
	case updReady:
		if s.upd.downloadPath != "" {
			return fmt.Sprintf(s.tr("v%s 已下载 · ", "v%s downloaded · "), s.upd.version) + s.updateReadyAction()
		}
		return fmt.Sprintf(s.tr("v%s 已原地安装完成 · 重启即可切换", "v%s installed in-place · restart to switch"), s.upd.version)
	case updError:
		if s.upd.errMsg != "" {
			return s.upd.errMsg
		}
		return s.tr("检查更新失败", "Update check failed")
	default:
		if s.updaterEnabled() && !s.updatesInPlace() {
			return s.tr("当前 v", "Current v") + s.appVersion()
		}
		if s.updaterEnabled() {
			return s.tr("当前 v", "Current v") + s.appVersion() + s.tr(" · 支持原地升级（保留系统授权）", " · in-place updates ready")
		}
		return "Current v" + s.appVersion() + " · dev build"
	}
}

// ---------- Native Version Upgrade Popup Card (builtin:update) ----------

func formatReleaseNotesLines(notes string) []string {
	raw := strings.TrimSpace(notes)
	if raw == "" {
		return nil
	}
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		l := strings.TrimSpace(line)
		if l == "" || strings.HasPrefix(l, "## What's New") {
			continue
		}
		l = strings.TrimLeft(l, "#")
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		out = append(out, l)
		if len(out) >= 14 {
			break
		}
	}
	return out
}

func (f *fragment) updateCardView() {
	s := f.s
	st := s.settings.get()
	seed := theme.Seed(theme.SeedIris)
	curVer := s.appVersion()
	newVer := s.upd.version

	ui.Column().Key("upd-card").Style(style.Grow(1), style.MinHeight(0), style.Gap(12), style.Padding(4, 2, 6, 2)).Children(func() {
		// 1. Hero version banner
		ui.Column().Key("upd-hero").Style(
			style.Padding(16, 16), style.Radius(20),
			style.Background(seed.Container.Alpha(0.55)),
			style.BorderWidth(1), style.BorderColor(seed.Primary.Alpha(0.22)),
			style.Gap(8),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Width(28), style.Height(28), style.Radius(10), style.Background(seed.Primary), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						ui.Icon(lucide.Sparkles()).Style(style.FontSize(15), style.TextColor(seed.OnPrimary), style.Margin(style.AutoMargin))
					})
					kicker := s.tr("版本更新", "APP UPDATE")
					if s.upd.status == updAvailable {
						kicker = s.tr("发现新版本", "NEW VERSION")
					} else if s.upd.status == updReady {
						kicker = s.tr("升级已就绪", "READY TO RESTART")
					}
					ui.Text(kicker).Style(style.Font(mono), style.FontSize(10.5), style.FontWeight(600), style.LetterSpacing(0.8), style.TextColor(seed.Primary))
				})
				verBadge := "v" + curVer
				if newVer != "" {
					verBadge = fmt.Sprintf("v%s → v%s", curVer, newVer)
				}
				statusPill(verBadge, theme.Paper, seed.Primary)
			})

			headline := s.tr("保持最新体验，原生原地升级", "Stay up to date with in-place updates")
			note := s.tr("原地更新会保留已授予的 macOS 系统权限与本机数据。", "In-place updates preserve your macOS permissions and local data.")
			if !s.updatesInPlace() {
				headline = s.tr("保持最新体验", "Stay up to date")
				note = s.tr("更新会保留本机数据。", "Updates keep your local data.")
			}
			switch s.upd.status {
			case updAvailable:
				headline = fmt.Sprintf(s.tr("Agent Lite v%s 已发布", "Agent Lite v%s is available"), newVer)
			case updDownloading:
				headline = fmt.Sprintf(s.tr("正在升级到 v%s…", "Updating to v%s…"), newVer)
			case updReady:
				headline = fmt.Sprintf(s.tr("v%s 已就绪，重启即完成", "v%s is installed — restart to finish"), newVer)
				if s.upd.downloadPath != "" {
					headline = fmt.Sprintf(s.tr("v%s 已下载", "v%s is downloaded"), newVer)
				}
			case updUpToDate:
				headline = fmt.Sprintf(s.tr("当前已是最新版本 v%s", "You are on the latest v%s"), curVer)
			case updError:
				headline = s.tr("更新遇到一点小问题", "Update couldn't complete")
			}
			ui.Text(headline).Style(style.Font(theme.Display), style.FontSize(17.5), style.FontWeight(600), style.LetterSpacing(-0.3), style.TextColor(theme.Ink))
			ui.Text(note).
				Style(style.FontSize(11.5), style.LineHeight(1.4), style.TextColor(theme.Ink2))
		})

		// 2. Progress bar (while downloading) OR Release Notes / Status body
		if s.upd.status == updDownloading {
			pct := 0
			if s.upd.total > 0 {
				pct = int(s.upd.downloaded * 100 / s.upd.total)
				if pct > 100 {
					pct = 100
				}
			}
			ui.Column().Key("upd-prog").Style(style.Padding(12, 14), style.Radius(14), style.Background(theme.Paper2), style.Gap(8)).Children(func() {
				ui.Row().Style(style.Justify(style.SpaceBetween), style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("正在下载并应用更新包", "Downloading and applying update")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Textf("%d%%", pct).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(seed.Primary))
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(8), style.Radius(999), style.Background(theme.Line), style.Overflow(style.Clip)).Children(func() {
					fillW := float32(max(8, pct*3))
					ui.Box().Style(style.Width(fillW), style.Height(8), style.Radius(999), style.Background(seed.Primary))
				})
			})
		}

		if s.upd.status == updError && s.upd.errMsg != "" {
			ui.Box().Key("upd-err").Style(style.Padding(10, 12), style.Radius(12), style.Background(theme.ErrBg), style.BorderWidth(1), style.BorderColor(theme.ErrFg.Alpha(0.25))).Children(func() {
				ui.Text(s.upd.errMsg).Style(style.FontSize(11.5), style.LineHeight(1.4), style.TextColor(theme.ErrFg))
			})
		}

		// Release notes card body
		lines := formatReleaseNotesLines(s.upd.notes)
		ui.ScrollView().Key("upd-notes-scroll").Style(style.Grow(1), style.MinHeight(80), style.Radius(14), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
			ui.Column().Style(style.Padding(10, 12), style.Gap(5)).Children(func() {
				ui.Text(s.tr("更新内容", "WHAT'S NEW")).Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.LetterSpacing(0.8), style.TextColor(theme.Ink3))
				if len(lines) == 0 {
					ui.Text(s.tr("包含稳定性优化、性能提升与新功能改进。", "Includes stability improvements, refinements, and new features.")).
						Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink2))
				} else {
					for i, l := range lines {
						isBullet := strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "* ")
						if isBullet {
							ui.Text("• "+strings.TrimSpace(l[2:])).Style(style.FontSize(11.8), style.LineHeight(1.45), style.TextColor(theme.Ink2)).Key(fmt.Sprintf("un-%d", i))
						} else {
							ui.Text(l).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.Margin(4, 0, 0, 0)).Key(fmt.Sprintf("un-%d", i))
						}
					}
				}
			})
		})

		// 3. Action buttons
		ui.Column().Key("upd-actions").Style(style.Gap(8)).Children(func() {
			switch s.upd.status {
			case updAvailable:
				install := s.tr("立即原地升级 v%s", "Install v%s In-Place")
				if !s.updatesInPlace() {
					install = s.tr("下载 v%s", "Download v%s")
				}
				btnEl(fmt.Sprintf(install, newVer), btnPrimary, true).Key("upd-card-install").
					Style(style.Width(style.Fill)).OnClick(func() {
					s.installUpdate()
				})
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					mini("upd-later", s.tr("稍后再说", "Later")).OnClick(func() {
						s.closeFragment(f, "user")
					})
					mini("upd-skip", s.tr("跳过此版本", "Skip v"+newVer)).OnClick(func() {
						s.settings.update(func(x *Settings) { x.SkippedUpdateVersion = newVer })
						s.toast(fmt.Sprintf(s.tr("已跳过 v%s 提醒", "Skipped v%s alert"), newVer))
						s.closeFragment(f, "user")
					})
					if s.upd.releaseURL != "" {
						mini("upd-web", s.tr("发行页 ↗", "Notes ↗")).OnClick(func() {
							_ = openExternalURL(s.upd.releaseURL)
						})
					}
				})
			case updReady:
				btnEl(s.updateReadyAction()+" →", btnPrimary, true).Key("upd-card-relaunch").
					Style(style.Width(style.Fill)).OnClick(func() {
					s.relaunchForUpdate()
				})
			case updDownloading, updChecking:
				fine(s.updateSummaryText())
			default:
				ui.Row().Style(style.Gap(8)).Children(func() {
					btnEl(s.tr("立即检查更新", "Check for Updates"), btnPrimary, true).Key("upd-card-check").
						Style(style.Grow(1)).OnClick(func() {
						s.checkUpdates(true)
					})
					if s.upd.releaseURL != "" {
						btnEl(s.tr("下载页 ↗", "Release ↗"), btnGhost, true).Key("upd-card-web").OnClick(func() {
							_ = openExternalURL(s.upd.releaseURL)
						})
					}
				})
			}

			// Compact inline setting row for Update Alerts right inside the card.
			ui.Row().Key("upd-alert-row").Style(
				style.Padding(8, 10), style.Radius(12), style.Background(theme.Paper2),
				style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(8),
			).Children(func() {
				ui.Text(s.tr("有新版本时自动弹出提醒", "Auto-alert on new versions")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
				sw("upd-alert-sw", s.tr("新版本提醒", "Update alerts"), st.EffectiveUpdateAlerts(), func(on bool) {
					s.settings.update(func(x *Settings) {
						v := on
						x.UpdateAlerts = &v
					})
					s.invalidate()
				})
			})
		})
	})
}

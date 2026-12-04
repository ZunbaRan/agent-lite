package shell

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/egoist/mygo"
)

// In-place app updater powered by mygo.Updater (signed Ed25519 manifests +
// binary delta updates + mygo.App.Relaunch). In development builds (running
// outside a signed .app bundle configured with updates in mygo.json), Enabled()
// is false and Settings reports a clear dev-build status instead of failing.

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
	status     updateStatus
	pending    *mygo.Update
	version    string
	notes      string
	downloaded int64
	total      int64
	errMsg     string
	checkedAt  time.Time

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
	return mygo.Updater.Enabled()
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
			s.checkUpdates(false)
		})
	}()
}

func (s *Shell) checkUpdates(manual bool) {
	if s.upd.status == updChecking || s.upd.status == updDownloading {
		return
	}
	if !s.updaterEnabled() {
		if manual {
			s.upd.status = updError
			s.upd.errMsg = "In-place updates activate in packaged signed .app builds (configure updates in mygo.json)"
			s.upd.checkedAt = time.Now()
			s.invalidate()
		}
		return
	}
	s.upd.status = updChecking
	s.upd.errMsg = ""
	s.invalidate()

	checkFn := s.upd.checkFn
	if checkFn == nil {
		checkFn = mygo.Updater.Check
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		up, err := checkFn(ctx)
		s.onMain(func() {
			s.upd.checkedAt = time.Now()
			if err != nil {
				if errors.Is(err, mygo.ErrUpdatesDisabled) {
					s.upd.status = updIdle
					s.upd.errMsg = "Updates disabled in this build"
				} else if manual {
					s.upd.status = updError
					s.upd.errMsg = err.Error()
				} else {
					s.upd.status = updIdle
				}
				s.invalidate()
				return
			}
			if up == nil {
				s.upd.pending = nil
				s.upd.version = ""
				s.upd.notes = ""
				s.upd.status = updUpToDate
				if manual {
					s.toast("Agent Lite is up to date")
				}
				s.invalidate()
				return
			}
			s.upd.pending = up
			s.upd.version = up.Version
			s.upd.notes = up.Notes
			s.upd.status = updAvailable
			s.toast(fmt.Sprintf("Update v%s available", up.Version))
			s.invalidate()
		})
	}()
}

func (s *Shell) installUpdate() {
	if s.upd.pending == nil || s.upd.status == updDownloading {
		return
	}
	up := s.upd.pending
	s.upd.status = updDownloading
	s.upd.downloaded = 0
	s.upd.total = 0
	s.upd.errMsg = ""
	s.invalidate()

	installFn := s.upd.installFn
	if installFn == nil {
		installFn = func(ctx context.Context, u *mygo.Update, progress func(downloaded, total int64)) error {
			return u.Install(ctx, progress)
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		err := installFn(ctx, up, func(downloaded, total int64) {
			s.onMain(func() {
				s.upd.downloaded = downloaded
				s.upd.total = total
				s.invalidate()
			})
		})
		s.onMain(func() {
			if err != nil {
				s.upd.status = updError
				s.upd.errMsg = err.Error()
				s.invalidate()
				return
			}
			s.upd.status = updReady
			s.toast(fmt.Sprintf("v%s installed — restart to finish", up.Version))
			s.invalidate()
		})
	}()
}

func (s *Shell) relaunchForUpdate() {
	if s.upd.relaunchFn != nil {
		s.upd.relaunchFn()
		return
	}
	mygo.App.Relaunch()
}

func (s *Shell) updateSummaryText() string {
	switch s.upd.status {
	case updChecking:
		return "Checking for updates…"
	case updUpToDate:
		return "Up to date · v" + s.appVersion()
	case updAvailable:
		return fmt.Sprintf("v%s is ready to download (current v%s)", s.upd.version, s.appVersion())
	case updDownloading:
		if s.upd.total > 0 {
			pct := int(s.upd.downloaded * 100 / s.upd.total)
			return fmt.Sprintf("Downloading v%s… %d%%", s.upd.version, pct)
		}
		return fmt.Sprintf("Downloading v%s…", s.upd.version)
	case updReady:
		return fmt.Sprintf("v%s installed in-place · restart to switch", s.upd.version)
	case updError:
		if s.upd.errMsg != "" {
			return s.upd.errMsg
		}
		return "Update check failed"
	default:
		if s.updaterEnabled() {
			return "Current v" + s.appVersion() + " · signed in-place updates ready"
		}
		return "Current v" + s.appVersion() + " · dev build (pack signed .app to enable)"
	}
}

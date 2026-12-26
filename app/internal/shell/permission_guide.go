package shell

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
)

// macOS permission guide (github.com/egoist/mygo/plugins/permissionflow).
//
// permissionflow.Check only reads the status, and is safe on the main
// thread. Guide (like Request and Wait) waits for the user, so it must never
// run there: LaunchPermissionGuide always runs it on a goroutine of its own
// and returns at once.
//
// These helpers cover the two permissions the desktop tools need:
// Accessibility (reading and driving other apps' windows) and Screen
// Recording (capturing them). macOS reports a new Screen Recording grant
// only after the app starts again, so its guide may end still Denied.

const (
	// MacPermissionAccessibility and MacPermissionScreenRecording are the
	// permissions these helpers take.
	MacPermissionAccessibility   = permissionflow.Accessibility
	MacPermissionScreenRecording = permissionflow.ScreenRecording

	// permissionGuideTimeout ends a guide the user walked away from, so its
	// goroutine and its panel under System Settings do not stay forever.
	permissionGuideTimeout = 10 * time.Minute
)

// permissionflow's functions, replaced in tests: Guide needs a running app
// and System Settings.
var (
	permFlowCheck = permissionflow.Check
	permFlowGuide = permissionflow.Guide
)

// permGuides are the guides that show, one per permission at most.
var permGuides struct {
	mu     sync.Mutex
	active map[permissionflow.Permission]bool
}

func guidedMacPermission(perm permissionflow.Permission) error {
	switch perm {
	case MacPermissionAccessibility, MacPermissionScreenRecording:
		return nil
	}
	return fmt.Errorf("permission guide: unsupported permission %q (want %q or %q)", perm, MacPermissionAccessibility, MacPermissionScreenRecording)
}

// CheckMacPermission reports whether the app has perm (Accessibility or
// Screen Recording), without asking the user and without blocking: it is
// safe on the main thread. The error is errors.ErrUnsupported where the
// system keeps no such permission, as off macOS.
func CheckMacPermission(perm permissionflow.Permission) (permissionflow.Status, error) {
	if err := guidedMacPermission(perm); err != nil {
		return permissionflow.Unknown, err
	}
	return permFlowCheck(perm)
}

// LaunchPermissionGuide opens System Settings at perm's page with the panel
// to drag the app from, on a background goroutine, and returns at once: it
// is safe on the main thread, which the guide itself would block. It
// returns an error for a permission it does not take, and nil without
// starting a second guide while one for perm already shows.
func LaunchPermissionGuide(perm permissionflow.Permission) error {
	return launchPermissionGuide(perm, nil)
}

// launchPermissionGuide is LaunchPermissionGuide with done, which gets the
// status the guide ended with, on the guide's goroutine. An app that already
// has perm is told so without a guide.
func launchPermissionGuide(perm permissionflow.Permission, done func(permissionflow.Status, error)) error {
	if err := guidedMacPermission(perm); err != nil {
		return err
	}
	permGuides.mu.Lock()
	if permGuides.active[perm] {
		permGuides.mu.Unlock()
		return nil
	}
	if permGuides.active == nil {
		permGuides.active = map[permissionflow.Permission]bool{}
	}
	permGuides.active[perm] = true
	permGuides.mu.Unlock()

	go func() {
		st, err := permFlowCheck(perm)
		if err == nil && st != permissionflow.Granted {
			ctx, cancel := context.WithTimeout(context.Background(), permissionGuideTimeout)
			st, err = permFlowGuide(ctx, perm, permissionflow.GuideOptions{})
			cancel()
		}
		permGuides.mu.Lock()
		delete(permGuides.active, perm)
		permGuides.mu.Unlock()
		if done != nil {
			done(st, err)
		}
	}()
	return nil
}

// GuideMacPermission is LaunchPermissionGuide for the shell's own cards: once
// the guide ends, the cached permission status is read again on the main
// thread, so the onboarding card and Settings show what the user just gave.
func (s *Shell) GuideMacPermission(perm permissionflow.Permission) error {
	return launchPermissionGuide(perm, func(permissionflow.Status, error) {
		s.onMainNoInv(s.refreshPermissionsNow)
	})
}

//go:build darwin

package macos

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestForbiddenTargetsAreRefusedByEveryOperation(t *testing.T) {
	for _, app := range []string{"1Password", "com.apple.keychainaccess", "System Settings", "SecurityAgent"} {
		if _, err := InspectAppAX(app, 4); !errors.Is(err, ErrForbiddenTarget) {
			t.Errorf("InspectAppAX(%q): %v", app, err)
		}
		if _, err := InspectDiff(app, 4, "", true); !errors.Is(err, ErrForbiddenTarget) {
			t.Errorf("InspectDiff(%q): %v", app, err)
		}
		if _, _, _, err := CaptureAppWindow1280(app); !errors.Is(err, ErrForbiddenTarget) {
			t.Errorf("CaptureAppWindow1280(%q): %v", app, err)
		}
		out, err := PerformBackgroundAction(app, BackgroundAction{Kind: "type_text", Text: "x"})
		if !errors.Is(err, ErrForbiddenTarget) || out.Delivery != DeliveryFailed {
			t.Errorf("PerformBackgroundAction(%q): %+v %v", app, out, err)
		}
	}
}

func TestProcessPathIdentifiesARawPID(t *testing.T) {
	if p := processPath(os.Getpid()); !strings.HasPrefix(p, "/") {
		t.Fatalf("processPath(self) = %q", p)
	}
}

func TestCaptureSymbolsLoad(t *testing.T) {
	if !loadCaptureCG() {
		t.Fatal("CoreGraphics capture symbols missing; every capture would use screencapture")
	}
	if _, ok := captureWindowPixels(0); ok {
		t.Fatal("window 0 captured")
	}
}

// The cache works on any CF object, so CFStrings stand in for AX elements.
func TestCommitAXCacheReusesRefsAndScopesThem(t *testing.T) {
	if !axReady() {
		t.Skip("no AX symbols")
	}
	loadComputerUseSys()
	mk := func(title string) axNode {
		h := newCFString(title)
		return axNode{meta: AXElementRef{Role: "AXButton", Title: title}, handle: h, hash: cfHash(h)}
	}
	pid := os.Getpid()
	key := axCacheKey{pid: pid, windowID: 1, maxDepth: 4}
	t.Cleanup(func() {
		cuCacheMu.Lock()
		defer cuCacheMu.Unlock()
		for k, c := range axCaches {
			c.release()
			delete(axCaches, k)
		}
		delete(axNextRef, pid)
	})

	id1, first, base, _ := commitAXCache(key, 0, []axNode{mk("Save"), mk("Cancel")})
	if len(base) != 0 || first[0].Ref != "e1" || first[1].Ref != "e2" {
		t.Fatalf("first commit %+v base %+v", first, base)
	}
	_, second, base, baseID := commitAXCache(key, 0, []axNode{mk("Cancel"), mk("New")})
	if baseID != id1 || len(base) != 2 || second[0].Ref != "e2" || second[1].Ref != "e3" {
		t.Fatalf("second commit %+v base %s %+v", second, baseID, base)
	}

	// Another depth of the same window shares refs but not the diff base.
	deeper := key
	deeper.maxDepth = 8
	_, third, _, baseID := commitAXCache(deeper, 0, []axNode{mk("New")})
	if baseID != "" || third[0].Ref != "e3" {
		t.Fatalf("other depth %+v base %q", third, baseID)
	}
	// Another window never reuses a ref, even for a look-alike.
	other := key
	other.windowID = 2
	_, fourth, _, _ := commitAXCache(other, 0, []axNode{mk("Cancel")})
	if fourth[0].Ref != "e4" {
		t.Fatalf("other window %+v", fourth)
	}

	if _, _, ok := lookupCachedRef(pid, "e1"); ok {
		t.Error("e1 left the tree and must be stale")
	}
	n, _, ok := lookupCachedRef(pid, "e2")
	if !ok || n.meta.Title != "Cancel" {
		t.Fatalf("lookup e2: %v %+v", ok, n.meta)
	}
	cfRelease(n.handle)
}

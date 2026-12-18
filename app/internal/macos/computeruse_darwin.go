//go:build darwin

package macos

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"

	"github.com/ebitengine/purego"
)

const (
	cgEventSourceStatePrivate int32 = -1

	cgEventLeftMouseDown  uint32 = 1
	cgEventLeftMouseUp    uint32 = 2
	cgEventRightMouseDown uint32 = 3
	cgEventRightMouseUp   uint32 = 4

	cgMouseButtonLeft  uint32 = 0
	cgMouseButtonRight uint32 = 1

	cgMouseEventClickState uint32 = 1 // kCGMouseEventClickState
	cgScrollUnitPixel      uint32 = 0 // kCGScrollEventUnitPixel
)

var (
	cuCGOnce sync.Once

	cgEventPostToPid                func(pid int32, event uintptr)
	cgEventSourceCreate             func(stateID int32) uintptr
	cgEventCreateMouseEvent         func(source uintptr, mouseType uint32, mouseCursorPosition cgPoint, mouseButton uint32) uintptr
	cgEventSetIntegerValueField     func(event uintptr, field uint32, value int64)
	cgEventSetFlags                 func(event uintptr, flags uint64)
	cgEventSetLocation              func(event uintptr, location cgPoint)
	cgEventCreateKeyboardEvent      func(source uintptr, virtualKey uint16, keyDown bool) uintptr
	cgEventKeyboardSetUnicodeString func(event uintptr, stringLength uintptr, unicodeString *uint16)
	cgEventCreateScrollWheelEvent2  func(source uintptr, units uint32, wheelCount uint32, wheel1 int32, wheel2 int32, wheel3 int32) uintptr
)

func loadComputerUseCG() {
	load()
	cuCGOnce.Do(func() {
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_GLOBAL)
		if err != nil {
			return
		}
		if sym, err := purego.Dlsym(cg, "CGEventPostToPid"); err == nil && sym != 0 {
			purego.RegisterFunc(&cgEventPostToPid, sym)
		}
		regOpt(&cgEventSourceCreate, cg, "CGEventSourceCreate")
		regOpt(&cgEventCreateMouseEvent, cg, "CGEventCreateMouseEvent")
		regOpt(&cgEventSetIntegerValueField, cg, "CGEventSetIntegerValueField")
		regOpt(&cgEventSetFlags, cg, "CGEventSetFlags")
		regOpt(&cgEventSetLocation, cg, "CGEventSetLocation")
		regOpt(&cgEventCreateKeyboardEvent, cg, "CGEventCreateKeyboardEvent")
		regOpt(&cgEventKeyboardSetUnicodeString, cg, "CGEventKeyboardSetUnicodeString")
		regOpt(&cgEventCreateScrollWheelEvent2, cg, "CGEventCreateScrollWheelEvent2")
	})
}

type cuCachedElem struct {
	meta  AXElementRef
	axRef uintptr
	path  []int
}

type cuPIDCache struct {
	winID                  int
	winTitle               string
	winX, winY, winW, winH float64
	shotW, shotH           int
	rootElem               uintptr
	refs                   map[string]cuCachedElem
}

func (c *cuPIDCache) releaseCF() {
	if c == nil {
		return
	}
	for k, e := range c.refs {
		if e.axRef != 0 {
			cfRelease(e.axRef)
			e.axRef = 0
			c.refs[k] = e
		}
	}
	if c.rootElem != 0 {
		cfRelease(c.rootElem)
		c.rootElem = 0
	}
}

var (
	cuCacheMu   sync.Mutex
	cuPIDCaches = map[int]*cuPIDCache{}
)

func storePIDAXCache(pid int, next *cuPIDCache) {
	cuCacheMu.Lock()
	defer cuCacheMu.Unlock()

	if prev, ok := cuPIDCaches[pid]; ok {
		if next.shotW == 0 && prev.shotW > 0 {
			next.shotW = prev.shotW
			next.shotH = prev.shotH
		}
		prev.releaseCF()
		delete(cuPIDCaches, pid)
	}
	if len(cuPIDCaches) >= 16 {
		for evictPID, old := range cuPIDCaches {
			old.releaseCF()
			delete(cuPIDCaches, evictPID)
			break
		}
	}
	cuPIDCaches[pid] = next
}

func updatePIDWindowShotCache(pid, winID int, winX, winY, winW, winH float64, shotW, shotH int) {
	cuCacheMu.Lock()
	defer cuCacheMu.Unlock()

	c, ok := cuPIDCaches[pid]
	if !ok {
		c = &cuPIDCache{}
		cuPIDCaches[pid] = c
	}
	c.winID = winID
	c.winX, c.winY, c.winW, c.winH = winX, winY, winW, winH
	c.shotW, c.shotH = shotW, shotH
}

func lookupCachedRef(pid int, ref string) (cuCachedElem, uintptr, bool) {
	cuCacheMu.Lock()
	defer cuCacheMu.Unlock()

	c, ok := cuPIDCaches[pid]
	if !ok || c == nil || c.refs == nil {
		return cuCachedElem{}, 0, false
	}
	entry, ok := c.refs[ref]
	if !ok {
		return cuCachedElem{}, 0, false
	}
	if entry.axRef != 0 && cfRetain != nil {
		entry.axRef = cfRetain(entry.axRef)
	}
	root := c.rootElem
	if root != 0 && cfRetain != nil {
		root = cfRetain(root)
	}
	return entry, root, true
}

func lookupCachedWindowShot(pid int) (winX, winY, winW, winH float64, shotW, shotH int, ok bool) {
	cuCacheMu.Lock()
	defer cuCacheMu.Unlock()

	c, exists := cuPIDCaches[pid]
	if !exists || c == nil {
		return 0, 0, 0, 0, 0, 0, false
	}
	return c.winX, c.winY, c.winW, c.winH, c.shotW, c.shotH, true
}

// ResolveTargetAppPID resolves an application name ("Safari"), bundle ID
// ("com.apple.Safari"), or numeric PID ("12345") to a running macOS process.
func ResolveTargetAppPID(appOrBundleOrPID string) (pid int, bundleID string, appName string, err error) {
	q := strings.TrimSpace(appOrBundleOrPID)
	if q == "" {
		return 0, "", "", errors.New("macos: empty target application identifier")
	}

	apps := listRunningApps()
	frames := WindowBounds()
	hasWindow := make(map[int]bool, len(frames))
	for _, f := range frames {
		if f.PID > 0 && f.W >= 40 && f.H >= 40 {
			hasWindow[f.PID] = true
		}
	}

	if parsed, parseErr := strconv.Atoi(q); parseErr == nil && parsed > 0 {
		for _, a := range apps {
			if a.pid == parsed {
				return a.pid, a.bundleID, a.name, nil
			}
		}
		for _, f := range frames {
			if f.PID == parsed {
				return parsed, "", strings.TrimSpace(f.Owner), nil
			}
		}
		if parsed == os.Getpid() || syscall.Kill(parsed, 0) == nil {
			return parsed, "", "", nil
		}
		return 0, "", "", fmt.Errorf("macos: process %d is not running", parsed)
	}

	low := strings.ToLower(q)
	score := func(a runningAppEntry) int {
		s := 0
		if a.isFront {
			s += 4
		}
		if hasWindow[a.pid] {
			s += 2
		}
		if a.bundleID != "" {
			s += 1
		}
		return s
	}

	pickBest := func(match func(runningAppEntry) bool) (runningAppEntry, bool) {
		var best runningAppEntry
		found := false
		bestScore := -1
		for _, a := range apps {
			if !match(a) {
				continue
			}
			sc := score(a)
			if !found || sc > bestScore {
				best = a
				bestScore = sc
				found = true
			}
		}
		return best, found
	}

	// 1. Exact bundle ID match.
	if a, ok := pickBest(func(a runningAppEntry) bool {
		return a.bundleID != "" && strings.ToLower(a.bundleID) == low
	}); ok {
		return a.pid, a.bundleID, a.name, nil
	}

	// 2. Exact localized application name match.
	if a, ok := pickBest(func(a runningAppEntry) bool {
		return a.name != "" && strings.ToLower(a.name) == low
	}); ok {
		return a.pid, a.bundleID, a.name, nil
	}

	// 3. Exact window owner match from WindowBounds().
	for _, f := range frames {
		if strings.ToLower(strings.TrimSpace(f.Owner)) == low && f.PID > 0 {
			for _, a := range apps {
				if a.pid == f.PID {
					return a.pid, a.bundleID, a.name, nil
				}
			}
			return f.PID, "", strings.TrimSpace(f.Owner), nil
		}
	}

	// 4. Unambiguous/best substring match on localizedName or bundleID.
	if a, ok := pickBest(func(a runningAppEntry) bool {
		return (a.name != "" && strings.Contains(strings.ToLower(a.name), low)) ||
			(a.bundleID != "" && strings.Contains(strings.ToLower(a.bundleID), low))
	}); ok {
		return a.pid, a.bundleID, a.name, nil
	}

	return 0, "", "", fmt.Errorf("macos: running application %q not found", q)
}

func selectAppPrimaryWindow(pid int, frames []Frame) (Frame, bool) {
	if pid <= 0 {
		return Frame{}, false
	}
	// Frontmost normal-layer window (WindowBounds returns front-to-back order).
	for _, f := range frames {
		if f.PID == pid && f.Number > 0 && f.Layer == 0 && f.W >= 80 && f.H >= 60 {
			return f, true
		}
	}
	// Fallback: largest positive-area window owned by pid.
	var best Frame
	found := false
	bestArea := 0.0
	for _, f := range frames {
		if f.PID != pid || f.Number <= 0 || f.W < 20 || f.H < 20 {
			continue
		}
		area := f.W * f.H
		if !found || area > bestArea {
			best = f
			bestArea = area
			found = true
		}
	}
	return best, found
}

func axCopyActionList(elem uintptr) []string {
	if elem == 0 || axUIElementCopyActionNames == nil {
		return nil
	}
	var arr uintptr
	if rc := axUIElementCopyActionNames(elem, &arr); rc != axErrorSuccess || arr == 0 {
		return nil
	}
	defer cfRelease(arr)
	if cfArrayGetTypeID != nil && cfGetTypeID(arr) != cfArrayGetTypeID() {
		return nil
	}
	n := cfArrayGetCount(arr)
	if n <= 0 {
		return nil
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		item := cfArrayGetValueAtIndex(arr, i)
		if item == 0 {
			continue
		}
		s := strings.TrimSpace(cfRefToString(item))
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func axPerformNamedAction(elem uintptr, action string) int32 {
	if elem == 0 || axUIElementPerformAction == nil {
		return -1
	}
	cfAct := newCFString(action)
	if cfAct == 0 {
		return -1
	}
	defer cfRelease(cfAct)
	return axUIElementPerformAction(elem, cfAct)
}

var interactiveAXRoles = map[string]bool{
	"AXButton":             true,
	"AXCheckBox":           true,
	"AXRadioButton":        true,
	"AXPopUpButton":        true,
	"AXMenuButton":         true,
	"AXComboBox":           true,
	"AXTextField":          true,
	"AXTextArea":           true,
	"AXSearchField":        true,
	"AXLink":               true,
	"AXTab":                true,
	"AXMenuItem":           true,
	"AXSlider":             true,
	"AXIncrementor":        true,
	"AXDisclosureTriangle": true,
	"AXColorWell":          true,
}

var containerOnlyAXRoles = map[string]bool{
	"AXApplication": true,
	"AXWindow":      true,
	"AXGroup":       true,
	"AXScrollArea":  true,
	"AXSplitGroup":  true,
	"AXLayoutArea":  true,
	"AXUnknown":     true,
}

func truncateAXField(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes]) + "…"
	}
	return s
}

// InspectAppAX walks the target application's primary window Accessibility tree
// without stealing focus and caches element refs ("e1", "e2", ...) per PID so
// PerformBackgroundAction can invoke actions on them directly.
func InspectAppAX(appOrBundleOrPID string, maxDepth int) (AXSnapshot, error) {
	pid, bundleID, appName, err := ResolveTargetAppPID(appOrBundleOrPID)
	if err != nil {
		return AXSnapshot{}, err
	}
	if !AccessibilityGranted() {
		return AXSnapshot{}, fmt.Errorf("macos: accessibility permission required: %w", os.ErrPermission)
	}
	if !axReady() {
		return AXSnapshot{}, errors.New("macos: ApplicationServices AX symbols unavailable")
	}

	if maxDepth <= 0 {
		maxDepth = 12
	} else if maxDepth > 32 {
		maxDepth = 32
	}

	snap := AXSnapshot{
		PID:      pid,
		BundleID: bundleID,
		AppName:  appName,
	}
	if winFrame, ok := selectAppPrimaryWindow(pid, WindowBounds()); ok {
		snap.WindowTitle = strings.TrimSpace(winFrame.Name)
		snap.WinX, snap.WinY, snap.WinW, snap.WinH = winFrame.X, winFrame.Y, winFrame.W, winFrame.H
	}

	cacheEntry := &cuPIDCache{
		winTitle: snap.WindowTitle,
		winX:     snap.WinX,
		winY:     snap.WinY,
		winW:     snap.WinW,
		winH:     snap.WinH,
		refs:     make(map[string]cuCachedElem),
	}

	pool(func() {
		appElem := axUIElementCreateApplication(int32(pid))
		if appElem == 0 {
			err = fmt.Errorf("macos: AXUIElementCreateApplication(%d) returned nil", pid)
			return
		}
		defer cfRelease(appElem)

		ensureAXManualAccessibility(pid, appElem)

		// Choose target window root: FocusedWindow -> MainWindow -> first AXWindows -> appElem.
		var rootElem uintptr
		if fw, ok := axCopyAttr(appElem, "AXFocusedWindow"); ok {
			rootElem = fw
		} else if mw, ok := axCopyAttr(appElem, "AXMainWindow"); ok {
			rootElem = mw
		} else if wins := axCopyElementArrayAttr(appElem, "AXWindows"); len(wins) > 0 {
			rootElem = wins[0]
			for i := 1; i < len(wins); i++ {
				cfRelease(wins[i])
			}
		} else if cfRetain != nil {
			rootElem = cfRetain(appElem)
		}

		if rootElem == 0 {
			return
		}
		if t := axCopyString(rootElem, "AXTitle"); t != "" {
			snap.WindowTitle = t
			cacheEntry.winTitle = t
		}
		if pos, ok := axCopyPosition(rootElem); ok {
			if sz, okSz := axCopySize(rootElem); okSz && sz.W > 0 && sz.H > 0 {
				snap.WinX, snap.WinY, snap.WinW, snap.WinH = pos.X, pos.Y, sz.W, sz.H
				cacheEntry.winX, cacheEntry.winY, cacheEntry.winW, cacheEntry.winH = pos.X, pos.Y, sz.W, sz.H
			}
		}
		cacheEntry.rootElem = rootElem // ownership transferred to cacheEntry

		const (
			maxVisited  = 1200
			maxElements = 300
		)
		type queueNode struct {
			elem  uintptr
			depth int
			path  []int
		}
		queue := make([]queueNode, 0, 128)
		if cfRetain != nil {
			queue = append(queue, queueNode{elem: cfRetain(rootElem), depth: 0, path: nil})
		}

		visited := 0
		head := 0
		for head < len(queue) && visited < maxVisited && len(snap.Elements) < maxElements {
			cur := queue[head]
			queue[head].elem = 0
			head++
			visited++

			role := axCopyString(cur.elem, "AXRole")
			if role == "AXMenuBar" {
				cfRelease(cur.elem)
				continue
			}
			if hidden, ok := axCopyBool(cur.elem, "AXHidden"); ok && hidden {
				cfRelease(cur.elem)
				continue
			}

			if cur.depth > 0 && role != "" {
				actions := axCopyActionList(cur.elem)
				title := truncateAXField(axCopyString(cur.elem, "AXTitle"), 140)
				val := truncateAXField(axCopyString(cur.elem, "AXValue"), 160)
				desc := truncateAXField(axCopyString(cur.elem, "AXDescription"), 140)
				if desc == "" {
					desc = truncateAXField(axCopyString(cur.elem, "AXHelp"), 140)
				}

				hasMeaningfulAction := false
				for _, a := range actions {
					if a != "AXShowMenu" && a != "AXScrollToVisible" {
						hasMeaningfulAction = true
						break
					}
				}
				include := interactiveAXRoles[role] || hasMeaningfulAction ||
					(!containerOnlyAXRoles[role] && (title != "" || val != "" || desc != ""))

				if include {
					enabled := true
					if b, ok := axCopyBool(cur.elem, "AXEnabled"); ok {
						enabled = b
					}
					focused, _ := axCopyBool(cur.elem, "AXFocused")
					pos, _ := axCopyPosition(cur.elem)
					sz, _ := axCopySize(cur.elem)

					refID := fmt.Sprintf("e%d", len(snap.Elements)+1)
					elRef := AXElementRef{
						Ref:         refID,
						Role:        role,
						Title:       title,
						Value:       val,
						Description: desc,
						Enabled:     enabled,
						Focused:     focused,
						X:           pos.X,
						Y:           pos.Y,
						W:           sz.W,
						H:           sz.H,
						Actions:     actions,
					}
					snap.Elements = append(snap.Elements, elRef)

					var retained uintptr
					if cfRetain != nil {
						retained = cfRetain(cur.elem)
					}
					pathCopy := slices.Clone(cur.path)
					cacheEntry.refs[refID] = cuCachedElem{
						meta:  elRef,
						axRef: retained,
						path:  pathCopy,
					}
				}
			}

			if cur.depth < maxDepth {
				children := axCopyChildren(cur.elem)
				for idx, ch := range children {
					if len(queue)-head >= maxVisited*2 {
						cfRelease(ch)
						continue
					}
					childPath := make([]int, len(cur.path)+1)
					copy(childPath, cur.path)
					childPath[len(cur.path)] = idx
					queue = append(queue, queueNode{
						elem:  ch,
						depth: cur.depth + 1,
						path:  childPath,
					})
				}
			}
			cfRelease(cur.elem)
		}

		for i := head; i < len(queue); i++ {
			if queue[i].elem != 0 {
				cfRelease(queue[i].elem)
				queue[i].elem = 0
			}
		}
	})

	if err != nil {
		cacheEntry.releaseCF()
		return AXSnapshot{}, err
	}

	storePIDAXCache(pid, cacheEntry)
	return snap, nil
}

func resolveElementFromPath(root uintptr, path []int) uintptr {
	if root == 0 || cfRetain == nil {
		return 0
	}
	cur := cfRetain(root)
	for _, idx := range path {
		children := axCopyChildren(cur)
		cfRelease(cur)
		if idx < 0 || idx >= len(children) {
			for _, ch := range children {
				cfRelease(ch)
			}
			return 0
		}
		cur = children[idx]
		for j, ch := range children {
			if j != idx {
				cfRelease(ch)
			}
		}
	}
	return cur
}

func currentFrontAppIdentifier() string {
	if id := strings.TrimSpace(FrontAppBundleID()); id != "" {
		return id
	}
	return strings.TrimSpace(FrontAppName())
}

// PerformBackgroundAction executes an Accessibility action or posts a synthetic
// CGEvent directly to the target application's PID without activating it or
// moving the user's cursor, verifying frontmost-app focus preservation.
func PerformBackgroundAction(appOrBundleOrPID string, act BackgroundAction) (ActionOutcome, error) {
	frontBefore := currentFrontAppIdentifier()
	finish := func(note string, err error) (ActionOutcome, error) {
		frontAfter := currentFrontAppIdentifier()
		return ActionOutcome{
			FocusPreserved: frontBefore == frontAfter,
			FrontAppBefore: frontBefore,
			FrontAppAfter:  frontAfter,
			Note:           note,
		}, err
	}

	pid, _, appName, err := ResolveTargetAppPID(appOrBundleOrPID)
	if err != nil {
		return finish("", err)
	}
	label := appName
	if label == "" {
		label = fmt.Sprintf("pid:%d", pid)
	}

	kind := strings.ToLower(strings.TrimSpace(act.Kind))
	ref := strings.TrimSpace(act.Ref)

	var cached cuCachedElem
	var cachedRoot uintptr
	var hasCachedRef bool
	if ref != "" {
		cached, cachedRoot, hasCachedRef = lookupCachedRef(pid, ref)
		defer func() {
			if cached.axRef != 0 {
				cfRelease(cached.axRef)
			}
			if cachedRoot != 0 {
				cfRelease(cachedRoot)
			}
		}()
		if !hasCachedRef {
			return finish("", fmt.Errorf("macos: element ref %q not found in AX cache for %s (call InspectAppAX first)", ref, label))
		}
	}

	// Path 1: Direct in-process Accessibility action (0 cursor movement, 0 focus steal).
	if ref != "" && (kind == "ax_press" || kind == "ax_confirm" || kind == "ax_set_value" ||
		(kind == "click" && slices.Contains(cached.meta.Actions, "AXPress"))) {
		if !AccessibilityGranted() {
			return finish("", fmt.Errorf("macos: accessibility permission required: %w", os.ErrPermission))
		}
		if !axReady() {
			return finish("", errors.New("macos: ApplicationServices AX symbols unavailable"))
		}

		var axErr error
		var note string
		fallthroughToCGClick := false

		pool(func() {
			targetElem := cached.axRef
			var extraRelease uintptr
			if targetElem == 0 && cachedRoot != 0 {
				targetElem = resolveElementFromPath(cachedRoot, cached.path)
				extraRelease = targetElem
			}
			if extraRelease != 0 {
				defer cfRelease(extraRelease)
			}
			if targetElem == 0 {
				axErr = fmt.Errorf("macos: cached AXUIElementRef for %s is no longer valid", ref)
				return
			}

			switch kind {
			case "ax_press", "click":
				rc := axPerformNamedAction(targetElem, "AXPress")
				if rc != axErrorSuccess && cachedRoot != 0 {
					if reResolved := resolveElementFromPath(cachedRoot, cached.path); reResolved != 0 {
						rc = axPerformNamedAction(reResolved, "AXPress")
						cfRelease(reResolved)
					}
				}
				if rc == axErrorSuccess {
					note = fmt.Sprintf("AXPress %s on %s", ref, label)
					return
				}
				if kind == "click" && cached.meta.W > 0 && cached.meta.H > 0 {
					fallthroughToCGClick = true
					return
				}
				axErr = fmt.Errorf("macos: AXPress on %s failed (AXError %d)", ref, rc)

			case "ax_confirm":
				rc := axPerformNamedAction(targetElem, "AXConfirm")
				if rc != axErrorSuccess && slices.Contains(cached.meta.Actions, "AXPress") {
					rc = axPerformNamedAction(targetElem, "AXPress")
				}
				if rc != axErrorSuccess {
					axErr = fmt.Errorf("macos: AXConfirm on %s failed (AXError %d)", ref, rc)
					return
				}
				note = fmt.Sprintf("AXConfirm %s on %s", ref, label)

			case "ax_set_value":
				if kCFBooleanTrueRef != 0 {
					_ = axSetAttr(targetElem, "AXFocused", kCFBooleanTrueRef)
				}
				cfVal := newCFString(act.Text)
				if cfVal == 0 {
					axErr = errors.New("macos: failed to allocate CFString for AXValue")
					return
				}
				defer cfRelease(cfVal)
				rc := axSetAttr(targetElem, "AXValue", cfVal)
				if rc != axErrorSuccess {
					axErr = fmt.Errorf("macos: set AXValue on %s failed (AXError %d)", ref, rc)
					return
				}
				note = fmt.Sprintf("AXValue set on %s (%s)", ref, label)
			}
		})

		if !fallthroughToCGClick {
			return finish(note, axErr)
		}
	}

	// Path 2: Synthetic CGEvent posted directly via CGEventPostToPid without app activation.
	loadComputerUseCG()
	if cgEventPostToPid == nil {
		return finish("", errors.New("macos: CGEventPostToPid symbol unavailable"))
	}

	winX, winY, winW, winH, shotW, shotH, hasCachedWin := lookupCachedWindowShot(pid)
	if liveWin, ok := selectAppPrimaryWindow(pid, WindowBounds()); ok {
		winX, winY, winW, winH = liveWin.X, liveWin.Y, liveWin.W, liveWin.H
		hasCachedWin = true
	}

	resolvePoint := func() (cgPoint, error) {
		if hasCachedRef && cached.meta.W > 0 && cached.meta.H > 0 {
			return cgPoint{
				X: cached.meta.X + cached.meta.W*0.5,
				Y: cached.meta.Y + cached.meta.H*0.5,
			}, nil
		}
		if !hasCachedWin && strings.ToLower(strings.TrimSpace(act.CoordSpace)) != "screen" {
			return cgPoint{}, fmt.Errorf("macos: no on-screen window bounds found for %s", label)
		}
		sx, sy, err := resolveActionScreenPoint(act, winX, winY, winW, winH, shotW, shotH)
		if err != nil {
			return cgPoint{}, err
		}
		return cgPoint{X: sx, Y: sy}, nil
	}

	var src uintptr
	if cgEventSourceCreate != nil {
		src = cgEventSourceCreate(cgEventSourceStatePrivate)
		if src != 0 {
			defer cfRelease(src)
		}
	}

	var modFlags uint64
	for _, m := range act.Modifiers {
		if m = strings.TrimSpace(m); m != "" {
			f, ok := parseModifierFlag(m)
			if !ok {
				return finish("", fmt.Errorf("macos: unknown modifier %q", m))
			}
			modFlags |= f
		}
	}

	postMouseClick := func(pt cgPoint, downType, upType, button uint32, clickState int64) error {
		if cgEventCreateMouseEvent == nil {
			return errors.New("macos: CGEventCreateMouseEvent unavailable")
		}
		down := cgEventCreateMouseEvent(src, downType, pt, button)
		if down == 0 {
			return errors.New("macos: failed to create mouse down CGEvent")
		}
		defer cfRelease(down)

		up := cgEventCreateMouseEvent(src, upType, pt, button)
		if up == 0 {
			return errors.New("macos: failed to create mouse up CGEvent")
		}
		defer cfRelease(up)

		if cgEventSetIntegerValueField != nil {
			cgEventSetIntegerValueField(down, cgMouseEventClickState, clickState)
			cgEventSetIntegerValueField(up, cgMouseEventClickState, clickState)
		}
		if modFlags != 0 && cgEventSetFlags != nil {
			cgEventSetFlags(down, modFlags)
			cgEventSetFlags(up, modFlags)
		}

		cgEventPostToPid(int32(pid), down)
		cgEventPostToPid(int32(pid), up)
		return nil
	}

	switch kind {
	case "click":
		pt, err := resolvePoint()
		if err != nil {
			return finish("", err)
		}
		if err := postMouseClick(pt, cgEventLeftMouseDown, cgEventLeftMouseUp, cgMouseButtonLeft, 1); err != nil {
			return finish("", err)
		}
		return finish(fmt.Sprintf("CGEventPostToPid click (%.1f, %.1f) -> %s", pt.X, pt.Y, label), nil)

	case "double_click":
		pt, err := resolvePoint()
		if err != nil {
			return finish("", err)
		}
		if err := postMouseClick(pt, cgEventLeftMouseDown, cgEventLeftMouseUp, cgMouseButtonLeft, 1); err != nil {
			return finish("", err)
		}
		if err := postMouseClick(pt, cgEventLeftMouseDown, cgEventLeftMouseUp, cgMouseButtonLeft, 2); err != nil {
			return finish("", err)
		}
		return finish(fmt.Sprintf("CGEventPostToPid double_click (%.1f, %.1f) -> %s", pt.X, pt.Y, label), nil)

	case "right_click":
		pt, err := resolvePoint()
		if err != nil {
			return finish("", err)
		}
		if err := postMouseClick(pt, cgEventRightMouseDown, cgEventRightMouseUp, cgMouseButtonRight, 1); err != nil {
			return finish("", err)
		}
		return finish(fmt.Sprintf("CGEventPostToPid right_click (%.1f, %.1f) -> %s", pt.X, pt.Y, label), nil)

	case "type_text":
		if cgEventCreateKeyboardEvent == nil || cgEventKeyboardSetUnicodeString == nil {
			return finish("", errors.New("macos: CGEvent keyboard unicode functions unavailable"))
		}
		if act.Text == "" {
			return finish(fmt.Sprintf("CGEventPostToPid type_text (empty) -> %s", label), nil)
		}
		runes := []rune(act.Text)
		// Send up to 8 runes per event (<= 16 UTF-16 code units, within CGEvent's 20-UniChar inline limit).
		const runeBatch = 8
		for i := 0; i < len(runes); i += runeBatch {
			end := i + runeBatch
			if end > len(runes) {
				end = len(runes)
			}
			u16 := utf16.Encode(runes[i:end])
			if len(u16) == 0 {
				continue
			}
			down := cgEventCreateKeyboardEvent(src, 0, true)
			up := cgEventCreateKeyboardEvent(src, 0, false)
			if down == 0 || up == 0 {
				if down != 0 {
					cfRelease(down)
				}
				if up != 0 {
					cfRelease(up)
				}
				return finish("", errors.New("macos: failed to create unicode keyboard CGEvent"))
			}
			cgEventKeyboardSetUnicodeString(down, uintptr(len(u16)), &u16[0])
			cgEventKeyboardSetUnicodeString(up, uintptr(len(u16)), &u16[0])
			runtime.KeepAlive(u16)
			cgEventPostToPid(int32(pid), down)
			cgEventPostToPid(int32(pid), up)
			cfRelease(down)
			cfRelease(up)
		}
		return finish(fmt.Sprintf("CGEventPostToPid type_text (%d runes) -> %s", len(runes), label), nil)

	case "key_combo":
		if cgEventCreateKeyboardEvent == nil {
			return finish("", errors.New("macos: CGEventCreateKeyboardEvent unavailable"))
		}
		code, flags, err := resolveKeyCombo(act.Key, act.Modifiers)
		if err != nil {
			return finish("", err)
		}
		down := cgEventCreateKeyboardEvent(src, code, true)
		up := cgEventCreateKeyboardEvent(src, code, false)
		if down == 0 || up == 0 {
			if down != 0 {
				cfRelease(down)
			}
			if up != 0 {
				cfRelease(up)
			}
			return finish("", errors.New("macos: failed to create key_combo CGEvent"))
		}
		defer cfRelease(down)
		defer cfRelease(up)

		if flags != 0 && cgEventSetFlags != nil {
			cgEventSetFlags(down, flags)
			cgEventSetFlags(up, flags)
		}
		cgEventPostToPid(int32(pid), down)
		cgEventPostToPid(int32(pid), up)
		return finish(fmt.Sprintf("CGEventPostToPid key_combo (%s) -> %s", act.Key, label), nil)

	case "scroll":
		if cgEventCreateScrollWheelEvent2 == nil {
			return finish("", errors.New("macos: CGEventCreateScrollWheelEvent2 unavailable"))
		}
		ev := cgEventCreateScrollWheelEvent2(src, cgScrollUnitPixel, 2, act.DeltaY, act.DeltaX, 0)
		if ev == 0 {
			return finish("", errors.New("macos: failed to create scroll CGEvent"))
		}
		defer cfRelease(ev)

		if cgEventSetLocation != nil {
			if pt, ptErr := resolvePoint(); ptErr == nil {
				cgEventSetLocation(ev, pt)
			}
		}
		cgEventPostToPid(int32(pid), ev)
		return finish(fmt.Sprintf("CGEventPostToPid scroll (%d, %d) -> %s", act.DeltaX, act.DeltaY, label), nil)

	default:
		return finish("", fmt.Errorf("macos: unsupported background action kind %q", act.Kind))
	}
}

// CaptureAppWindow1280 captures the target application's primary on-screen
// window without activating it (screencapture -x -o -l <wid>) and downscales to
// maxWidth = 1280 using CatmullRom resampling, returning crisp PNG bytes.
func CaptureAppWindow1280(appOrBundleOrPID string) (pngBytes []byte, width int, height int, err error) {
	pid, _, appName, err := ResolveTargetAppPID(appOrBundleOrPID)
	if err != nil {
		return nil, 0, 0, err
	}
	if !ScreenRecordingGranted() {
		return nil, 0, 0, os.ErrPermission
	}
	win, ok := selectAppPrimaryWindow(pid, WindowBounds())
	if !ok {
		name := appName
		if name == "" {
			name = fmt.Sprintf("pid %d", pid)
		}
		return nil, 0, 0, fmt.Errorf("macos: no on-screen window found for %s: %w", name, ErrNoForegroundWindow)
	}

	rawPNG, err := captureWindowPNG(win.Number)
	if err != nil {
		return nil, 0, 0, err
	}
	scaled, w, h, err := downscalePNGMaxWidth(rawPNG, 1280)
	if err != nil {
		return nil, 0, 0, err
	}
	updatePIDWindowShotCache(pid, win.Number, win.X, win.Y, win.W, win.H, w, h)
	return scaled, w, h, nil
}

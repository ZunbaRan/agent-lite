//go:build darwin

package macos

import (
	"math"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	cfStringEncodingUTF8 uint32 = 0x08000100
	axErrorSuccess       int32  = 0
	axValueTypeCGPoint   uint32 = 1
	axValueTypeCGSize    uint32 = 2
)

type cgPoint struct {
	X, Y float64
}

type cgSize struct {
	W, H float64
}

type cgRect struct {
	X, Y, W, H float64
}

var (
	axOnce sync.Once

	axUIElementCreateApplication  func(pid int32) uintptr
	axUIElementCopyAttributeValue func(element uintptr, attribute uintptr, value *uintptr) int32
	axUIElementSetAttributeValue  func(element uintptr, attribute uintptr, value uintptr) int32
	axUIElementCopyActionNames    func(element uintptr, names *uintptr) int32
	axUIElementPerformAction      func(element uintptr, action uintptr) int32
	axValueGetValue               func(value uintptr, theType uint32, valuePtr unsafe.Pointer) bool

	cfRetain                  func(cf uintptr) uintptr
	cfStringCreateWithCString func(alloc uintptr, cStr *byte, encoding uint32) uintptr
	cfArrayGetCount           func(theArray uintptr) int
	cfArrayGetValueAtIndex    func(theArray uintptr, idx int) uintptr
	cfBooleanGetValue         func(boolean uintptr) bool
	cfGetTypeID               func(cf uintptr) uintptr
	cfStringGetTypeID         func() uintptr
	cfURLGetTypeID            func() uintptr
	cfBooleanGetTypeID        func() uintptr
	cfArrayGetTypeID          func() uintptr
	cfNumberGetTypeID         func() uintptr

	kCFBooleanTrueRef uintptr

	// axManualPIDs records PIDs on which AXManualAccessibility = kCFBooleanTrue
	// has already been set so we only send the activation attribute once per PID.
	axManualPIDs sync.Map
)

func loadAX() {
	load()
	axOnce.Do(func() {
		appSvc, err := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_GLOBAL)
		if err == nil {
			regOpt(&axUIElementCreateApplication, appSvc, "AXUIElementCreateApplication")
			regOpt(&axUIElementCopyAttributeValue, appSvc, "AXUIElementCopyAttributeValue")
			regOpt(&axUIElementSetAttributeValue, appSvc, "AXUIElementSetAttributeValue")
			regOpt(&axUIElementCopyActionNames, appSvc, "AXUIElementCopyActionNames")
			regOpt(&axUIElementPerformAction, appSvc, "AXUIElementPerformAction")
			regOpt(&axValueGetValue, appSvc, "AXValueGetValue")
		}

		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL)
		if err == nil {
			regOpt(&cfRetain, cf, "CFRetain")
			regOpt(&cfStringCreateWithCString, cf, "CFStringCreateWithCString")
			regOpt(&cfArrayGetCount, cf, "CFArrayGetCount")
			regOpt(&cfArrayGetValueAtIndex, cf, "CFArrayGetValueAtIndex")
			regOpt(&cfBooleanGetValue, cf, "CFBooleanGetValue")
			regOpt(&cfGetTypeID, cf, "CFGetTypeID")
			regOpt(&cfStringGetTypeID, cf, "CFStringGetTypeID")
			regOpt(&cfURLGetTypeID, cf, "CFURLGetTypeID")
			regOpt(&cfBooleanGetTypeID, cf, "CFBooleanGetTypeID")
			regOpt(&cfArrayGetTypeID, cf, "CFArrayGetTypeID")
			regOpt(&cfNumberGetTypeID, cf, "CFNumberGetTypeID")
		}

		// [NSNumber numberWithBool:YES] is toll-free bridged to the singleton kCFBooleanTrue.
		pool(func() {
			kCFBooleanTrueRef = uintptr(objc.ID(objc.GetClass("NSNumber")).Send(sel("numberWithBool:"), true))
		})
	})
}

func regOpt(fptr any, handle uintptr, name string) {
	if sym, err := purego.Dlsym(handle, name); err == nil && sym != 0 {
		purego.RegisterFunc(fptr, sym)
	}
}

func axReady() bool {
	loadAX()
	return axUIElementCreateApplication != nil &&
		axUIElementCopyAttributeValue != nil &&
		axUIElementSetAttributeValue != nil &&
		cfStringCreateWithCString != nil &&
		cfArrayGetCount != nil &&
		cfArrayGetValueAtIndex != nil &&
		cfBooleanGetValue != nil &&
		cfGetTypeID != nil
}

func newCFString(s string) uintptr {
	if cfStringCreateWithCString == nil {
		return 0
	}
	b := append([]byte(s), 0)
	return cfStringCreateWithCString(0, &b[0], cfStringEncodingUTF8)
}

func axCopyAttr(elem uintptr, attr string) (uintptr, bool) {
	if elem == 0 || axUIElementCopyAttributeValue == nil {
		return 0, false
	}
	cfAttr := newCFString(attr)
	if cfAttr == 0 {
		return 0, false
	}
	defer cfRelease(cfAttr)

	var val uintptr
	if rc := axUIElementCopyAttributeValue(elem, cfAttr, &val); rc != axErrorSuccess || val == 0 {
		return 0, false
	}
	return val, true
}

func axSetAttr(elem uintptr, attr string, val uintptr) int32 {
	if elem == 0 || val == 0 || axUIElementSetAttributeValue == nil {
		return -1
	}
	cfAttr := newCFString(attr)
	if cfAttr == 0 {
		return -1
	}
	defer cfRelease(cfAttr)
	return axUIElementSetAttributeValue(elem, cfAttr, val)
}

func cfRefToString(ref uintptr) string {
	if ref == 0 || cfGetTypeID == nil {
		return ""
	}
	tid := cfGetTypeID(ref)
	if cfStringGetTypeID != nil && tid == cfStringGetTypeID() {
		return goString(objc.ID(ref))
	}
	if cfURLGetTypeID != nil && tid == cfURLGetTypeID() {
		// CFURLRef is toll-free bridged to NSURL.
		return goString(objc.ID(ref).Send(sel("absoluteString")))
	}
	if cfBooleanGetTypeID != nil && cfBooleanGetValue != nil && tid == cfBooleanGetTypeID() {
		if cfBooleanGetValue(ref) {
			return "true"
		}
		return "false"
	}
	if cfNumberGetTypeID != nil && tid == cfNumberGetTypeID() {
		return goString(objc.ID(ref).Send(sel("stringValue")))
	}
	// Fallback for NSURL subclasses or bridged URL objects.
	obj := objc.ID(ref)
	if objc.Send[bool](obj, sel("respondsToSelector:"), sel("absoluteString")) {
		return goString(obj.Send(sel("absoluteString")))
	}
	return ""
}

func axCopyString(elem uintptr, attr string) string {
	val, ok := axCopyAttr(elem, attr)
	if !ok {
		return ""
	}
	defer cfRelease(val)
	return strings.TrimSpace(cfRefToString(val))
}

func axCopyBool(elem uintptr, attr string) (bool, bool) {
	val, ok := axCopyAttr(elem, attr)
	if !ok {
		return false, false
	}
	defer cfRelease(val)
	if cfBooleanGetTypeID != nil && cfGetTypeID(val) == cfBooleanGetTypeID() {
		return cfBooleanGetValue(val), true
	}
	return false, false
}

func axCopyPosition(elem uintptr) (cgPoint, bool) {
	val, ok := axCopyAttr(elem, "AXPosition")
	if !ok {
		return cgPoint{}, false
	}
	defer cfRelease(val)
	if axValueGetValue == nil {
		return cgPoint{}, false
	}
	var pt cgPoint
	if !axValueGetValue(val, axValueTypeCGPoint, unsafe.Pointer(&pt)) {
		return cgPoint{}, false
	}
	return pt, true
}

func axCopySize(elem uintptr) (cgSize, bool) {
	val, ok := axCopyAttr(elem, "AXSize")
	if !ok {
		return cgSize{}, false
	}
	defer cfRelease(val)
	if axValueGetValue == nil {
		return cgSize{}, false
	}
	var sz cgSize
	if !axValueGetValue(val, axValueTypeCGSize, unsafe.Pointer(&sz)) {
		return cgSize{}, false
	}
	return sz, true
}

func axCopyChildren(elem uintptr) []uintptr {
	return axCopyElementArrayAttr(elem, "AXChildren")
}

func axCopyElementArrayAttr(elem uintptr, attr string) []uintptr {
	val, ok := axCopyAttr(elem, attr)
	if !ok {
		return nil
	}
	defer cfRelease(val)
	if cfArrayGetTypeID != nil && cfGetTypeID(val) != cfArrayGetTypeID() {
		return nil
	}
	n := cfArrayGetCount(val)
	if n <= 0 {
		return nil
	}
	out := make([]uintptr, 0, n)
	for i := 0; i < n; i++ {
		child := cfArrayGetValueAtIndex(val, i)
		if child != 0 {
			if cfRetain != nil {
				child = cfRetain(child)
			}
			out = append(out, child)
		}
	}
	return out
}

func ensureAXManualAccessibility(pid int, appElem uintptr) (firstTime bool) {
	if pid <= 0 || appElem == 0 || kCFBooleanTrueRef == 0 {
		return false
	}
	if _, loaded := axManualPIDs.LoadOrStore(pid, true); !loaded {
		axSetAttr(appElem, "AXManualAccessibility", kCFBooleanTrueRef)
		return true
	}
	return false
}

// canonicalBrowserName identifies known macOS browsers by bundle identifier or
// application/window-owner name (Chrome, Safari, Arc, Brave, Edge, Vivaldi,
// Opera, Firefox, Zen, Kaze, Dia, Orion, Chromium).
func canonicalBrowserName(bundleID, appName string) (string, bool) {
	b := strings.ToLower(strings.TrimSpace(bundleID))
	n := strings.ToLower(strings.TrimSpace(appName))

	switch {
	case strings.HasPrefix(b, "com.google.chrome") || n == "google chrome" || n == "chrome" || strings.HasPrefix(n, "google chrome "):
		return "Google Chrome", true
	case strings.HasPrefix(b, "org.chromium.") || n == "chromium":
		return "Chromium", true
	case strings.HasPrefix(b, "com.apple.safari") || n == "safari" || n == "safari technology preview":
		return "Safari", true
	case b == "company.thebrowser.browser" || n == "arc":
		return "Arc", true
	case b == "company.thebrowser.dia" || strings.Contains(b, ".dia") || n == "dia" || n == "dia browser":
		return "Dia", true
	case strings.HasPrefix(b, "com.brave.browser") || n == "brave" || n == "brave browser" || strings.HasPrefix(n, "brave browser "):
		return "Brave Browser", true
	case strings.HasPrefix(b, "com.microsoft.edgemac") || n == "microsoft edge" || n == "edge" || strings.HasPrefix(n, "microsoft edge "):
		return "Microsoft Edge", true
	case strings.HasPrefix(b, "com.vivaldi.") || n == "vivaldi":
		return "Vivaldi", true
	case strings.HasPrefix(b, "com.operasoftware.opera") || n == "opera" || n == "opera gx":
		return "Opera", true
	case strings.HasPrefix(b, "org.mozilla.firefox") || strings.HasPrefix(b, "org.mozilla.nightly") ||
		n == "firefox" || strings.HasPrefix(n, "firefox "):
		return "Firefox", true
	case strings.Contains(b, "zen-browser") || b == "org.mozilla.zen" || n == "zen" || n == "zen browser":
		return "Zen", true
	case strings.Contains(b, "kaze") || n == "kaze" || n == "kaze browser":
		return "Kaze", true
	case strings.HasPrefix(b, "com.kagi.kagimacos") || strings.Contains(b, "orion") || n == "orion":
		return "Orion", true
	default:
		return "", false
	}
}

type runningAppEntry struct {
	pid      int
	bundleID string
	name     string
	isFront  bool
}

func listRunningApps() (out []runningAppEntry) {
	pool(func() {
		ws := objc.ID(objc.GetClass("NSWorkspace")).Send(sel("sharedWorkspace"))
		if ws == 0 {
			return
		}
		frontPID := 0
		if front := ws.Send(sel("frontmostApplication")); front != 0 {
			frontPID = objc.Send[int](front, sel("processIdentifier"))
		}
		arr := ws.Send(sel("runningApplications"))
		if arr == 0 {
			return
		}
		count := objc.Send[uint](arr, sel("count"))
		out = make([]runningAppEntry, 0, count)
		for i := range count {
			app := arr.Send(sel("objectAtIndex:"), i)
			if app == 0 {
				continue
			}
			if objc.Send[bool](app, sel("isTerminated")) {
				continue
			}
			pid := objc.Send[int](app, sel("processIdentifier"))
			if pid <= 0 {
				continue
			}
			out = append(out, runningAppEntry{
				pid:      pid,
				bundleID: strings.TrimSpace(goString(app.Send(sel("bundleIdentifier")))),
				name:     strings.TrimSpace(goString(app.Send(sel("localizedName")))),
				isFront:  pid == frontPID,
			})
		}
	})
	return out
}

type webAreaCandidate struct {
	title string
	url   string
	area  float64
	order int
}

// chooseBetterWebArea selects the largest visible AXWebArea, breaking ties in
// favor of later siblings / later traversal order.
func chooseBetterWebArea(cur *webAreaCandidate, next webAreaCandidate) bool {
	if next.url == "" || next.area <= 0 {
		return false
	}
	if cur == nil {
		return true
	}
	if math.Abs(next.area-cur.area) <= 1.0 {
		return next.order >= cur.order
	}
	return next.area > cur.area
}

func activeBrowserPageAX(candidateOwners []string) (BrowserPage, bool) {
	if !AccessibilityGranted() || !axReady() {
		return BrowserPage{}, false
	}
	apps := listRunningApps()
	if len(apps) == 0 {
		return BrowserPage{}, false
	}

	type targetBrowser struct {
		pid     int
		browser string
	}
	var targets []targetBrowser
	seenPID := map[int]bool{}
	addTarget := func(pid int, browser string) {
		if pid <= 0 || browser == "" || seenPID[pid] {
			return
		}
		seenPID[pid] = true
		targets = append(targets, targetBrowser{pid: pid, browser: browser})
	}

	if len(candidateOwners) > 0 {
		for _, owner := range candidateOwners {
			wantBrowser, wantOK := canonicalBrowserName("", owner)
			lowOwner := strings.ToLower(strings.TrimSpace(owner))
			// Pass 1: frontmost matching browser.
			for _, a := range apps {
				if !a.isFront {
					continue
				}
				bName, ok := canonicalBrowserName(a.bundleID, a.name)
				if !ok {
					continue
				}
				if (wantOK && bName == wantBrowser) || strings.ToLower(a.name) == lowOwner {
					addTarget(a.pid, bName)
				}
			}
			// Pass 2: any running matching browser.
			for _, a := range apps {
				bName, ok := canonicalBrowserName(a.bundleID, a.name)
				if !ok {
					continue
				}
				if (wantOK && bName == wantBrowser) || strings.ToLower(a.name) == lowOwner {
					addTarget(a.pid, bName)
				}
			}
		}
	} else {
		// No explicit candidates: check frontmost app first, then other running browsers.
		for _, a := range apps {
			if a.isFront {
				if bName, ok := canonicalBrowserName(a.bundleID, a.name); ok {
					addTarget(a.pid, bName)
				}
			}
		}
		for _, a := range apps {
			if bName, ok := canonicalBrowserName(a.bundleID, a.name); ok {
				addTarget(a.pid, bName)
			}
		}
	}

	for _, t := range targets {
		if page, ok := readBrowserTabAX(t.pid, t.browser); ok && page.URL != "" {
			return page, true
		}
	}
	return BrowserPage{}, false
}

func readBrowserTabAX(pid int, browserName string) (BrowserPage, bool) {
	var out BrowserPage
	var found bool

	pool(func() {
		appElem := axUIElementCreateApplication(int32(pid))
		if appElem == 0 {
			return
		}
		defer cfRelease(appElem)

		firstEnable := ensureAXManualAccessibility(pid, appElem)
		out, found = extractBrowserTabFromAppElem(appElem, browserName)
		if !found && firstEnable {
			// Chromium/Electron/Gecko apps populate their AX tree asynchronously on
			// initial AXManualAccessibility activation; retry once after a short beat.
			time.Sleep(25 * time.Millisecond)
			out, found = extractBrowserTabFromAppElem(appElem, browserName)
		}
	})

	return out, found
}

func inspectWebAreaElem(elem uintptr, order int) (webAreaCandidate, bool) {
	if hidden, ok := axCopyBool(elem, "AXHidden"); ok && hidden {
		return webAreaCandidate{}, false
	}
	rawURL := axCopyString(elem, "AXURL")
	cleanURL := sanitizeBrowserURL(rawURL)
	if cleanURL == "" {
		return webAreaCandidate{}, false
	}
	area := 1.0
	if sz, ok := axCopySize(elem); ok {
		if sz.W <= 1 || sz.H <= 1 {
			return webAreaCandidate{}, false
		}
		area = sz.W * sz.H
	}
	return webAreaCandidate{
		title: axCopyString(elem, "AXTitle"),
		url:   cleanURL,
		area:  area,
		order: order,
	}, true
}

func extractBrowserTabFromAppElem(appElem uintptr, browserName string) (BrowserPage, bool) {
	const (
		maxNodes = 500
		maxDepth = 24
	)

	var fallbackWinTitle string
	if fw, ok := axCopyAttr(appElem, "AXFocusedWindow"); ok {
		fallbackWinTitle = axCopyString(fw, "AXTitle")
		cfRelease(fw)
	}
	if fallbackWinTitle == "" {
		if mw, ok := axCopyAttr(appElem, "AXMainWindow"); ok {
			fallbackWinTitle = axCopyString(mw, "AXTitle")
			cfRelease(mw)
		}
	}

	// Fast path: walk UP AXParent from AXFocusedUIElement to find the outermost
	// visible AXWebArea ancestor containing focus (e.g. active split pane).
	if focused, ok := axCopyAttr(appElem, "AXFocusedUIElement"); ok {
		var bestFocused *webAreaCandidate
		cur := focused
		if cfRetain != nil {
			cur = cfRetain(cur)
		}
		cfRelease(focused)

		for depth := 0; depth < maxDepth && cur != 0; depth++ {
			role := axCopyString(cur, "AXRole")
			if role == "AXWebArea" {
				if cand, ok := inspectWebAreaElem(cur, depth); ok {
					if chooseBetterWebArea(bestFocused, cand) {
						c := cand
						bestFocused = &c
					}
				}
			}
			parent, hasParent := axCopyAttr(cur, "AXParent")
			cfRelease(cur)
			if !hasParent || parent == 0 {
				cur = 0
				break
			}
			cur = parent
		}
		if cur != 0 {
			cfRelease(cur)
		}
		if bestFocused != nil {
			title := bestFocused.title
			if title == "" {
				title = fallbackWinTitle
			}
			return BrowserPage{
				Browser: browserName,
				Title:   title,
				URL:     bestFocused.url,
			}, true
		}
	}

	// Bounded BFS (max 500 nodes, max depth 24) seeded from FocusedWindow /
	// MainWindow / AXWindows (falling back to appElem) to locate the largest
	// visible AXWebArea with later-sibling tie-break.
	type bfsItem struct {
		elem  uintptr
		depth int
	}
	queue := make([]bfsItem, 0, 64)
	enqueueOwned := func(elem uintptr, depth int) {
		if elem != 0 {
			queue = append(queue, bfsItem{elem: elem, depth: depth})
		}
	}
	releaseRemaining := func(idx int) {
		for i := idx; i < len(queue); i++ {
			if queue[i].elem != 0 {
				cfRelease(queue[i].elem)
				queue[i].elem = 0
			}
		}
	}

	if fw, ok := axCopyAttr(appElem, "AXFocusedWindow"); ok {
		enqueueOwned(fw, 0)
	}
	if mw, ok := axCopyAttr(appElem, "AXMainWindow"); ok {
		enqueueOwned(mw, 0)
	}
	for _, w := range axCopyElementArrayAttr(appElem, "AXWindows") {
		enqueueOwned(w, 0)
	}
	if len(queue) == 0 {
		if cfRetain != nil {
			enqueueOwned(cfRetain(appElem), 0)
		}
	}

	var best *webAreaCandidate
	visited := 0
	head := 0
	for head < len(queue) && visited < maxNodes {
		item := queue[head]
		queue[head].elem = 0
		head++

		visited++
		role := axCopyString(item.elem, "AXRole")
		if role == "AXMenuBar" || role == "AXMenu" {
			cfRelease(item.elem)
			continue
		}
		if hidden, ok := axCopyBool(item.elem, "AXHidden"); ok && hidden {
			cfRelease(item.elem)
			continue
		}

		if role == "AXWebArea" {
			if cand, ok := inspectWebAreaElem(item.elem, visited); ok {
				if chooseBetterWebArea(best, cand) {
					c := cand
					best = &c
				}
			}
		}

		if item.depth < maxDepth {
			children := axCopyChildren(item.elem)
			for _, ch := range children {
				if len(queue)-head >= maxNodes*2 {
					cfRelease(ch)
					continue
				}
				enqueueOwned(ch, item.depth+1)
			}
		}
		cfRelease(item.elem)
	}
	releaseRemaining(head)

	if best == nil {
		return BrowserPage{}, false
	}
	title := best.title
	if title == "" {
		title = fallbackWinTitle
	}
	return BrowserPage{
		Browser: browserName,
		Title:   title,
		URL:     best.url,
	}, true
}

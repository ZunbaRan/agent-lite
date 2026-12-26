//go:build darwin

package macos

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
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

var (
	cuSysOnce sync.Once

	procPIDPath          func(pid int32, buffer *byte, size uint32) int32
	cfEqual              func(a, b uintptr) bool
	cfHash               func(cf uintptr) uintptr
	axUIElementGetWindow func(element uintptr, windowID *uint32) int32
)

func loadComputerUseSys() {
	load()
	cuSysOnce.Do(func() {
		if lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_GLOBAL); err == nil {
			regOpt(&procPIDPath, lib, "proc_pidpath")
		}
		if cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL); err == nil {
			regOpt(&cfEqual, cf, "CFEqual")
			regOpt(&cfHash, cf, "CFHash")
		}
		if appSvc, err := purego.Dlopen("/System/Library/Frameworks/ApplicationServices.framework/ApplicationServices", purego.RTLD_GLOBAL); err == nil {
			// Private but long-stable; without it the window is found by its bounds.
			regOpt(&axUIElementGetWindow, appSvc, "_AXUIElementGetWindow")
		}
	})
}

// axCacheKey is what makes two inspections comparable: the same window walked
// to the same depth.
type axCacheKey struct {
	pid, windowID, maxDepth int
}

// axCache is one retained snapshot. It owns rootElem and every node handle.
type axCache struct {
	snapshotID string
	rootElem   uintptr
	nodes      []axNode
	seq        uint64 // commit order; the highest is the newest
}

func (c *axCache) release() {
	releaseNodes(c.nodes)
	c.nodes = nil
	if c.rootElem != 0 {
		cfRelease(c.rootElem)
		c.rootElem = 0
	}
}

func releaseNodes(nodes []axNode) {
	for i := range nodes {
		if nodes[i].handle != 0 {
			cfRelease(nodes[i].handle)
			nodes[i].handle = 0
		}
	}
}

func (c *axCache) elements() []AXElementRef {
	out := make([]AXElementRef, len(c.nodes))
	for i, n := range c.nodes {
		out[i] = n.meta
	}
	return out
}

// windowShot remembers which window the last screenshot of a process showed,
// so screenshot pixels map back to the right window.
type windowShot struct {
	winID, shotW, shotH int
}

const (
	maxAXCaches    = 16
	maxWindowShots = 64
)

var (
	cuCacheMu   sync.Mutex
	axCaches    = map[axCacheKey]*axCache{}
	axCacheSeq  uint64
	axNextRef   = map[int]int{} // per PID; never reset, so refs are never reused
	windowShots = map[int]windowShot{}
)

// commitAXCache names the walked nodes (keeping refs from earlier snapshots of
// the same window), stores them as the newest snapshot for key and returns its
// elements and the snapshot it replaces. It takes ownership of rootElem and the node handles.
func commitAXCache(key axCacheKey, rootElem uintptr, nodes []axNode) (id string, elems, base []AXElementRef, baseID string) {
	cuCacheMu.Lock()
	defer cuCacheMu.Unlock()

	for k, c := range axCaches {
		if k.pid != key.pid && errors.Is(syscall.Kill(k.pid, 0), syscall.ESRCH) {
			c.release()
			delete(axCaches, k)
		}
	}

	// The same key first, then other depths of the window, newest first.
	var prevCaches []*axCache
	for k, c := range axCaches {
		if k != key && k.pid == key.pid && k.windowID == key.windowID {
			prevCaches = append(prevCaches, c)
		}
	}
	slices.SortFunc(prevCaches, func(a, b *axCache) int { return cmp.Compare(b.seq, a.seq) })
	old := axCaches[key]
	if old != nil {
		prevCaches = slices.Insert(prevCaches, 0, old)
	}
	var prev []axNode
	for _, c := range prevCaches {
		prev = append(prev, c.nodes...)
	}
	equal := func(a, b uintptr) bool { return a == b || (cfEqual != nil && cfEqual(a, b)) }
	next := axNextRef[key.pid]
	assignStableRefs(prev, nodes, equal, &next)
	axNextRef[key.pid] = next

	if old != nil {
		base, baseID = old.elements(), old.snapshotID
		old.release()
		delete(axCaches, key)
	}
	for len(axCaches) >= maxAXCaches {
		var oldest axCacheKey
		var oldestSeq uint64 = math.MaxUint64
		for k, c := range axCaches {
			if c.seq < oldestSeq {
				oldest, oldestSeq = k, c.seq
			}
		}
		axCaches[oldest].release()
		delete(axCaches, oldest)
	}
	axCacheSeq++
	id = fmt.Sprintf("ax-%d-%d", key.pid, axCacheSeq)
	c := &axCache{snapshotID: id, rootElem: rootElem, nodes: nodes, seq: axCacheSeq}
	axCaches[key] = c
	return id, c.elements(), base, baseID
}

// lookupCachedRef finds ref in the newest snapshot of pid that holds it. The
// returned handles are retained for the caller.
func lookupCachedRef(pid int, ref string) (node axNode, root uintptr, ok bool) {
	cuCacheMu.Lock()
	defer cuCacheMu.Unlock()

	var newest uint64
	for k, c := range axCaches {
		if k.pid != pid || (ok && c.seq < newest) {
			continue
		}
		for _, n := range c.nodes {
			if n.meta.Ref == ref {
				node, root, newest, ok = n, c.rootElem, c.seq, true
				break
			}
		}
	}
	if node.handle != 0 {
		node.handle = cfRetain(node.handle)
	}
	if root != 0 {
		root = cfRetain(root)
	}
	return node, root, ok
}

func rememberWindowShot(pid int, shot windowShot) {
	cuCacheMu.Lock()
	defer cuCacheMu.Unlock()
	if _, ok := windowShots[pid]; !ok && len(windowShots) >= maxWindowShots {
		for k := range windowShots {
			delete(windowShots, k)
			break
		}
	}
	windowShots[pid] = shot
}

func lastWindowShot(pid int) (windowShot, bool) {
	cuCacheMu.Lock()
	defer cuCacheMu.Unlock()
	shot, ok := windowShots[pid]
	return shot, ok
}

// processPath is the executable of pid, or "".
func processPath(pid int) string {
	loadComputerUseSys()
	if procPIDPath == nil || pid <= 0 {
		return ""
	}
	buf := make([]byte, 4096) // PROC_PIDPATHINFO_MAXSIZE
	n := procPIDPath(int32(pid), &buf[0], uint32(len(buf)))
	if n <= 0 || int(n) > len(buf) {
		return ""
	}
	return string(buf[:n])
}

// resolveAllowedTarget resolves an app and refuses blocked ones. Every
// computer-use entry point goes through it. The check runs on the resolved
// process, so a PID, a partial name or a renamed app does not get around it.
func resolveAllowedTarget(appOrBundleOrPID string) (pid int, bundleID, appName string, err error) {
	if IsForbiddenTarget(appOrBundleOrPID) {
		return 0, "", "", forbiddenTargetError(strings.TrimSpace(appOrBundleOrPID))
	}
	pid, bundleID, appName, err = ResolveTargetAppPID(appOrBundleOrPID)
	if err != nil {
		return 0, "", "", err
	}
	exe := processPath(pid)
	if IsForbiddenTarget(bundleID, appName, exe) {
		label := appName
		if label == "" {
			label = fmt.Sprintf("pid %d", pid)
		}
		return 0, "", "", forbiddenTargetError(label)
	}
	if bundleID == "" && appName == "" && exe == "" {
		return 0, "", "", fmt.Errorf("macos: cannot identify process %d, refusing to operate it", pid)
	}
	return pid, bundleID, appName, nil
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
	for i, f := range frames {
		if f.PID == pid && f.Number > 0 && f.Layer == 0 && f.W >= 80 && f.H >= 60 {
			return frames[skipToolbarStrip(frames, i)], true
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
// without stealing focus. Elements get refs ("e1", "e2", ...) that
// PerformBackgroundAction accepts and that stay with the same element across
// calls for as long as it exists.
func InspectAppAX(appOrBundleOrPID string, maxDepth int) (AXSnapshot, error) {
	snap, _, _, err := inspectAX(appOrBundleOrPID, maxDepth)
	return snap, err
}

// InspectDiff is InspectAppAX, but reports only what changed since the previous
// inspection of the same window at the same depth. baseSnapshotID, when set,
// must name that inspection; otherwise the result is full, as it is on a first
// call, with forceFull, or when most of the tree changed.
func InspectDiff(appOrBundleOrPID string, maxDepth int, baseSnapshotID string, forceFull bool) (AXSnapshot, error) {
	snap, base, baseID, err := inspectAX(appOrBundleOrPID, maxDepth)
	if err != nil {
		return AXSnapshot{}, err
	}
	return diffSnapshot(snap, base, baseID, baseSnapshotID, forceFull), nil
}

// axRootWindowID finds the window server ID of the AX window root.
func axRootWindowID(root uintptr, pid int, x, y, w, h float64, frames []Frame) int {
	if axUIElementGetWindow != nil {
		var id uint32
		if axUIElementGetWindow(root, &id) == axErrorSuccess && id != 0 {
			return int(id)
		}
	}
	near := func(a, b float64) bool { return math.Abs(a-b) <= 2 }
	for _, f := range frames {
		if f.PID == pid && f.Number > 0 && near(f.X, x) && near(f.Y, y) && near(f.W, w) && near(f.H, h) {
			return f.Number
		}
	}
	if f, ok := selectAppPrimaryWindow(pid, frames); ok {
		return f.Number
	}
	return 0
}

// inspectAX walks and caches the tree, and also returns the snapshot it
// replaced as the base for a diff.
func inspectAX(appOrBundleOrPID string, maxDepth int) (snap AXSnapshot, base []AXElementRef, baseID string, err error) {
	pid, bundleID, appName, err := resolveAllowedTarget(appOrBundleOrPID)
	if err != nil {
		return AXSnapshot{}, nil, "", err
	}
	if !AccessibilityGranted() {
		return AXSnapshot{}, nil, "", fmt.Errorf("macos: accessibility permission required: %w", os.ErrPermission)
	}
	if !axReady() || cfRetain == nil {
		return AXSnapshot{}, nil, "", errors.New("macos: ApplicationServices AX symbols unavailable")
	}
	loadComputerUseSys()

	if maxDepth <= 0 {
		maxDepth = 12
	} else if maxDepth > 32 {
		maxDepth = 32
	}

	snap = AXSnapshot{
		PID:      pid,
		BundleID: bundleID,
		AppName:  appName,
	}
	frames := WindowBounds()
	if winFrame, ok := selectAppPrimaryWindow(pid, frames); ok {
		snap.WindowTitle = strings.TrimSpace(winFrame.Name)
		snap.WindowID = winFrame.Number
		snap.WinX, snap.WinY, snap.WinW, snap.WinH = winFrame.X, winFrame.Y, winFrame.W, winFrame.H
	}

	var (
		root  uintptr // owned until commitAXCache
		nodes []axNode
	)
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
		} else {
			rootElem = cfRetain(appElem)
		}

		if rootElem == 0 {
			return
		}
		if t := axCopyString(rootElem, "AXTitle"); t != "" {
			snap.WindowTitle = t
		}
		if pos, ok := axCopyPosition(rootElem); ok {
			if sz, okSz := axCopySize(rootElem); okSz && sz.W > 0 && sz.H > 0 {
				snap.WinX, snap.WinY, snap.WinW, snap.WinH = pos.X, pos.Y, sz.W, sz.H
			}
		}
		snap.WindowID = axRootWindowID(rootElem, pid, snap.WinX, snap.WinY, snap.WinW, snap.WinH, frames)
		root = rootElem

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
		queue = append(queue, queueNode{elem: cfRetain(rootElem), depth: 0, path: nil})

		visited := 0
		head := 0
		for head < len(queue) && visited < maxVisited && len(nodes) < maxElements {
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

					node := axNode{
						meta: AXElementRef{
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
						},
						handle: cfRetain(cur.elem),
						path:   slices.Clone(cur.path),
						relX:   pos.X - snap.WinX,
						relY:   pos.Y - snap.WinY,
					}
					if cfHash != nil {
						node.hash = cfHash(cur.elem)
					}
					nodes = append(nodes, node)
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
		return AXSnapshot{}, nil, "", err
	}

	key := axCacheKey{pid: pid, windowID: snap.WindowID, maxDepth: maxDepth}
	snap.SnapshotID, snap.Elements, base, baseID = commitAXCache(key, root, nodes)
	return snap, base, baseID, nil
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

func frontAppPID() (pid int) {
	pool(func() {
		ws := objc.ID(objc.GetClass("NSWorkspace")).Send(sel("sharedWorkspace"))
		if app := ws.Send(sel("frontmostApplication")); app != 0 {
			pid = int(objc.Send[int32](app, sel("processIdentifier")))
		}
	})
	return pid
}

// bringToFront puts pid back in front and reports whether it got there.
// AXFrontmost comes first: since macOS 14 an app in the background cannot
// activate others through NSRunningApplication alone.
func bringToFront(pid int) bool {
	pool(func() {
		// Accessibility calls to our own process run on this thread, which AppKit
		// does not allow off the main one.
		if pid != os.Getpid() && AccessibilityGranted() && axReady() {
			if app := axUIElementCreateApplication(int32(pid)); app != 0 {
				rc := axSetAttr(app, "AXFrontmost", kCFBooleanTrueRef)
				cfRelease(app)
				if rc == axErrorSuccess {
					return
				}
			}
		}
		const ignoringOtherApps uint = 1 << 1 // NSApplicationActivateIgnoringOtherApps
		app := objc.ID(objc.GetClass("NSRunningApplication")).Send(sel("runningApplicationWithProcessIdentifier:"), int32(pid))
		if app != 0 {
			app.Send(sel("activateWithOptions:"), ignoringOtherApps)
		}
	})
	for i := 0; i < 5; i++ {
		time.Sleep(30 * time.Millisecond)
		if frontAppPID() == pid {
			return true
		}
	}
	return false
}

// axReadText reads a string attribute as is, neither trimmed nor shortened.
func axReadText(elem uintptr, attr string) axText {
	val, ok := axCopyAttr(elem, attr)
	if !ok {
		return axText{}
	}
	defer cfRelease(val)
	if cfStringGetTypeID == nil || cfGetTypeID(val) != cfStringGetTypeID() {
		return axText{}
	}
	return axText{s: goString(objc.ID(val)), ok: true}
}

func axReadInt(elem uintptr, attr string) int {
	val, ok := axCopyAttr(elem, attr)
	if !ok {
		return 0
	}
	defer cfRelease(val)
	if cfNumberGetTypeID == nil || cfGetTypeID(val) != cfNumberGetTypeID() {
		return 0
	}
	return objc.Send[int](objc.ID(val), sel("integerValue"))
}

// readValue reads elem's AXValue. A password field shows only bullets, so its
// value says nothing and counts as unreadable.
func readValue(elem uintptr) (t axText) {
	if elem == 0 {
		return axText{}
	}
	pool(func() {
		if axCopyString(elem, "AXSubrole") != "AXSecureTextField" {
			t = axReadText(elem, "AXValue")
		}
	})
	return t
}

// focusedElement returns the app's focused element, retained, or 0.
func focusedElement(pid int) (elem uintptr) {
	pool(func() {
		app := axUIElementCreateApplication(int32(pid))
		if app == 0 {
			return
		}
		defer cfRelease(app)
		ensureAXManualAccessibility(pid, app)
		elem, _ = axCopyAttr(app, "AXFocusedUIElement")
	})
	return elem
}

type menuPress struct {
	path    string // "File > Save"
	found   bool
	enabled bool
	rc      int32
}

// pressMenuShortcut finds the menu item whose key equivalent is the chord and
// presses it through Accessibility, which works while the app is in the
// background. The Apple menu is skipped: its shortcuts log out, lock or force
// quit, and belong to the system rather than the app.
func pressMenuShortcut(pid int, code uint16, flags uint64) (res menuPress) {
	if !AccessibilityGranted() || !axReady() || cfRetain == nil {
		return res
	}
	const (
		maxItems = 2500
		maxDepth = 8 // bar item, menu, item, submenu, ...
	)
	deadline := time.Now().Add(2 * time.Second)
	pool(func() {
		app := axUIElementCreateApplication(int32(pid))
		if app == 0 {
			return
		}
		defer cfRelease(app)
		bar, ok := axCopyAttr(app, "AXMenuBar")
		if !ok {
			return
		}
		type item struct {
			elem  uintptr
			depth int
			path  string
		}
		var queue []item
		defer func() {
			for _, it := range queue {
				cfRelease(it.elem)
			}
		}()
		for i, ch := range axCopyChildren(bar) {
			if i == 0 && axCopyString(ch, "AXTitle") == "Apple" {
				cfRelease(ch)
				continue
			}
			queue = append(queue, item{elem: ch})
		}
		cfRelease(bar)

		for seen := 0; len(queue) > 0 && seen < maxItems && time.Now().Before(deadline); seen++ {
			cur := queue[0]
			queue = queue[1:]
			path := cur.path
			role := axCopyString(cur.elem, "AXRole")
			if role != "AXMenu" {
				if title := axCopyString(cur.elem, "AXTitle"); title != "" {
					if path != "" {
						path += " > "
					}
					path += title
				}
			}
			if role == "AXMenuItem" {
				sc := menuShortcut{
					Char:  axReadText(cur.elem, "AXMenuItemCmdChar").s,
					VKey:  axReadInt(cur.elem, "AXMenuItemCmdVirtualKey"),
					Glyph: axReadInt(cur.elem, "AXMenuItemCmdGlyph"),
				}
				if sc != (menuShortcut{}) {
					sc.Mods = axReadInt(cur.elem, "AXMenuItemCmdModifiers")
					if sc.matches(code, flags) {
						enabled, known := axCopyBool(cur.elem, "AXEnabled")
						res = menuPress{path: path, found: true, enabled: enabled || !known}
						if res.enabled {
							res.rc = axPerformNamedAction(cur.elem, "AXPress")
							cfRelease(cur.elem)
							return
						}
						// Another item may share the shortcut and be enabled.
					}
				}
			}
			if cur.depth < maxDepth {
				for _, ch := range axCopyChildren(cur.elem) {
					queue = append(queue, item{elem: ch, depth: cur.depth + 1, path: path})
				}
			}
			cfRelease(cur.elem)
		}
	})
	return res
}

// toggleAXRoles have an AXValue that a press flips, so a press can be verified.
var toggleAXRoles = map[string]bool{
	"AXCheckBox":           true,
	"AXRadioButton":        true,
	"AXDisclosureTriangle": true,
	"AXTab":                true,
}

// PerformBackgroundAction executes an Accessibility action or posts a synthetic
// CGEvent directly to the target application's PID without activating it or
// moving the user's cursor. The outcome's Delivery says what was observed. An
// action that was sent is followed by a focus check of up to a second.
func PerformBackgroundAction(appOrBundleOrPID string, act BackgroundAction) (ActionOutcome, error) {
	frontBefore, frontPID := currentFrontAppIdentifier(), frontAppPID()
	pid, _, appName, err := resolveAllowedTarget(appOrBundleOrPID)

	// sent is set once something reached the target; before that there is no
	// focus to guard.
	sent := false
	finish := func(delivery, note string, err error) (ActionOutcome, error) {
		out := ActionOutcome{
			FocusPreserved: true,
			FrontAppBefore: frontBefore,
			Delivery:       delivery,
		}
		if sent {
			rep := guardFocus(frontPID, pid, frontAppPID, bringToFront, time.Sleep)
			out.FocusPreserved, out.FocusRestored = !rep.Stolen, rep.Restored
			switch {
			case rep.Restored:
				note += "; the app took focus and it was given back"
			case rep.Stolen:
				note += "; the app took focus"
			}
		}
		out.FrontAppAfter = currentFrontAppIdentifier()
		if note = strings.TrimPrefix(note, "; "); note != "" {
			out.Note = delivery + ": " + note
		}
		return out, err
	}
	failed := func(err error) (ActionOutcome, error) { return finish(DeliveryFailed, "", err) }

	if err != nil {
		return failed(err)
	}
	label := appName
	if label == "" {
		label = fmt.Sprintf("pid:%d", pid)
	}

	kind := strings.ToLower(strings.TrimSpace(act.Kind))
	ref := strings.TrimSpace(act.Ref)

	var cached axNode
	var cachedRoot uintptr
	var hasCachedRef bool
	if ref != "" {
		cached, cachedRoot, hasCachedRef = lookupCachedRef(pid, ref)
		defer func() {
			if cached.handle != 0 {
				cfRelease(cached.handle)
			}
			if cachedRoot != 0 {
				cfRelease(cachedRoot)
			}
		}()
		if !hasCachedRef {
			return failed(fmt.Errorf("macos: element ref %q not found in AX cache for %s (call InspectAppAX first)", ref, label))
		}
	}

	// Path 1: Direct in-process Accessibility action (0 cursor movement, 0 focus steal).
	if ref != "" && (kind == "ax_press" || kind == "ax_confirm" || kind == "ax_set_value" ||
		(kind == "click" && slices.Contains(cached.meta.Actions, "AXPress"))) {
		if !AccessibilityGranted() {
			return failed(fmt.Errorf("macos: accessibility permission required: %w", os.ErrPermission))
		}
		if !axReady() {
			return failed(errors.New("macos: ApplicationServices AX symbols unavailable"))
		}

		var axErr error
		var note string
		delivery := DeliveryUnverified
		fallthroughToCGClick := false

		pool(func() {
			targetElem := cached.handle
			if targetElem == 0 {
				axErr = fmt.Errorf("macos: cached AXUIElementRef for %s is no longer valid", ref)
				return
			}

			switch kind {
			case "ax_press", "click":
				toggles := toggleAXRoles[cached.meta.Role]
				var before string
				if toggles {
					before = axCopyString(targetElem, "AXValue")
				}
				rc := axPerformNamedAction(targetElem, "AXPress")
				if rc != axErrorSuccess && cachedRoot != 0 {
					// The app may have rebuilt the object. Press what is at the same
					// place now only if it is still recognizably the same element.
					if again := resolveElementFromPath(cachedRoot, cached.path); again != 0 {
						if axCopyString(again, "AXRole") == cached.meta.Role &&
							truncateAXField(axCopyString(again, "AXTitle"), 140) == cached.meta.Title {
							rc = axPerformNamedAction(again, "AXPress")
						}
						cfRelease(again)
					}
				}
				if rc == axErrorSuccess {
					sent = true
					note = fmt.Sprintf("AXPress %s on %s", ref, label)
					if toggles && before != "" {
						delivery = pollDelivery(
							func() axText { return axText{s: axCopyString(targetElem, "AXValue"), ok: true} },
							func(after axText) string {
								if after.s != "" && after.s != before {
									return DeliveryVerified
								}
								return DeliveryUnverified
							}, time.Sleep)
					}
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
				sent = true
				note = fmt.Sprintf("AXConfirm %s on %s", ref, label)

			case "ax_set_value":
				if kCFBooleanTrueRef != 0 {
					_ = axSetAttr(targetElem, "AXFocused", kCFBooleanTrueRef)
				}
				before := readValue(targetElem)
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
				sent = true
				delivery = pollDelivery(
					func() axText { return readValue(targetElem) },
					func(after axText) string { return classifySetValue(before, after, act.Text) }, time.Sleep)
				note = fmt.Sprintf("AXValue set on %s (%s)", ref, label)
				if delivery == DeliveryFailed {
					note += ", but the value read back is unchanged"
				}
			}
		})

		if axErr != nil {
			return failed(axErr)
		}
		if !fallthroughToCGClick {
			return finish(delivery, note, nil)
		}
	}

	// Path 2: Synthetic CGEvent posted directly via CGEventPostToPid without app activation.
	loadComputerUseCG()
	if cgEventPostToPid == nil {
		return failed(errors.New("macos: CGEventPostToPid symbol unavailable"))
	}

	frames := WindowBounds()
	win, hasWin := selectAppPrimaryWindow(pid, frames)
	shot, hasShot := lastWindowShot(pid)
	if hasShot && strings.EqualFold(strings.TrimSpace(act.CoordSpace), "screenshot1280") {
		// The coordinates belong to the window in the screenshot, which may no
		// longer be the front one.
		for _, f := range frames {
			if f.Number == shot.winID && f.PID == pid {
				win, hasWin = f, true
				break
			}
		}
	}
	if shot.winID != win.Number {
		shot = windowShot{}
	}

	resolvePoint := func() (cgPoint, error) {
		if hasCachedRef {
			x, y, w, h := cached.meta.X, cached.meta.Y, cached.meta.W, cached.meta.H
			if cached.handle != 0 && AccessibilityGranted() && axReady() {
				// The window may have moved or scrolled since the inspection.
				pool(func() {
					pos, okPos := axCopyPosition(cached.handle)
					sz, okSize := axCopySize(cached.handle)
					if okPos && okSize && sz.W > 0 && sz.H > 0 {
						x, y, w, h = pos.X, pos.Y, sz.W, sz.H
					}
				})
			}
			if w > 0 && h > 0 {
				return cgPoint{X: x + w*0.5, Y: y + h*0.5}, nil
			}
		}
		if !hasWin && strings.ToLower(strings.TrimSpace(act.CoordSpace)) != "screen" {
			return cgPoint{}, fmt.Errorf("macos: no on-screen window bounds found for %s", label)
		}
		sx, sy, err := resolveActionScreenPoint(act, win.X, win.Y, win.W, win.H, shot.shotW, shot.shotH)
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
				return failed(fmt.Errorf("macos: unknown modifier %q", m))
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
		sent = true
		return nil
	}

	switch kind {
	case "click":
		pt, err := resolvePoint()
		if err != nil {
			return failed(err)
		}
		if err := postMouseClick(pt, cgEventLeftMouseDown, cgEventLeftMouseUp, cgMouseButtonLeft, 1); err != nil {
			return failed(err)
		}
		return finish(DeliveryUnverified, fmt.Sprintf("CGEventPostToPid click (%.1f, %.1f) -> %s", pt.X, pt.Y, label), nil)

	case "double_click":
		pt, err := resolvePoint()
		if err != nil {
			return failed(err)
		}
		if err := postMouseClick(pt, cgEventLeftMouseDown, cgEventLeftMouseUp, cgMouseButtonLeft, 1); err != nil {
			return failed(err)
		}
		if err := postMouseClick(pt, cgEventLeftMouseDown, cgEventLeftMouseUp, cgMouseButtonLeft, 2); err != nil {
			return failed(err)
		}
		return finish(DeliveryUnverified, fmt.Sprintf("CGEventPostToPid double_click (%.1f, %.1f) -> %s", pt.X, pt.Y, label), nil)

	case "right_click":
		pt, err := resolvePoint()
		if err != nil {
			return failed(err)
		}
		if err := postMouseClick(pt, cgEventRightMouseDown, cgEventRightMouseUp, cgMouseButtonRight, 1); err != nil {
			return failed(err)
		}
		return finish(DeliveryUnverified, fmt.Sprintf("CGEventPostToPid right_click (%.1f, %.1f) -> %s", pt.X, pt.Y, label), nil)

	case "type_text":
		if cgEventCreateKeyboardEvent == nil || cgEventKeyboardSetUnicodeString == nil {
			return failed(errors.New("macos: CGEvent keyboard unicode functions unavailable"))
		}
		if act.Text == "" {
			return finish(DeliverySuppressed, fmt.Sprintf("type_text with empty text sends nothing to %s", label), nil)
		}
		// The field the text should land in, to read it back afterwards.
		var field uintptr
		if AccessibilityGranted() && axReady() && cfRetain != nil {
			if cached.handle != 0 {
				field = cfRetain(cached.handle)
				pool(func() { _ = axSetAttr(field, "AXFocused", kCFBooleanTrueRef) })
			} else {
				field = focusedElement(pid)
			}
		}
		if field != 0 {
			defer cfRelease(field)
		}
		before := readValue(field)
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
				return failed(fmt.Errorf("macos: failed to create unicode keyboard CGEvent after %d of %d runes", i, len(runes)))
			}
			cgEventKeyboardSetUnicodeString(down, uintptr(len(u16)), &u16[0])
			cgEventKeyboardSetUnicodeString(up, uintptr(len(u16)), &u16[0])
			runtime.KeepAlive(u16)
			cgEventPostToPid(int32(pid), down)
			cgEventPostToPid(int32(pid), up)
			sent = true
			cfRelease(down)
			cfRelease(up)
		}
		delivery := DeliveryUnverified
		if before.ok {
			delivery = pollDelivery(
				func() axText { return readValue(field) },
				func(after axText) string { return classifyTypedText(before, after, act.Text) }, time.Sleep)
		}
		note := fmt.Sprintf("CGEventPostToPid type_text (%d runes) -> %s", len(runes), label)
		if delivery == DeliveryFailed {
			note += ", but the focused field did not change"
		}
		return finish(delivery, note, nil)

	case "key_combo":
		if cgEventCreateKeyboardEvent == nil {
			return failed(errors.New("macos: CGEventCreateKeyboardEvent unavailable"))
		}
		code, flags, err := resolveKeyCombo(act.Key, act.Modifiers)
		if err != nil {
			return failed(err)
		}
		if flags&(cgEventFlagCommand|cgEventFlagControl) != 0 && frontPID != pid {
			// A background app drops posted key equivalents, or beeps at each one.
			// Its menu item for the chord can still be pressed.
			switch m := pressMenuShortcut(pid, code, flags); {
			case !m.found:
				return finish(DeliverySuppressed, fmt.Sprintf("%s is in the background and no menu item of it has the shortcut %s; nothing was sent. Use desktop_inspect and ax_press instead of retrying", label, act.Key), nil)
			case !m.enabled:
				return finish(DeliverySuppressed, fmt.Sprintf("menu item %q of %s is disabled; nothing was sent", m.path, label), nil)
			case m.rc != axErrorSuccess:
				return failed(fmt.Errorf("macos: AXPress on menu item %q of %s failed (AXError %d)", m.path, label, m.rc))
			default:
				sent = true
				return finish(DeliveryUnverified, fmt.Sprintf("key_combo (%s) pressed menu item %q of %s", act.Key, m.path, label), nil)
			}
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
			return failed(errors.New("macos: failed to create key_combo CGEvent"))
		}
		defer cfRelease(down)
		defer cfRelease(up)

		if flags != 0 && cgEventSetFlags != nil {
			cgEventSetFlags(down, flags)
			cgEventSetFlags(up, flags)
		}
		cgEventPostToPid(int32(pid), down)
		cgEventPostToPid(int32(pid), up)
		sent = true
		return finish(DeliveryUnverified, fmt.Sprintf("CGEventPostToPid key_combo (%s) -> %s", act.Key, label), nil)

	case "scroll":
		if cgEventCreateScrollWheelEvent2 == nil {
			return failed(errors.New("macos: CGEventCreateScrollWheelEvent2 unavailable"))
		}
		ev := cgEventCreateScrollWheelEvent2(src, cgScrollUnitPixel, 2, act.DeltaY, act.DeltaX, 0)
		if ev == 0 {
			return failed(errors.New("macos: failed to create scroll CGEvent"))
		}
		defer cfRelease(ev)

		if cgEventSetLocation != nil {
			if pt, ptErr := resolvePoint(); ptErr == nil {
				cgEventSetLocation(ev, pt)
			}
		}
		cgEventPostToPid(int32(pid), ev)
		sent = true
		return finish(DeliveryUnverified, fmt.Sprintf("CGEventPostToPid scroll (%d, %d) -> %s", act.DeltaX, act.DeltaY, label), nil)

	default:
		return failed(fmt.Errorf("macos: unsupported background action kind %q", act.Kind))
	}
}

// CaptureAppWindow1280 captures the target application's primary on-screen
// window without activating it, in memory when possible, and downscales to
// maxWidth = 1280 using CatmullRom resampling, returning crisp PNG bytes.
func CaptureAppWindow1280(appOrBundleOrPID string) (pngBytes []byte, width int, height int, err error) {
	pid, _, appName, err := resolveAllowedTarget(appOrBundleOrPID)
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

	const maxWidth = 1280
	if img, ok := captureWindowPixels(win.Number); ok {
		if img.Bounds().Dx() > maxWidth {
			img = downscaleImage(img, maxWidth)
		}
		pngBytes, err = encodePNGFast(img)
		width, height = img.Bounds().Dx(), img.Bounds().Dy()
	} else {
		var raw []byte
		if raw, err = captureWindowPNGWithTool(win.Number); err == nil {
			pngBytes, width, height, err = downscalePNGMaxWidth(raw, maxWidth)
		}
	}
	if err != nil {
		return nil, 0, 0, err
	}
	rememberWindowShot(pid, windowShot{winID: win.Number, shotW: width, shotH: height})
	return pngBytes, width, height, nil
}

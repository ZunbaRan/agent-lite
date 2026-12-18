//go:build darwin

package macos

import (
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

const (
	cgEventSourceStateHIDSystem int32  = 1  // kCGEventSourceStateHIDSystemState
	cgEventTypeLeftMouseDown    uint32 = 1  // kCGEventLeftMouseDown
	cgEventTypeKeyDown          uint32 = 10 // kCGEventKeyDown
	doubleTapPollInterval              = 25 * time.Millisecond
)

var (
	hotkeyOnce                      sync.Once
	cgEventSourceFlagsState         func(stateID int32) uint64
	cgEventSourceCounterForEventTyp func(stateID int32, eventType uint32) uint32
)

func loadHotkeyCG() {
	load()
	hotkeyOnce.Do(func() {
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_GLOBAL)
		if err != nil {
			return
		}
		if sym, err := purego.Dlsym(cg, "CGEventSourceFlagsState"); err == nil && sym != 0 {
			purego.RegisterFunc(&cgEventSourceFlagsState, sym)
		}
		if sym, err := purego.Dlsym(cg, "CGEventSourceCounterForEventType"); err == nil && sym != 0 {
			purego.RegisterFunc(&cgEventSourceCounterForEventTyp, sym)
		}
	})
}

// WatchDoubleTapCmd polls CoreGraphics HID modifier flags and keyDown/mouseDown
// event counters every 25ms in a pure-Go background goroutine to detect two
// clean solo Command (⌘) taps completed within 340ms without any ObjC block FFI.
func WatchDoubleTapCmd(onTrigger func()) (stop func()) {
	loadHotkeyCG()
	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stop = func() {
		stopOnce.Do(func() {
			close(stopCh)
		})
	}
	if cgEventSourceFlagsState == nil || cgEventSourceCounterForEventTyp == nil {
		return stop
	}

	initFlags := cgEventSourceFlagsState(cgEventSourceStateHIDSystem)
	det := doubleTapCmdDetector{
		waitAllUp: (initFlags & (cgEventFlagCommand | cgEventDisallowedMods)) != 0,
	}

	go func() {
		ticker := time.NewTicker(doubleTapPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case now := <-ticker.C:
				flags := cgEventSourceFlagsState(cgEventSourceStateHIDSystem)
				keys := cgEventSourceCounterForEventTyp(cgEventSourceStateHIDSystem, cgEventTypeKeyDown)
				mice := cgEventSourceCounterForEventTyp(cgEventSourceStateHIDSystem, cgEventTypeLeftMouseDown)
				if det.step(now, flags, keys, mice) && onTrigger != nil {
					go onTrigger()
				}
			}
		}
	}()

	return stop
}

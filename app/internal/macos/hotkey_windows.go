//go:build windows

package macos

import (
	"sync"
	"time"
)

const (
	doubleTapPollInterval = 25 * time.Millisecond
	doubleTapCtrlWindow   = 360 * time.Millisecond

	vkShift   = 0x10
	vkControl = 0x11
	vkMenu    = 0x12 // Alt
	vkLWin    = 0x5B
	vkRWin    = 0x5C
)

// WatchDoubleTapCmd calls onTrigger when Ctrl, which takes Command's place
// here, is tapped twice within 360ms with no other key or mouse button.
func WatchDoubleTapCmd(onTrigger func()) (stop func()) {
	done := make(chan struct{})
	go func() {
		// A Ctrl already held when watching starts is no tap.
		det := doubleTapCmdDetector{window: doubleTapCtrlWindow, waitAllUp: true}
		var others uint32 // samples in which another key was pressed
		ticker := time.NewTicker(doubleTapPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-ticker.C:
				flags := doubleTapFlags()
				// The other keys matter only while taps are under way.
				if flags&cgEventFlagCommand != 0 || det.state != dtCmdIdle {
					if otherInput() {
						others++
					}
				}
				if det.step(now, flags, others, 0) && onTrigger != nil {
					go onTrigger()
				}
			}
		}
	}()
	return sync.OnceFunc(func() { close(done) })
}

// doubleTapFlags is the modifiers held, in the detector's terms: Ctrl as the
// key tapped, and Alt, Shift and Win as the ones that spoil it.
func doubleTapFlags() (flags uint64) {
	if keyDown(vkControl) {
		flags |= cgEventFlagCommand
	}
	for _, vk := range []int{vkMenu, vkShift, vkLWin, vkRWin} {
		if keyDown(vk) {
			flags |= cgEventFlagShift
		}
	}
	return flags
}

// otherInput reports whether any key but the modifiers, or a mouse button, is
// down or was pressed since it was last asked.
func otherInput() bool {
	pressed := false
	for vk := vkLButton; vk < 0xFF; vk++ {
		switch {
		case vk >= vkShift && vk <= vkMenu, vk >= 0xA0 && vk <= 0xA5, vk == vkLWin, vk == vkRWin:
			continue
		}
		// Every key is read, so that each one's "since last asked" bit is
		// cleared before the next tap.
		if r, _, _ := procGetAsyncKeyState.Call(uintptr(vk)); r&0x8001 != 0 {
			pressed = true
		}
	}
	return pressed
}

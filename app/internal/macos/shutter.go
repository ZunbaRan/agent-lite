package macos

import (
	"encoding/binary"
	"math"
	"sync"
	"time"
)

const (
	shutterSampleRate  = 44100
	shutterDurationSec = 0.095

	cgEventFlagShift   uint64 = 1 << 17 // kCGEventFlagMaskShift
	cgEventFlagControl uint64 = 1 << 18 // kCGEventFlagMaskControl
	cgEventFlagOption  uint64 = 1 << 19 // kCGEventFlagMaskAlternate
	cgEventFlagCommand uint64 = 1 << 20 // kCGEventFlagMaskCommand

	cgEventDisallowedMods = cgEventFlagShift | cgEventFlagControl | cgEventFlagOption
	doubleTapCmdWindow    = 340 * time.Millisecond
)

var (
	shutterWAVOnce sync.Once
	shutterWAVData []byte
)

// SynthesizeShutterWAV generates a pure-Go 44.1 kHz 16-bit mono PCM WAV (~95ms)
// synthesized from 5 damped harmonics plus an exponential mechanical click burst,
// clamped cleanly without clipping.
func SynthesizeShutterWAV() []byte {
	shutterWAVOnce.Do(func() {
		shutterWAVData = buildShutterWAV()
	})
	out := make([]byte, len(shutterWAVData))
	copy(out, shutterWAVData)
	return out
}

func buildShutterWAV() []byte {
	type harmonic struct {
		freq  float64
		amp   float64
		decay float64
	}
	harmonics := [5]harmonic{
		{freq: 880.0, amp: 0.34, decay: 11.0},
		{freq: 1320.5, amp: 0.22, decay: 17.0},
		{freq: 1761.2, amp: 0.16, decay: 22.0},
		{freq: 2637.4, amp: 0.10, decay: 30.0},
		{freq: 4434.1, amp: 0.05, decay: 50.0},
	}

	numSamples := int(math.Round(shutterSampleRate * shutterDurationSec))
	dataSize := numSamples * 2
	buf := make([]byte, 44+dataSize)

	// RIFF/WAVE header (44 bytes).
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataSize))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)                        // PCM fmt chunk length
	binary.LittleEndian.PutUint16(buf[20:22], 1)                         // AudioFormat = 1 (PCM)
	binary.LittleEndian.PutUint16(buf[22:24], 1)                         // NumChannels = 1 (mono)
	binary.LittleEndian.PutUint32(buf[24:28], uint32(shutterSampleRate)) // SampleRate = 44100
	binary.LittleEndian.PutUint32(buf[28:32], uint32(shutterSampleRate*2))
	binary.LittleEndian.PutUint16(buf[32:34], 2)  // BlockAlign = 2 bytes
	binary.LittleEndian.PutUint16(buf[34:36], 16) // BitsPerSample = 16
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataSize))

	fadeOutStart := shutterDurationSec - 0.005
	for i := 0; i < numSamples; i++ {
		t := float64(i) / float64(shutterSampleRate)

		var v float64
		for _, h := range harmonics {
			v += h.amp * math.Sin(2*math.Pi*h.freq*t) * math.Exp(-h.decay*t)
		}

		// Deterministic fast click burst envelope math.Exp(-260*t).
		noise := deterministicSampleNoise(uint32(i))
		clickCarrier := 0.65*math.Sin(2*math.Pi*5850.0*t) + 0.35*noise
		v += 0.11 * clickCarrier * math.Exp(-260.0*t)

		// Smooth final 5ms cosine fade-out to eliminate end-of-buffer DC pop.
		if t > fadeOutStart {
			u := (t - fadeOutStart) / (shutterDurationSec - fadeOutStart)
			if u > 1 {
				u = 1
			}
			v *= 0.5 * (1 + math.Cos(math.Pi*u))
		}

		// Clamp without flat-top clipping at int16 extremes.
		if v > 0.98 {
			v = 0.98
		} else if v < -0.98 {
			v = -0.98
		}

		pcm := int16(math.Round(v * 32767.0))
		binary.LittleEndian.PutUint16(buf[44+i*2:44+i*2+2], uint16(pcm))
	}

	return buf
}

func deterministicSampleNoise(x uint32) float64 {
	x ^= x << 13
	x ^= x >> 17
	x ^= x << 5
	x *= 0x9e3779b1
	return (float64(x&0xffff)/32767.5 - 1.0)
}

type dtCmdState uint8

const (
	dtCmdIdle dtCmdState = iota
	dtCmdFirstDown
	dtCmdFirstUp
	dtCmdSecondDown
)

// doubleTapCmdDetector is a pure-Go deterministic edge detector for two clean
// solo Command (⌘) press-and-release taps completed within 340ms (or window,
// where set) with zero intervening keyDown or mouseDown events.
type doubleTapCmdDetector struct {
	window        time.Duration
	state         dtCmdState
	waitAllUp     bool
	seqStart      time.Time
	baseKeyDown   uint32
	baseMouseDown uint32
}

func (d *doubleTapCmdDetector) abort(requireRelease bool) {
	d.state = dtCmdIdle
	d.waitAllUp = requireRelease
}

func (d *doubleTapCmdDetector) limit() time.Duration {
	if d.window > 0 {
		return d.window
	}
	return doubleTapCmdWindow
}

func (d *doubleTapCmdDetector) step(now time.Time, flags uint64, keyDownCount, mouseDownCount uint32) bool {
	cmdDown := (flags & cgEventFlagCommand) != 0
	badMods := (flags & cgEventDisallowedMods) != 0

	if d.waitAllUp {
		if !cmdDown && !badMods {
			d.waitAllUp = false
		}
		return false
	}

	// If the first tap expired while Command was already released, return to idle
	// before evaluating this sample so a new Command press starts a fresh sequence.
	if d.state == dtCmdFirstUp && now.Sub(d.seqStart) > d.limit() {
		d.state = dtCmdIdle
	}

	switch d.state {
	case dtCmdIdle:
		if badMods {
			if cmdDown {
				d.waitAllUp = true
			}
			return false
		}
		if cmdDown {
			d.state = dtCmdFirstDown
			d.seqStart = now
			d.baseKeyDown = keyDownCount
			d.baseMouseDown = mouseDownCount
		}
		return false

	case dtCmdFirstDown:
		if badMods || keyDownCount != d.baseKeyDown || mouseDownCount != d.baseMouseDown || now.Sub(d.seqStart) > d.limit() {
			d.abort(cmdDown || badMods)
			return false
		}
		if !cmdDown {
			d.state = dtCmdFirstUp
		}
		return false

	case dtCmdFirstUp:
		if badMods || keyDownCount != d.baseKeyDown || mouseDownCount != d.baseMouseDown {
			d.abort(cmdDown || badMods)
			return false
		}
		if cmdDown {
			d.state = dtCmdSecondDown
		}
		return false

	case dtCmdSecondDown:
		if badMods || keyDownCount != d.baseKeyDown || mouseDownCount != d.baseMouseDown || now.Sub(d.seqStart) > d.limit() {
			d.abort(cmdDown || badMods)
			return false
		}
		if !cmdDown {
			d.state = dtCmdIdle
			d.waitAllUp = false
			return true
		}
		return false
	}

	return false
}

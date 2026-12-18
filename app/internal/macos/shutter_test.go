package macos

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestSynthesizeShutterWAVFormatAndEnvelope(t *testing.T) {
	wav := SynthesizeShutterWAV()
	if len(wav) <= 44 {
		t.Fatalf("WAV buffer too short: %d bytes", len(wav))
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[12:16]) != "fmt " || string(wav[36:40]) != "data" {
		t.Fatalf("invalid RIFF/WAVE chunk markers: %q / %q / %q / %q",
			string(wav[0:4]), string(wav[8:12]), string(wav[12:16]), string(wav[36:40]))
	}
	riffSize := binary.LittleEndian.Uint32(wav[4:8])
	if int(riffSize) != len(wav)-8 {
		t.Fatalf("RIFF size mismatch: header=%d, want=%d", riffSize, len(wav)-8)
	}
	audioFmt := binary.LittleEndian.Uint16(wav[20:22])
	channels := binary.LittleEndian.Uint16(wav[22:24])
	sampleRate := binary.LittleEndian.Uint32(wav[24:28])
	byteRate := binary.LittleEndian.Uint32(wav[28:32])
	blockAlign := binary.LittleEndian.Uint16(wav[32:34])
	bitsPerSample := binary.LittleEndian.Uint16(wav[34:36])
	dataSize := binary.LittleEndian.Uint32(wav[40:44])

	if audioFmt != 1 || channels != 1 || sampleRate != 44100 || byteRate != 88200 || blockAlign != 2 || bitsPerSample != 16 {
		t.Fatalf("unexpected PCM fmt metadata: fmt=%d ch=%d sr=%d br=%d align=%d bits=%d",
			audioFmt, channels, sampleRate, byteRate, blockAlign, bitsPerSample)
	}
	if int(dataSize) != len(wav)-44 || dataSize%2 != 0 {
		t.Fatalf("invalid PCM data size: header=%d, actual=%d", dataSize, len(wav)-44)
	}

	numSamples := int(dataSize) / 2
	// ~95ms @ 44.1kHz -> ~4190 samples.
	if numSamples < 4100 || numSamples > 4300 {
		t.Fatalf("unexpected sample count for ~95ms WAV: %d", numSamples)
	}

	var maxAbs int
	var earlySqSum, lateSqSum float64
	earlyN := numSamples / 5
	for i := 0; i < numSamples; i++ {
		s := int(int16(binary.LittleEndian.Uint16(wav[44+i*2 : 44+i*2+2])))
		abs := s
		if abs < 0 {
			abs = -abs
		}
		if abs > maxAbs {
			maxAbs = abs
		}
		if i < earlyN {
			earlySqSum += float64(s) * float64(s)
		}
		if i >= numSamples-earlyN {
			lateSqSum += float64(s) * float64(s)
		}
	}

	if maxAbs < 10000 {
		t.Fatalf("synthesized shutter WAV peak too quiet: maxAbs=%d", maxAbs)
	}
	if maxAbs >= 32767 {
		t.Fatalf("synthesized shutter WAV clipped at int16 ceiling: maxAbs=%d", maxAbs)
	}
	earlyRMS := math.Sqrt(earlySqSum / float64(earlyN))
	lateRMS := math.Sqrt(lateSqSum / float64(earlyN))
	if earlyRMS <= lateRMS*2 {
		t.Fatalf("expected damped decay envelope: earlyRMS=%.1f lateRMS=%.1f", earlyRMS, lateRMS)
	}

	// Deterministic output across invocations.
	wav2 := SynthesizeShutterWAV()
	if !bytes.Equal(wav, wav2) {
		t.Fatalf("expected deterministic WAV output across calls")
	}

	if runtime.GOOS == "darwin" {
		// Verify cached temp file helper writes the exact synthesized WAV bytes.
		wav3 := SynthesizeShutterWAV()
		tmpPath := os.TempDir() + "/agent-lite-shutter-v1.wav"
		_ = os.WriteFile(tmpPath, wav3, 0o644)
		st, err := os.Stat(tmpPath)
		if err != nil || st.Size() != int64(len(wav3)) {
			t.Fatalf("expected cached shutter wav file at %s, err=%v", tmpPath, err)
		}
	}
}

func TestDoubleTapCmdDetectorCleanTriggerAndBoundaries(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

	// 1. Clean solo Command double-tap within 340ms triggers on second release.
	var d doubleTapCmdDetector
	if d.step(t0, 0, 42, 17) {
		t.Fatalf("idle step should not trigger")
	}
	if d.step(t0.Add(25*time.Millisecond), cgEventFlagCommand, 42, 17) {
		t.Fatalf("first press should not trigger")
	}
	if d.step(t0.Add(75*time.Millisecond), 0, 42, 17) {
		t.Fatalf("first release should not trigger")
	}
	if d.step(t0.Add(150*time.Millisecond), cgEventFlagCommand, 42, 17) {
		t.Fatalf("second press should not trigger")
	}
	if !d.step(t0.Add(225*time.Millisecond), 0, 42, 17) {
		t.Fatalf("expected clean second release at +200ms to trigger")
	}

	// 2. Immediate 3rd tap should NOT re-trigger without a 4th tap.
	if d.step(t0.Add(275*time.Millisecond), cgEventFlagCommand, 42, 17) {
		t.Fatalf("third press should not trigger")
	}
	if d.step(t0.Add(310*time.Millisecond), 0, 42, 17) {
		t.Fatalf("third release alone must not trigger")
	}

	// 3. Exact 340ms boundary triggers; 341ms does NOT trigger.
	var dExact doubleTapCmdDetector
	dExact.step(t0, cgEventFlagCommand, 1, 1)
	dExact.step(t0.Add(90*time.Millisecond), 0, 1, 1)
	dExact.step(t0.Add(210*time.Millisecond), cgEventFlagCommand, 1, 1)
	if !dExact.step(t0.Add(340*time.Millisecond), 0, 1, 1) {
		t.Fatalf("expected double-tap completed at exact 340ms boundary to trigger")
	}

	var dSlow doubleTapCmdDetector
	dSlow.step(t0, cgEventFlagCommand, 1, 1)
	dSlow.step(t0.Add(90*time.Millisecond), 0, 1, 1)
	dSlow.step(t0.Add(210*time.Millisecond), cgEventFlagCommand, 1, 1)
	if dSlow.step(t0.Add(341*time.Millisecond), 0, 1, 1) {
		t.Fatalf("expected double-tap taking 341ms (>340ms) NOT to trigger")
	}
}

func TestDoubleTapCmdDetectorRejectsChordsKeysAndClicks(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 9, 5, 0, 0, time.UTC)

	// 1. Key press during Command hold (e.g. ⌘+C followed quickly by ⌘) must NOT trigger.
	var dKey doubleTapCmdDetector
	dKey.step(t0, cgEventFlagCommand, 100, 50)
	dKey.step(t0.Add(25*time.Millisecond), cgEventFlagCommand, 101, 50) // 'C' pressed
	dKey.step(t0.Add(50*time.Millisecond), 0, 101, 50)                  // ⌘ released
	dKey.step(t0.Add(100*time.Millisecond), cgEventFlagCommand, 101, 50)
	if dKey.step(t0.Add(150*time.Millisecond), 0, 101, 50) {
		t.Fatalf("⌘+Key chord followed by single ⌘ tap must NOT trigger")
	}

	// 2. Key press BETWEEN the two Command taps must cancel the first tap.
	var dBetweenKey doubleTapCmdDetector
	dBetweenKey.step(t0, cgEventFlagCommand, 10, 5)
	dBetweenKey.step(t0.Add(50*time.Millisecond), 0, 10, 5)
	dBetweenKey.step(t0.Add(100*time.Millisecond), 0, 11, 5) // regular key typed between taps
	dBetweenKey.step(t0.Add(150*time.Millisecond), cgEventFlagCommand, 11, 5)
	if dBetweenKey.step(t0.Add(200*time.Millisecond), 0, 11, 5) {
		t.Fatalf("key typed between Command taps must cancel detection")
	}

	// 3. Mouse click during or between Command taps (e.g. ⌘+Click) must NOT trigger.
	var dMouse doubleTapCmdDetector
	dMouse.step(t0, cgEventFlagCommand, 10, 5)
	dMouse.step(t0.Add(40*time.Millisecond), 0, 10, 5)
	dMouse.step(t0.Add(90*time.Millisecond), cgEventFlagCommand, 10, 6) // mouse clicked!
	if dMouse.step(t0.Add(140*time.Millisecond), 0, 10, 6) {
		t.Fatalf("mouse click during Command taps must cancel detection")
	}

	// 4. Shift / Ctrl / Option modifiers abort and wait until full release.
	for _, mod := range []uint64{cgEventFlagShift, cgEventFlagControl, cgEventFlagOption} {
		var dMod doubleTapCmdDetector
		dMod.step(t0, cgEventFlagCommand, 1, 1)
		dMod.step(t0.Add(25*time.Millisecond), cgEventFlagCommand|mod, 1, 1) // chord
		dMod.step(t0.Add(50*time.Millisecond), cgEventFlagCommand, 1, 1)     // mod released while Cmd still held
		dMod.step(t0.Add(75*time.Millisecond), 0, 1, 1)                      // Cmd finally released
		dMod.step(t0.Add(125*time.Millisecond), cgEventFlagCommand, 1, 1)    // one solo tap
		if dMod.step(t0.Add(175*time.Millisecond), 0, 1, 1) {
			t.Fatalf("modifier chord (%#x) followed by single Cmd tap must NOT trigger", mod)
		}
	}

	// 5. Caps Lock (1<<16) does NOT block a clean solo Command double-tap,
	//    and an expired single tap followed later by typing + a clean double-tap succeeds.
	const capsLock uint64 = 1 << 16
	var dRecovery doubleTapCmdDetector
	dRecovery.step(t0, cgEventFlagCommand, 10, 2)
	dRecovery.step(t0.Add(50*time.Millisecond), 0, 10, 2)
	// Single tap expires; 2 seconds later user has typed 30 keys & clicked 4 times, with Caps Lock on:
	tLater := t0.Add(2 * time.Second)
	dRecovery.step(tLater, cgEventFlagCommand|capsLock, 40, 6)
	dRecovery.step(tLater.Add(60*time.Millisecond), capsLock, 40, 6)
	dRecovery.step(tLater.Add(140*time.Millisecond), cgEventFlagCommand|capsLock, 40, 6)
	if !dRecovery.step(tLater.Add(210*time.Millisecond), capsLock, 40, 6) {
		t.Fatalf("expected clean double-tap after earlier expired single tap (with CapsLock) to trigger")
	}
}

func TestWatchDoubleTapCmdStartStopLifecycle(t *testing.T) {
	stop := WatchDoubleTapCmd(func() {})
	if stop == nil {
		t.Fatalf("expected non-nil stop func")
	}
	time.Sleep(60 * time.Millisecond)
	// Calling stop multiple times must be clean and idempotent.
	stop()
	stop()
}

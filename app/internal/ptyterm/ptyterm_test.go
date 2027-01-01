package ptyterm

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func waitForOutput(t *testing.T, s *Session, needle string, timeout time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		lines := s.SnapshotLines(200)
		joined := strings.Join(lines, "\n")
		if strings.Contains(joined, needle) {
			return joined
		}
		time.Sleep(25 * time.Millisecond)
	}
	lines := s.SnapshotLines(200)
	t.Fatalf("timed out waiting for %q in PTY output; got:\n%s", needle, strings.Join(lines, "\n"))
	return ""
}

func TestAnsiLineBufferStrippingAndRing(t *testing.T) {
	b := newAnsiLineBuffer(3)
	var reportedCwd string
	b.onOSC7 = func(p string) { reportedCwd = p }

	// Feed split ANSI CSI colors, OSC title, OSC 7 cwd, carriage return overwrite, and UTF-8 split across writes.
	chunks := [][]byte{
		[]byte("\x1b[1;32mhello\x1b["),
		[]byte("0m world\r\n"),
		[]byte("\x1b]0;Window Title\x07\x1b]7;file://localhost/tmp/my%20dir\x1b\\"),
		[]byte("progress 10%\rprogress 100%\n"),
		[]byte("中文"),
		[]byte{0xe6, 0xb5}, // first 2 bytes of '测'
		[]byte{0x8b, '\n'}, // last byte of '测' + newline
		[]byte("line4\n"),
		[]byte("tail"),
	}
	for _, c := range chunks {
		b.write(c)
	}

	if reportedCwd != "/tmp/my dir" {
		t.Fatalf("OSC-7 cwd mismatch: got %q want %q", reportedCwd, "/tmp/my dir")
	}

	got := b.snapshot(10)
	// Max stored completed lines = 3 ("progress 100%", "中文测", "line4") + partial "tail"
	want := []string{"progress 100%", "中文测", "line4", "tail"}
	if len(got) != len(want) {
		t.Fatalf("snapshot len mismatch: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("line %d mismatch: got %q want %q", i, got[i], want[i])
		}
	}

	limited := b.snapshot(2)
	if len(limited) != 2 || limited[0] != "line4" || limited[1] != "tail" {
		t.Fatalf("limited snapshot mismatch: got %v", limited)
	}
}

// ConPTY moves the cursor where a Unix PTY passes on spaces and newlines.
func TestAnsiLineBufferFollowsConPTYCursor(t *testing.T) {
	b := newAnsiLineBuffer(20)
	b.screenRows = 4
	b.write([]byte("\x1b[?25l\x1b[2J\x1b[m\x1b[HName\x1b[4CSize\r\n"))
	b.write([]byte("PS> dix\x1b[2;7Hr\x1b[K"))   // PSReadLine correcting its line
	b.write([]byte("\x1b[4;1Hlast\r\nscrolled")) // over an empty row, then off the last
	b.write([]byte("\x1b[4;1H\x1b[3Xnew"))
	want := []string{"Name    Size", "PS> dir", "", "last", "newolled"}
	if got := b.snapshot(0); !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}

	plain := newAnsiLineBuffer(20)
	plain.write([]byte("a\x1b[4Cb\x1b[9;9Hc"))
	if got := plain.snapshot(0); !slices.Equal(got, []string{"abc"}) {
		t.Fatalf("a Unix PTY's lines changed: %q", got)
	}
}

func TestOSC7Dir(t *testing.T) {
	for _, c := range []struct{ goos, path, want string }{
		{"windows", "/C:/Users/me", `C:\Users\me`},
		{"windows", "/srv/x", "/srv/x"},
		{"darwin", "/C:/odd", "/C:/odd"},
	} {
		if got := osc7Dir(c.goos, c.path); got != c.want {
			t.Errorf("osc7Dir(%s, %q) = %q, want %q", c.goos, c.path, got, c.want)
		}
	}
}

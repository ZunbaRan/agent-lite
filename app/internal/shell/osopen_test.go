package shell

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestOpenersPerSystem(t *testing.T) {
	const link = "https://example.com/a?b=c&d=e"
	for _, c := range []struct {
		what string
		got  opener
		name string
		args []string
		raw  string
	}{
		{"mac url", urlOpener("darwin", link), "open", []string{link}, ""},
		{"windows url", urlOpener("windows", link), "rundll32.exe", []string{"url.dll,FileProtocolHandler", link}, ""},
		{"linux url", urlOpener("linux", link), "xdg-open", []string{link}, ""},
		{"mac path", pathOpener("darwin", "/a b"), "open", []string{"/a b"}, ""},
		{"windows path", pathOpener("windows", `C:\a b`), "explorer.exe", []string{`C:\a b`}, ""},
		{"mac reveal", revealOpener("darwin", "/a b/c"), "open", []string{"-R", "/a b/c"}, ""},
		{"windows reveal", revealOpener("windows", `C:/a b/c.txt`), "explorer.exe", []string{`/select,C:\a b\c.txt`}, `explorer.exe /select,"C:\a b\c.txt"`},
		{"linux reveal", revealOpener("linux", "/a/c"), "xdg-open", []string{filepath.Dir("/a/c")}, ""},
	} {
		if c.got.name != c.name || !slices.Equal(c.got.args, c.args) || c.got.raw != c.raw {
			t.Errorf("%s: %+v", c.what, c.got)
		}
	}
}

func TestOpenersRefuse(t *testing.T) {
	for _, raw := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "https://", "-a Calculator"} {
		if err := openExternalURL(raw); err == nil {
			t.Errorf("openExternalURL(%q) was let through", raw)
		}
	}
	missing := filepath.Join(t.TempDir(), "missing")
	for _, path := range []string{"", missing} {
		if err := openLocalPath(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("openLocalPath(%q): %v", path, err)
		}
		if err := revealInFileManager(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("revealInFileManager(%q): %v", path, err)
		}
	}
}

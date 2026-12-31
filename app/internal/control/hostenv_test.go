package control

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestIsBareLaunchdPath(t *testing.T) {
	if !isBareLaunchdPath("/usr/bin:/bin:/usr/sbin:/sbin") {
		t.Fatal("expected launchd default PATH to be detected as bare")
	}
	if !isBareLaunchdPath("") {
		t.Fatal("expected empty PATH to be detected as bare")
	}
	if isBareLaunchdPath("/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin") {
		t.Fatal("PATH containing /opt/homebrew/bin must not be classified as bare")
	}
}

func TestExtractSentinelPath(t *testing.T) {
	noisy := "Welcome to zsh!\n" + loginPathSentinelBegin + "/opt/homebrew/bin:/usr/bin:/bin" + loginPathSentinelEnd + "\nbye"
	got := extractSentinelPath(noisy)
	want := []string{"/opt/homebrew/bin", "/usr/bin", "/bin"}
	if !slices.Equal(got, want) {
		t.Fatalf("extractSentinelPath = %v, want %v", got, want)
	}
}

func TestBuildHydratedPathIncludesHomebrewAndUserToolchains(t *testing.T) {
	home := "/Users/tester"
	existing := map[string]bool{
		"/Users/tester/.local/bin":   true,
		"/Users/tester/go/bin":       true,
		"/opt/homebrew/bin":          true,
		"/opt/homebrew/sbin":         true,
		"/usr/local/bin":             true,
		"/Users/tester/custom-sdk":   true,
	}
	merged := buildHydratedPath(
		"/usr/bin:/bin:/usr/sbin:/sbin",
		home,
		[]string{"/Users/tester/custom-sdk", "/opt/homebrew/bin"},
		func(p string) bool { return existing[p] },
	)
	parts := strings.Split(merged, string(os.PathListSeparator))

	for _, must := range []string{
		"/Users/tester/custom-sdk",
		"/Users/tester/.local/bin",
		"/Users/tester/go/bin",
		"/opt/homebrew/bin",
		"/opt/homebrew/sbin",
		"/usr/local/bin",
		"/usr/bin",
		"/bin",
	} {
		if !slices.Contains(parts, filepath.Clean(must)) {
			t.Errorf("hydrated PATH missing %q; got %v", must, parts)
		}
	}
	hbIdx := slices.Index(parts, "/opt/homebrew/bin")
	usrIdx := slices.Index(parts, "/usr/bin")
	if hbIdx < 0 || usrIdx < 0 || hbIdx > usrIdx {
		t.Errorf("expected /opt/homebrew/bin ahead of /usr/bin; got %v", parts)
	}
}

package macos

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// ErrForbiddenTarget is wrapped by every computer-use call that refuses to
// touch a password manager, credential store or system security pane. There is
// deliberately no option, environment variable or argument that lifts it.
var ErrForbiddenTarget = errors.New("macos: computer use is blocked for password managers, credential stores and system security panes")

// forbiddenBundleIDs are matched exactly or as a dotted prefix
// ("com.bitwarden.desktop" also covers "com.bitwarden.desktop.helper").
// Bundle IDs are the reliable signal: localized app names vary by language.
var forbiddenBundleIDs = []string{
	"com.1password",
	"com.agilebits",
	"com.bitwarden",
	"com.8bit.bitwarden",
	"com.lastpass",
	"com.dashlane",
	"com.callpod.keepermac",
	"com.keepersecurity",
	"com.nordpass",
	"in.sinew.enpass-desktop",
	"me.proton.pass",
	"org.keepassxc.keepassxc",
	"com.markmcguill.strongbox",
	"com.apple.keychainaccess",
	"com.apple.passwords",
	"com.apple.systempreferences",
	"com.apple.systemsettings",
	"com.apple.securityagent",
	"com.apple.localauthentication",
	"com.apple.coreauthd",
	"com.apple.loginwindow",
}

// forbiddenNames are exact app names, lowercased and without ".app".
var forbiddenNames = map[string]bool{
	"passwords":          true,
	"keychain access":    true,
	"system settings":    true,
	"system preferences": true,
	"securityagent":      true,
	"security agent":     true,
	"coreautha":          true,
	"loginwindow":        true,
	"lastpass":           true,
	"dashlane":           true,
	"keeper":             true,
	"nordpass":           true,
	"enpass":             true,
	"proton pass":        true,
	"keepassxc":          true,
	"strongbox":          true,
	// Localized names of the same system apps (Chinese, the app's other language).
	"密码":     true,
	"密碼":     true,
	"钥匙串访问":  true,
	"鑰匙圈存取":  true,
	"系统设置":   true,
	"系統設定":   true,
	"系统偏好设置": true,
	"系統偏好設定": true,
}

// forbiddenNamePrefixes also cover versions and helpers ("1Password 7",
// "Bitwarden Helper (Renderer)").
var forbiddenNamePrefixes = []string{"1password", "bitwarden"}

func normalizeTargetName(s string) string {
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	return strings.TrimSpace(strings.TrimSuffix(s, ".app"))
}

func isForbiddenIdentifier(s string) bool {
	n := normalizeTargetName(s)
	if n == "" {
		return false
	}
	if forbiddenNames[n] {
		return true
	}
	for _, p := range forbiddenNamePrefixes {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	for _, id := range forbiddenBundleIDs {
		if n == id || strings.HasPrefix(n, id+".") {
			return true
		}
	}
	return false
}

// IsForbiddenTarget reports whether any identifier names a blocked app. Each
// may be an app name, a bundle ID, or an executable path; for a path every
// enclosing bundle is checked, so helpers inside a blocked app are blocked too.
func IsForbiddenTarget(identifiers ...string) bool {
	for _, id := range identifiers {
		id = strings.TrimSpace(id)
		if !strings.HasPrefix(id, "/") {
			if isForbiddenIdentifier(id) {
				return true
			}
			continue
		}
		for _, part := range strings.Split(path.Clean(id), "/") {
			ext := strings.ToLower(path.Ext(part))
			switch ext {
			case ".app", ".bundle", ".appex", ".xpc":
				if isForbiddenIdentifier(part[:len(part)-len(ext)]) {
					return true
				}
			}
		}
		if isForbiddenIdentifier(path.Base(id)) {
			return true
		}
	}
	return false
}

func forbiddenTargetError(label string) error {
	return fmt.Errorf("%w (%s)", ErrForbiddenTarget, label)
}

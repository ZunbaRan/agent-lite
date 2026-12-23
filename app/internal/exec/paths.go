package exec

import (
	"path/filepath"
	"strings"
)

// PathWithin reports whether p lies inside root once symbolic links are
// resolved. A relative p is taken relative to root. A path that starts with
// "~" is never inside: tools expand it to a home directory.
func PathWithin(root, p string) bool {
	root = strings.TrimSpace(root)
	p = strings.TrimSpace(p)
	if root == "" || p == "" || strings.HasPrefix(p, "~") {
		return false
	}
	root = resolveNearestAncestor(root)
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	p = resolveNearestAncestor(p)
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// resolveNearestAncestor cleans p and resolves the symbolic links of its
// longest existing prefix, so a path that does not exist yet is still judged
// by where it would really be created.
func resolveNearestAncestor(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(eval)
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Clean(filepath.Join(append([]string{eval}, tail...)...))
		}
	}
}

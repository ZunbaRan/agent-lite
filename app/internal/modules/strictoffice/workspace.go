package strictoffice

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

// WorkspaceInfo identifies the case/project workspace that owns a file or Studio artifact.
type WorkspaceInfo struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	Token string `json:"token,omitempty"` // LAN share token for Option B case isolation (only exposed to host)
}

const DefaultWorkspaceID = "default"
const DefaultWorkspaceName = "默认工作区"

// ResolveWorkspaceInfo derives a stable WorkspaceID and human-friendly WorkspaceName from a directory.
// If the directory (or its immediate parent when dir is a `.lanoffice-studio` subdir) contains a
// `project.toml` with `[project] name = "..."` (Agent Lite / Project convention), it uses that name;
// otherwise it falls back to the directory basename.
func ResolveWorkspaceInfo(workDir string, hubOfficeDir string) WorkspaceInfo {
	cleanWD := strings.TrimSpace(workDir)
	cleanHub := strings.TrimSpace(hubOfficeDir)
	if cleanWD != "" {
		if abs, err := filepath.Abs(cleanWD); err == nil {
			cleanWD = abs
		}
	}
	if cleanHub != "" {
		if abs, err := filepath.Abs(cleanHub); err == nil {
			cleanHub = abs
		}
	}
	hubRoot := filepath.Dir(cleanHub)
	if cleanWD == "" || cleanWD == cleanHub || cleanWD == hubRoot || strings.HasPrefix(cleanWD, filepath.Join(hubRoot, "studio")) {
		return WorkspaceInfo{
			ID:   DefaultWorkspaceID,
			Name: DefaultWorkspaceName,
			Path: hubRoot,
		}
	}
	// If workDir is `<caseDir>/.lanoffice-studio/<slug>`, attribute to `<caseDir>`
	if base := filepath.Base(cleanWD); base == ".agentlite-studio" {
		cleanWD = filepath.Dir(cleanWD)
	} else if filepath.Base(filepath.Dir(cleanWD)) == ".agentlite-studio" {
		cleanWD = filepath.Dir(filepath.Dir(cleanWD))
	}

	name := readProjectTomlName(filepath.Join(cleanWD, "project.toml"))
	if name == "" {
		name = filepath.Base(cleanWD)
	}
	if name == "" || name == "." || name == "/" {
		name = DefaultWorkspaceName
	}
	return WorkspaceInfo{
		ID:   stableIDForKey("ws:" + cleanWD)[:12],
		Name: name,
		Path: cleanWD,
	}
}

// readProjectTomlName reads `name = "..."` inside the `[project]` section of a project.toml file.
func readProjectTomlName(tomlPath string) string {
	f, err := os.Open(tomlPath)
	if err != nil {
		return ""
	}
	defer f.Close()

	inProject := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec := strings.TrimSpace(line[1 : len(line)-1])
			inProject = strings.EqualFold(sec, "project")
			continue
		}
		if !inProject {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		if !strings.EqualFold(key, "name") {
			continue
		}
		val := strings.TrimSpace(line[eq+1:])
		// Strip trailing inline comment outside quotes
		if strings.HasPrefix(val, `"`) {
			if end := strings.Index(val[1:], `"`); end >= 0 {
				return strings.TrimSpace(val[1 : 1+end])
			}
		}
		if strings.HasPrefix(val, `'`) {
			if end := strings.Index(val[1:], `'`); end >= 0 {
				return strings.TrimSpace(val[1 : 1+end])
			}
		}
		return strings.Trim(val, `"' `)
	}
	return ""
}

func randomHexToken(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return stableIDForKey(string(b))
	}
	return hex.EncodeToString(b)
}

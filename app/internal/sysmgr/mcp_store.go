// Package sysmgr manages Agent Lite's system-level configuration stores:
// external MCP servers (<agentDir>/mcp.json) and user/built-in Skills
// (<agentDir>/skills/<id>/SKILL.md). Plain Go with atomic writes.
package sysmgr

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"agentlite/internal/store"
)

// Exposures lists valid pi-go MCP tool exposure strategies.
var Exposures = []string{"direct", "codemode", "deferred", "hidden"}

// MCPServer describes one configured MCP server entry in mcp.json.
type MCPServer struct {
	Name        string            `json:"-"`
	Builtin     bool              `json:"-"` // true for the in-process "lite" server
	Type        string            `json:"type,omitempty"`
	Command     string            `json:"command,omitempty"`
	Args        []string          `json:"args,omitempty"`
	Env         map[string]string `json:"env,omitempty"`
	URL         string            `json:"url,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Exposure    string            `json:"exposure,omitempty"` // direct | codemode | deferred | hidden
	Enabled     *bool             `json:"enabled,omitempty"`
	Timeout     float64           `json:"timeout,omitempty"`
	Description string            `json:"description,omitempty"`
}

// IsEnabled reports whether this server is enabled (default true).
func (s MCPServer) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }

// EffectiveExposure returns the normalized exposure string.
func (s MCPServer) EffectiveExposure() string {
	if slices.Contains(Exposures, s.Exposure) {
		return s.Exposure
	}
	if s.Builtin {
		return "direct"
	}
	return "codemode"
}

// TransportSummary returns a compact label describing how the server connects.
func (s MCPServer) TransportSummary() string {
	if s.Builtin {
		return "in-process · memory pipe"
	}
	if s.URL != "" {
		return "http · " + s.URL
	}
	if s.Command != "" {
		if len(s.Args) > 0 {
			return "stdio · " + s.Command + " " + strings.Join(s.Args, " ")
		}
		return "stdio · " + s.Command
	}
	return "unconfigured"
}

type rawMCPFile struct {
	AutoEnableCodemode *bool                      `json:"autoEnableCodemode,omitempty"`
	MCPServers         map[string]json.RawMessage `json:"mcpServers"`
}

// MCPStore reads and writes <agentDir>/mcp.json cleanly while preserving
// unknown keys inside server definitions.
type MCPStore struct {
	agentDir string
}

// NewMCPStore binds to <agentDir>/mcp.json.
func NewMCPStore(agentDir string) *MCPStore {
	return &MCPStore{agentDir: agentDir}
}

func (m *MCPStore) path() string { return filepath.Join(m.agentDir, "mcp.json") }

// List returns the built-in in-process "lite" server first, followed by all
// user-configured servers from mcp.json sorted by name.
func (m *MCPStore) List() ([]MCPServer, error) {
	t := true
	out := []MCPServer{{
		Name:        "lite",
		Builtin:     true,
		Type:        "in-memory",
		Exposure:    "direct",
		Enabled:     &t,
		Timeout:     300,
		Description: "Agent Lite UI and personal apps (zero-socket)",
	}}
	if m == nil || m.agentDir == "" {
		return out, nil
	}
	raw, err := m.loadRaw()
	if err != nil {
		return out, err
	}
	names := make([]string, 0, len(raw.MCPServers))
	for name := range raw.MCPServers {
		if name == "lite" {
			continue // built-in in-memory server supersedes any legacy HTTP "lite" entry
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var srv MCPServer
		if err := json.Unmarshal(raw.MCPServers[name], &srv); err != nil {
			srv = MCPServer{Description: "invalid JSON entry"}
		}
		srv.Name = name
		out = append(out, srv)
	}
	return out, nil
}

// Upsert validates and saves an external MCP server entry into mcp.json.
func (m *MCPStore) Upsert(srv MCPServer) error {
	if m == nil || m.agentDir == "" {
		return errors.New("agent dir not configured")
	}
	name := strings.TrimSpace(srv.Name)
	if name == "" {
		return errors.New("server name is required")
	}
	if name == "lite" {
		return errors.New(`"lite" is reserved for the built-in server`)
	}
	if strings.TrimSpace(srv.URL) == "" && strings.TrimSpace(srv.Command) == "" {
		return errors.New("provide either an HTTP URL or a stdio command")
	}
	if srv.Exposure != "" && !slices.Contains(Exposures, srv.Exposure) {
		return fmt.Errorf("invalid exposure %q; valid: %s", srv.Exposure, strings.Join(Exposures, ", "))
	}
	raw, err := m.loadRaw()
	if err != nil {
		return err
	}
	if raw.MCPServers == nil {
		raw.MCPServers = map[string]json.RawMessage{}
	}
	b, err := json.Marshal(srv)
	if err != nil {
		return err
	}
	raw.MCPServers[name] = b
	return m.saveRaw(raw)
}

// SetEnabled enables or disables an external MCP server.
func (m *MCPStore) SetEnabled(name string, enabled bool) error {
	if name == "lite" {
		return errors.New("built-in lite server cannot be disabled")
	}
	return m.patch(name, func(s *MCPServer) {
		e := enabled
		s.Enabled = &e
	})
}

// SetExposure updates the exposure strategy of an external MCP server.
func (m *MCPStore) SetExposure(name, exposure string) error {
	if name == "lite" {
		return errors.New("built-in lite server uses direct exposure")
	}
	if !slices.Contains(Exposures, exposure) {
		return fmt.Errorf("invalid exposure %q", exposure)
	}
	return m.patch(name, func(s *MCPServer) {
		s.Exposure = exposure
	})
}

// Delete removes an external MCP server from mcp.json.
func (m *MCPStore) Delete(name string) error {
	if m == nil || m.agentDir == "" {
		return errors.New("agent dir not configured")
	}
	if name == "lite" {
		return errors.New("built-in lite server cannot be deleted")
	}
	raw, err := m.loadRaw()
	if err != nil {
		return err
	}
	delete(raw.MCPServers, name)
	return m.saveRaw(raw)
}

func (m *MCPStore) patch(name string, fn func(*MCPServer)) error {
	if m == nil || m.agentDir == "" {
		return errors.New("agent dir not configured")
	}
	raw, err := m.loadRaw()
	if err != nil {
		return err
	}
	entry, ok := raw.MCPServers[name]
	if !ok {
		return fmt.Errorf("unknown MCP server %q", name)
	}
	var srv MCPServer
	if err := json.Unmarshal(entry, &srv); err != nil {
		return err
	}
	srv.Name = name
	fn(&srv)
	b, err := json.Marshal(srv)
	if err != nil {
		return err
	}
	raw.MCPServers[name] = b
	return m.saveRaw(raw)
}

func (m *MCPStore) loadRaw() (rawMCPFile, error) {
	var raw rawMCPFile
	b, err := os.ReadFile(m.path())
	if errors.Is(err, os.ErrNotExist) {
		return raw, nil
	}
	if err != nil {
		return raw, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return raw, nil
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return raw, fmt.Errorf("parse mcp.json: %w", err)
	}
	return raw, nil
}

func (m *MCPStore) saveRaw(raw rawMCPFile) error {
	if err := os.MkdirAll(m.agentDir, 0o700); err != nil {
		return err
	}
	if raw.MCPServers == nil {
		raw.MCPServers = map[string]json.RawMessage{}
	}
	b, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteAtomic(m.path(), append(b, '\n'))
}

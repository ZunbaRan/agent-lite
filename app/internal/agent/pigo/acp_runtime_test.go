package pigo_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"pi-go/pkg/ai"
	"pi-go/pkg/ai/acp"

	"agentlite/internal/agent/pigo"
)

func TestACPFormatPermissionToolCall(t *testing.T) {
	name, in := pigo.ACPFormatPermissionToolCall(acp.PermissionToolCall{
		Kind:  "execute",
		Title: "git status",
	})
	if name != "bash" || in["command"] != "git status" {
		t.Fatalf("execute mapping = (%q, %+v), want (bash, command=git status)", name, in)
	}

	name, in = pigo.ACPFormatPermissionToolCall(acp.PermissionToolCall{
		Kind: "edit",
		Args: map[string]any{"file_path": "/tmp/a.go"},
	})
	if name != "edit" || in["path"] != "/tmp/a.go" {
		t.Fatalf("edit mapping = (%q, %+v), want (edit, path=/tmp/a.go)", name, in)
	}

	name, in = pigo.ACPFormatPermissionToolCall(acp.PermissionToolCall{
		Kind:  "read",
		Title: "README.md",
	})
	if name != "read" || in["path"] != "README.md" {
		t.Fatalf("read mapping = (%q, %+v), want (read, path=README.md)", name, in)
	}
}

func TestBackendSetACPConfigAndDiscoveredModels(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX fake agy binary")
	}
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "agy")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake agy: %v", err)
	}
	profA := filepath.Join(dir, "prof-a")
	if err := os.MkdirAll(filepath.Join(profA, "antigravity-acp"), 0o700); err != nil {
		t.Fatalf("mkdir profA: %v", err)
	}
	if err := os.WriteFile(filepath.Join(profA, "antigravity-acp", "oauth_creds.json"), []byte(`{"access_token":"ya29.test","id_token_email":"work@example.com"}`), 0o600); err != nil {
		t.Fatalf("write creds: %v", err)
	}

	b := pigo.New(pigo.Config{
		AgentDir:  filepath.Join(dir, "agent"),
		Cwd:       dir,
		NoSession: true,
		Provider:  "antigravity",
		Model:     "antigravity/gemini-4-neon-custom",
		Thinking:  "xhigh",
		Env:       map[string]string{"DEEPSEEK_API_KEY": "sk-test-key"},
		ACP: pigo.ACPRuntimeConfig{
			Command:    fakeBin,
			Args:       []string{"acp"},
			ProfileDir: profA,
			DiscoveredModels: []ai.Model{
				{
					ID:               "gemini-4-neon-custom",
					Name:             "Gemini 4 Neon Custom",
					API:              acp.DriverName,
					Provider:         acp.ProviderID,
					BaseURL:          acp.DefaultBaseURL,
					Reasoning:        true,
					ThinkingLevelMap: map[string]any{"off": nil, "low": "low", "medium": "medium", "high": "high", "xhigh": "xhigh"},
					Input:            []string{"text", "image"},
					ContextWindow:    1_048_576,
					MaxTokens:        65_536,
				},
			},
			PermissionHandler: func(_ context.Context, req acp.PermissionRequest) (string, error) {
				return acp.SelectPermissionOption(req.Options, true), nil
			},
		},
	})
	defer b.Close()

	if err := b.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	prov, mdl, think := b.CurrentProviderModelThinking()
	if prov != "antigravity" || mdl != "gemini-4-neon-custom" || think != "xhigh" {
		t.Fatalf("CurrentProviderModelThinking = (%q, %q, %q), want (antigravity, gemini-4-neon-custom, xhigh)", prov, mdl, think)
	}

	// Hot-swap to an unauthenticated empty profile and verify AvailableModels reflects the live profile switch.
	profEmpty := filepath.Join(dir, "prof-empty")
	if err := os.MkdirAll(profEmpty, 0o700); err != nil {
		t.Fatalf("mkdir profEmpty: %v", err)
	}
	b.SetACPConfig(pigo.ACPRuntimeConfig{
		Command:    fakeBin,
		Args:       []string{"acp"},
		ProfileDir: profEmpty,
	})
	for _, m := range b.AvailableModels() {
		if m.Provider == acp.ProviderID {
			t.Fatalf("expected no antigravity models when switched to signed-out profile, found %s", m.ID)
		}
	}

	// Switch back to signed-in profile A and add another discovered model.
	b.SetACPConfig(pigo.ACPRuntimeConfig{
		Command:    fakeBin,
		Args:       []string{"acp"},
		ProfileDir: profA,
		DiscoveredModels: []ai.Model{
			{
				ID:            "gemini-4-ultra-live",
				Name:          "Gemini 4 Ultra Live",
				API:           acp.DriverName,
				Provider:      acp.ProviderID,
				BaseURL:       acp.DefaultBaseURL,
				Reasoning:     true,
				ContextWindow: 1_048_576,
				MaxTokens:     65_536,
			},
		},
	})
	foundUltra := false
	for _, m := range b.AvailableModels() {
		if m.Provider == acp.ProviderID && m.ID == "gemini-4-ultra-live" {
			foundUltra = true
			break
		}
	}
	if !foundUltra {
		t.Fatalf("expected gemini-4-ultra-live in AvailableModels after hot SetACPConfig")
	}
}

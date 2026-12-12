// Package launchd manages macOS LaunchAgent .plist files and launchctl
// registration for running Agent Lite as a background daemon.
package launchd

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// DefaultLabel is the default reverse-DNS LaunchAgent label for Agent Lite.
const DefaultLabel = "com.agentlite.agent"

// Config describes the macOS LaunchAgent plist to generate and install.
type Config struct {
	Label      string   `json:"label"`
	BinaryPath string   `json:"binary_path"`
	Args       []string `json:"args,omitempty"`
	WorkingDir string   `json:"working_dir,omitempty"`
	KeepAlive  bool     `json:"keep_alive"`
	RunAtLoad  bool     `json:"run_at_load"`
	LogPath    string   `json:"log_path,omitempty"`
}

// AgentStatus describes whether a LaunchAgent plist is installed and loaded.
type AgentStatus struct {
	Installed  bool   `json:"installed"`
	Loaded     bool   `json:"loaded"`
	PlistPath  string `json:"plist_path"`
	BinaryPath string `json:"binary_path,omitempty"`
	Label      string `json:"label"`
}

// BuildPlist generates a clean, XML-escaped macOS LaunchAgent .plist document.
func BuildPlist(cfg Config) (string, error) {
	label, err := normalizeLabel(cfg.Label)
	if err != nil {
		return "", err
	}
	binPath := strings.TrimSpace(cfg.BinaryPath)
	if binPath == "" {
		return "", errors.New("launchd: binary path is required")
	}

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("<dict>\n")

	writeKeyString(&b, "Label", label)

	b.WriteString("\t<key>ProgramArguments</key>\n")
	b.WriteString("\t<array>\n")
	writeArrayString(&b, binPath)
	for _, arg := range cfg.Args {
		writeArrayString(&b, arg)
	}
	b.WriteString("\t</array>\n")

	if wd := strings.TrimSpace(cfg.WorkingDir); wd != "" {
		writeKeyString(&b, "WorkingDirectory", wd)
	}

	writeKeyBool(&b, "RunAtLoad", cfg.RunAtLoad)
	writeKeyBool(&b, "KeepAlive", cfg.KeepAlive)

	if lp := strings.TrimSpace(cfg.LogPath); lp != "" {
		writeKeyString(&b, "StandardOutPath", lp)
		writeKeyString(&b, "StandardErrorPath", lp)
	}

	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return b.String(), nil
}

// Install renders and atomically writes the LaunchAgent plist into plistDir
// (defaulting to ~/Library/LaunchAgents when empty). If runLaunchctl is true
// on macOS, it reloads the agent via launchctl bootout + bootstrap.
func Install(plistDir string, cfg Config, runLaunchctl bool) (string, error) {
	label, err := normalizeLabel(cfg.Label)
	if err != nil {
		return "", err
	}
	cfg.Label = label

	plistContent, err := BuildPlist(cfg)
	if err != nil {
		return "", err
	}

	dir, err := resolvePlistDir(plistDir)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("launchd: create plist directory: %w", err)
	}

	plistPath := filepath.Join(dir, label+".plist")
	if err := writeFileAtomic(plistPath, []byte(plistContent), 0o644); err != nil {
		return "", fmt.Errorf("launchd: write plist atomically: %w", err)
	}

	if runLaunchctl && runtime.GOOS == "darwin" {
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		// Best-effort bootout of any existing registration before bootstrapping.
		_ = exec.Command("launchctl", "bootout", domain+"/"+label).Run()
		if out, err := exec.Command("launchctl", "bootstrap", domain, plistPath).CombinedOutput(); err != nil {
			return plistPath, fmt.Errorf("launchd: launchctl bootstrap %s %s: %w (%s)", domain, plistPath, err, strings.TrimSpace(string(out)))
		}
	}

	return plistPath, nil
}

// Uninstall removes the LaunchAgent plist from plistDir (defaulting to
// ~/Library/LaunchAgents when empty). If runLaunchctl is true on macOS,
// it runs launchctl bootout before deleting the plist. Removing a non-existent
// plist succeeds without error.
func Uninstall(plistDir, label string, runLaunchctl bool) error {
	normLabel, err := normalizeLabel(label)
	if err != nil {
		return err
	}
	dir, err := resolvePlistDir(plistDir)
	if err != nil {
		return err
	}
	plistPath := filepath.Join(dir, normLabel+".plist")

	if runLaunchctl && runtime.GOOS == "darwin" {
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		if err := exec.Command("launchctl", "bootout", domain+"/"+normLabel).Run(); err != nil {
			_ = exec.Command("launchctl", "bootout", domain, plistPath).Run()
		}
	}

	if err := os.Remove(plistPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("launchd: remove plist %s: %w", plistPath, err)
	}
	return nil
}

// Status checks whether the LaunchAgent plist exists in plistDir and extracts
// its configured BinaryPath. When checkLaunchctl is true on macOS, it also
// checks whether the agent is currently loaded in launchd.
func Status(plistDir, label string, checkLaunchctl bool) AgentStatus {
	normLabel, err := normalizeLabel(label)
	if err != nil {
		normLabel = strings.TrimSpace(label)
	}
	dir, dirErr := resolvePlistDir(plistDir)
	var plistPath string
	if dirErr == nil && normLabel != "" {
		plistPath = filepath.Join(dir, normLabel+".plist")
	}

	st := AgentStatus{
		PlistPath: plistPath,
		Label:     normLabel,
	}

	if plistPath != "" {
		if data, err := os.ReadFile(plistPath); err == nil {
			st.Installed = true
			parsedLabel, parsedBin := parsePlistFields(data)
			if parsedLabel != "" {
				st.Label = parsedLabel
			}
			st.BinaryPath = parsedBin
		}
	}

	if checkLaunchctl && runtime.GOOS == "darwin" && normLabel != "" {
		domain := fmt.Sprintf("gui/%d/%s", os.Getuid(), normLabel)
		if err := exec.Command("launchctl", "print", domain).Run(); err == nil {
			st.Loaded = true
		}
	}

	return st
}

// ---------- Helpers ----------

func normalizeLabel(label string) (string, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return DefaultLabel, nil
	}
	if strings.ContainsAny(label, `/\`) || strings.Contains(label, "..") {
		return "", fmt.Errorf("launchd: invalid label %q", label)
	}
	return label, nil
}

func resolvePlistDir(plistDir string) (string, error) {
	plistDir = strings.TrimSpace(plistDir)
	if plistDir != "" {
		return plistDir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("launchd: resolve home directory: %w", err)
	}
	return filepath.Join(home, "Library", "LaunchAgents"), nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".launchd-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func writeKeyString(b *strings.Builder, key, val string) {
	b.WriteString("\t<key>")
	b.WriteString(xmlEscape(key))
	b.WriteString("</key>\n\t<string>")
	b.WriteString(xmlEscape(val))
	b.WriteString("</string>\n")
}

func writeArrayString(b *strings.Builder, val string) {
	b.WriteString("\t\t<string>")
	b.WriteString(xmlEscape(val))
	b.WriteString("</string>\n")
}

func writeKeyBool(b *strings.Builder, key string, val bool) {
	b.WriteString("\t<key>")
	b.WriteString(xmlEscape(key))
	b.WriteString("</key>\n")
	if val {
		b.WriteString("\t<true/>\n")
	} else {
		b.WriteString("\t<false/>\n")
	}
}

func parsePlistFields(data []byte) (label, binaryPath string) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var currentKey string
	inProgramArgs := false

	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return label, binaryPath
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "key":
				var k string
				if err := dec.DecodeElement(&k, &t); err == nil {
					currentKey = strings.TrimSpace(k)
				}
			case "string":
				var val string
				if err := dec.DecodeElement(&val, &t); err == nil {
					if inProgramArgs && binaryPath == "" {
						binaryPath = val
					} else if currentKey == "Label" {
						label = val
						currentKey = ""
					} else {
						currentKey = ""
					}
				}
			case "array":
				if currentKey == "ProgramArguments" {
					inProgramArgs = true
					currentKey = ""
				}
			default:
				if !inProgramArgs && t.Name.Local != "plist" && t.Name.Local != "dict" {
					currentKey = ""
				}
			}
		case xml.EndElement:
			if t.Name.Local == "array" && inProgramArgs {
				inProgramArgs = false
			}
		}
	}
	return label, binaryPath
}

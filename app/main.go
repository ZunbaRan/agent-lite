// Agent Lite: a small floating agent for the Mac. A tray icon, a floating
// ball and Option-Shift-Space open a chat panel with chips; the agent (Pi
// over RPC, DeepSeek as the model) drives the app's fragments and personal
// apps through a local MCP server.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pi"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/shell"
	"agentlite/internal/store"
	"agentlite/internal/theme"
)

//go:embed SYSTEM.md
var systemPrompt string

const secretKey = "deepseek-api-key"

func main() {
	// Keep resident Go heap tight for a background desktop accessory app.
	debug.SetGCPercent(50)
	debug.SetMemoryLimit(128 << 20)

	mygo.App.SetName("Agent Lite")
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	mygo.App.OnWindowAllClosed(func() {})
	theme.RegisterFonts()

	// Quit cleanly on SIGTERM and Ctrl-C too, so Pi is stopped with the app.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		mygo.App.Quit()
	}()

	mygo.App.WhenReady(func() {
		if err := start(); err != nil {
			log.Printf("start: %v", err)
			mygo.Dialog.Error("Agent Lite couldn't start", err.Error())
			mygo.App.Quit()
		}
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func start() error {
	// Development and smoke tests keep their data apart.
	if d := os.Getenv("AGENT_LITE_DATA"); d != "" {
		mygo.App.SetPath(mygo.PathUserData, d)
		mygo.App.SetPath(mygo.PathLogs, filepath.Join(d, "logs"))
	}
	userData, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return err
	}
	if logs, err := mygo.App.Path(mygo.PathLogs); err == nil {
		os.MkdirAll(logs, 0o700)
		if f, err := os.OpenFile(filepath.Join(logs, "agent-lite.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			log.SetOutput(f)
		}
	}
	dir, err := store.Open(filepath.Join(userData, "data"))
	if err != nil {
		return err
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		return fmt.Errorf("loading data: %w", err)
	}
	reg := capability.New()
	events := bus.New()

	// The pinned Pi, from the app's own install (plan §6.2).
	runtimeDir := filepath.Join(userData, "pi-runtime")
	piBin := os.Getenv("AGENT_LITE_PI_BIN") // development override
	if piBin == "" {
		piBin = filepath.Join(runtimeDir, "node_modules", ".bin", "pi")
	}
	piOK, piErr := checkPi(piBin)

	// The fake agent needs no key: it never reads the keychain, so a
	// development build asks nothing.
	fake := os.Getenv("AGENT_LITE_FAKE") == "1"
	var key []byte
	var keyErr error
	if !fake {
		key, keyErr = mygo.Secrets.Get(secretKey)
	}
	hasKey := keyErr == nil && len(key) > 0
	if keyErr != nil && !errors.Is(keyErr, mygo.ErrSecretNotFound) {
		log.Printf("keychain: %v", keyErr)
	}

	var sh *shell.Shell
	ui := &lateUI{}
	mcp := mcpserver.New(data, reg, ui)
	if err := mcp.Start(); err != nil {
		return fmt.Errorf("MCP server: %w", err)
	}
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { mcp.Close() })

	agentDir := filepath.Join(userData, "pi-agent")

	var backend agent.Backend
	var piBackend *pi.Backend
	if fake {
		backend = agent.NewFake() // run the UI without a model
		hasKey, piOK = true, true
	} else {
		model, thinking := "deepseek-v4-flash", "low"
		var st struct {
			Model    string `json:"model"`
			Thinking string `json:"thinking"`
		}
		if dir.Load("settings.json", &st) == nil {
			if st.Model != "" {
				model = st.Model
			}
			if st.Thinking != "" {
				thinking = st.Thinking
			}
		}
		piBackend = pi.New(pi.Config{
			Bin: piBin, AgentDir: agentDir, Cwd: filepath.Join(userData, "pi-cwd"), SessionDir: filepath.Join(userData, "sessions"),
			Provider: "deepseek", Model: model, Thinking: thinking,
			Env: map[string]string{"DEEPSEEK_API_KEY": string(key), "LITE_MCP_TOKEN": mcp.Token},
			BeforeStart: func() error {
				return writeAgentDir(agentDir, mcp.URL, reg)
			},
		})
		backend = piBackend
	}

	shell.SetPiVersion(pi.Version)
	sh, err = shell.New(shell.Options{
		Data: data, Registry: reg, Bus: events, Backend: backend, Dir: dir,
		UIChinese: strings.HasPrefix(mygo.App.Locale(), "zh"),
		HasKey:    hasKey, PiOK: piOK, PiErr: piErr,
		OnKey: func(k string) error {
			if !strings.HasPrefix(k, "sk-") || len(k) < 20 {
				return errors.New("That doesn't look like a DeepSeek key (they start with sk-).")
			}
			if err := mygo.Secrets.Set(secretKey, []byte(k)); err != nil {
				return fmt.Errorf("couldn't save to the keychain: %w", err)
			}
			if piBackend != nil {
				piBackend.SetEnv("DEEPSEEK_API_KEY", k)
				hasKey = true
				if piOK {
					go piBackend.Restart()
				}
			}
			return nil
		},
		OnInstall: func() error {
			if err := installPi(runtimeDir); err != nil {
				return err
			}
			if ok, msg := checkPi(piBin); !ok {
				return errors.New(msg)
			}
			piOK = true
			if piBackend != nil && hasKey {
				go piBackend.Restart()
			}
			return nil
		},
	})
	if err != nil {
		return err
	}
	ui.set(sh.UI())
	sh.Run()
	if piBackend != nil && hasKey && piOK {
		if err := piBackend.Start(); err != nil {
			log.Printf("pi start: %v", err)
		}
	}
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { backend.Close() })
	return nil
}

// checkPi reports whether the pinned Pi is installed.
func checkPi(bin string) (bool, string) {
	if _, err := os.Stat(bin); err != nil {
		return false, ""
	}
	v, err := pi.CheckVersion(bin)
	if err != nil {
		if v != "" {
			return false, fmt.Sprintf("Pi %s is installed; Agent Lite needs %s. Reinstall to fix it.", v, pi.Version)
		}
		return false, "Pi is installed but doesn't run: " + err.Error()
	}
	return true, ""
}

// installPi installs the pinned Pi into the app's own folder.
func installPi(dir string) error {
	npm, err := findTool("npm")
	if err != nil {
		return errors.New("Node.js isn't installed. Install it from nodejs.org, then try again.")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, npm, "install", "--prefix", dir, "--no-audit", "--no-fund", "--save-exact",
		pi.Package+"@"+pi.Version)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(npm)+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		tail := string(out)
		if len(tail) > 300 {
			tail = tail[len(tail)-300:]
		}
		return fmt.Errorf("npm install failed: %v: %s", err, strings.TrimSpace(tail))
	}
	return nil
}

// findTool finds a Node tool, also where apps started from Finder don't
// look (their PATH is minimal).
func findTool(name string) (string, error) {
	// Apps opened from Finder lack the shell's PATH (nvm and the like).
	for _, d := range pi.NodeDirs() {
		c := filepath.Join(d, name)
		if _, err := os.Stat(c); err == nil {
			// Pi's launcher runs `env node`, so node must be found too.
			os.Setenv("PATH", d+":"+os.Getenv("PATH"))
			return c, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("%s not found", name)
}

// writeAgentDir writes mcp.json and SYSTEM.md before each Pi start. The
// token is expanded from the environment, so it is never on disk.
func writeAgentDir(dir, mcpURL string, reg *capability.Registry) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	cfg := map[string]any{
		"autoEnableCodemode": false,
		"mcpServers": map[string]any{
			"lite": map[string]any{
				"url":         mcpURL,
				"headers":     map[string]any{"Authorization": "Bearer ${LITE_MCP_TOKEN}"},
				"exposure":    "direct",
				"timeout":     300,
				"description": "Agent Lite UI and personal apps",
			},
		},
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	if err := store.WriteAtomic(filepath.Join(dir, "mcp.json"), b); err != nil {
		return err
	}
	prompt := strings.Replace(systemPrompt, "{{capabilities}}", reg.SystemList(), 1)
	return store.WriteAtomic(filepath.Join(dir, "SYSTEM.md"), []byte(prompt))
}

// lateUI forwards to the shell's UI once it exists: the MCP server starts
// first, so its URL can go into the agent's config.
type lateUI struct{ ui mcpserver.UI }

func (l *lateUI) set(u mcpserver.UI)            { l.ui = u }
func (l *lateUI) ShowChips(c []capability.Chip) { l.ui.ShowChips(c) }
func (l *lateUI) OpenFragment(id string, p map[string]string) (string, string, error) {
	return l.ui.OpenFragment(id, p)
}
func (l *lateUI) UpdateFragment(i string, p map[string]string) (string, error) {
	return l.ui.UpdateFragment(i, p)
}
func (l *lateUI) CloseFragment(i string) error { return l.ui.CloseFragment(i) }
func (l *lateUI) ShowCard(c card.Card)         { l.ui.ShowCard(c) }
func (l *lateUI) Confirm(ctx context.Context, r mcpserver.ConfirmRequest) bool {
	return l.ui.Confirm(ctx, r)
}
func (l *lateUI) CopyText(t string) error { return l.ui.CopyText(t) }
func (l *lateUI) BeforeTool(ctx context.Context, name string, args []byte) func(string, bool) {
	return l.ui.BeforeTool(ctx, name, args)
}

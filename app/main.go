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
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/shell"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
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

	// The fake agent needs no key: it never reads the keychain, so a
	// development build asks nothing.
	fake := os.Getenv("AGENT_LITE_FAKE") == "1"
	piBin := os.Getenv("AGENT_LITE_PI_BIN") // optional legacy Node.js Pi override
	legacyPi := !fake && (os.Getenv("AGENT_LITE_LEGACY_PI") == "1" || piBin != "")

	runtimeDir := filepath.Join(userData, "pi-runtime")
	piOK, piErr := true, ""
	if legacyPi {
		if piBin == "" {
			piBin = filepath.Join(runtimeDir, "node_modules", ".bin", "pi")
		}
		piOK, piErr = checkPi(piBin)
	}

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
	if legacyPi {
		if err := mcp.Start(); err != nil {
			return fmt.Errorf("MCP server: %w", err)
		}
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) { mcp.Close() })
	}

	agentDir := filepath.Join(userData, "pi-agent")
	pluginsDir := filepath.Join(userData, "plugins")
	pb := pbhost.NewHost(filepath.Join(userData, "pb_data"))
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { _ = pb.Close() })
	cwdDir := filepath.Join(userData, "pi-cwd")
	sessionDir := filepath.Join(userData, "sessions")

	type managedBackend interface {
		agent.Backend
		Start() error
		SetEnv(k, v string)
	}

	var backend agent.Backend
	var managed managedBackend
	if fake {
		backend = agent.NewFake() // run the UI without a model
		hasKey, piOK = true, true
		shell.SetPiVersion(pigo.Version)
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
		if legacyPi {
			pb := pi.New(pi.Config{
				Bin: piBin, AgentDir: agentDir, Cwd: cwdDir, SessionDir: sessionDir,
				Provider: "deepseek", Model: model, Thinking: thinking,
				Env: map[string]string{"DEEPSEEK_API_KEY": string(key), "LITE_MCP_TOKEN": mcp.Token},
				BeforeStart: func() error {
					return writeAgentDir(agentDir, pluginsDir, dir, mcp.URL, reg)
				},
			})
			managed, backend = pb, pb
			shell.SetPiVersion(pi.Version)
		} else {
			// Default V5 Phase 0 engine: in-process pure-Go pi-go with direct
			// in-memory MCP transport (zero Node.js, zero localhost sockets).
			pg := pigo.New(pigo.Config{
				AgentDir: agentDir, Cwd: cwdDir, SessionDir: sessionDir,
				Provider: "deepseek", Model: model, Thinking: thinking,
				Env:        map[string]string{"DEEPSEEK_API_KEY": string(key)},
				LiteServer: mcp.MCP(),
				BeforeStart: func() error {
					return writeSystemPrompt(agentDir, pluginsDir, dir, reg)
				},
			})
			managed, backend = pg, pg
			shell.SetPiVersion(pigo.Version)
		}
	}

	var onInstall func() error
	if legacyPi {
		onInstall = func() error {
			if err := installPi(runtimeDir); err != nil {
				return err
			}
			if ok, msg := checkPi(piBin); !ok {
				return errors.New(msg)
			}
			piOK = true
			if managed != nil && hasKey {
				go managed.Restart()
			}
			return nil
		}
	}

	var suggester *pigo.Suggester
	var sugIface agent.Suggester
	if !fake {
		suggester = pigo.NewSuggester(string(key))
		sugIface = suggester
	}

	sh, err = shell.New(shell.Options{
		Data: data, Registry: reg, Bus: events, Backend: backend, Suggester: sugIface, Dir: dir, AgentDir: agentDir, PluginsDir: pluginsDir, PB: pb,
		UIChinese: strings.HasPrefix(mygo.App.Locale(), "zh"),
		HasKey:    hasKey, PiOK: piOK, PiErr: piErr,
		OnKey: func(k string) error {
			if !strings.HasPrefix(k, "sk-") || len(k) < 20 {
				return errors.New("That doesn't look like a DeepSeek key (they start with sk-).")
			}
			if err := mygo.Secrets.Set(secretKey, []byte(k)); err != nil {
				return fmt.Errorf("couldn't save to the keychain: %w", err)
			}
			if suggester != nil {
				suggester.SetAPIKey(k)
			}
			if managed != nil {
				managed.SetEnv("DEEPSEEK_API_KEY", k)
				hasKey = true
				if piOK {
					go managed.Restart()
				}
			}
			return nil
		},
		OnInstall: onInstall,
	})
	if err != nil {
		return err
	}
	ui.set(sh.UI())
	mcp.SetPluginRuntime(pluginsDir, pb, func() {
		sh.ReloadPlugins()
	})
	sh.Run()
	if managed != nil && hasKey && piOK {
		if err := managed.Start(); err != nil {
			log.Printf("agent start: %v", err)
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

// writeSystemPrompt writes SYSTEM.md into agentDir before starting pi-go.
// It appends enabled user skills (<agentDir>/skills/) and discovered plugins
// (<pluginsDir>/*/skill.md), leaving <agentDir>/mcp.json untouched.
func writeSystemPrompt(agentDir, pluginsDir string, dir *store.Dir, reg *capability.Registry) error {
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return err
	}
	disabledSkills := map[string]bool{}
	disabledApps := map[string]bool{}
	if dir != nil {
		var st struct {
			DisabledSkills []string `json:"disabled_skills"`
			DisabledApps   []string `json:"disabled_apps"`
		}
		if dir.Load("settings.json", &st) == nil {
			for _, id := range st.DisabledSkills {
				disabledSkills[id] = true
			}
			for _, id := range st.DisabledApps {
				disabledApps[id] = true
			}
		}
	}
	plugReg := plugin.NewRegistry(pluginsDir, reg)
	prompt := strings.Replace(systemPrompt, "{{capabilities}}", reg.SystemList(), 1)
	prompt += sysmgr.NewSkillStore(agentDir).UserPromptSection(disabledSkills)
	prompt += plugReg.PromptSection(disabledApps)
	return store.WriteAtomic(filepath.Join(agentDir, "SYSTEM.md"), []byte(prompt))
}

// writeAgentDir writes mcp.json and SYSTEM.md before each legacy Pi start. The
// token is expanded from the environment, so it is never on disk.
func writeAgentDir(agentDir, pluginsDir string, dir *store.Dir, mcpURL string, reg *capability.Registry) error {
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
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
	if err := store.WriteAtomic(filepath.Join(agentDir, "mcp.json"), b); err != nil {
		return err
	}
	return writeSystemPrompt(agentDir, pluginsDir, dir, reg)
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

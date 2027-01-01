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
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pi"
	"agentlite/internal/agent/pigo"
	"pi-go/pkg/ai"
	"pi-go/pkg/ai/acp"
	"agentlite/internal/applog"
	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/bgmgr"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/chromerelay"
	"agentlite/internal/control"
	"agentlite/internal/eval"
	devexec "agentlite/internal/exec"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/modelbroker"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/project"
	"agentlite/internal/refs"
	"agentlite/internal/sandbox"
	"agentlite/internal/shell"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

//go:embed SYSTEM.md
var systemPrompt string

//go:embed SYSTEM_WORKBENCH.md
var workbenchSystemPrompt string

const consensusPromptGuidance = "- **Consensus Comparison (`consensus`)**: when comparing conflicting multi-source claims, you may emit a ```consensus JSON block: " +
	"`{\"question\":\"...\",\"shared_fact\":\"...\",\"items\":[{\"stance\":\"support|oppose|neutral\",\"origin_group\":\"...\",\"source\":\"...\",\"summary\":\"...\"}]}`.\n" +
	"  Use `origin_group` to group syndicated reprints of the same source and `shared_fact` for the uncontested common ground."

func init() {
	systemPrompt = injectConsensusGuidance(systemPrompt, "\nProgressive Skills")
	workbenchSystemPrompt = injectConsensusGuidance(workbenchSystemPrompt, "\nOn-Demand Skills")
}

func injectConsensusGuidance(base, anchor string) string {
	if strings.Contains(base, "```consensus") {
		return base
	}
	if idx := strings.Index(base, anchor); idx >= 0 {
		return base[:idx] + "\n" + consensusPromptGuidance + "\n" + base[idx:]
	}
	return strings.TrimRight(base, "\n") + "\n\n" + consensusPromptGuidance + "\n"
}

//go:embed resources/icon.png
var appIconPNG []byte

var (
	openEventsMu    sync.Mutex
	openEventsShell *shell.Shell
	pendingOpenURLs []string
	pendingOpenFile []string
)

func enqueueOpenURL(rawURL string) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return
	}
	openEventsMu.Lock()
	sh := openEventsShell
	if sh == nil {
		pendingOpenURLs = append(pendingOpenURLs, rawURL)
		openEventsMu.Unlock()
		return
	}
	openEventsMu.Unlock()
	sh.DispatchOpenURL(rawURL)
}

func enqueueOpenFile(rawPath string) {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return
	}
	openEventsMu.Lock()
	sh := openEventsShell
	if sh == nil {
		pendingOpenFile = append(pendingOpenFile, rawPath)
		openEventsMu.Unlock()
		return
	}
	openEventsMu.Unlock()
	sh.DispatchOpenFile(rawPath)
}

func bindShellOpenEvents(sh *shell.Shell) {
	openEventsMu.Lock()
	openEventsShell = sh
	urls := pendingOpenURLs
	files := pendingOpenFile
	pendingOpenURLs = nil
	pendingOpenFile = nil
	openEventsMu.Unlock()
	for _, u := range urls {
		sh.DispatchOpenURL(u)
	}
	for _, f := range files {
		sh.DispatchOpenFile(f)
	}
}

func initialSettingPath() string {
	if d := strings.TrimSpace(os.Getenv("AGENT_LITE_DATA")); d != "" {
		return filepath.Join(d, "setting.json")
	}
	return shell.DefaultSettingPath()
}

func main() {
	control.HydrateProcessLoginPath()
	if len(os.Args) > 1 && os.Args[1] == "--eval" {
		os.Exit(runEvalCLI(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "--eval-long" {
		os.Exit(runEvalLongCLI(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "--eval-recall" {
		os.Exit(runEvalRecallCLI(os.Args[2:]))
	}
	// Keep a realistic soft memory ceiling well above the normal Metal + font +
	// SQLite + pi-go live working set (~150-300 MiB) so Go GC never enters a
	// continuous GOMEMLIMIT thrashing spiral that stalls the AppKit main thread.
	debug.SetMemoryLimit(1024 << 20)

	mygo.App.SetName("Agent Lite")
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	bootCfg := shell.LoadSettingsFile(initialSettingPath(), nil)
	mygo.App.SetActivationPolicy(shell.DockActivationPolicy(bootCfg.EffectiveDockIcon()))
	mygo.App.SetOpenFileExtensions(".almod")
	mygo.App.OnOpenURL(enqueueOpenURL)
	mygo.App.OnOpenFile(enqueueOpenFile)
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
	// Give the macOS Dock tile the embedded Agent Lite icon at runtime too so
	// in-place bundle updates immediately show the fresh icon without waiting
	// on LaunchServices / Dock icon-cache eviction.
	if len(appIconPNG) > 0 {
		_ = mygo.App.Dock.SetIcon(appIconPNG)
	}
	userData, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return err
	}
	if logs, err := mygo.App.Path(mygo.PathLogs); err == nil {
		bootCfg := shell.LoadSettingsFile(initialSettingPath(), nil)
		if lp, lerr := applog.Init(applog.Options{
			Dir:          logs,
			Debug:        bootCfg.DeveloperMode,
			TeeStderr:    !mygo.App.IsPackaged() || strings.TrimSpace(os.Getenv("AGENT_LITE_LOG_STDERR")) != "",
			CaptureCrash: true,
		}); lerr == nil {
			applog.Info("boot", "agent_lite_start",
				"version", control.AppVersion,
				"pid", os.Getpid(),
				"go", runtime.Version(),
				"os", runtime.GOOS,
				"arch", runtime.GOARCH,
				"packaged", mygo.App.IsPackaged(),
				"dev_mode", bootCfg.DeveloperMode,
				"frame_stats_ms", applog.FrameStatsMs(),
				"data_dir", userData,
				"path", os.Getenv("PATH"),
				"app_log", lp.AppLog,
				"crash_log", lp.CrashLog,
			)
			mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
				applog.Info("boot", "agent_lite_quit", "pid", os.Getpid())
				applog.Close()
			})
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

	settingPath := shell.DefaultSettingPath()
	workspaceDir := memory.DefaultWorkspaceDir()
	if os.Getenv("AGENT_LITE_DATA") != "" {
		settingPath = filepath.Join(userData, "setting.json")
		workspaceDir = filepath.Join(userData, "workspace")
	}
	memStore := memory.Open(workspaceDir)
	sessDB, _ := memory.OpenSessionDB(filepath.Join(workspaceDir, "state.db"))
	bgStore, _ := bgmgr.Open(filepath.Join(workspaceDir, "bg_checkpoints"), bgmgr.WatchdogConfig{})
	cfg := shell.LoadSettingsFile(settingPath, dir)

	var key []byte
	var envDeepSeekKey string
	if !fake {
		// Prefer ~/.agent_lite/setting.json over shell environment variables so a
		// stale DEEPSEEK_API_KEY in the parent shell never overrides the user's key.
		envDeepSeekKey = strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
		if cfgKey := strings.TrimSpace(cfg.DeepSeekAPIKey); cfgKey != "" {
			key = []byte(cfgKey)
		} else if envDeepSeekKey != "" {
			key = []byte(envDeepSeekKey)
		}
	}
	agentDir := filepath.Join(userData, "pi-agent")
	hasKey := len(key) > 0 || shell.HasReadyProvider(cfg, envDeepSeekKey) || (!fake && !legacyPi && shell.HasConfiguredModelAuth(cfg, agentDir))

	var keyMu sync.RWMutex
	activeKey := string(key)
	getAPIKey := func() string {
		keyMu.RLock()
		defer keyMu.RUnlock()
		return activeKey
	}
	setAPIKey := func(k string) {
		keyMu.Lock()
		activeKey = k
		keyMu.Unlock()
	}

	var sh *shell.Shell
	ui := &lateUI{}
	termExec := &lateTerminal{}
	mcp := mcpserver.New(data, reg, ui)
	mcp.RegisterTerminalTools(termExec)
	if relayHub, rerr := chromerelay.New(chromerelay.Config{
		StatePath:    filepath.Join(userData, "chromerelay.json"),
		ExtensionDir: filepath.Join(userData, "chrome-extension"),
	}); rerr != nil {
		log.Printf("chromerelay init: %v", rerr)
	} else {
		if serr := relayHub.Start(); serr != nil {
			log.Printf("chromerelay start: %v", serr)
		}
		mcp.RegisterBrowserRelayTools(relayHub)
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) { _ = relayHub.Close() })
	}
	if refGraph, gerr := refs.Open(filepath.Join(workspaceDir, "refs.db")); gerr != nil {
		log.Printf("refs open: %v", gerr)
	} else {
		refGraph.ViewerProjects = func(sessionID string) []string {
			if sh == nil {
				return nil
			}
			return sh.SessionMountedProjects(sessionID)
		}
		mcp.RegisterRefTools(refGraph)
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) { _ = refGraph.Close() })
	}
	artifacts, err := artifact.Open(filepath.Join(userData, "artifacts"))
	if err != nil {
		return fmt.Errorf("open artifacts: %w", err)
	}
	mcp.SetArtifactService(artifacts)
	const mainSessionID = "main"
	mcp.SetWebSearch(getAPIKey)
	mcp.SetMemoryStore(memStore)
	mcp.SetSessionDB(sessDB)
	pluginsDir := filepath.Join(userData, "plugins")
	bgDir := filepath.Join(userData, "bgworker")
	pb := pbhost.NewHost(filepath.Join(userData, "pb_data"))
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { _ = pb.Close() })
	cwdDir := workspaceDir
	if mainSessDir, err := memStore.SessionDir(mainSessionID); err == nil && strings.TrimSpace(mainSessDir) != "" {
		cwdDir = mainSessDir
	}
	sessionDir := filepath.Join(userData, "sessions")

	type managedBackend interface {
		agent.Backend
		Start() error
		SetEnv(k, v string)
	}

	var suggester *pigo.Suggester
	var sugIface agent.Suggester
	var distiller memory.Distiller
	var wikiLLM memory.LLMFunc
	var hostBroker *modelbroker.HostBroker
	var backendFactory shell.BackendFactory
	if !fake {
		suggester = pigo.NewSuggester(string(key))
		sugIface = suggester
		distiller = suggester
		wikiLLM = suggester.CallModel
		mcp.SetWikiLLM(wikiLLM)
		defaultMod := shell.ResolveAuthenticatedDefaultModel(cfg, agentDir)
		if defaultMod == "" {
			defaultMod = "deepseek-v4-flash"
		}
		hostBroker = modelbroker.New(modelbroker.Config{
			APIKey:       string(key),
			DefaultModel: defaultMod,
			FallbackFunc: wikiLLM,
		})
	}

	var backend agent.Backend
	var managed managedBackend
	if fake {
		backend = agent.NewFake() // run the UI without a model
		hasKey, piOK = true, true
		shell.SetPiVersion(pigo.Version)
	} else {
		model := shell.ResolveReadyModel(cfg, envDeepSeekKey, "")
		if !hasKey || (!shell.HasReadyProvider(cfg, envDeepSeekKey) && hasKey) {
			if alt := shell.ResolveAuthenticatedDefaultModel(cfg, agentDir); alt != "" {
				model = alt
			}
		}
		thinking := cfg.Thinking
		if model == "" {
			model = "deepseek-v4-flash"
		}
		if thinking == "" {
			thinking = "low"
		}
		if legacyPi {
			pb := pi.New(pi.Config{
				Bin: piBin, AgentDir: agentDir, Cwd: cwdDir, SessionDir: sessionDir,
				Provider: "deepseek", Model: model, Thinking: thinking,
				Env: map[string]string{"DEEPSEEK_API_KEY": string(key), "LITE_MCP_TOKEN": mcp.Token},
				BeforeStart: func() error {
					return writeAgentDir(agentDir, pluginsDir, settingPath, dir, memStore, mcp.URL, reg, sh)
				},
			})
			managed, backend = pb, pb
			shell.SetPiVersion(pi.Version)
		} else {
			// Default V5 Phase 0 engine: in-process pure-Go pi-go with direct
			// in-memory MCP transport (zero Node.js, zero localhost sockets).
			// Core everyday tools + skill_read stay direct; heavy L2 app-builder
			// schemas mount on deferred "studio" to cut Turn-1 context cost.
			mcp.SetSkillRuntime(agentDir, pluginsDir,
				func() map[string]bool { return loadDisabledSet(settingPath, dir, "skills") },
				func() map[string]bool { return loadDisabledSet(settingPath, dir, "apps") },
			)
			mcp.SetBGArtifactDir(bgDir)
			makeACPPermHandler := func(sessID string) func(context.Context, acp.PermissionRequest) (string, error) {
				return func(_ context.Context, req acp.PermissionRequest) (string, error) {
					toolName, input := pigo.ACPFormatPermissionToolCall(req.ToolCall)
					beforeJSON, _ := json.Marshal(input)
					block, _, editedArgs, mutated := enforceACPBeforeToolCall(sh, sessID, workspaceDir, toolName, input)
					afterJSON, _ := json.Marshal(input)
					if string(beforeJSON) != string(afterJSON) {
						mutated = true
					}
					return pigo.ACPSelectPermissionOption(req.Options, !block, editedArgs, mutated), nil
				}
			}
			mainCore, mainStudio, mainWorker := mcp.SessionServersForKind(mainSessionID, "main", cwdDir)
			pg := pigo.New(pigo.Config{
				AgentDir: agentDir, Cwd: cwdDir, SessionDir: sessionDir,
				Provider: "deepseek", Model: model, Thinking: thinking,
				Env:                   map[string]string{"DEEPSEEK_API_KEY": string(key)},
				LiteServer:            mainCore,
				StudioServer:          mainStudio,
				EnableBackgroundTasks: true,
				BGArtifactDir:         bgDir,
				MaxBGConcurrency:      3,
				WorkerServer:          mainWorker,
				ACP: shell.BuildInitialACPRuntimeConfig(cfg, makeACPPermHandler("main"), func(models []ai.Model) {
					if sh != nil {
						sh.OnLiveACPModelsDiscovered(models)
					}
				}),
				OnCompact: func(sessionLabel, summary string) {
					runCompactionMemoryHook(sh, memStore, distiller, wikiLLM, "main", sessionLabel, summary)
				},
				BeforeStart: func() error {
					return writeSystemPrompt(agentDir, pluginsDir, settingPath, dir, memStore, reg, sh)
				},
				BeforeToolCall: func(toolName string, input map[string]any) (bool, string) {
					return enforceBeforeToolCall(sh, "main", workspaceDir, toolName, input)
				},
				BeforeChildToolCall: func(toolName string, input map[string]any) (bool, string) {
					return enforceChildBeforeToolCall(sh, "main", workspaceDir, toolName, input)
				},
			})
			managed, backend = pg, pg
			backendFactory = func(sessID, sDir, sBGDir string) (agent.Backend, error) {
				if sDir == "" {
					sDir = filepath.Join(workspaceDir, "sessions", sessID)
				}
				if sBGDir == "" {
					sBGDir = filepath.Join(sDir, "bg_artifacts")
				}
				sessCwd := sDir
				if strings.TrimSpace(sessCwd) == "" {
					sessCwd = cwdDir
				}
				sessModel, sessThinking := model, thinking
				sessKind := "side"
				runtimeProfile := "side"
				if sh != nil {
					if d := sh.ActiveWorkDirForSession(sessID); d != "" {
						sessCwd = d
					}
					sessModel, sessThinking = sh.EffectiveSessionModelThinking(sessID)
					if k := sh.SessionKind(sessID); k != "" {
						sessKind = k
					}
					if rp := sh.SessionRuntimeProfile(sessID); rp != "" {
						runtimeProfile = rp
					} else {
						runtimeProfile = sessKind
					}
				}
				promptProfile := "bot"
				if runtimeProfile == "workbench" {
					promptProfile = "workbench"
				}
				coreSrv, studio, worker := mcp.SessionServersForKind(sessID, runtimeProfile, sessCwd)
				// Freeze an immutable per-session SystemPrompt in memory so concurrent
				// sessions never race on the shared agentDir/SYSTEM.md disk file, and
				// forked child sessions reuse their parent's exact byte prefix.
				var sessSysPrompt string
				if sh != nil {
					sessSysPrompt = sh.SessionFrozenSystemPrompt(sessID)
				}
				// A session anchored to a project (layout p2 / p2v) gets canonical
				// L1 + frozen L2 as its system prompt; the member profile and project
				// updates reach the model through the transcript. Every other
				// session keeps the v1 prompt below, byte for byte.
				var layers projectPromptLayers
				if sh != nil && runtimeProfile != "bot" {
					if anchor := sh.SessionAnchor(sessID); anchor.Anchored() {
						built, lerr := buildProjectPromptLayers(anchor, promptProfile, agentDir, pluginsDir, settingPath, dir, memStore, reg, sh, sh.ProjectRegistry())
						if lerr != nil {
							log.Printf("session %s: project prompt layout %s unavailable (%v); using the v1 prompt", sessID, anchor.Layout, lerr)
						} else {
							layers = built
							if sessSysPrompt == "" {
								sessSysPrompt = built.SystemPrompt
								if botPrompt, ok := sh.BuildBotSystemPromptForSession(sessID); ok && strings.TrimSpace(botPrompt) != "" {
									sessSysPrompt = botPrompt + "\n\n" + sessSysPrompt
								}
							}
						}
					}
				}
				if sessSysPrompt == "" && sh != nil && runtimeProfile == "bot" {
					if botPrompt, ok := sh.BuildBotSystemPromptForSession(sessID); ok && strings.TrimSpace(botPrompt) != "" {
						sessSysPrompt = botPrompt + "\n\n" + buildSpecialistBotExecutionTail(memStore)
					}
				}
				if sessSysPrompt == "" {
					sessSysPrompt = buildSystemPrompt(promptProfile, agentDir, pluginsDir, settingPath, dir, memStore, reg, sh)
					if sh != nil {
						if botPrompt, ok := sh.BuildBotSystemPromptForSession(sessID); ok && strings.TrimSpace(botPrompt) != "" {
							sessSysPrompt = botPrompt + "\n\n" + sessSysPrompt
						}
					}
				}
				if sh != nil && sessSysPrompt != "" {
					sh.SetSessionFrozenSystemPrompt(sessID, sessSysPrompt)
				}
				sessEnv := map[string]string{}
				if sh != nil {
					for ek, ev := range sh.SessionExtraEnv(sessID) {
						if strings.TrimSpace(ek) != "" {
							sessEnv[ek] = ev
						}
					}
				}
				sessEnv["DEEPSEEK_API_KEY"] = getAPIKey()
				var sessACP pigo.ACPRuntimeConfig
				if sh != nil {
					sessACP = sh.BuildSessionACPRuntimeConfig(sessID, makeACPPermHandler(sessID))
				} else {
					sessACP = shell.BuildInitialACPRuntimeConfig(cfg, makeACPPermHandler(sessID), nil)
				}
				sessMaxTurns := 0
				if strings.HasPrefix(sessID, "cron-") || strings.HasPrefix(sessID, "bot-") || runtimeProfile == "bot" {
					sessMaxTurns = control.DefaultUnattendedMaxTurns
				}
				spg := pigo.New(pigo.Config{
					AgentDir: agentDir, Cwd: sessCwd, SessionDir: sDir,
					Provider: "deepseek", Model: sessModel, Thinking: sessThinking,
					SystemPrompt:          sessSysPrompt,
					MaxTurns:              sessMaxTurns,
					Env:                   sessEnv,
					LiteServer:            coreSrv,
					StudioServer:          studio,
					EnableBackgroundTasks: true,
					EnableHashlineEdit:    runtimeProfile == "workbench",
					BGArtifactDir:         sBGDir,
					MaxBGConcurrency:      2,
					WorkerServer:          worker,
					ACP:                   sessACP,
					FirstTurnMessages:     layers.MemberProfile,
					ProjectUpdate:         layers.ProjectUpdate,
					OnCompact: func(sessionLabel, summary string) {
						runCompactionMemoryHook(sh, memStore, distiller, wikiLLM, sessID, sessionLabel, summary)
					},
					BeforeToolCall: func(toolName string, input map[string]any) (bool, string) {
						return enforceBeforeToolCall(sh, sessID, workspaceDir, toolName, input)
					},
					BeforeChildToolCall: func(toolName string, input map[string]any) (bool, string) {
						return enforceChildBeforeToolCall(sh, sessID, workspaceDir, toolName, input)
					},
				})
				if err := spg.Start(); err != nil {
					return nil, err
				}
				return spg, nil
			}
			mcp.SetBGTaskLookup(func(taskID string) (string, bool) {
				if sh != nil {
					if p, ok := sh.LookupBGTaskOutput(taskID); ok {
						return p, true
					}
				}
				for _, t := range pg.BGTasks() {
					if t.ID == taskID && strings.TrimSpace(t.OutputFile) != "" {
						return t.OutputFile, true
					}
				}
				return "", false
			})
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

	var backendStartMu sync.Mutex
	var backendStarted bool
	ensureManagedRunning := func(targetModel, targetThinking string) {
		if managed == nil || !piOK {
			return
		}
		go func() {
			backendStartMu.Lock()
			started := backendStarted
			var err error
			if !started {
				err = managed.Start()
				if err == nil {
					backendStarted = true
				}
			} else {
				err = managed.Restart()
			}
			backendStartMu.Unlock()
			if err != nil {
				log.Printf("agent start/restart: %v", err)
				return
			}
			if r, ok := managed.(interface{ ReloadAuth() error }); ok {
				_ = r.ReloadAuth()
			}
			if strings.TrimSpace(targetModel) != "" {
				if strings.TrimSpace(targetThinking) == "" {
					targetThinking = "low"
				}
				_ = managed.SetModel(targetModel, targetThinking)
			}
			if !started && sh != nil {
				sh.RestoreMainSession()
			}
		}()
	}

	sh, err = shell.New(shell.Options{
		Data: data, Registry: reg, Bus: events, Backend: backend, Suggester: sugIface, Distiller: distiller, Dir: dir, SettingsPath: settingPath, AgentDir: agentDir, PluginsDir: pluginsDir, SessionDir: sessionDir, Memory: memStore, SessionDB: sessDB, BGStore: bgStore, WikiLLM: wikiLLM, ModelBroker: hostBroker, BackendFactory: backendFactory, PB: pb,
		UIChinese: strings.HasPrefix(mygo.App.Locale(), "zh"),
		HasKey:    hasKey, PiOK: piOK, PiErr: piErr,
		OnKey: func(k string) error {
			if !strings.HasPrefix(k, "sk-") || len(k) < 20 {
				return errors.New("That doesn't look like a DeepSeek key (they start with sk-).")
			}
			sh.SaveAPIKey(k)
			setAPIKey(k)
			if suggester != nil {
				suggester.SetAPIKey(k)
			}
			if hostBroker != nil {
				hostBroker.SetAPIKey(k)
			}
			if managed != nil {
				managed.SetEnv("DEEPSEEK_API_KEY", k)
				hasKey = true
				ensureManagedRunning("", "")
			}
			sh.UpdateAllBackendsEnv("DEEPSEEK_API_KEY", k)
			return nil
		},
		OnProviderReady: func(targetModel, targetThinking string) error {
			hasKey = true
			ensureManagedRunning(targetModel, targetThinking)
			return nil
		},
		OnInstall: onInstall,
	})
	if err != nil {
		_ = artifacts.Close()
		return err
	}
	sh.SetArtifactService(artifacts)
	// The shared transport belongs to Main, even when another tab is visible.
	mainInvocation := mcpserver.Invocation{SessionID: mainSessionID, Principal: "agent", WorkDir: sh.ActiveWorkDirForSession(mainSessionID)}
	mcp.SetInvocationResolver(func(context.Context) mcpserver.Invocation { return mainInvocation })
	mcp.SetAllowedRootsResolver(sh.AllowedRootsForSession)
	mcp.SetDeliveryHandler(sh.HandleDelivery)
	mcp.SetOutboundSendVerifier(sh.VerifyOutboundSendForMCP)
	mcp.SetArtifactOpener(sh.OpenArtifact)
	ui.set(sh.UI())
	termExec.set(sh.TerminalExecutor())
	mcp.SetProjectMounter(func(action, projectID string) ([]string, error) {
		targetSess := globalMountTracker.consume(action, projectID)
		switch action {
		case "mount":
			if err := sh.MountProject(targetSess, projectID); err != nil {
				return nil, err
			}
		case "unmount":
			if err := sh.UnmountProject(targetSess, projectID); err != nil {
				return nil, err
			}
		case "unmount_all":
			sh.UnmountProjectFromAllSessions(projectID)
		}
		return sh.SessionMountedProjects(targetSess), nil
	})
	// Dual-layer memory routing: a turn of a project thread writes its durable
	// knowledge to the project, and a vault thread never sees personal memory.
	mcp.SetMemoryTargetResolver(sh.MemoryTargetForSession)
	mcp.SetTeamProjects(sh.TeamProjects)
	mcp.SetPluginRuntime(pluginsDir, pb, func() {
		sh.ReloadPlugins()
	})
	mcp.SetIdeasScanner(sh.RunIdeasScanNow)
	mcp.SetScheduleTrigger(sh.TriggerSchedule)
	mcp.SetScriptCheckStateStore(sh.ScriptCheckStateStore())
	mcp.SetConnectorStore(sh.ConnectorStore())
	mcp.SetArtifactCardOpener(sh.ReopenArtifactCard)
	mcp.SetA2A(sh.A2ANode(), sh.SetA2AEnabled)
	mcp.SetA2APrivacyApproved(sh.ApproveA2ATurnPrivacy)
	mcp.SetIMController(sh)
	mcp.SetChatSessionController(sh)
	mcp.SetProjectThreadController(sh)
	mcp.SetModuleController(sh)
	mcp.SetLoopController(sh)
	mcp.SetEarlySamplesController(sh)
	mcp.SetTakeoverController(sh)
	studioSrv := sh.ArtifactStudioServer()
	if studioSrv != nil {
		studioSrv.SetWebSearchFunc(mcp.SearchWebSnippets)
	}
	mcp.SetArtifactStudio(studioSrv, sh.OnStudioArtifactOpened)
	mcp.SetStrictOfficeProvider(sh.StrictOfficeServer, sh.OnStrictOfficeOpened)
	mcp.SetArtifactBuilderProvider(sh.ArtifactBuilderServer, sh.OnBuilderAppOpened)
	mcp.SetAppContainer(sh.AppContainer())
	mcp.SetBotService(sh.BotService(), sh.ResolveSessionBotCaller)
	mcp.SetVisionOCR(sh.RunVisionOCR)
	mcp.SetArtifactVisualQA(sh.RunOutOfBandArtifactVisualQA)
	mcp.SetInlineWidgetCapable(sh.IsInlineHTMLWidgetsCapableForSession)
	mcp.SetComputerUseDriver(sh.ComputerUseDriver())
	mcp.SetDesktopGuideHandler(sh.ShowDesktopGuideFromMCP)
	if legacyPi {
		if err := mcp.Start(); err != nil {
			sh.CloseArtifactJobs()
			_ = artifacts.Close()
			return fmt.Errorf("MCP server: %w", err)
		}
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) { mcp.Close() })
	}

	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		sh.CloseModules()
		if bs := sh.BotService(); bs != nil {
			_ = bs.Close()
		}
	})
	if data.Schedules != nil {
		_, _ = data.Schedules.EnsureBuiltinIdeasSchedule()
	}
	sh.Run()
	bindShellOpenEvents(sh)
	ctrlSock := control.DefaultSocketPath(userData)
	if envSock := strings.TrimSpace(os.Getenv("AGENT_LITE_SOCKET")); envSock != "" {
		ctrlSock = envSock
	}
	if ctrlSrv, ctrlErr := control.StartServer(ctrlSock, shell.NewControlBridge(sh, userData, ctrlSock)); ctrlErr != nil {
		applog.Error("ipc", "control_server_failed", "socket", ctrlSock, "err", ctrlErr)
	} else {
		applog.Info("ipc", "control_server_listening", "socket", ctrlSock)
		mygo.App.OnWillQuit(func(*mygo.QuitEvent) { _ = ctrlSrv.Close() })
	}
	// Synced threads bound to this Mac run their tools with the app's own MCP
	// servers, behind the same permission guard as local sessions.
	sh.SetDeviceHooks(control.DeviceHooks{
		CallMCP: func(ctx context.Context, b devexec.Binding, tool string, args map[string]any) (string, bool, error) {
			core, studio, _ := mcp.SessionServersForKind(sh.SessionIDForThread(b.ThreadID), b.Kind, b.Cwd)
			return devexec.CallServerTool(ctx, []*gomcp.Server{core, studio}, tool, args)
		},
		BeforeToolCall: func(b devexec.Binding, tool string, args map[string]any) (bool, string) {
			return enforceBeforeToolCall(sh, sh.SessionIDForThread(b.ThreadID), workspaceDir, tool, args)
		},
		PersonalAdditions: func(kind string) string {
			profile := "bot"
			if kind == "workbench" {
				profile = "workbench"
			}
			return buildPersonalAdditions(profile, agentDir, pluginsDir, settingPath, dir, reg, sh)
		},
	})
	// Initialize the Team Server client workspace link (if this Mac is
	// connected to a Team Server) and close it cleanly on quit.
	sh.InitTeamClient()
	sh.StartLoopsScheduler()
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) { sh.Close() })
	if managed != nil && (hasKey || !legacyPi) && piOK {
		backendStartMu.Lock()
		err := managed.Start()
		if err == nil {
			backendStarted = true
		}
		backendStartMu.Unlock()
		if err != nil {
			log.Printf("agent start: %v", err)
		} else {
			sh.RestoreMainSession()
		}
	}
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		backend.Close()
		sh.CloseArtifactJobs()
		_ = artifacts.Close()
	})
	return nil
}

// runCompactionMemoryHook updates compaction state for sessionID and runs
// async boundary distillation + wiki compilation + fallback summary flush
// without returning early on a "discard" plan or leaking isolated projects.
func runCompactionMemoryHook(sh *shell.Shell, memStore *memory.Store, distiller memory.Distiller, wikiLLM memory.LLMFunc, sessionID, sessionLabel, summary string) {
	if sh != nil {
		sh.MarkPostCompactionFor(sessionID)
	}
	trimmed := strings.TrimSpace(summary)
	if memStore == nil || trimmed == "" {
		return
	}
	// Never leak transcripts from a session bound to an isolated project into
	// global personal wiki / events / daily memory.
	if sh != nil && sessionID != "" {
		for _, pid := range sh.SessionMountedProjects(sessionID) {
			if memStore.IsProjectIsolated(pid) {
				return
			}
		}
		// A session whose memory target is a project distills into that project,
		// never into personal events / daily / the personal wiki.
		if tgt, inf := sh.MemoryTargetForSession(sessionID); tgt.Mode == project.MemoryProject && tgt.Project != "" {
			go runProjectCompactionMemory(memStore, distiller, tgt, inf, sessionID, sessionLabel, trimmed)
			return
		}
	}
	go func() {
		distilled := false
		if distiller != nil {
			sourcePrefix := "主聊压缩 · "
			if sessionID != "" && sessionID != "main" {
				sourcePrefix = "会话压缩(" + sessionID + ") · "
			}
			dctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			plan, err := distiller.DistillMemory(dctx, memory.DistillInput{
				SourceLabel:   sourcePrefix + sessionLabel,
				AllowNewEvent: true,
				ActiveIndex:   memStore.ActiveIndexDigest(memory.DefaultDigestItems),
				UserProfile:   memStore.StaticUserPrompt(),
				Transcript:    trimmed,
			})
			cancel()
			if err == nil {
				if outcome, aerr := memStore.ApplyDistillPlanWithMerge(plan, true, false); aerr == nil {
					if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(outcome)), "discarded") {
						distilled = true
					}
				}
			}
		}
		if wikiLLM != nil {
			wctx, wcancel := context.WithTimeout(context.Background(), 45*time.Second)
			_, _ = memory.CompileWiki(wctx, memStore.PersonalWiki(), wikiLLM, memory.CompileInput{
				Kind:        memory.CompileKindTranscript,
				SourceLabel: "compact:" + sessionLabel,
				Sources:     map[string]string{"compaction_summary.md": trimmed},
			})
			wcancel()
		}
		if !distilled {
			_ = memStore.FlushCompactionSummary(sessionLabel, trimmed)
		}
	}()
}

// projectMountTracker correlates synchronous BeforeToolCall(sessionID, "project_space", ...)
// invocations with the immediately following mcp.SetProjectMounter callback so
// mounts always target the originating session even if the user switched tabs.
type projectMountCall struct {
	action    string
	projectID string
	sessionID string
	at        time.Time
}

type projectMountTracker struct {
	mu    sync.Mutex
	calls []projectMountCall
}

var globalMountTracker projectMountTracker

func (t *projectMountTracker) record(sessionID, toolName string, input map[string]any) {
	if sessionID == "" {
		return
	}
	base := strings.ToLower(strings.TrimSpace(toolName))
	base = strings.TrimPrefix(base, "mcp__lite__")
	base = strings.TrimPrefix(base, "mcp__studio__")
	base = strings.TrimPrefix(base, "mcp__worker__")
	if base != "project_space" {
		return
	}
	act, _ := input["action"].(string)
	act = strings.ToLower(strings.TrimSpace(act))
	pid, _ := input["id"].(string)
	if pid == "" {
		pid, _ = input["project_id"].(string)
	}
	pid = memory.SanitizeSlug(pid)
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	// Prune stale entries older than 30s.
	cutoff := now.Add(-30 * time.Second)
	kept := t.calls[:0]
	for _, c := range t.calls {
		if c.at.After(cutoff) {
			kept = append(kept, c)
		}
	}
	t.calls = append(kept, projectMountCall{
		action:    act,
		projectID: pid,
		sessionID: sessionID,
		at:        now,
	})
}

func (t *projectMountTracker) consume(action, projectID string) string {
	act := strings.ToLower(strings.TrimSpace(action))
	pid := memory.SanitizeSlug(projectID)
	now := time.Now()
	cutoff := now.Add(-30 * time.Second)
	t.mu.Lock()
	defer t.mu.Unlock()
	// Drop stale entries.
	kept := t.calls[:0]
	for _, c := range t.calls {
		if c.at.After(cutoff) {
			kept = append(kept, c)
		}
	}
	t.calls = kept
	// 1. Exact (action, projectID) match.
	for i := len(t.calls) - 1; i >= 0; i-- {
		c := t.calls[i]
		if c.action == act && (pid == "" || c.projectID == pid) {
			sess := c.sessionID
			t.calls = append(t.calls[:i], t.calls[i+1:]...)
			return sess
		}
	}
	// 2. project_space(action:"create") auto-calls projectMounter("mount", newID).
	if act == "mount" {
		for i := len(t.calls) - 1; i >= 0; i-- {
			c := t.calls[i]
			if c.action == "create" {
				sess := c.sessionID
				t.calls = append(t.calls[:i], t.calls[i+1:]...)
				return sess
			}
		}
	}
	// 3. Most recent project_space call within window (e.g. list).
	if len(t.calls) > 0 {
		last := t.calls[len(t.calls)-1]
		if act == "list" {
			return last.sessionID
		}
		t.calls = t.calls[:len(t.calls)-1]
		return last.sessionID
	}
	return ""
}

type beforeToolPolicyOpts struct {
	skipTurnBudget bool
	readOnlyACP    bool
}

// enforceBeforeToolCall enforces both A2A privacy isolation and the session's
// 3-tier PermissionMode via sandbox.ClassifyToolCallWithRoots (defaulting to
// ModeAutoSafe so existing workflows stay smooth while blocking catastrophic
// root destruction and gating out-of-workspace writes / ask mode).
func enforceBeforeToolCall(sh *shell.Shell, sessionID, workspaceDir, toolName string, input map[string]any) (bool, string) {
	blk, rsn, _, _ := enforceBeforeToolCallWithOptions(sh, sessionID, workspaceDir, toolName, input, beforeToolPolicyOpts{})
	return blk, rsn
}

// enforceChildBeforeToolCall enforces all hard security and sandbox policies
// for background worker and child subagent tool calls without decrementing the
// parent session's turn budget.
func enforceChildBeforeToolCall(sh *shell.Shell, sessionID, workspaceDir, toolName string, input map[string]any) (bool, string) {
	blk, rsn, _, _ := enforceBeforeToolCallWithOptions(sh, sessionID, workspaceDir, toolName, input, beforeToolPolicyOpts{skipTurnBudget: true})
	return blk, rsn
}

// enforceACPBeforeToolCall enforces all policies for external ACP permission
// requests with ReadOnlyArgs enabled and surfaces any edited/mutated flag so
// the ACP transport rejects rather than executing unedited commands.
func enforceACPBeforeToolCall(sh *shell.Shell, sessionID, workspaceDir, toolName string, input map[string]any) (bool, string, map[string]string, bool) {
	return enforceBeforeToolCallWithOptions(sh, sessionID, workspaceDir, toolName, input, beforeToolPolicyOpts{readOnlyACP: true})
}

func enforceBeforeToolCallWithOptions(sh *shell.Shell, sessionID, workspaceDir, toolName string, input map[string]any, opts beforeToolPolicyOpts) (bool, string, map[string]string, bool) {
	if sh != nil {
		if block, reason := sh.ValidateToolCallHardPolicies(sessionID, workspaceDir, toolName, input); block {
			return true, reason, nil, false
		}
		if !opts.skipTurnBudget {
			if block, reason := sh.CheckTurnBudgetBeforeToolCall(sessionID, toolName, input); block {
				return true, reason, nil, false
			}
		}
	}
	globalMountTracker.record(sessionID, toolName, input)
	mode := sandbox.ModeAutoSafe
	var mountedRoots []string
	privRoot := sandbox.DefaultPrivateBotsRoot()
	isPrivate := false
	if sh != nil {
		mode, mountedRoots = sh.SessionSandboxPolicy(sessionID)
		privRoot = sh.PrivateBotsRoot()
		isPrivate = sh.IsPrivateBotSession(sessionID)
	}
	dec := sandbox.ClassifySessionToolCall(mode, workspaceDir, mountedRoots, privRoot, isPrivate, toolName, input)
	if dec.Deny {
		return true, dec.Reason, nil, false
	}
	if dec.Allow {
		return false, "", nil, false
	}
	// MCP tools are classified inside the sandbox (read-only internal tools
	// are allowed; external mcp__<server>__* and mutating internal tools ask
	// in ModeAsk), so every Ask reaches the user. ConfirmSandboxToolForSession
	// reuses an Ask-mode approval for 30 minutes per (session, namespace).
	if dec.Ask {
		if sh != nil {
			if opts.readOnlyACP {
				return sh.ConfirmACPToolForSession(sessionID, mode, toolName, input, dec, workspaceDir)
			}
			block, reason, editedArgs, mutated := sh.ConfirmSandboxToolForSessionWithOptions(sessionID, mode, toolName, input, dec, shell.ConfirmToolOptions{
				WorkspaceDir: workspaceDir,
			})
			if block {
				return true, reason, editedArgs, mutated
			}
			// Defense-in-depth re-validation against all hard policies after
			// edited/redacted args mutate input (without re-counting turn budget).
			if mutated {
				if blk, rsn := sh.ValidateToolCallHardPolicies(sessionID, workspaceDir, toolName, input); blk {
					return true, rsn, editedArgs, true
				}
			}
			return false, "", editedArgs, mutated
		}
		// Nobody to ask: fail closed on anything risky.
		if dec.RiskLevel == sandbox.RiskHigh || dec.RiskLevel == sandbox.RiskCritical {
			return true, dec.Reason, nil, false
		}
	}
	return false, "", nil, false
}

// isShellCommandTool reports whether toolName runs its "command" input
// through a shell: bash, and bg_proc_start (a supervised background bash).
func isShellCommandTool(toolName string) bool {
	switch strings.ToLower(strings.TrimSpace(toolName)) {
	case "bash", "bg_proc_start":
		return true
	}
	return false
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

// loadDisabledSet reads either disabled_skills or disabled_apps from ~/.agent_lite/setting.json.
func loadDisabledSet(settingPath string, dir *store.Dir, kind string) map[string]bool {
	out := map[string]bool{}
	st := shell.LoadSettingsFile(settingPath, dir)
	list := st.DisabledSkills
	if kind == "apps" {
		list = st.DisabledApps
	}
	for _, id := range list {
		out[id] = true
	}
	return out
}

var workbenchExcludedSkills = map[string]bool{
	"agent-lite-design":       true,
	"agent-lite-app-builder":  true,
	"agent-lite-proactive":    true,
	"agent-lite-check-script": true,
	"koi-pond":                true,
	"pixel-stroll":            true,
	"legal-practice":          true,
}

func buildSpecialistBotExecutionTail(memStore *memory.Store) string {
	memSnap := ""
	if memStore != nil {
		memSnap = strings.TrimSpace(memStore.StaticUserPrompt())
	}
	if memSnap == "" {
		memSnap = "(No saved user preferences yet.)"
	}
	return `## Specialist Execution & Verification Rules
- You have full local execution (` + "`bash`, `read`, `write`, `edit`, `grep`, `find`, `ls`, `subagent`, `bg_proc_*`" + `) plus ` + "`quick_calc`, `web_search`, `memory`, `artifact_studio`, `artifact_manage`, `send_file`, `send_media`, `send_widget`, and `show_card`" + `.
- Use ` + "`quick_calc`" + ` for arithmetic, unit conversions, and time zones; verify code changes with real tests (` + "`pytest`, `go test -race`, `node --test`" + `) and keep git repos clean (` + "`__pycache__`" + `/temp files removed before final commits).
- For Design & Office Studio projects (` + "`design` `.dc.html` artboards/prototypes, `design-system` `tokens.json`, `slides` 1920x1080 decks, `sheets` formula workbooks, `whiteboard` diagrams, or `verify` acceptance boards" + `), ALWAYS call ` + "`skill_read(\"artifact-studio\")`" + ` FIRST (before calling ` + "`artifact_studio`" + `), build/validate via ` + "`artifact_studio`" + ` (` + "`check`" + ` ` + "`problems: 0`" + `), and finish directly without external headless browser loops. For quick single-file inline calculators/simulators, use ` + "`send_widget`" + ` (run ` + "`artifact_visual_qa`" + ` at most once; do not run Playwright screenshot loops unless asked).
- Honor ` + "`[active_rules]`" + ` priority (L1 > L2 > L3 > Project > turn) and ` + "`[auto_recall]`" + ` project boundaries (never write into unmounted projects; never read ` + "`clipboard.json`" + `).
- User Profile (USER.md):
` + memSnap
}

// buildSystemPrompt renders a static, KV-Cache-friendly system prompt for
// either the "bot" (Personal Agent) or "workbench" (Engineering Workspace)
// profile. Progressive disclosure (3-tier): only compact 1-line skill/module
// indices go into the system prompt; full playbooks load on demand via skill_read.
func buildSystemPrompt(profile, agentDir, pluginsDir, settingPath string, dir *store.Dir, memStore *memory.Store, reg *capability.Registry, sh *shell.Shell) string {
	return buildSystemPromptLayout(profile, agentDir, pluginsDir, settingPath, dir, memStore, reg, sh, false)
}

// buildSystemPromptLayout is buildSystemPrompt with the layout choice. With
// canonical == false the output is the v1 prompt, byte-identical to v0.10.1.
// With canonical == true it is L1 of the 4-layer layout: built-in skills and
// capabilities only, and a constant in place of USER.md, so the text is the
// same for every member of a project and never changes with user settings.
func buildSystemPromptLayout(profile, agentDir, pluginsDir, settingPath string, dir *store.Dir, memStore *memory.Store, reg *capability.Registry, sh *shell.Shell, canonical bool) string {
	if canonical {
		return buildCanonicalSystemPrompt(profile)
	}
	disabledSkills := loadDisabledSet(settingPath, dir, "skills")
	if profile == "workbench" {
		merged := make(map[string]bool, len(disabledSkills)+len(workbenchExcludedSkills))
		for k, v := range disabledSkills {
			merged[k] = v
		}
		for k := range workbenchExcludedSkills {
			merged[k] = true
		}
		disabledSkills = merged
	}
	disabledApps := loadDisabledSet(settingPath, dir, "apps")
	skillsIdx := sysmgr.NewSkillStore(agentDir).CatalogSection(disabledSkills)
	if profile != "workbench" {
		if reg != nil {
			plugReg := plugin.NewRegistry(pluginsDir, reg)
			skillsIdx += plugReg.CatalogSection(disabledApps)
		}
		if sh != nil {
			// Compact 1-line module catalog only (full playbooks load via skill_read
			// or module_control(action:"list"), preventing multi-KB SYSTEM.md bloat).
			if modCat := strings.TrimSpace(sh.ModuleSkillCatalogSection()); modCat != "" {
				skillsIdx += "\n" + modCat + "\n"
			}
		}
	} else if sh == nil {
		skillsIdx += "\n- module:artifact-studio (Artifacts Studio): Create, revise, validate, review, and share Design (.dc.html), Design System, Slides, Sheets, Whiteboard, and Verify studio artifacts via artifact_studio.\n"
	} else if _, _, ok := sh.ReadModuleSkill(oabridge.BuiltinModuleID); ok {
		skillsIdx += "\n- module:artifact-studio (Artifacts Studio): Create, revise, validate, review, and share Design (.dc.html), Design System, Slides, Sheets, Whiteboard, and Verify studio artifacts via artifact_studio.\n"
	}
	memSnap := ""
	if memStore != nil {
		// Inject ONLY static USER.md so dynamic INDEX.md/daily updates never
		// invalidate DeepSeek's prompt KV-Cache prefix.
		memSnap = memStore.StaticUserPrompt()
	}
	if strings.TrimSpace(memSnap) == "" {
		memSnap = "(No saved user preferences yet.)"
	}
	tmpl := systemPrompt
	if profile == "workbench" {
		tmpl = workbenchSystemPrompt
	}
	prompt := strings.Replace(tmpl, "{{skills}}", skillsIdx, 1)
	prompt = strings.Replace(prompt, "{{memory}}", memSnap, 1)
	if reg != nil {
		prompt = strings.Replace(prompt, "{{capabilities}}", reg.SystemList(), 1)
	} else {
		prompt = strings.Replace(prompt, "{{capabilities}}", "", 1)
	}
	return prompt
}

// writeSystemPrompt writes the Bot SYSTEM.md into agentDir before starting pi-go.
func writeSystemPrompt(agentDir, pluginsDir, settingPath string, dir *store.Dir, memStore *memory.Store, reg *capability.Registry, sh *shell.Shell) error {
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return err
	}
	prompt := buildSystemPrompt("bot", agentDir, pluginsDir, settingPath, dir, memStore, reg, sh)
	if sh != nil {
		sh.SetSessionFrozenSystemPrompt("main", prompt)
	}
	return store.WriteAtomic(filepath.Join(agentDir, "SYSTEM.md"), []byte(prompt))
}

// writeAgentDir writes mcp.json and SYSTEM.md before each legacy Pi start. The
// token is expanded from the environment, so it is never on disk.
func writeAgentDir(agentDir, pluginsDir, settingPath string, dir *store.Dir, memStore *memory.Store, mcpURL string, reg *capability.Registry, sh *shell.Shell) error {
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
	return writeSystemPrompt(agentDir, pluginsDir, settingPath, dir, memStore, reg, sh)
}

// lateUI forwards to the shell's UI once it exists: the MCP server starts
// first, so its URL can go into the agent's config.
type lateUI struct{ ui mcpserver.UI }

type lateTerminal struct {
	mu   sync.RWMutex
	exec mcpserver.TerminalExecutor
}

func (l *lateTerminal) set(exec mcpserver.TerminalExecutor) {
	l.mu.Lock()
	l.exec = exec
	l.mu.Unlock()
}

func (l *lateTerminal) TerminalExec(ctx context.Context, req mcpserver.TerminalExecRequest) (mcpserver.TerminalExecResult, error) {
	l.mu.RLock()
	exec := l.exec
	l.mu.RUnlock()
	if exec == nil {
		return mcpserver.TerminalExecResult{ExitCode: -1}, errors.New("terminal is not ready yet")
	}
	return exec.TerminalExec(ctx, req)
}

func (l *lateTerminal) TerminalRead(ctx context.Context, req mcpserver.TerminalReadRequest) (mcpserver.TerminalScreen, error) {
	l.mu.RLock()
	exec := l.exec
	l.mu.RUnlock()
	if exec == nil {
		return mcpserver.TerminalScreen{}, nil
	}
	return exec.TerminalRead(ctx, req)
}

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
func (l *lateUI) DesktopSnapshot() mcpserver.DesktopSnapshot {
	if dc, ok := l.ui.(mcpserver.DesktopController); ok {
		return dc.DesktopSnapshot()
	}
	return mcpserver.DesktopSnapshot{}
}
func (l *lateUI) MoveCard(ctx context.Context, target string, x, y *int, dx, dy int, anchor string) (mcpserver.WindowInfo, error) {
	if dc, ok := l.ui.(mcpserver.DesktopController); ok {
		return dc.MoveCard(ctx, target, x, y, dx, dy, anchor)
	}
	return mcpserver.WindowInfo{}, fmt.Errorf("desktop controller unavailable")
}
func (l *lateUI) ResizeCard(ctx context.Context, target string, width, height int) (mcpserver.WindowInfo, error) {
	if dc, ok := l.ui.(mcpserver.DesktopController); ok {
		return dc.ResizeCard(ctx, target, width, height)
	}
	return mcpserver.WindowInfo{}, fmt.Errorf("desktop controller unavailable")
}
func (l *lateUI) ArrangeDesktop(ctx context.Context, action, target, group, boardID string) (string, error) {
	if dc, ok := l.ui.(mcpserver.DesktopController); ok {
		return dc.ArrangeDesktop(ctx, action, target, group, boardID)
	}
	return "", fmt.Errorf("desktop controller unavailable")
}
func (l *lateUI) ControlApp(ctx context.Context, setting, value string) (string, error) {
	if dc, ok := l.ui.(mcpserver.DesktopController); ok {
		return dc.ControlApp(ctx, setting, value)
	}
	return "", fmt.Errorf("desktop controller unavailable")
}

// runEvalCLI runs the headless multi-task DeepSeek Design-Harness benchmark in
// isolated temporary sandboxes (zero impact on user data/sessions/plugins).
// Usage: Agent Lite --eval [--profiles=legacy:deepseek-v4-flash:low,progressive:deepseek-v4-flash:off,progressive:deepseek-v4-flash:low] [--tasks=all|T1,T2] [--bust-cache] [--out=/path/to/report.json]
func runEvalCLI(args []string) int {
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	profilesFlag := fs.String("profiles", "progressive:deepseek-v4-flash:off,progressive:deepseek-v4-flash:low", "comma-separated mode:model:thinking specs")
	tasksFlag := fs.String("tasks", "all", "all or comma-separated task ID prefixes (e.g. T1,T4,T5)")
	bustCache := fs.Bool("bust-cache", false, "append unique nonce to system prompt to bypass server KV prefix cache")
	outPath := fs.String("out", "", "optional JSON report output path")
	timeoutSecs := fs.Int("timeout", 90, "per-task timeout in seconds")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	mygo.App.SetName("Agent Lite")
	key := resolveEvalAPIKey()
	if key == "" {
		fmt.Fprintf(os.Stderr, "eval: neither %s deepseek_api_key nor DEEPSEEK_API_KEY is set\n", shell.DefaultSettingPath())
		return 1
	}

	var tasks []eval.Task
	allTasks := eval.DefaultTasks()
	if strings.TrimSpace(*tasksFlag) == "" || *tasksFlag == "all" {
		tasks = allTasks
	} else {
		wanted := strings.Split(*tasksFlag, ",")
		for _, t := range allTasks {
			for _, w := range wanted {
				w = strings.TrimSpace(w)
				if w != "" && strings.HasPrefix(strings.ToLower(t.ID), strings.ToLower(w)) {
					tasks = append(tasks, t)
					break
				}
			}
		}
	}
	if len(tasks) == 0 {
		fmt.Fprintf(os.Stderr, "eval: no tasks matched %q\n", *tasksFlag)
		return 2
	}

	var profiles []eval.Profile
	for _, spec := range strings.Split(*profilesFlag, ",") {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		parts := strings.Split(spec, ":")
		if len(parts) != 3 {
			fmt.Fprintf(os.Stderr, "eval: invalid profile %q (want mode:model:thinking)\n", spec)
			return 2
		}
		mode := eval.HarnessMode(parts[0])
		if mode != eval.ModeProgressive && mode != eval.ModeLegacy {
			fmt.Fprintf(os.Stderr, "eval: invalid mode %q (want progressive|legacy)\n", parts[0])
			return 2
		}
		profiles = append(profiles, eval.Profile{
			Name:        spec,
			Mode:        mode,
			Model:       parts[1],
			Thinking:    parts[2],
			BustCache:   *bustCache,
			TimeoutSecs: *timeoutSecs,
		})
	}

	report := eval.SuiteReport{GeneratedAt: time.Now().Format(time.RFC3339)}
	ctx := context.Background()
	for _, p := range profiles {
		fmt.Fprintf(os.Stderr, "=== Profile: %s (bust_cache=%v) ===\n", p.Name, p.BustCache)
		for _, task := range tasks {
			fmt.Fprintf(os.Stderr, "  running %s ... ", task.ID)
			r := eval.RunTask(ctx, key, systemPrompt, p, task)
			report.Results = append(report.Results, r)
			fmt.Fprintf(os.Stderr, "score=%d/%d turn1_in=%d cacheR=%d out=%d ttft=%dms total=%dms errs=%d\n",
				r.Score, r.MaxScore, r.Turn1InputTokens, r.CacheReadTokens, r.OutputTokens, r.TTFTMs, r.TotalMs, len(r.ToolErrors))
		}
	}

	fmt.Println(eval.FormatMarkdownTable(report.Results))
	if *outPath != "" {
		b, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(*outPath, b, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "eval: write report %s: %v\n", *outPath, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "saved JSON report -> %s\n", *outPath)
	}
	return 0
}

// resolveEvalAPIKey prefers ~/.agent_lite/setting.json over shell environment
// variables, matching start(), so a stale DEEPSEEK_API_KEY in the parent shell
// never shadows the user's configured key.
func resolveEvalAPIKey() string {
	cfg := shell.LoadSettingsFile(shell.DefaultSettingPath(), nil)
	if k := strings.TrimSpace(cfg.DeepSeekAPIKey); k != "" {
		return k
	}
	return strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
}

// runEvalLongCLI executes the real multi-day, multi-session, compaction +
// restart long-horizon benchmark in an isolated temporary sandbox.
func runEvalLongCLI(args []string) int {
	fs := flag.NewFlagSet("eval-long", flag.ContinueOnError)
	modelFlag := fs.String("model", "deepseek-v4-flash", "DeepSeek model ID")
	thinkingFlag := fs.String("thinking", "low", "thinking level (off|low|medium|high)")
	timeoutSecs := fs.Int("timeout", 110, "per-turn timeout in seconds")
	outPath := fs.String("out", "", "optional JSON report output path")
	mdPath := fs.String("md", "", "optional Markdown report output path")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	mygo.App.SetName("Agent Lite")
	key := resolveEvalAPIKey()
	if key == "" {
		fmt.Fprintf(os.Stderr, "eval-long: neither %s deepseek_api_key nor DEEPSEEK_API_KEY is set\n", shell.DefaultSettingPath())
		return 1
	}

	fmt.Fprintf(os.Stderr, "=== Agent Lite Long-Horizon Benchmark (%s thinking=%s) ===\n", *modelFlag, *thinkingFlag)
	rep := eval.RunLongHorizon(context.Background(), eval.LongHorizonOptions{
		APIKey:              key,
		ProgressiveSystemMD: systemPrompt,
		Model:               *modelFlag,
		Thinking:            *thinkingFlag,
		TurnTimeout:         time.Duration(*timeoutSecs) * time.Second,
		ProgressFn: func(msg string) {
			fmt.Fprintf(os.Stderr, "%s %s\n", time.Now().Format("15:04:05"), msg)
		},
	})

	md := eval.RenderLongHorizonMarkdown(rep)
	fmt.Fprintf(os.Stderr, "\n=== RESULT: %d / %d (cache=%d%%, %.1fs, $%.4f, %d workspace files) ===\n",
		rep.Score, rep.MaxScore, rep.OverallCachePct, rep.DurationSecs, rep.TotalCostUSD, len(rep.WorkspaceFiles))
	for _, ch := range rep.Checks {
		mark := "FAIL"
		if ch.Pass {
			mark = "PASS"
		}
		fmt.Fprintf(os.Stderr, "  [%s] (%2d) %-12s %s — %s\n", mark, ch.Weight, ch.Category, ch.Name, ch.Detail)
	}

	if *outPath != "" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		if err := os.WriteFile(*outPath, b, 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "eval-long: write json %s: %v\n", *outPath, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "saved JSON report -> %s\n", *outPath)
	}
	if *mdPath != "" {
		if err := os.WriteFile(*mdPath, []byte(md), 0o600); err != nil {
			fmt.Fprintf(os.Stderr, "eval-long: write md %s: %v\n", *mdPath, err)
			return 1
		}
		fmt.Fprintf(os.Stderr, "saved Markdown report -> %s\n", *mdPath)
	} else {
		fmt.Println(md)
	}
	return 0
}

func runEvalRecallCLI(args []string) int {
	fs := flag.NewFlagSet("eval-recall", flag.ContinueOnError)
	modelFlag := fs.String("model", "deepseek-v4-flash", "DeepSeek model ID")
	thinkingFlag := fs.String("thinking", "low", "thinking level")
	outPath := fs.String("out", "", "optional JSON report output path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	mygo.App.SetName("Agent Lite")
	key := resolveEvalAPIKey()
	if key == "" {
		fmt.Fprintf(os.Stderr, "eval-recall: API key missing\n")
		return 1
	}
	fmt.Fprintf(os.Stderr, "=== Agent Lite 4-Topic Cross-Change + Archive Zero-History Recall Stress ===\n")
	rep := eval.RunRecallStress(context.Background(), eval.LongHorizonOptions{
		APIKey:              key,
		ProgressiveSystemMD: systemPrompt,
		Model:               *modelFlag,
		Thinking:            *thinkingFlag,
		ProgressFn: func(msg string) {
			fmt.Fprintf(os.Stderr, "%s %s\n", time.Now().Format("15:04:05"), msg)
		},
	})
	fmt.Fprintf(os.Stderr, "\n=== RECALL STRESS RESULT: %d/%d | hits=%d/%d | mixups=%d | avg_ms=%dms | avg_mem_hops=%.2f | cache=%d%% | $%.4f ===\n",
		rep.Score, rep.MaxScore, rep.RecallHits, rep.RecallTotal, rep.CrossTopicMixups, rep.AvgRecallMs, rep.AvgMemoryHops, rep.OverallCachePct, rep.TotalCostUSD)
	for _, ch := range rep.Checks {
		mark := "FAIL"
		if ch.Pass {
			mark = "PASS"
		}
		fmt.Fprintf(os.Stderr, "  [%s] (%2d) %-16s %s — %s\n", mark, ch.Weight, ch.Category, ch.Name, ch.Detail)
	}
	if *outPath != "" {
		b, _ := json.MarshalIndent(rep, "", "  ")
		_ = os.WriteFile(*outPath, b, 0o600)
	}
	return 0
}

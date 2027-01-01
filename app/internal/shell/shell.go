// Package shell is Agent Lite's interface: the tray icon, the floating
// ball, the global shortcut, the chat panel with chips and cards, and the
// fragments (small windows showing one app view). It also runs the
// reminder and timer scheduler and the clipboard watcher.
package shell

import (
	"context"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/a2a"
	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/bgmgr"
	"agentlite/internal/botpool"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/imbridge"
	"agentlite/internal/macos"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/modelbroker"
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// Shell holds the app's state and windows.
type Shell struct {
	taskLive     map[string]*taskLive
	taskReceipts taskReceiptOutbox

	artifactSvc *artifact.Service
	artifactUI  *ArtifactController
	commentUI   *composerCommentStore
	thumbs      *artifactThumbCache
	lightbox    *ui.Signal[*artifactLightbox]
	mediaTail   *ui.Signal[int]

	data       *apps.Data
	reg        *capability.Registry
	bus        *bus.Bus
	backend    agent.Backend
	suggester  agent.Suggester
	distiller  memory.Distiller
	settings   *settingsStore
	usage      *usageLog
	dir        *store.Dir
	agentDir   string
	sessionDir string
	mcpStore   *sysmgr.MCPStore
	skStore    *sysmgr.SkillStore
	connStore  *sysmgr.ConnectorStore
	a2aNode      *a2a.Node
	a2aMu        sync.Mutex
	a2aTurn      a2aTurnState
	a2aQueue     []a2aQueuedWakeup
	a2aConfirm   func(ctx context.Context, req mcpserver.ConfirmRequest) bool
	feishuMu     sync.Mutex
	feishuBridge *imbridge.FeishuBridge
	feishuCancel context.CancelFunc
	plugins    *plugin.Registry
	pb         *pbhost.Host

	synced           syncedState
	chat             chat
	frags            fragments
	pulse            pulseState
	testPerms        macos.PermissionStatus
	permCache        macos.PermissionStatus
	permCachedAt     time.Time
	permResetting    bool
	permResetNote    string
	enforcePermGate  bool
	observeContextFn func() DesktopContextSnapshot

	panel *mygo.Window
	ball  *mygo.Window
	dock  *mygo.Window // arranges the cards (cards.go)
	shelf *mygo.Window // the stowed cards' header
	tray  *mygo.Tray
	lite  liteState

	petals         *mygo.Window // the ball's hover menu (petals.go)
	ballIn         bool
	petalsIn       bool
	petalsClosing  bool
	petalsGen      uint64
	petalsRun      uint64
	ballHoverSince time.Time
	ballClickAt    time.Time
	ballActiveAt   time.Time
	ballDimmed     bool
	ballDragging   bool
	ballDragMoved  bool
	ballDragCursor mygo.Point
	ballDragWin    mygo.Point
	ballDraggedAt  time.Time
	ballDragGen    uint64
	ballDragAbort  bool // the press was canceled: its end is no click
	petalsShownAt  time.Time
	petalsLeftAt   time.Time
	mouseWasDown   bool

	chipsWin     *mygo.Window // chips under the panel (chips.go)
	chipsClosing bool
	chipsGen     uint64
	chipsRun     uint64
	chipsH       int
	chipsFor     rect // the panel bounds the chips were placed for
	chipsForH    int
	chipsRound   int

	panelOpen      bool // user-opened main Chat window (behaves like a persistent desktop App card)
	panelStowed    bool // main Chat window tucked away via Stow, restored by Restore
	panelClosing   bool
	panelGen       uint64
	panelRun       uint64
	panelCurW      int
	panelCurH      int
	panelResizing  bool
	panelResizeW   float64
	panelResizeH   float64
	panelResizeGen uint64
	autoPopUI      bool // tests may enable to verify tall Interactive UI auto-pop without real windows

	manage  *mygo.Window // the window manager sheet (manage.go)
	mg      manageState
	explore exploreState // Material Design 3 Expressive Spotlight "探索" hub (explore.go)
	console consoleState // Unified Quiet-M3E Desktop Console & T3 Workbench (console.go)
	board   boardState   // Paradigm A: unified Blueprint Board window (board.go)
	side   sidecarState // Paradigm B: horizontal Master-Detail sidecar (sidecar.go)
	hintW  *mygo.Window // a short hint at the bottom (hint.go)
	hint   hintState
	pileWs map[string]*mygo.Window // pile labels in By group (piles.go)

	ranked     []capability.Chip // the ranker's chips, for suggestions
	copiedCard *card.Card        // the result card whose Copy says "Copied"

	liteShortcut string // Option-Space when it registered

	uiChinese   bool
	shortcut    string // the shortcut that registered, or ""
	shortcutErr string

	// setup
	hasKey            bool
	piOK              bool
	piErr             string
	onKey             func(key string) error             // saves the key and restarts the agent
	onProviderReady   func(model, thinking string) error // starts or restarts the managed backend after any provider is configured
	onInstall         func() error                       // installs the pinned Pi
	mainBackendWaking atomic.Bool

	// turn metrics for the usage log
	turnStart  time.Time
	firstToken time.Duration
	toolCalls  int
	toolErrors int

	// panel placement
	panelSource string
	lastBlur    time.Time

	pickingAttachments bool // native picker temporarily takes focus from Lite

	// ball
	pulseUntil time.Time
	pulseRun   uint64 // bumps when a reminder fires: the ball wobbles

	// the agent on the cards (agentfx.go) and the trace (trace.go)
	work       map[string]*cardWork
	rowFx      map[string]*rowEffect
	clipThumbs map[string]ui.ImageSource
	upd        updateState
	trace      traceState

	clip clipWatch
	ps   panelState
	sug  smartSuggestState
	pro  proactiveState
	mem      *memory.Store
	sessDB   *memory.SessionDB
	autoWiki *memory.AutoWikiEngine
	bgStore  *bgmgr.Store
	wikiLLM     memory.LLMFunc
	modelBroker *modelbroker.HostBroker
	botSvc         *botpool.Service
	providerBridge ProviderAuthBridge
	modRT          *moduleRuntime
	modRTMu     sync.Mutex
	modWV       *moduleWebViewHost
	pluginModel pluginModelGate
	sess    sessionsState
	sessRT  struct {
		mu          sync.Mutex
		backends    map[string]agent.Backend
		loadedFile  map[string]string
		sessionMu   map[string]*sync.Mutex
		pendingInit map[string]chan struct{}
	}
	backendFactory BackendFactory
	scriptCheck    shellScriptCheckState

	// the embedded team server and this device's team connection
	// (team_server_bridge.go, team_server_gui.go)
	team teamServerState

	// background task delegation (bgtasks.go) & message routing (routing.go)
	bgWakeupTurn   bool
	bgDismissedSig string
	ambientNotes   []AmbientNote
	ambientSeq     int
	hitlLitePops   int
	hitlNotifyHook func(hitlNotice)

	toasts        []pendingToast
	focusInput    bool
	testClipboard string                                          // what tests would have copied
	pickFolder    func(title, defaultPath string) (string, error) // optional override for folder picker in tests

	quitting bool

	seen map[string]bool // entrances that played (anim.go)

	// MyGo 1.0 reactive signals & context tracking
	rev         *ui.Signal[uint64]
	rightRev    *ui.Signal[uint64]
	themeS      *ui.Signal[*ui.Theme]
	strSigs     map[string]*ui.Signal[string]
	uiCtxs      []*ui.Context
	suppressInv int

	queueMu   sync.Mutex
	queue     []func()
	testMu    sync.Mutex   // tests: mainWait's stand-in for the main thread
	uiGID     atomic.Int64 // live MyGo UI goroutine ID for re-entrant-safe runOnUI
	testUIGID atomic.Int64 // testMu owner goroutine ID for re-entrant-safe runOnUI
}

// runQueued runs what onMain queued (tests only) and returns how many ran.
func (s *Shell) runQueued() int {
	s.queueMu.Lock()
	q := s.queue
	s.queue = nil
	s.queueMu.Unlock()
	for _, fn := range q {
		fn()
	}
	return len(q)
}

func (s *Shell) revSig() *ui.Signal[uint64] {
	if s.rev == nil {
		s.rev = ui.NewSignal(uint64(0))
	}
	return s.rev
}

func (s *Shell) rightRevSig() *ui.Signal[uint64] {
	if s.rightRev == nil {
		s.rightRev = ui.NewSignal(uint64(0))
	}
	return s.rightRev
}

func (s *Shell) themeSig() *ui.Signal[*ui.Theme] {
	if s.themeS == nil {
		s.themeS = ui.NewSignal(theme.Pieces())
	}
	return s.themeS
}

// attachView binds a window or Tester *ui.Context so queued onMain callbacks
// drain cleanly and background goroutines can post updates via c.Post.
func (s *Shell) attachView(c *ui.Context) {
	if s.panel != nil {
		if gid := currentGoroutineID(); gid != 0 {
			s.uiGID.Store(gid)
		}
	}
	s.suppressInv++
	s.runQueued()
	s.suppressInv--
	s.queueMu.Lock()
	s.uiCtxs = append(s.uiCtxs, c)
	s.queueMu.Unlock()
	ui.OnCleanup(func() {
		s.queueMu.Lock()
		for i, x := range s.uiCtxs {
			if x == c {
				s.uiCtxs = append(s.uiCtxs[:i], s.uiCtxs[i+1:]...)
				break
			}
		}
		s.queueMu.Unlock()
	})
}

// strSig returns a stable *ui.Signal[string] keyed by id, initialized from *ptr.
func (s *Shell) strSig(key string, ptr *string) *ui.Signal[string] {
	if s.strSigs == nil {
		s.strSigs = map[string]*ui.Signal[string]{}
	}
	sig, ok := s.strSigs[key]
	if !ok {
		v := ""
		if ptr != nil {
			v = *ptr
		}
		sig = ui.NewSignal(v)
		s.strSigs[key] = sig
	}
	return sig
}

// setStr updates both *ptr and its bound *ui.Signal[string] (if created).
func (s *Shell) setStr(key string, ptr *string, val string) {
	if ptr != nil {
		*ptr = val
	}
	if s.strSigs != nil {
		if sig, ok := s.strSigs[key]; ok && sig.Peek() != val {
			sig.Set(val)
		}
	}
}

// initStrInRender initializes or replaces a string draft signal before an input
// mounts during render without mutating a tracked signal inside a component body.
func (s *Shell) initStrInRender(key string, ptr *string, val string) {
	if ptr != nil {
		*ptr = val
	}
	if s.strSigs == nil {
		s.strSigs = map[string]*ui.Signal[string]{}
	}
	if sig, ok := s.strSigs[key]; !ok || sig.Peek() != val {
		s.strSigs[key] = ui.NewSignal(val)
	}
}

// bindInput wires a TextInputElement to a stable string signal backed by *ptr.
func (s *Shell) bindInput(key string, ptr *string, onEdit func(string)) *ui.TextInputElement {
	sig := s.strSig(key, ptr)
	in := ui.TextInput(sig)
	in.OnChange(func() {
		v := sig.Peek()
		if ptr != nil {
			*ptr = v
		}
		if onEdit != nil {
			onEdit(v)
		}
	})
	return in
}

// bindArea wires a TextAreaElement to a stable string signal backed by *ptr.
func (s *Shell) bindArea(key string, ptr *string, onEdit func(string)) *ui.TextAreaElement {
	sig := s.strSig(key, ptr)
	ta := ui.TextArea(sig)
	ta.OnChange(func() {
		v := sig.Peek()
		if ptr != nil {
			*ptr = v
		}
		if onEdit != nil {
			onEdit(v)
		}
	})
	return ta
}

// Options are what the shell needs.
type Options struct {
	Data         *apps.Data
	Registry     *capability.Registry
	Bus          *bus.Bus
	Backend      agent.Backend
	Suggester    agent.Suggester
	Distiller    memory.Distiller
	Dir          *store.Dir
	SettingsPath string
	AgentDir     string
	PluginsDir   string
	SessionDir   string
	Memory         *memory.Store
	SessionDB      *memory.SessionDB
	BGStore        *bgmgr.Store
	WikiLLM        memory.LLMFunc
	ModelBroker    *modelbroker.HostBroker
	BotService     *botpool.Service
	BackendFactory BackendFactory
	PB             *pbhost.Host
	UIChinese    bool
	HasKey       bool
	PiOK         bool
	PiErr        string
	OnKey           func(key string) error
	OnProviderReady func(model, thinking string) error
	OnInstall       func() error
}

// New makes a shell without windows (tests use it as is).
func New(o Options) (*Shell, error) {
	st, err := loadSettings(o.Dir, o.SettingsPath)
	if err != nil {
		return nil, err
	}
	theme.SetSkin(st.get().Theme)
	agentDir := o.AgentDir
	if agentDir == "" && o.Dir != nil {
		agentDir = o.Dir.Path()
	}
	pluginsDir := o.PluginsDir
	if pluginsDir == "" && o.Dir != nil {
		pluginsDir = o.Dir.Path() + "/plugins"
	}
	pb := o.PB
	if pb == nil && o.Dir != nil {
		pb = pbhost.NewHost(o.Dir.Path() + "/pb_data")
	}
	uiZh := st.get().Language != LangEN
	if !o.UIChinese && st.get().Language == LangEN {
		uiZh = false
	}
	mem := o.Memory
	if mem == nil && o.Dir != nil {
		mem = memory.Open(o.Dir.Path() + "/workspace")
	}
	sessDB := o.SessionDB
	if sessDB == nil && mem != nil {
		sessDB, _ = memory.OpenSessionDB(mem.Root() + "/state.db")
	}
	bgStore := o.BGStore
	if bgStore == nil && mem != nil {
		bgStore, _ = bgmgr.Open(mem.Root()+"/bg_checkpoints", bgmgr.WatchdogConfig{})
	}
	var autoWiki *memory.AutoWikiEngine
	if mem != nil {
		autoWiki = memory.NewAutoWikiEngine(mem, sessDB, memory.AutoWikiConfig{})
		if o.Data != nil {
			autoWiki.SetClock(o.Data.Now)
		}
	}
	mcpSt := sysmgr.NewMCPStore(agentDir)
	skSt := sysmgr.NewSkillStore(agentDir)
	s := &Shell{data: o.Data, reg: o.Registry, bus: o.Bus, backend: o.Backend, suggester: o.Suggester, distiller: o.Distiller, dir: o.Dir, agentDir: agentDir, sessionDir: o.SessionDir, settings: st,
		mcpStore: mcpSt, skStore: skSt, connStore: sysmgr.NewConnectorStore(agentDir, mcpSt, skSt),
		plugins: plugin.NewRegistry(pluginsDir, o.Registry), pb: pb, mem: mem, sessDB: sessDB, autoWiki: autoWiki, bgStore: bgStore, wikiLLM: o.WikiLLM, modelBroker: o.ModelBroker, botSvc: o.BotService, backendFactory: o.BackendFactory,
		usage: newUsageLog(o.Dir), uiChinese: uiZh, hasKey: o.HasKey, piOK: o.PiOK, piErr: o.PiErr,
		onKey: o.OnKey, onProviderReady: o.OnProviderReady, onInstall: o.OnInstall, work: map[string]*cardWork{},
		rev: ui.NewSignal(uint64(0)), themeS: ui.NewSignal(theme.Pieces()),
		strSigs: map[string]*ui.Signal[string]{}}
	if o.Data != nil {
		o.Data.OnChange(func(string) { s.onMain(func() {}) })
	}
	s.frags.s = s
	s.chat.sel = -1
	s.initSessions()
	s.initBotService()
	s.initProviderAuthBridge()
	s.clip.self = macos.SelfBundleID()
	s.chat.status = agent.Starting
	if o.Backend != nil {
		s.chat.status = o.Backend.Status()
	}
	s.addSetupCards()
	s.rankChips()
	return s, nil
}

// ConnectorStore returns the independent Just-in-Time Connector store.
func (s *Shell) ConnectorStore() *sysmgr.ConnectorStore { return s.connStore }

// Settings returns a copy of the settings.
func (s *Shell) Settings() Settings { return s.settings.get() }

// SaveAPIKey persists the DeepSeek API key in plaintext ~/.agent_lite/setting.json.
func (s *Shell) SaveAPIKey(key string) {
	s.settings.update(func(x *Settings) { x.DeepSeekAPIKey = strings.TrimSpace(key) })
}

// SettingsPath returns the active setting.json file path on disk.
func (s *Shell) SettingsPath() string {
	if s.settings == nil {
		return DefaultSettingPath()
	}
	return s.settings.path
}

// ReloadPlugins rescans external L2 plugins on the main thread, closes any
// open desktop windows belonging to uninstalled plugins, and refreshes UI.
func (s *Shell) ReloadPlugins() {
	s.onMain(func() {
		if s.plugins != nil {
			s.plugins.Reload()
		}
		// Close any open desktop fragment whose external plugin was uninstalled.
		var stale []*fragment
		for _, f := range s.frags.open {
			if f == nil || f.pinnedCard != nil || strings.HasPrefix(f.id, "builtin:") || plugin.IsBuiltin(f.id) {
				continue
			}
			if s.plugins != nil {
				if _, ok := s.plugins.ByView(f.id); !ok {
					stale = append(stale, f)
				}
			}
		}
		for _, f := range stale {
			s.closeFragment(f, "uninstall")
		}
		if s.board.activeID != "" && s.blueprintByID(s.board.activeID) == nil {
			s.CloseBoard()
		}
		if s.plugins != nil && s.settings != nil {
			s.settings.update(func(x *Settings) {
				if len(x.DisabledApps) == 0 {
					return
				}
				var kept []string
				for _, id := range x.DisabledApps {
					if plugin.IsBuiltin(id) {
						kept = append(kept, id)
						continue
					}
					if _, ok := s.plugins.Get(id); ok {
						kept = append(kept, id)
					} else if _, ok := s.plugins.ByView(id); ok {
						kept = append(kept, id)
					}
				}
				x.DisabledApps = kept
			})
		}
		s.rankChips()
		s.invalidate()
	})
}

// onMain runs fn on the main thread and redraws. Without windows (tests)
// it queues fn and posts a drain to every active ui.Context so tt.Frame() runs it.
func (s *Shell) onMain(fn func()) {
	s.onMainNoInv(func() {
		fn()
		s.invalidate()
	})
}

// onMainNoInv runs fn on the main thread WITHOUT forcing a full-window
// s.invalidate(). Use for fine-grained reactive signal updates (streaming
// TextDelta, busy elapsed timer) so mounted views like markdown.Stream are
// never torn down and recreated mid-stream.
func (s *Shell) onMainNoInv(fn func()) {
	if s.panel == nil {
		s.queueMu.Lock()
		s.queue = append(s.queue, fn)
		ctxs := append([]*ui.Context(nil), s.uiCtxs...)
		s.queueMu.Unlock()
		for _, ctx := range ctxs {
			ctx.Post(func() {
				s.runQueued()
			})
		}
		return
	}
	s.panel.Update(fn)
}

// invalidate notifies all reactive views via s.rev (and updates theme if skin changed).
func (s *Shell) invalidate() {
	if s.suppressInv > 0 {
		return
	}
	if ts := s.themeSig(); ts.Peek() != theme.Pieces() {
		ts.Set(theme.Pieces())
	}
	r := s.revSig()
	r.Set(r.Peek() + 1)
}

// invalidateRight refreshes ONLY the Console right panel (and any view explicitly
// subscribed to rightRevSig) without rebuilding topbar, sidebar, or center chat.
func (s *Shell) invalidateRight() {
	if s.suppressInv > 0 {
		return
	}
	r := s.rightRevSig()
	r.Set(r.Peek() + 1)
}

func (s *Shell) invalidateArtifactHost(h *artifactHost) {
	if h != nil && h.where == HostBoard {
		s.invalidateRight()
		return
	}
	s.invalidate()
}

func (s *Shell) copyText(text string) {
	if s.panel == nil {
		s.testClipboard = text
		return
	}
	s.clip.ignoreNext(text)
	if err := mygo.Clipboard.Write(transferText(text)); err != nil {
		log.Printf("clipboard write: %v", err)
	}
}

func (s *Shell) toast(msg string) {
	s.toasts = append(s.toasts, pendingToast{msg: msg})
	s.invalidate()
}

func (s *Shell) needsSetup() bool { return !s.hasKey || !s.piOK }

// addSetupCards adds the first-run cards that apply (plan §5.6).
func (s *Shell) addSetupCards() {
	if !s.piOK {
		s.addMsg(&message{role: roleCard, setup: "pi", done: true})
	}
	if !s.hasKey {
		s.addMsg(&message{role: roleCard, setup: "key", done: true})
	}
}

func (s *Shell) markSetupDoneMain(key, pi bool) {
	if key {
		s.hasKey = true
	}
	if pi {
		s.piOK, s.piErr = true, ""
	}
	var kept []*message
	for _, m := range s.chat.msgs {
		if (m.setup == "key" && s.hasKey) || (m.setup == "pi" && s.piOK) {
			continue
		}
		kept = append(kept, m)
	}
	s.chat.msgs = kept
}

// SetupDone records that the key or Pi is in place now.
func (s *Shell) SetupDone(key, pi bool) {
	s.onMain(func() {
		s.markSetupDoneMain(key, pi)
		if !s.needsSetup() {
			s.notice("All set. Try a chip below, or type anything.", false)
		}
	})
}

// ---------- mcpserver.UI ----------

// UI returns the shell as the MCP server's UI.
func (s *Shell) UI() mcpserver.UI { return (*shellUI)(s) }

type shellUI Shell

func (u *shellUI) sh() *Shell { return (*Shell)(u) }

func (u *shellUI) ShowChips(chips []capability.Chip) {
	s := u.sh()
	s.onMain(func() {
		s.chat.chips = chips
		s.chat.turnHadChips = true
		for i, ch := range chips {
			s.usage.log("chip_shown", map[string]any{"id": ch.ID, "source": "agent", "rank": i})
		}
	})
}

func (s *Shell) openAgentFragment(id string, params map[string]string) (inst, sum string) {
	f := s.openFragment(id, params, "agent")
	s.recordAgentFragmentCardRef(f, id, params)
	return f.inst, f.summary()
}

func (u *shellUI) OpenFragment(id string, params map[string]string) (string, string, error) {
	s := u.sh()
	var inst, sum string
	done := make(chan struct{})
	s.onMain(func() {
		inst, sum = s.openAgentFragment(id, params)
		close(done)
	})
	<-done
	return inst, sum, nil
}

func (u *shellUI) UpdateFragment(inst string, params map[string]string) (string, error) {
	s := u.sh()
	var sum string
	var err error
	done := make(chan struct{})
	s.onMain(func() {
		defer close(done)
		f := s.frags.byInst(inst)
		if f == nil {
			err = errNoFragment(inst, s.frags.instances())
			return
		}
		f.setParams(params)
		sum = f.summary()
	})
	<-done
	return sum, err
}

func (u *shellUI) CloseFragment(inst string) error {
	s := u.sh()
	var err error
	done := make(chan struct{})
	s.onMain(func() {
		defer close(done)
		f := s.frags.byInst(inst)
		if f == nil {
			err = errNoFragment(inst, s.frags.instances())
			return
		}
		s.closeFragment(f, "agent")
	})
	<-done
	return err
}

func (u *shellUI) ShowCard(c card.Card) {
	s := u.sh()
	s.onMain(func() { s.showCard(c) })
}

func (u *shellUI) Confirm(ctx context.Context, req mcpserver.ConfirmRequest) bool {
	return u.sh().confirm(ctx, req)
}

func (u *shellUI) CopyText(text string) error {
	s := u.sh()
	s.onMain(func() { s.copyText(text) })
	return nil
}

func (u *shellUI) BeforeTool(ctx context.Context, name string, args []byte) func(string, bool) {
	return u.sh().beforeTool(ctx, name, args)
}

// ---------- helpers ----------

func foreign(text string, uiChinese bool) bool { return apps.Foreign(text, uiChinese) }

type errString string

func (e errString) Error() string { return string(e) }

func errNoFragment(inst string, valid []string) error {
	return errString("no open fragment " + quote(inst) + "; open ones: " + strings.Join(valid, ", "))
}

func quote(s string) string { return "\"" + s + "\"" }

var _ = style.Transparent

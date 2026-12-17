// Package uikit provides Agent Lite's addressable, detachable native UI component
// library with explicit rendering Context, automatic One-Container Rule enforcement
// across Board / FloatingCard / PinDock hosts, live AgentFX target tracking with
// 2-second typing yield, and an L2 declarative JSON view compiler.
//
// Zero *Shell dependency; strictly MD3E Bright tokens; zero Blur() effects.
package uikit

import (
	"context"
	"strings"

	"github.com/egoist/mygo/style"

	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
)

// HostKind identifies the visual container hosting a uikit component tree.
type HostKind string

const (
	HostBoard        HostKind = "board"         // Full L3 Board page (Calm Board dialect)
	HostFloatingCard HostKind = "floating-card" // Torn-out desktop floating card (Expressive Card dialect)
	HostPinDock      HostKind = "pin-dock"      // Single-window multi-widget desktop Pin Dock
)

// PinSpec configures how a PinScope or detachable control behaves when torn out.
type PinSpec struct {
	Label         string
	DefaultW      int
	DefaultH      int
	Detachable    bool
	ShowPinButton bool
}

// ContainerChrome holds the resolved visual chrome for a container at (Host, ContainerDepth),
// enforcing the One-Container Rule (zero double borders across all three hosts).
type ContainerChrome struct {
	HasOuterFrame     bool
	Background        style.Color
	BorderWidth       float32
	BorderColor       style.Color
	Radius            float32
	PadV              float32
	PadH              float32
	ShowPinAffordance bool
}

// ContextConfig configures a new explicit uikit.Context.
type ContextConfig struct {
	AppID          string
	Host           HostKind
	ContainerDepth int
	InstanceID     string
	Seed           string
	Width          float32
	ExplicitSkin   string // empty resolves live theme.Skin() on every frame
	IsZH           bool

	StateBag  *appkit.StateBag
	Container *appkit.Container
	Bus       *appkit.ActionBus
	Tracker   *TargetTracker

	OnPin          func(controlURI string, spec PinSpec)
	OnUnpin        func(controlURI string)
	OnNavigateView func(viewID string, params map[string]string)
	OnSelectRecord func(collection, recordID string)
	OnActionDone   func(res appkit.ActionResult, err error)
}

// Context is the explicit rendering context passed through uikit components,
// eliminating global look stacks and per-fragment business field pollution.
type Context struct {
	AppID          string
	Host           HostKind
	ContainerDepth int
	InstanceID     string
	Seed           string
	Width          float32
	ExplicitSkin   string
	Look           theme.Look
	IsZH           bool

	StateBag  *appkit.StateBag
	Container *appkit.Container
	Bus       *appkit.ActionBus
	Tracker   *TargetTracker

	OnPin          func(controlURI string, spec PinSpec)
	OnUnpin        func(controlURI string)
	OnNavigateView func(viewID string, params map[string]string)
	OnSelectRecord func(collection, recordID string)
	OnActionDone   func(res appkit.ActionResult, err error)
}

// NewContext creates an explicit uikit.Context and resolves its initial MD3E Look.
func NewContext(cfg ContextConfig) *Context {
	host := cfg.Host
	if host == "" {
		host = HostBoard
	}
	inst := strings.TrimSpace(cfg.InstanceID)
	if inst == "" {
		inst = string(host) + ":" + strings.TrimSpace(cfg.AppID)
	}
	bag := cfg.StateBag
	if bag == nil && cfg.Container != nil {
		bag = cfg.Container.StateBags().ForInstance(inst)
	}
	if bag == nil {
		bag = appkit.NewStateBag(inst)
	}
	bus := cfg.Bus
	if bus == nil && cfg.Container != nil {
		bus = cfg.Container.Bus()
	}
	seed := strings.TrimSpace(cfg.Seed)
	if seed == "" && cfg.Container != nil && cfg.AppID != "" {
		if app, ok := cfg.Container.App(cfg.AppID); ok && app.Seed != "" {
			seed = app.Seed
		}
	}
	if seed == "" {
		if cfg.AppID != "" {
			seed = theme.CanonicalSeed(cfg.AppID)
		} else {
			seed = theme.SeedSlate
		}
	}
	c := &Context{
		AppID:          strings.TrimSpace(cfg.AppID),
		Host:           host,
		ContainerDepth: max(0, cfg.ContainerDepth),
		InstanceID:     inst,
		Seed:           seed,
		Width:          cfg.Width,
		ExplicitSkin:   strings.TrimSpace(cfg.ExplicitSkin),
		IsZH:           cfg.IsZH,
		StateBag:       bag,
		Container:      cfg.Container,
		Bus:            bus,
		Tracker:        cfg.Tracker,
		OnPin:          cfg.OnPin,
		OnUnpin:        cfg.OnUnpin,
		OnNavigateView: cfg.OnNavigateView,
		OnSelectRecord: cfg.OnSelectRecord,
		OnActionDone:   cfg.OnActionDone,
	}
	c.Look = c.LiveLook()
	return c
}

// LiveLook resolves the active theme.Look on the fly so runtime skin toggles
// (Paper / Dark / Glass) re-compute immediately without stale color caches.
func (c *Context) LiveLook() theme.Look {
	if c == nil {
		return theme.Resolve(theme.LookCtx{Host: theme.HostBoard, Seed: theme.SeedSlate, Skin: theme.Skin()})
	}
	skin := c.ExplicitSkin
	if skin == "" {
		skin = theme.Skin()
	}
	var thHost theme.Host
	w := c.Width
	switch c.Host {
	case HostFloatingCard:
		thHost = theme.HostCard
		if w <= 0 {
			w = 360
		}
	case HostPinDock:
		thHost = theme.HostLite
		if w <= 0 {
			w = 240
		}
	default: // HostBoard
		thHost = theme.HostBoard
		if w > 0 && w < 480 {
			thHost = theme.HostBoardSlot
		}
	}
	lk := theme.Resolve(theme.LookCtx{
		Host:  thHost,
		Width: w,
		Seed:  c.Seed,
		Skin:  skin,
	})
	c.Look = lk
	return lk
}

// ResolveContainerChrome computes the container frame tokens according to the
// One-Container Rule:
//   - HostBoard at depth 0: bordered Tile container + optional top-right pin affordance.
//   - HostBoard at depth >= 1: flat transparent section (zero nested bordered boxes).
//   - HostFloatingCard / HostPinDock at ANY depth: outer frame stripped because the
//     floating card frame or Pin Dock already provides the container boundary.
func (c *Context) ResolveContainerChrome() ContainerChrome {
	lk := c.LiveLook()
	if c == nil {
		return ContainerChrome{}
	}
	if c.Host == HostBoard && c.ContainerDepth == 0 {
		return ContainerChrome{
			HasOuterFrame:     true,
			Background:        lk.Tile,
			BorderWidth:       lk.TileBorderW,
			BorderColor:       lk.TileBorder,
			Radius:            lk.ROuter,
			PadV:              lk.PadTileV,
			PadH:              lk.PadTileH,
			ShowPinAffordance: true,
		}
	}
	return ContainerChrome{
		HasOuterFrame:     false,
		Background:        style.Transparent,
		BorderWidth:       0,
		BorderColor:       style.Transparent,
		Radius:            0,
		PadV:              0,
		PadH:              0,
		ShowPinAffordance: false,
	}
}

// Child returns a derived Context with ContainerDepth incremented by 1.
func (c *Context) Child() *Context {
	if c == nil {
		return NewContext(ContextConfig{})
	}
	cp := *c
	cp.ContainerDepth = c.ContainerDepth + 1
	cp.Look = cp.LiveLook()
	return &cp
}

// WithHost returns a derived Context re-targeted to host (with ContainerDepth reset to 0).
func (c *Context) WithHost(host HostKind, width float32) *Context {
	if c == nil {
		return NewContext(ContextConfig{Host: host, Width: width})
	}
	cp := *c
	cp.Host = host
	cp.ContainerDepth = 0
	if width > 0 {
		cp.Width = width
	}
	cp.Look = cp.LiveLook()
	return &cp
}

// Tr returns zh when c.IsZH is true, else en.
func (c *Context) Tr(zh, en string) string {
	if c != nil && c.IsZH {
		return zh
	}
	return en
}

// DispatchAction dispatches an action through ActionBus as a direct human UI interaction.
func (c *Context) DispatchAction(rawAction string, args map[string]any, controlURI string) (appkit.ActionResult, error) {
	if c == nil || c.Bus == nil {
		return appkit.ActionResult{}, appkit.ErrActionNotFound
	}
	_, _, canonAction, ok := appkit.ResolveActionURI(c.AppID, rawAction)
	if !ok {
		return appkit.ActionResult{}, appkit.ErrActionNotFound
	}
	ctx := appkit.WithInvocation(context.Background(), appkit.InvocationMeta{
		Principal:  "human",
		ControlURI: controlURI,
	})
	res, err := c.Bus.Dispatch(ctx, canonAction, args)
	if c.OnActionDone != nil {
		c.OnActionDone(res, err)
	}
	return res, err
}

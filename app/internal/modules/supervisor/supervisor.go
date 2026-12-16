// Package supervisor manages local, HTTP-v1 module sidecars.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

type LaunchSpec struct {
	ModuleID       string
	Generation     uint64
	ModuleDir      string
	ExecutableRel  string
	DataDir        string
	HostGatewayURL string
	ModuleToken    string        `json:"-"`
	Activation     string        // on_demand (default), or eager for a host pre-started module
	IdleTimeout    time.Duration // zero inherits the supervisor setting, negative disables
	StartTimeout   time.Duration
}

// Zero values select 8s for startup, 5m for idle, 3 consecutive crashes
// and 3s between TERM and KILL. A negative IdleTimeout disables recycling.
type SupervisorConfig struct {
	StartTimeout    time.Duration
	IdleTimeout     time.Duration
	MaxRestarts     int
	ShutdownTimeout time.Duration
}

type ProcessStatus struct {
	State      string
	PID        int
	Port       int
	Restarts   int
	LastError  string
	StartedAt  time.Time
	LastUsedAt time.Time
}

type ActionResponse struct {
	OK      bool           `json:"ok"`
	Message string         `json:"message"`
	Data    map[string]any `json:"data"`
}

var ErrCircuitOpen = errors.New("sidecar restart limit reached, reset or reinstall the module")

// Supervisor's zero value uses the default configuration.
type Supervisor struct {
	mu      sync.Mutex
	config  SupervisorConfig
	modules map[string]*module
}

func New(config SupervisorConfig) *Supervisor { return &Supervisor{config: config} }

func NewSupervisor(config SupervisorConfig) *Supervisor { return New(config) }

// Each module serializes lifecycle transitions. During process I/O, busy is
// open and mu is unlocked so Status and cancellation remain available.
type module struct {
	mu          sync.Mutex
	config      SupervisorConfig
	busy        chan struct{}
	cancelStart context.CancelFunc
	generation  uint64
	retryAt     time.Time
	status      ProcessStatus
	current     *process
}

type process struct {
	child           *os.Process
	endpoint, token string
	port            int
	done            chan struct{}
	waitErr         error // published by closing done

	// Protected by module.mu.
	idle   time.Duration
	timer  *time.Timer
	active int
}

func (s *Supervisor) get(id string) *module {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.modules == nil {
		s.modules = make(map[string]*module)
	}
	if m := s.modules[id]; m != nil {
		return m
	}
	c := s.config
	if c.StartTimeout <= 0 {
		c.StartTimeout = 8 * time.Second
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = 5 * time.Minute
	}
	if c.MaxRestarts <= 0 {
		c.MaxRestarts = 3
	}
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = 3 * time.Second
	}
	m := &module{config: c, status: ProcessStatus{State: "stopped"}}
	s.modules[id] = m
	return m
}

func (s *Supervisor) Status(moduleID string) ProcessStatus {
	m := s.get(moduleID)
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.status
}

// On success the caller holds m.mu.
func (m *module) lock(ctx context.Context, interrupt bool) error {
	for {
		m.mu.Lock()
		if err := ctx.Err(); err != nil {
			m.mu.Unlock()
			return err
		}
		if m.busy == nil {
			return nil
		}
		if interrupt && m.cancelStart != nil {
			m.cancelStart()
		}
		done := m.busy
		m.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (m *module) finish() {
	close(m.busy)
	m.busy = nil
	m.cancelStart = nil
}

// EnsureRunning starts or reuses a generation. The host calls it during
// activation for eager modules. InvokeAction calls it on demand otherwise.
func (s *Supervisor) EnsureRunning(ctx context.Context, spec LaunchSpec) (endpoint string, reverseToken string, err error) {
	p, err := s.get(spec.ModuleID).ensure(ctx, spec, false)
	if err != nil {
		return "", "", err
	}
	return p.endpoint, p.token, nil
}

func (m *module) ensure(ctx context.Context, spec LaunchSpec, action bool) (*process, error) {
	if spec.ModuleID == "" || spec.Activation != "" && spec.Activation != "on_demand" && spec.Activation != "eager" {
		return nil, errors.New("invalid module ID or activation")
	}
	if err := m.lock(ctx, false); err != nil {
		return nil, err
	}
	defer m.mu.Unlock()

	if m.generation != spec.Generation {
		if err := m.stopLocked(); err != nil {
			return nil, err
		}
		m.resetLocked()
		m.generation = spec.Generation
	}
	if p := m.current; p != nil {
		select {
		case <-p.done:
			m.exited(p)
		default:
			if m.status.State == "failed" {
				return nil, errors.New(m.status.LastError)
			}
			m.touch(p, action)
			return p, nil
		}
	}
	if m.status.Restarts >= m.config.MaxRestarts {
		return nil, ErrCircuitOpen
	}
	if spec.StartTimeout <= 0 {
		spec.StartTimeout = m.config.StartTimeout
	}
	if spec.IdleTimeout == 0 {
		spec.IdleTimeout = m.config.IdleTimeout
	}

	start, cancel := context.WithTimeout(ctx, spec.StartTimeout)
	defer cancel()
	m.busy = make(chan struct{})
	m.cancelStart = cancel
	m.status = ProcessStatus{State: "starting", Restarts: m.status.Restarts}
	delay := time.Until(m.retryAt)
	m.mu.Unlock()

	var p *process
	var err error
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-start.Done():
			err = start.Err()
		}
	}
	if err == nil {
		p, err = m.launch(start, spec)
	}
	m.mu.Lock()
	defer m.finish()
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			m.status.State = "stopped"
		} else if p == nil {
			m.status.State = "failed"
			m.status.LastError = err.Error()
		} else {
			m.failed(err)
		}
		return nil, err
	}
	select {
	case <-p.done:
		err = p.exitError()
		m.failed(err)
		return nil, err
	default:
	}
	m.current = p
	m.status.State = "running"
	m.status.PID = p.child.Pid
	m.status.Port = p.port
	m.status.StartedAt = time.Now()
	m.touch(p, action)
	return p, nil
}

func (p *process) exitError() error {
	if p.waitErr != nil {
		return fmt.Errorf("sidecar exited unexpectedly: %w", p.waitErr)
	}
	return errors.New("sidecar exited unexpectedly")
}

func (m *module) exited(p *process) {
	if m.current != p || m.busy != nil {
		return
	}
	m.detach()
	// A minute of stable operation breaks a sequence of crashes.
	if time.Since(m.status.StartedAt) >= time.Minute {
		m.status.Restarts = 0
	}
	m.failed(p.exitError())
}

func (m *module) failed(err error) {
	m.status.State = "failed"
	m.status.LastError = err.Error()
	m.status.Restarts++
	m.retryAt = time.Now().Add(100 * time.Millisecond << min(m.status.Restarts-1, 5))
}

// An in-flight action pins its process until the response has been read.
func (m *module) touch(p *process, action bool) {
	m.status.LastUsedAt = time.Now()
	if action {
		p.active++
	}
	if p.timer != nil {
		p.timer.Stop()
	}
	if p.idle > 0 && p.active == 0 {
		p.timer = time.AfterFunc(p.idle, func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if m.current == p && m.busy == nil && p.active == 0 && time.Since(m.status.LastUsedAt) >= p.idle {
				m.stopLocked()
			}
		})
	}
}

func (m *module) release(p *process) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current == p && m.busy == nil {
		p.active--
		m.touch(p, false)
	}
}

func (m *module) detach() {
	if m.current.timer != nil {
		m.current.timer.Stop()
	}
	m.current = nil
	m.status.PID = 0
	m.status.Port = 0
}

// While busy the waiter leaves shutdown accounting to stopLocked. Keep
// the child tracked until Wait has completed, even if signalling fails.
func (m *module) stopLocked() error {
	p := m.current
	if p == nil {
		return nil
	}
	m.busy = make(chan struct{})
	m.mu.Unlock()
	err := p.shutdown(m.config.ShutdownTimeout)
	m.mu.Lock()
	m.finish()
	select {
	case <-p.done:
		m.detach()
		m.status.State = "stopped"
	default:
		m.status.State = "failed"
		m.status.LastError = err.Error()
	}
	return err
}

func (s *Supervisor) Stop(moduleID string) error {
	m := s.get(moduleID)
	m.lock(context.Background(), true)
	defer m.mu.Unlock()
	return m.stopLocked()
}

func (m *module) resetLocked() {
	m.status = ProcessStatus{State: "stopped"}
	m.retryAt = time.Time{}
}

// Reset stops the module and clears its restart circuit breaker.
func (s *Supervisor) Reset(moduleID string) error {
	m := s.get(moduleID)
	m.lock(context.Background(), true)
	defer m.mu.Unlock()
	if err := m.stopLocked(); err != nil {
		return err
	}
	m.resetLocked()
	return nil
}

func (s *Supervisor) StopAll() error {
	s.mu.Lock()
	results := make(chan error, len(s.modules))
	for id := range s.modules {
		go func() { results <- s.Stop(id) }()
	}
	s.mu.Unlock()
	var err error
	for range cap(results) {
		err = errors.Join(err, <-results)
	}
	return err
}

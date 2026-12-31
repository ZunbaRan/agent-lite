package serve

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"agentlite/internal/agent"
	"agentlite/internal/control"
	"agentlite/internal/exec"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
	"agentlite/internal/sandboxrun"
	"agentlite/internal/thread"
)

// The runtime of synced threads. A thread's agent runs inside its owner's
// tenant. The model sees the same system text and the same tools whether the
// thread is local, server-only or bound to a device; only where a tool runs
// differs, and which device that is reaches the model through the [devices]
// block.

const errServerSideProcess = `{"error":"runs_on_server","hint":"this session's shell is the bound device: use bash"}`

func (s *Server) newThreadRegistry() *thread.Registry {
	return thread.NewRegistry(thread.Options{
		DB:      s.db,
		UserDir: s.TenantDir,
		Open:    s.openThread,
		OnTurnEnd: func(t thread.Thread) {
			s.router.EndTurn(t.ID)
			s.onServerThreadTurnEnd(t)
		},
		Now:  s.now,
		Logf: s.logf,
		Idle: s.opts.ThreadIdleUnload,
	})
}

func (s *Server) newRouter() *exec.Router {
	return exec.NewRouter(exec.RouterOptions{
		Send: func(uid, deviceID string, f wire.Frame) error {
			return s.hub.sendDevice(uid, deviceID, f)
		},
		Online:      func(uid, deviceID string) bool { return s.hub.deviceOnline(uid, deviceID) },
		FailForward: s.opts.FailForwardTimeout,
	})
}

// userIdentity looks an active user up.
func (s *Server) userIdentity(uid string) (identity, error) {
	var id identity
	err := s.db.QueryRow(`SELECT uid, handle, display_name, role FROM users WHERE uid = ? AND status = 'active'`, uid).
		Scan(&id.UID, &id.Handle, &id.DisplayName, &id.Role)
	if err != nil {
		return identity{}, control.ErrUnauthorized("this account is not active")
	}
	return id, nil
}

// deviceName returns the name of a device of uid that still has a usable
// token; ok is false for any other device.
func (s *Server) deviceName(uid, deviceID string) (name string, ok bool) {
	err := s.db.QueryRow(`SELECT d.name FROM devices d WHERE d.device_id = ? AND d.uid = ?
		AND EXISTS (SELECT 1 FROM auth_tokens t WHERE t.device_id = d.device_id AND t.revoked_at IS NULL)`, deviceID, uid).Scan(&name)
	return name, err == nil
}

// target tells where a thread's device calls go right now.
func (s *Server) target(uid, threadID string) exec.Target {
	out := exec.Target{UID: uid, ThreadID: threadID, SyncMode: control.SyncModeServer, ServerName: s.meta.Name}
	if id, err := s.userIdentity(uid); err == nil {
		out.Handle = id.Handle
	}
	t, err := s.threads.Get(uid, threadID)
	if err != nil {
		return out
	}
	out.SyncMode, out.DeviceID = t.SyncMode, t.BoundDevice
	if t.BoundDevice != "" {
		out.DeviceName, _ = s.deviceName(uid, t.BoundDevice)
	}
	return out
}

// openThread starts the agent backend of a thread. It is thread.Options.Open.
func (s *Server) openThread(_ context.Context, t thread.Thread) (agent.Backend, func(), error) {
	id, err := s.userIdentity(t.UID)
	if err != nil {
		return nil, nil, err
	}
	a := actorOf(id)
	system := control.CanonicalSystemPrompt(t.Kind)
	cacheKey := "al1:" + control.CanonicalL1Hash() + ":u:" + t.UID
	if t.AnchorProject != "" {
		// Reading the prefix also checks that the user is still a member.
		block, err := s.shared.Prefix(a, t.AnchorProject, t.PrefixRev)
		if err != nil {
			return nil, nil, threadAPIError(err)
		}
		system = promptlayer.JoinPrefix(system, block.Text)
		cacheKey = "al1:" + control.CanonicalL1Hash() + ":" + t.AnchorProject + ":" + block.Rev
	}
	// The tenant stays loaded for as long as the thread's agent does.
	ten, release, err := s.tenants.acquire(t.UID)
	if err != nil {
		return nil, nil, err
	}
	envScope := "thread:" + t.ID
	if t.AnchorProject != "" {
		envScope = "project:" + t.AnchorProject
	}
	cwd, err := ten.h.SyncedWorkDir(t.ID)
	if t.SyncMode != control.SyncModeDevice && s.sandbox != nil {
		if envWork, _, eerr := s.sandbox.EnsureDir(t.UID, envScope); eerr == nil && envWork != "" {
			cwd = envWork
			err = nil
		}
	}
	if err != nil {
		release()
		return nil, nil, control.ErrInternal(err.Error())
	}

	guard := s.threadToolGuard(a, t, ten, cwd)
	call := func(ctx context.Context, callID, tool string, args map[string]any) (string, bool) {
		return s.router.Call(ctx, s.target(t.UID, t.ID), callID, tool, args)
	}
	opts := control.SyncedBackendOptions{
		ThreadID:          t.ID,
		Kind:              t.Kind,
		SessionDir:        s.threads.Dir(t),
		Cwd:               cwd,
		Model:             t.Model,
		Thinking:          t.Thinking,
		SystemPrompt:      system,
		CacheKey:          cacheKey,
		FirstTurnMessages: s.memberProfile(a, t, ten, cwd),
		DevicesDigest: func() string {
			workDir := ""
			if cur, err := s.threads.Get(t.UID, t.ID); err == nil {
				workDir = cur.WorkDir
			}
			return s.router.DevicesBlock(s.target(t.UID, t.ID), workDir)
		},
		DeviceReport:   func() string { return s.router.TakeReport(t.ID) },
		Route:          exec.Middleware(call),
		BeforeToolCall: guard,
		StreamFn:       s.opts.ThreadStreamFn,
	}
	if t.AnchorProject != "" {
		opts.ProjectUpdate = func() string { return s.projectUpdate(a, t) }
	}
	if t.SyncMode == control.SyncModeDevice {
		opts.RoutedBuiltins = exec.RoutedCodingTools(cwd, func(ctx context.Context, callID, tool string, args map[string]any) (string, bool, error) {
			content, isErr := call(ctx, callID, tool, args)
			return content, isErr, nil
		})
	} else {
		opts.RoutedBuiltins = exec.SandboxedCodingTools(cwd, guard, func(ctx context.Context, command string, timeoutSec int) (string, bool, error) {
			var roDirs, denyDirs []string
			if t.AnchorProject != "" {
				if pDir, _, perr := s.shared.ProjectDir(a, t.AnchorProject); perr == nil && pDir != "" {
					roDirs = append(roDirs, pDir)
					denyDirs = append(denyDirs, filepath.Join(pDir, "_meta"))
				}
			}
			return s.sandbox.RunBash(ctx, sandboxrun.RunRequest{
				UID:            t.UID,
				Scope:          envScope,
				Command:        command,
				CwdOverride:    cwd,
				ExtraReadOnly:  roDirs,
				ExtraDenied:    denyDirs,
				TimeoutSeconds: timeoutSec,
			})
		})
	}
	b, err := ten.h.NewSyncedBackend(opts)
	if err != nil {
		release()
		return nil, nil, err
	}
	return b, release, nil
}

// threadToolGuard is the permission guard of a thread's own tools on this
// server: the tenant's, plus reading the Team Projects its owner belongs to.
// The coding tools of a device thread run on the device, under its guard.
func (s *Server) threadToolGuard(a project.Actor, t thread.Thread, ten *Tenant, cwd string) func(string, map[string]any) (bool, string) {
	workspace := control.ResolveWorkspaceDir(ten.Dir, true)
	envsRoot := filepath.Join(ten.Dir, "envs")
	shellReady := s.opts.ServerShell && s.sandbox.Active()
	tenant := tenantToolGuardWithRoots([]string{workspace, envsRoot}, shellReady)
	return func(tool string, input map[string]any) (bool, string) {
		name := strings.ToLower(strings.TrimSpace(tool))
		if t.SyncMode == control.SyncModeDevice {
			if exec.IsCodingTool(name) {
				return false, ""
			}
			if name == "bg_proc_start" {
				return true, errServerSideProcess
			}
		}
		block, reason := tenant(t.ID, cwd, tool, input)
		if block && s.mayReadShared(a.UID, cwd, name, input) {
			return false, ""
		}
		return block, reason
	}
}

// memberProfile returns the source of a thread's [member_profile] block: what
// the device sent for a device thread, else what this account keeps here.
func (s *Server) memberProfile(a project.Actor, t thread.Thread, ten *Tenant, cwd string) func() string {
	return func() string {
		if t.SyncMode == control.SyncModeDevice {
			if raw, err := os.ReadFile(filepath.Join(s.threads.Dir(t), thread.MemberProfileFile)); err == nil && len(raw) > 0 {
				return string(raw)
			}
		}
		opts := promptlayer.MemberProfileOpts{Handle: a.Handle, DisplayName: a.DisplayName, WorkDir: cwd}
		if t.SyncMode == control.SyncModeServer {
			opts.ServerName = s.meta.Name
		}
		if t.AnchorProject != "" {
			if dir, role, err := s.shared.ProjectDir(a, t.AnchorProject); err == nil {
				opts.Role = string(role)
				if t.SyncMode == control.SyncModeServer {
					opts.ProjectDir = dir
				}
			}
		}
		return ten.h.SyncedMemberProfile(opts)
	}
}

func (s *Server) projectUpdate(a project.Actor, t thread.Thread) string {
	dir, role, err := s.shared.ProjectDir(a, t.AnchorProject)
	if err != nil {
		return ""
	}
	opts := promptlayer.CollectProjectUpdate(dir, t.AnchorProject, t.PrefixRev, string(role), "")
	if len(opts.Changed) > 0 {
		if m, err := s.shared.Manifest(a, t.AnchorProject, 0); err == nil {
			by := make(map[string]string, len(m.Entries))
			for _, e := range m.Entries {
				by[e.Path] = e.UpdatedBy
			}
			for i := range opts.Changed {
				opts.Changed[i].By = by[opts.Changed[i].Path]
			}
		}
	}
	return promptlayer.BuildProjectUpdate(opts)
}

// threadAPIError maps the errors of synced threads to the wire. A project's
// vault error is the caller's mistake here (400), not a missing permission.
func threadAPIError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, thread.ErrNotFound):
		return control.ErrNotFound("no such thread")
	case errors.Is(err, thread.ErrEmptyInput):
		return control.ErrInvalidArg("the message is empty")
	case errors.Is(err, project.ErrVault):
		return control.ErrInvalidArg(err.Error())
	}
	return projectAPIError(err)
}

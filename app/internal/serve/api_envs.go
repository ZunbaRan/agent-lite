package serve

import (
	"net/http"
	"net/url"
	"strings"

	"agentlite/internal/control"
	"agentlite/internal/project"
	"agentlite/internal/sandboxrun"
)

// /v2/envs manages a caller's persistent cloud environments (`users/<uid>/envs/<id>/`),
// including `.env` secrets (write-only; GET returns variable names only),
// hash-stamped `setup_script`, and per-environment `allowed_domains`.
func (s *Server) handleEnvs(w http.ResponseWriter, r *http.Request) {
	id, err := s.authenticate(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if s.sandbox == nil {
		writeError(w, control.ErrInternal("cloud environment manager is unavailable"))
		return
	}

	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/v2/envs"), "/")
	if rest == "" {
		if r.Method != http.MethodGet {
			writeError(w, methodNotAllowed(r.Method))
			return
		}
		list, err := s.sandbox.List(id.UID)
		if err != nil {
			writeError(w, control.ErrInternal(err.Error()))
			return
		}
		writeOK(w, map[string]any{
			"sandbox_driver": s.sandbox.DriverName(),
			"sandbox_active": s.sandbox.Active(),
			"environments":   list,
		})
		return
	}

	scope, err := url.PathUnescape(rest)
	if err != nil || strings.TrimSpace(scope) == "" {
		writeError(w, control.ErrInvalidArg("invalid environment scope"))
		return
	}
	// If scope targets a Team Project ("project:<pid>"), verify the caller is a member.
	if pid, ok := strings.CutPrefix(scope, "project:"); ok && project.TeamProjectID(pid) {
		if _, err := s.shared.Info(actorOf(id), pid); err != nil {
			writeError(w, projectAPIError(err))
			return
		}
	}

	switch r.Method {
	case http.MethodGet:
		info, err := s.sandbox.Inspect(id.UID, scope)
		if err != nil {
			writeError(w, control.ErrInternal(err.Error()))
			return
		}
		writeOK(w, info)
	case http.MethodPut, http.MethodPatch:
		var patch sandboxrun.Recipe
		if err := decodeBody(r, &patch, false); err != nil {
			writeError(w, err)
			return
		}
		info, err := s.sandbox.UpdateRecipe(id.UID, scope, patch)
		if err != nil {
			writeError(w, control.ErrInternal(err.Error()))
			return
		}
		writeOK(w, info)
	default:
		writeError(w, methodNotAllowed(r.Method))
	}
}

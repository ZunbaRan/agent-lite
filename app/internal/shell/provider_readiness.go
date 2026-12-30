package shell

import (
	"os"
	"strings"

	"pi-go/pkg/ai/acp"
)

// HasReadyProvider reports whether at least one supported model provider is
// configured and ready to use (DeepSeek API key, an enabled Custom API
// provider with models, connected OpenAI Auth, or a connected Antigravity ACP
// Google account).
func HasReadyProvider(st Settings, envDeepSeekKey string) bool {
	if hasDeepSeekCredentials(st, envDeepSeekKey) {
		return true
	}
	if effectiveOpenAIState(st).State == "connected" {
		return true
	}
	for _, acc := range st.AntigravityACP.Accounts {
		if strings.TrimSpace(acc.State) == "connected" {
			return true
		}
	}
	for _, spec := range builtinKeySpecs {
		if normalizeAPIKeys(spec.get(st)) != "" {
			return true
		}
	}
	for _, cp := range st.CustomProviders {
		if customProviderReady(cp) {
			return true
		}
	}
	return false
}

func hasDeepSeekCredentials(st Settings, envDeepSeekKey string) bool {
	return strings.TrimSpace(st.DeepSeekAPIKey) != "" || strings.TrimSpace(envDeepSeekKey) != ""
}

func customProviderReady(cp CustomProviderConfig) bool {
	if !cp.Enabled || strings.TrimSpace(cp.ID) == "" || strings.TrimSpace(cp.BaseURL) == "" {
		return false
	}
	for _, m := range cp.Models {
		if strings.TrimSpace(m.ID) != "" {
			return true
		}
	}
	return false
}

// ModelBelongsToConfiguredProvider reports whether model is non-empty and
// refers to a provider that is currently configured in st (or envDeepSeekKey).
func ModelBelongsToConfiguredProvider(st Settings, envDeepSeekKey, model string) bool {
	mod := strings.TrimSpace(model)
	if mod == "" {
		return false
	}
	if slash := strings.IndexByte(mod, '/'); slash > 0 {
		prov := strings.TrimSpace(mod[:slash])
		modID := strings.TrimSpace(mod[slash+1:])
		if prov == "" || modID == "" {
			return false
		}
		switch strings.ToLower(prov) {
		case "deepseek":
			return hasDeepSeekCredentials(st, envDeepSeekKey)
		case "openai", "openai-codex":
			return effectiveOpenAIState(st).State == "connected"
		case strings.ToLower(acp.ProviderID), "antigravity-acp":
			for _, acc := range st.AntigravityACP.Accounts {
				if strings.TrimSpace(acc.State) == "connected" {
					return true
				}
			}
			return false
		default:
			for _, spec := range builtinKeySpecs {
				if strings.EqualFold(spec.providerID, prov) && normalizeAPIKeys(spec.get(st)) != "" {
					return true
				}
			}
			for _, cp := range st.CustomProviders {
				if cp.Enabled && strings.EqualFold(strings.TrimSpace(cp.ID), prov) && customProviderReady(cp) {
					return true
				}
			}
			return false
		}
	}
	// Unqualified model IDs (e.g. deepseek-v4-flash, deepseek-v4-pro) route to DeepSeek.
	return hasDeepSeekCredentials(st, envDeepSeekKey)
}

// ResolveReadyModel returns a valid model ID for the configured providers.
// If preferredProvider is empty and st.Model already belongs to a configured
// provider, st.Model is preserved. Otherwise a valid default model is chosen,
// prioritizing preferredProvider when supplied.
func ResolveReadyModel(st Settings, envDeepSeekKey, preferredProvider string) string {
	pref := strings.TrimSpace(preferredProvider)
	if pref == "" && ModelBelongsToConfiguredProvider(st, envDeepSeekKey, st.Model) {
		return strings.TrimSpace(st.Model)
	}

	pickDeepSeek := func() string {
		if hasDeepSeekCredentials(st, envDeepSeekKey) {
			return deepSeekBuiltinModels[0]
		}
		return ""
	}
	pickOpenAI := func() string {
		if effectiveOpenAIState(st).State != "connected" {
			return ""
		}
		for _, m := range st.OpenAIAuth.Models {
			if m = strings.TrimSpace(m); m != "" {
				return m
			}
		}
		if fallback := openAIModelsForProvider(openAIAuthModeCodex); len(fallback) > 0 {
			return fallback[0]
		}
		return ""
	}
	pickAntigravity := func() string {
		for _, acc := range st.AntigravityACP.Accounts {
			if strings.TrimSpace(acc.State) != "connected" {
				continue
			}
			for _, m := range acc.Models {
				if m = strings.TrimSpace(m); m != "" {
					if !strings.Contains(m, "/") {
						return acp.ProviderID + "/" + m
					}
					return m
				}
			}
			if fallback := antigravityModelIDs(); len(fallback) > 0 {
				return fallback[0]
			}
		}
		return ""
	}
	pickCustom := func(targetID string) string {
		for _, cp := range st.CustomProviders {
			if !customProviderReady(cp) {
				continue
			}
			if targetID != "" && !strings.EqualFold(strings.TrimSpace(cp.ID), targetID) {
				continue
			}
			for _, m := range cp.Models {
				if id := strings.TrimSpace(m.ID); id != "" {
					return strings.TrimSpace(cp.ID) + "/" + id
				}
			}
		}
		return ""
	}

	if pref != "" {
		switch strings.ToLower(pref) {
		case "deepseek":
			if m := pickDeepSeek(); m != "" {
				return m
			}
		case "openai", "openai-auth", "openai-codex":
			if m := pickOpenAI(); m != "" {
				return m
			}
		case "antigravity", "antigravity-acp":
			if m := pickAntigravity(); m != "" {
				return m
			}
		default:
			if m := pickCustom(pref); m != "" {
				return m
			}
		}
	}

	if m := pickDeepSeek(); m != "" {
		return m
	}
	if m := pickOpenAI(); m != "" {
		return m
	}
	if m := pickAntigravity(); m != "" {
		return m
	}
	for _, spec := range builtinKeySpecs {
		if normalizeAPIKeys(spec.get(st)) != "" {
			if list := builtinProviderModelIDs(spec.providerID); len(list) > 0 {
				return list[0]
			}
		}
	}
	if m := pickCustom(""); m != "" {
		return m
	}
	if cur := strings.TrimSpace(st.Model); cur != "" {
		return cur
	}
	return deepSeekBuiltinModels[0]
}

// hasDeepSeekConfigured reports whether DeepSeek itself has credentials (as
// opposed to s.hasKey being true solely because another provider is connected).
func (s *Shell) hasDeepSeekConfigured(st Settings) bool {
	if hasDeepSeekCredentials(st, os.Getenv("DEEPSEEK_API_KEY")) {
		return true
	}
	// Preserve legacy behavior when tests construct Shell with HasKey: true
	// and no explicit provider records in settings.
	if s.hasKey && !HasReadyProvider(st, "") {
		return true
	}
	return false
}

// completeProviderSetup is the unified readiness unlock helper shared by
// DeepSeek key save, Custom API save, OpenAI Auth sign-in, and Antigravity ACP
// sign-in. It ensures a valid default model is selected, reloads backend auth,
// starts or restarts the managed backend when needed, and dismisses the setup gate.
func (s *Shell) completeProviderSetup(preferredProvider string, skipBackendRestart bool) {
	s.applySetupAgentNameIfNeeded()

	envKey := strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
	var targetModel, targetThinking string
	modelChanged := false

	if s.settings != nil {
		st := s.settings.get()
		syncProviderModelsToGlobalCatalog(st)
		targetModel = strings.TrimSpace(st.Model)
		targetThinking = strings.TrimSpace(st.Thinking)
		if targetThinking == "" {
			targetThinking = "low"
		}
		if !ModelBelongsToConfiguredProvider(st, envKey, targetModel) {
			resolved := ResolveReadyModel(st, envKey, preferredProvider)
			if resolved != "" && resolved != targetModel {
				targetModel = resolved
				modelChanged = true
				s.settings.update(func(x *Settings) {
					x.Model = targetModel
					if strings.TrimSpace(preferredProvider) != "" {
						x.ActiveProvider = strings.TrimSpace(preferredProvider)
					}
				})
				syncProviderModelsToGlobalCatalog(s.settings.get())
			}
		} else if strings.TrimSpace(preferredProvider) != "" && strings.TrimSpace(st.ActiveProvider) == "" {
			s.settings.update(func(x *Settings) {
				x.ActiveProvider = strings.TrimSpace(preferredProvider)
			})
		}
	}

	s.reloadBackendsAuth()
	if modelChanged && s.backend != nil && targetModel != "" {
		_ = s.backend.SetModel(targetModel, targetThinking)
	}
	if !skipBackendRestart && s.onProviderReady != nil {
		_ = s.onProviderReady(targetModel, targetThinking)
	}
	s.SetupDone(true, false)
}

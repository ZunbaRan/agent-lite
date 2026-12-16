package shell

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"agentlite/internal/modelbroker"
	"agentlite/internal/plugin"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type pluginModelGate struct {
	active atomic.Int32
}

// ModelBroker returns the host's ModelBroker used by built-in and dynamically
// installed Modules. Lazily creates one backed by s.wikiLLM fallback when
// tests construct Shell without an explicit Options.ModelBroker.
func (s *Shell) ModelBroker() *modelbroker.HostBroker {
	if s == nil {
		return nil
	}
	s.modRTMu.Lock()
	defer s.modRTMu.Unlock()
	if s.modelBroker == nil {
		var defModel string
		if s.settings != nil {
			defModel = strings.TrimSpace(s.settings.get().Model)
		}
		s.modelBroker = modelbroker.New(modelbroker.Config{
			DefaultModel: defModel,
			FallbackFunc: func(ctx context.Context, system, input string, maxTokens int) (string, error) {
				if s.wikiLLM == nil {
					return "", modelbroker.ErrModelUnavailable
				}
				return s.wikiLLM(ctx, system, input, maxTokens)
			},
		})
	} else if s.wikiLLM != nil {
		// Keep fallback synced if tests override s.wikiLLM after Shell construction.
		s.modelBroker.SetFallbackFunc(func(ctx context.Context, system, input string, maxTokens int) (string, error) {
			if s.wikiLLM == nil {
				return "", modelbroker.ErrModelUnavailable
			}
			return s.wikiLLM(ctx, system, input, maxTokens)
		})
	}
	return s.modelBroker
}

func (s *Shell) CallPluginLLM(ctx context.Context, id, system, input string, tokens int) (string, error) {
	mod, enabled := s.moduleRegistry().Lookup(id)
	if !enabled {
		return "", errors.New("module unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	system, input = strings.TrimSpace(system), strings.TrimSpace(input)
	if input == "" || len(input) > 16384 || len(system) > 8192 || tokens <= 0 {
		return "", errors.New("invalid plugin model input")
	}
	broker := s.ModelBroker()
	if broker == nil {
		return "", errors.New("model unavailable")
	}
	deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// Resolve caller permissions & quotas from persistent ModuleGrant for external
	// modules; built-in Go modules (like pixel-stroll NPCs) get default fast/default tiers.
	caller := modelbroker.Caller{
		ModuleID:        mod.ID,
		CallerKind:      "native",
		AllowedTiers:    []modelbroker.Tier{modelbroker.TierFast, modelbroker.TierDefault},
		MaxOutputTokens: min(tokens, 1024),
	}
	if mod.SourcePath != "" {
		caller.CallerKind = "action"
		grant := s.ModuleGrantFor(mod.ID)
		if !hasGrantPermission(grant, "llm") && len(mod.Permissions.LLM.Tiers) > 0 {
			return "", modelbroker.ErrPermissionDenied
		}
		if len(grant.LLMTiers) > 0 {
			caller.AllowedTiers = parseBrokerTiers(grant.LLMTiers)
		}
		if grant.DailyTokenLimit > 0 {
			caller.DailyTokenLimit = grant.DailyTokenLimit
		}
	}

	resp, err := broker.Complete(deadline, caller, modelbroker.ChatRequest{
		Tier:            modelbroker.TierFast,
		System:          system,
		Messages:        []modelbroker.Message{{Role: "user", Content: input}},
		MaxOutputTokens: min(tokens, 1024),
	})
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", err
	}
	if strings.TrimSpace(resp.Text) == "" {
		return "", errors.New("plugin model request failed")
	}
	return strings.TrimSpace(resp.Text), nil
}

func (s *Shell) CallAppLLM(ctx context.Context, id, input string) (string, error) {
	app, ok := s.plugins.Get(id)
	disabled := s.settings.get().DisabledApps
	if !ok || strings.TrimSpace(app.Manifest.LLMPrompt) == "" || slices.Contains(disabled, id) || slices.Contains(disabled, app.Manifest.PrimaryView) {
		return "", errors.New("app model unavailable")
	}
	return s.runPluginModel(ctx, app.Manifest.LLMPrompt, input, 512)
}

func (s *Shell) runPluginModel(ctx context.Context, system, input string, tokens int) (string, error) {
	system, input = strings.TrimSpace(system), strings.TrimSpace(input)
	if input == "" || len(input) > 16384 || len(system) > 8192 || tokens <= 0 {
		return "", errors.New("invalid plugin model input")
	}
	if s.wikiLLM == nil {
		return "", errors.New("model unavailable")
	}
	if s.pluginModel.active.Add(1) > 3 {
		s.pluginModel.active.Add(-1)
		return "", errors.New("model busy")
	}
	defer s.pluginModel.active.Add(-1)
	deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := deadline.Err(); err != nil {
		return "", err
	}
	reply, err := s.wikiLLM(deadline, system, input, min(tokens, 1024))
	if err != nil || strings.TrimSpace(reply) == "" || deadline.Err() != nil {
		return "", errors.New("plugin model request failed")
	}
	return strings.TrimSpace(reply), nil
}

func (f *fragment) pluginModelComposer(manifest plugin.Manifest) {
	host := f.s
	key := "plugin-model:" + f.inst
	text := host.strSig(key, &f.modelInput)
	send := func() {
		input := strings.TrimSpace(text.Peek())
		if input == "" || f.modelRunning {
			return
		}
		installed, ok := host.plugins.Get(manifest.ID)
		if !ok || installed.Manifest.LLMPrompt != manifest.LLMPrompt {
			f.modelAnswer = "此应用未启用"
			host.invalidate()
			return
		}
		f.modelRunning = true
		f.modelAnswer = "正在回复…"
		host.invalidate()
		go func() {
			reply, err := host.CallAppLLM(context.Background(), manifest.ID, input)
			if err != nil {
				reply = "未能生成回复，请检查模型配置或稍后重试。"
			}
			host.onMain(func() { f.modelRunning = false; f.modelAnswer = reply })
		}()
	}
	ui.Row().Key(key).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
		host.bindInput(key, &f.modelInput, nil).Placeholder("输入发给模型的内容").OnSubmit(send).Key(key+":input").Style(style.Grow(1), host.consoleInputStyle())
		host.consolePrimaryBtn(key+":send", "问 AI", send)
	})
	if f.modelAnswer != "" {
		ui.Text(f.modelAnswer).Style(style.FontSize(13), style.LineHeight(1.45))
	}
}

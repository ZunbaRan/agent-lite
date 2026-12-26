package shell

import (
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

type speechASRPreset struct {
	ID              string
	Title           string
	BaseURL         string
	StreamingURL    string
	BatchModels     []string
	StreamingModels []string
	NeedsAppID      bool
}

var speechASRPresets = []speechASRPreset{
	{
		ID:              "openai",
		Title:           "OpenAI Transcribe",
		BaseURL:         "https://api.openai.com/v1",
		BatchModels:     []string{"gpt-4o-transcribe", "whisper-1", "gpt-4o-mini-transcribe"},
		StreamingModels: []string{"gpt-4o-mini-transcribe", "gpt-4o-transcribe"},
	},
	{
		ID:              "siliconflow",
		Title:           "SiliconFlow 硅基流动",
		BaseURL:         "https://api.siliconflow.cn/v1",
		BatchModels:     []string{"FunAudioLLM/SenseVoiceSmall", "TeleAI/TeleSpeechASR"},
		StreamingModels: []string{"FunAudioLLM/SenseVoiceSmall"},
	},
	{
		ID:              "groq",
		Title:           "Groq Whisper 极速",
		BaseURL:         "https://api.groq.com/openai/v1",
		BatchModels:     []string{"whisper-large-v3-turbo", "whisper-large-v3"},
		StreamingModels: []string{"whisper-large-v3-turbo"},
	},
	{
		ID:              "aliyun",
		Title:           "阿里云百炼 Paraformer",
		BaseURL:         "https://dashscope.aliyuncs.com/compatible-mode/v1",
		BatchModels:     []string{"paraformer-v2", "qwen-audio-asr"},
		StreamingModels: []string{"paraformer-realtime-v2", "qwen-audio-asr"},
	},
	{
		ID:              "volcengine",
		Title:           "火山引擎豆包语音",
		BaseURL:         "https://openspeech.bytedance.com/api/v3",
		BatchModels:     []string{"bigmodel", "volc.bigasr.auc"},
		StreamingModels: []string{"bigmodel_stream", "volc.bigasr.sauc.duration"},
		NeedsAppID:      true,
	},
	{
		ID:              "gemini",
		Title:           "Google Gemini 音频",
		BaseURL:         "https://generativelanguage.googleapis.com/v1beta",
		BatchModels:     []string{"gemini-2.5-flash", "gemini-2.5-pro"},
		StreamingModels: []string{"gemini-2.5-flash"},
	},
	{
		ID:              "custom",
		Title:           "自定义兼容网关",
		BaseURL:         "",
		BatchModels:     []string{"whisper-1", "gpt-4o-transcribe", "FunAudioLLM/SenseVoiceSmall"},
		StreamingModels: []string{"gpt-4o-mini-transcribe", "paraformer-realtime-v2"},
	},
}

type speechASRUIState struct {
	provider         string
	customProviderID string
	baseURLDraft     string
	apiKeyDraft      string
	showKey          bool
	appIDDraft       string
	modelDraft       string
	streamModelDraft string
	streamURLDraft   string
	language         string
	notice           string
	errMsg           string
}

var (
	speechASRUIMu sync.Mutex
	speechASRUI   = map[*Shell]*speechASRUIState{}
)

func asrUI(s *Shell) *speechASRUIState {
	speechASRUIMu.Lock()
	defer speechASRUIMu.Unlock()
	st, ok := speechASRUI[s]
	if !ok {
		st = &speechASRUIState{
			provider: "openai",
			language: "auto",
		}
		speechASRUI[s] = st
	}
	return st
}

func findSpeechASRPreset(id string) speechASRPreset {
	for _, p := range speechASRPresets {
		if p.ID == id {
			return p
		}
	}
	return speechASRPresets[0]
}

func firstNormalizedKey(raw string) string {
	norm := normalizeAPIKeys(raw)
	if norm == "" {
		return ""
	}
	parts := strings.Split(norm, "\n")
	return strings.TrimSpace(parts[0])
}

// effectiveSpeechASRConfig resolves Settings.SpeechASR (including inherited API keys
// or BaseURL from Google Gemini / Custom API providers) into a runtime apps.SpeechASRConfig.
func (s *Shell) effectiveSpeechASRConfig(st Settings) apps.SpeechASRConfig {
	cfg := st.SpeechASR
	prov := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if prov == "" {
		prov = "openai"
	}
	baseURL := strings.TrimSpace(cfg.BaseURL)
	apiKey := firstNormalizedKey(cfg.APIKey)

	if cfg.CustomProviderID != "" {
		for _, cp := range st.CustomProviders {
			if cp.ID == cfg.CustomProviderID {
				if baseURL == "" {
					baseURL = strings.TrimSpace(cp.BaseURL)
				}
				if apiKey == "" {
					apiKey = firstNormalizedKey(cp.APIKey)
				}
				break
			}
		}
	}
	if prov == "gemini" && apiKey == "" {
		apiKey = firstNormalizedKey(st.GoogleAPIKey)
	}
	if baseURL == "" {
		preset := findSpeechASRPreset(prov)
		baseURL = preset.BaseURL
	}

	return apps.SpeechASRConfig{
		Provider:       prov,
		BaseURL:        baseURL,
		APIKey:         apiKey,
		AppID:          strings.TrimSpace(cfg.AppID),
		Model:          strings.TrimSpace(cfg.Model),
		StreamingModel: strings.TrimSpace(cfg.StreamingModel),
		StreamingURL:   strings.TrimSpace(cfg.StreamingURL),
		Language:       strings.TrimSpace(cfg.Language),
	}
}

func (s *Shell) loadSpeechASRDraftFromSettings(st Settings) {
	au := asrUI(s)
	cfg := st.SpeechASR
	prov := strings.ToLower(strings.TrimSpace(cfg.Provider))
	if prov == "" {
		prov = "openai"
	}
	preset := findSpeechASRPreset(prov)
	au.provider = prov
	au.customProviderID = cfg.CustomProviderID
	au.language = strings.TrimSpace(cfg.Language)
	if au.language == "" {
		au.language = "auto"
	}
	au.showKey = false
	au.notice = ""
	au.errMsg = ""

	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = preset.BaseURL
	}
	model := strings.TrimSpace(cfg.Model)
	if model == "" && len(preset.BatchModels) > 0 && cfg.Provider == "" {
		model = preset.BatchModels[0]
	}
	streamModel := strings.TrimSpace(cfg.StreamingModel)
	if streamModel == "" && len(preset.StreamingModels) > 0 && cfg.Provider == "" {
		streamModel = preset.StreamingModels[0]
	}

	s.setStr("prov:asr:url", &au.baseURLDraft, baseURL)
	s.setStr("prov:asr:key", &au.apiKeyDraft, "")
	s.setStr("prov:asr:appid", &au.appIDDraft, cfg.AppID)
	s.setStr("prov:asr:model", &au.modelDraft, model)
	s.setStr("prov:asr:smodel", &au.streamModelDraft, streamModel)
	s.setStr("prov:asr:surl", &au.streamURLDraft, cfg.StreamingURL)
}

// OpenSpeechASRProviderSettings jumps straight to Settings -> Models -> Speech Recognition & Streaming ASR.
func (s *Shell) OpenSpeechASRProviderSettings(returnView string) {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	s.loadSpeechASRDraftFromSettings(st)
	s.NavigateToConsoleSetting("models", "providers", returnView)
	providerUI(s).page = "speech-asr"
	s.invalidate()
}

func (s *Shell) speechASRProviderRow(st Settings, p *providerUIState) provRowSpec {
	eff := s.effectiveSpeechASRConfig(st)
	configured := eff.IsConfigured()
	badge, bg, fg := s.tr("未配置", "Unconfigured"), theme.SurfaceContainer, theme.Ink2
	sub := s.tr("云端语音识别模型 + 流式语音识别模型（会议纪要与语音输入 · 零本地模型体积）", "Cloud Speech Recognition & Streaming ASR models (zero local model footprint)")
	extra := ""
	if configured {
		badge, bg, fg = s.tr("已配置", "Configured"), theme.OkBg, theme.OkFg
		var parts []string
		if m := eff.EffectiveBatchModel(); m != "" {
			parts = append(parts, s.tr("识别: ", "Batch: ")+m)
		}
		if sm := strings.TrimSpace(eff.StreamingModel); sm != "" {
			parts = append(parts, s.tr("流式: ", "Stream: ")+sm)
		}
		sub = strings.Join(parts, " · ")
		extra = strings.ToUpper(eff.Provider)
	}
	return provRowSpec{
		key:       "prov-row-speech-asr",
		monogram:  "SR",
		title:     s.tr("语音识别与流式转写（ASR）", "Speech Recognition & Streaming ASR"),
		subtitle:  sub,
		badgeText: badge,
		badgeBg:   bg,
		badgeFg:   fg,
		extraMeta: extra,
		onClick: func() {
			s.loadSpeechASRDraftFromSettings(st)
			p.page = "speech-asr"
			s.invalidate()
		},
	}
}

func (s *Shell) renderSpeechASRProviderView(st Settings, p *providerUIState) {
	au := asrUI(s)
	accent := s.consoleAccent()
	eff := s.effectiveSpeechASRConfig(st)
	configured := eff.IsConfigured()
	preset := findSpeechASRPreset(au.provider)

	s.providerPageHeader("prov-asr-back", s.tr("语音识别与流式转写模型", "Speech Recognition & Streaming ASR"), p)

	save := func() {
		baseURL := strings.TrimSpace(s.strSig("prov:asr:url", &au.baseURLDraft).Peek())
		newKey := firstNormalizedKey(s.strSig("prov:asr:key", &au.apiKeyDraft).Peek())
		appID := strings.TrimSpace(s.strSig("prov:asr:appid", &au.appIDDraft).Peek())
		model := strings.TrimSpace(s.strSig("prov:asr:model", &au.modelDraft).Peek())
		streamModel := strings.TrimSpace(s.strSig("prov:asr:smodel", &au.streamModelDraft).Peek())
		streamURL := strings.TrimSpace(s.strSig("prov:asr:surl", &au.streamURLDraft).Peek())

		if model == "" && streamModel == "" {
			au.errMsg = s.tr("请至少填写「语音识别模型」或「流式语音识别模型」中的一个模型 ID", "Please specify at least one Speech Recognition or Streaming ASR model ID")
			au.notice = ""
			s.invalidate()
			return
		}

		keptKey := st.SpeechASR.APIKey
		if newKey != "" {
			keptKey = newKey
		}
		next := SpeechASRSettings{
			Provider:         au.provider,
			CustomProviderID: au.customProviderID,
			BaseURL:          baseURL,
			APIKey:           keptKey,
			AppID:            appID,
			Model:            model,
			StreamingModel:   streamModel,
			StreamingURL:     streamURL,
			Language:         au.language,
		}
		if s.settings != nil {
			s.settings.update(func(x *Settings) {
				x.SpeechASR = next
			})
		}
		s.setStr("prov:asr:key", &au.apiKeyDraft, "")
		au.errMsg = ""
		au.notice = s.tr("已保存语音识别与流式语音识别模型配置，会议录音与纪要立即生效。", "Saved Speech Recognition & Streaming ASR configuration.")
		s.recordSettingTouch("providers")
		s.consoleToast(s.tr("已保存语音识别模型配置", "Speech ASR models saved"))
		s.invalidate()
	}

	ui.Column().Style(
		style.Padding(14, 16), style.Radius(14), style.Gap(12),
		style.Background(theme.Paper2),
	).Children(func() {
		// Status note: pure cloud API, zero local model bloat
		ui.Row().Style(
			style.Padding(9, 12), style.Radius(10), style.Gap(8), style.Align(style.Center),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
		).Children(func() {
			ui.Icon(lucide.Sparkles()).Style(style.FontSize(14), style.TextColor(accent.Primary), style.NoShrink(true))
			ui.Text(s.tr("采用云端 API 驱动语音转写（不下载任何本地离线语音模型，零磁盘与 CPU 驻留占用）：「语音识别模型」用于完整录音文件转写，「流式语音识别模型」用于会议实时分段流式识别。",
				"Powered strictly by cloud ASR APIs (zero local model downloads): Speech Recognition Model handles uploaded audio files; Streaming ASR Model handles live segmented recording.")).
				Style(style.Grow(1), style.FontSize(11.5), style.LineHeight(1.48), style.TextColor(theme.Ink2))
			if configured {
				s.consolePill(s.tr("已就绪", "Ready"), theme.OkBg, theme.OkFg)
			}
		})

		// 1. Provider Preset Chips (+ reuse Custom APIs)
		ui.Column().Style(style.Gap(6)).Children(func() {
			ui.Text(s.tr("服务商预设", "ASR Service Provider")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				for _, pr := range speechASRPresets {
					pr := pr
					act := au.provider == pr.ID && au.customProviderID == ""
					bg, fg, borderC := theme.SurfaceLowest, theme.Ink2, theme.Line
					if act {
						bg, fg, borderC = accent.Container, accent.OnContainer, accent.Primary
					}
					ui.Row().Key("prov-asr-pre-" + pr.ID).Style(
						style.Height(28), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(pr.Title).Children(func() {
						ui.Text(pr.Title).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg))
					}).OnClick(func() {
						au.provider = pr.ID
						au.customProviderID = ""
						au.errMsg, au.notice = "", ""
						s.setStr("prov:asr:url", &au.baseURLDraft, pr.BaseURL)
						if len(pr.BatchModels) > 0 {
							s.setStr("prov:asr:model", &au.modelDraft, pr.BatchModels[0])
						}
						if len(pr.StreamingModels) > 0 {
							s.setStr("prov:asr:smodel", &au.streamModelDraft, pr.StreamingModels[0])
						}
						s.invalidate()
					})
				}

				for _, cp := range st.CustomProviders {
					cp := cp
					act := au.customProviderID == cp.ID
					bg, fg, borderC := theme.SurfaceLowest, theme.Ink2, theme.Line
					if act {
						bg, fg, borderC = accent.Container, accent.OnContainer, accent.Primary
					}
					name := strings.TrimSpace(cp.DisplayName)
					if name == "" {
						name = cp.ID
					}
					lbl := s.tr("复用: ", "Reuse: ") + name
					ui.Row().Key("prov-asr-cp-" + cp.ID).Style(
						style.Height(28), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
						style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg))
					}).OnClick(func() {
						au.provider = "custom"
						au.customProviderID = cp.ID
						au.errMsg, au.notice = "", ""
						s.setStr("prov:asr:url", &au.baseURLDraft, cp.BaseURL)
						s.invalidate()
					})
				}
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		// 2. Speech Recognition Model (语音识别模型)
		ui.Column().Style(style.Gap(5)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(s.tr("语音识别模型", "Speech Recognition Model")).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink))
				ui.Text(s.tr("· 录音文件上传与全量高精度转写", "· Uploaded audio & full-pass transcription")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
			s.bindInput("prov:asr:model", &au.modelDraft, func(string) { au.errMsg = "" }).
				Placeholder("gpt-4o-transcribe / whisper-1 / FunAudioLLM/SenseVoiceSmall / paraformer-v2").
				OnSubmit(save).Key("prov-asr-in-model").Label(s.tr("语音识别模型", "Speech Recognition Model")).
				Style(style.Width(style.Fill), s.consoleInputStyle())
			if len(preset.BatchModels) > 0 {
				curM := strings.TrimSpace(s.strSig("prov:asr:model", &au.modelDraft).Peek())
				ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
					for _, m := range preset.BatchModels {
						m := m
						act := curM == m
						bg, fg := theme.SurfaceLowest, theme.Ink2
						if act {
							bg, fg = accent.Container, accent.OnContainer
						}
						ui.Row().Key("prov-asr-bm-" + m).Style(
							style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(m).Children(func() {
							ui.Text(m).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg))
						}).OnClick(func() {
							s.setStr("prov:asr:model", &au.modelDraft, m)
							s.invalidate()
						})
					}
				})
			}
		})

		// 3. Streaming Speech Recognition Model (流式语音识别模型)
		ui.Column().Style(style.Gap(5)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(s.tr("流式语音识别模型", "Streaming Speech Recognition Model")).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink))
				ui.Text(s.tr("· 会议实时录音分段流式识别（低延迟 SSE / 分片流）", "· Live segmented streaming recognition")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
			})
			s.bindInput("prov:asr:smodel", &au.streamModelDraft, func(string) { au.errMsg = "" }).
				Placeholder("gpt-4o-mini-transcribe / paraformer-realtime-v2 / bigmodel_stream").
				OnSubmit(save).Key("prov-asr-in-smodel").Label(s.tr("流式语音识别模型", "Streaming Speech Recognition Model")).
				Style(style.Width(style.Fill), s.consoleInputStyle())
			if len(preset.StreamingModels) > 0 {
				curSM := strings.TrimSpace(s.strSig("prov:asr:smodel", &au.streamModelDraft).Peek())
				ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
					for _, m := range preset.StreamingModels {
						m := m
						act := curSM == m
						bg, fg := theme.SurfaceLowest, theme.Ink2
						if act {
							bg, fg = accent.Container, accent.OnContainer
						}
						ui.Row().Key("prov-asr-sm-" + m).Style(
							style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
							style.Background(bg), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(m).Children(func() {
							ui.Text(m).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg))
						}).OnClick(func() {
							s.setStr("prov:asr:smodel", &au.streamModelDraft, m)
							s.invalidate()
						})
					}
				})
			}
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		// 4. Endpoint BaseURL + Optional Streaming URL + API Key (+ AppID when needed)
		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Text(s.tr("接口地址（Base URL）", "Endpoint Base URL")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			s.bindInput("prov:asr:url", &au.baseURLDraft, nil).
				Placeholder("https://api.openai.com/v1").
				OnSubmit(save).Key("prov-asr-in-url").Label(s.tr("语音接口地址", "ASR Base URL")).
				Style(style.Width(style.Fill), s.consoleInputStyle())
		})

		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Text(s.tr("独立流式接口地址（可选，留空则自动复用上方 Base URL）", "Dedicated Streaming Endpoint (optional)")).
				Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			s.bindInput("prov:asr:surl", &au.streamURLDraft, nil).
				Placeholder(s.tr("留空默认走 <Base URL>/audio/transcriptions (stream=true)", "Defaults to <Base URL>/audio/transcriptions")).
				OnSubmit(save).Key("prov-asr-in-surl").
				Style(style.Width(style.Fill), s.consoleInputStyle())
		})

		if preset.NeedsAppID || strings.TrimSpace(st.SpeechASR.AppID) != "" {
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Text("App ID").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
				s.bindInput("prov:asr:appid", &au.appIDDraft, nil).
					Placeholder(s.tr("服务商控制台分配的 App ID（可选）", "Optional App ID")).
					OnSubmit(save).Key("prov-asr-in-appid").
					Style(style.Width(style.Fill), s.consoleInputStyle())
			})
		}

		keyLabel := s.tr("API 密钥", "API Key")
		if m := maskAPIKeys(st.SpeechASR.APIKey); m != "" {
			keyLabel = s.tr("API 密钥（当前独立密钥：", "API Key (current: ") + m + s.tr("）", ")")
		} else if au.customProviderID != "" {
			keyLabel = s.tr("API 密钥（留空自动复用所选自定义 API 密钥）", "API Key (blank reuses selected Custom API key)")
		} else if au.provider == "gemini" && firstNormalizedKey(st.GoogleAPIKey) != "" {
			keyLabel = s.tr("API 密钥（留空自动复用已配置的 Google Gemini 密钥）", "API Key (blank reuses configured Google Gemini key)")
		}

		ui.Column().Style(style.Gap(4)).Children(func() {
			ui.Text(keyLabel).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				s.bindInput("prov:asr:key", &au.apiKeyDraft, func(string) { au.errMsg = "" }).
					Password(!au.showKey).
					Placeholder(s.tr("输入语音服务商 API Key…", "Enter ASR API key…")).
					OnSubmit(save).Key("prov-asr-in-key").Label(s.tr("语音 API 密钥", "ASR API Key")).
					Style(style.Grow(1), s.consoleInputStyle())
				eyeLbl := s.tr("显示", "Show")
				if au.showKey {
					eyeLbl = s.tr("隐藏", "Hide")
				}
				s.consoleQuietBtn("prov-asr-eye", eyeLbl, func() {
					au.showKey = !au.showKey
					s.invalidate()
				})
			})
		})

		// 5. Recognition Language
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("识别语种偏好", "Recognition Language")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))
			for _, lg := range []struct{ id, lbl string }{
				{"auto", s.tr("中英自动识别", "Auto (ZH/EN)")},
				{"zh", s.tr("中文优先", "Chinese (zh)")},
				{"en", "English (en)"},
			} {
				lg := lg
				act := au.language == lg.id
				bg, fg := theme.SurfaceLowest, theme.Ink2
				if act {
					bg, fg = accent.Container, accent.OnContainer
				}
				ui.Row().Key("prov-asr-lang-" + lg.id).Style(
					style.Height(26), style.Padding(0, 10), style.Radius(999), style.Align(style.Center),
					style.Background(bg), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lg.lbl).Children(func() {
					ui.Text(lg.lbl).Style(style.FontSize(11.5), style.FontWeight(550), style.TextColor(fg))
				}).OnClick(func() {
					au.language = lg.id
					s.invalidate()
				})
			}

			ui.Spacer()

			if st.SpeechASR.Model != "" || st.SpeechASR.StreamingModel != "" || st.SpeechASR.APIKey != "" {
				s.consoleGhostBtn("prov-asr-clear", s.tr("清除配置", "Clear"), func() {
					if s.settings != nil {
						s.settings.update(func(x *Settings) {
							x.SpeechASR = SpeechASRSettings{}
						})
					}
					s.loadSpeechASRDraftFromSettings(Settings{})
					au.notice = s.tr("已清除语音识别配置", "Cleared Speech ASR settings")
					s.invalidate()
				})
			}
			s.consolePrimaryBtn("prov-asr-save", s.tr("保存语音模型配置", "Save Speech Models"), save)
		})

		if au.notice != "" {
			ui.Text(au.notice).Style(style.FontSize(11.5), style.TextColor(theme.OkFg))
		}
		s.renderNoticeAndError("", au.errMsg)
	})
}

package apps

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// SpeechASRConfig holds cloud/provider Speech Recognition & Streaming Speech Recognition
// model credentials (zero local offline model download or local CPU inference).
type SpeechASRConfig struct {
	Provider       string `json:"provider,omitempty"`        // "openai" | "siliconflow" | "groq" | "aliyun" | "volcengine" | "gemini" | "custom"
	BaseURL        string `json:"base_url,omitempty"`        // e.g. "https://api.openai.com/v1"
	APIKey         string `json:"api_key,omitempty"`         // Bearer API key
	AppID          string `json:"app_id,omitempty"`          // optional AppID (Volcengine / Aliyun)
	Model          string `json:"model,omitempty"`           // 语音识别模型 (batch / uploaded files)
	StreamingModel string `json:"streaming_model,omitempty"` // 流式语音识别模型 (real-time / segmented chunks)
	StreamingURL   string `json:"streaming_url,omitempty"`   // optional dedicated streaming endpoint
	Language       string `json:"language,omitempty"`        // "" / "auto" | "zh" | "en"
}

// IsConfigured reports whether at least one speech recognition model and endpoint/key are ready.
func (c SpeechASRConfig) IsConfigured() bool {
	hasModel := strings.TrimSpace(c.Model) != "" || strings.TrimSpace(c.StreamingModel) != ""
	hasAuth := strings.TrimSpace(c.APIKey) != ""
	hasEndpoint := strings.TrimSpace(c.BaseURL) != "" || strings.TrimSpace(c.StreamingURL) != "" || strings.EqualFold(strings.TrimSpace(c.Provider), "gemini")
	return hasModel && hasAuth && hasEndpoint
}

// EffectiveBatchModel returns the configured batch speech recognition model (falling back to StreamingModel).
func (c SpeechASRConfig) EffectiveBatchModel() string {
	if m := strings.TrimSpace(c.Model); m != "" {
		return m
	}
	return strings.TrimSpace(c.StreamingModel)
}

// EffectiveStreamingModel returns the configured streaming speech recognition model (falling back to Model).
func (c SpeechASRConfig) EffectiveStreamingModel() string {
	if m := strings.TrimSpace(c.StreamingModel); m != "" {
		return m
	}
	return strings.TrimSpace(c.Model)
}

// MeetingSegment is one timestamped speech recognition segment from live streaming chunks or file transcription.
type MeetingSegment struct {
	Seq       int     `json:"seq"`
	StartSec  float64 `json:"start_sec"`
	EndSec    float64 `json:"end_sec"`
	Text      string  `json:"text"`
	Streaming bool    `json:"streaming,omitempty"`
}

// MeetingActionItem is a follow-up todo extracted from AI meeting minutes.
type MeetingActionItem struct {
	Title    string `json:"title"`
	DueAt    string `json:"due_at,omitempty"`
	Priority string `json:"priority,omitempty"` // "high" | "medium" | "low"
	Added    bool   `json:"added,omitempty"`
	TodoID   string `json:"todo_id,omitempty"`
}

// MeetingQATurn stores one interactive Q&A exchange grounded in a meeting's transcript & minutes.
type MeetingQATurn struct {
	ID        string    `json:"id"`
	Question  string    `json:"question"`
	Answer    string    `json:"answer,omitempty"`
	Citations []string  `json:"citations,omitempty"` // e.g. ["00:45", "02:10"]
	Status    string    `json:"status"`              // "pending" | "ready" | "error"
	Error     string    `json:"error,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// MeetingRecord represents one meeting session (cloud ASR transcript + structured AI minutes + Q&A).
type MeetingRecord struct {
	ID           string              `json:"id"`
	Title        string              `json:"title"`
	Mode         string              `json:"mode,omitempty"` // "recording" | "upload"
	Status       string              `json:"status"`         // "recording" | "transcribing" | "summarizing" | "ready" | "error"
	StartedAt    time.Time           `json:"started_at"`
	EndedAt      *time.Time          `json:"ended_at,omitempty"`
	DurationSec  float64             `json:"duration_sec,omitempty"`
	SegmentCount int                 `json:"segment_count,omitempty"`
	ASRModelUsed string              `json:"asr_model_used,omitempty"`
	ASRError     string              `json:"asr_error,omitempty"`
	AudioRelPath string              `json:"audio_rel_path,omitempty"`
	MinutesMD    string              `json:"minutes_md,omitempty"`
	ActionItems  []MeetingActionItem `json:"action_items,omitempty"`
	QA           []MeetingQATurn     `json:"qa,omitempty"`
	UpdatedAt    time.Time           `json:"updated_at"`
}

type meetingsDisk struct {
	Meetings []MeetingRecord             `json:"meetings"`
	Segments map[string][]MeetingSegment `json:"segments,omitempty"`
}

// Meetings manages meeting recordings, cloud/streaming ASR transcription, AI minutes, and Q&A.
type Meetings struct {
	data       *Data
	dir        *store.Dir
	mu         sync.RWMutex
	items      []MeetingRecord
	segments   map[string][]MeetingSegment
	httpClient *http.Client
}

func openMeetings(d *Data, dir *store.Dir) (*Meetings, error) {
	m := &Meetings{
		data:       d,
		dir:        dir,
		segments:   map[string][]MeetingSegment{},
		httpClient: &http.Client{Timeout: 90 * time.Second},
	}
	if dir != nil {
		var disk meetingsDisk
		if err := loadJSONWithBackup(dir, "meetings.json", &disk); err == nil {
			m.items = disk.Meetings
			if disk.Segments != nil {
				m.segments = disk.Segments
			}
		}
	}
	return m, nil
}

func (m *Meetings) saveLocked() error {
	if m.dir == nil {
		return nil
	}
	return m.dir.Save("meetings.json", meetingsDisk{
		Meetings: m.items,
		Segments: m.segments,
	})
}

func (m *Meetings) meetingAudioDir(meetingID string) string {
	if m.dir == nil || m.dir.Path() == "" {
		return ""
	}
	p := filepath.Join(m.dir.Path(), "meetings_audio", meetingID)
	_ = os.MkdirAll(p, 0o755)
	return p
}

// List returns all MeetingRecords ordered newest-first.
func (m *Meetings) List() []MeetingRecord {
	m.mu.RLock()
	out := make([]MeetingRecord, len(m.items))
	for i, it := range m.items {
		it.ActionItems = slices.Clone(it.ActionItems)
		it.QA = slices.Clone(it.QA)
		out[i] = it
	}
	m.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].StartedAt.After(out[j].StartedAt)
	})
	return out
}

// Get returns a single MeetingRecord and its transcript segments.
func (m *Meetings) Get(id string) (MeetingRecord, []MeetingSegment, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, it := range m.items {
		if it.ID == id {
			it.ActionItems = slices.Clone(it.ActionItems)
			it.QA = slices.Clone(it.QA)
			segs := slices.Clone(m.segments[id])
			return it, segs, true
		}
	}
	return MeetingRecord{}, nil, false
}

// Create starts a new meeting record ("recording" or "upload").
func (m *Meetings) Create(title, mode string) (MeetingRecord, error) {
	now := m.data.Now()
	title = strings.TrimSpace(title)
	if title == "" {
		title = "会议记录 " + now.Format("01-02 15:04")
	}
	if mode == "" {
		mode = "recording"
	}
	st := "recording"
	if mode == "upload" {
		st = "transcribing"
	}
	rec := MeetingRecord{
		ID:        NewID("mtg"),
		Title:     title,
		Mode:      mode,
		Status:    st,
		StartedAt: now,
		UpdatedAt: now,
	}
	m.mu.Lock()
	m.items = append([]MeetingRecord{rec}, m.items...)
	err := m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		return MeetingRecord{}, err
	}
	m.data.changed("meeting")
	return rec, nil
}

// Rename updates a meeting's title.
func (m *Meetings) Rename(id, newTitle string) error {
	t := strings.TrimSpace(newTitle)
	if t == "" {
		return nil
	}
	m.mu.Lock()
	found := false
	for i := range m.items {
		if m.items[i].ID == id {
			m.items[i].Title = t
			m.items[i].UpdatedAt = m.data.Now()
			found = true
			break
		}
	}
	var err error
	if found {
		err = m.saveLocked()
	}
	m.mu.Unlock()
	if found && err == nil {
		m.data.changed("meeting")
	}
	return err
}

// SetStatus updates a meeting's status and optional ASR error message.
func (m *Meetings) SetStatus(id, status, asrErr string) {
	m.mu.Lock()
	changed := false
	for i := range m.items {
		if m.items[i].ID == id {
			m.items[i].Status = status
			m.items[i].ASRError = strings.TrimSpace(asrErr)
			m.items[i].UpdatedAt = m.data.Now()
			if status != "recording" && m.items[i].EndedAt == nil {
				now := m.data.Now()
				m.items[i].EndedAt = &now
			}
			changed = true
			break
		}
	}
	if changed {
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	if changed {
		m.data.changed("meeting")
	}
}

// AppendSegment appends one transcribed segment to a meeting.
func (m *Meetings) AppendSegment(meetingID string, seg MeetingSegment, modelUsed string) error {
	text := strings.TrimSpace(seg.Text)
	if text == "" {
		return nil
	}
	seg.Text = text
	m.mu.Lock()
	idx := slices.IndexFunc(m.items, func(it MeetingRecord) bool { return it.ID == meetingID })
	if idx < 0 {
		m.mu.Unlock()
		return errors.New("meeting not found")
	}
	curSegs := m.segments[meetingID]
	if seg.Seq <= 0 {
		seg.Seq = len(curSegs) + 1
	}
	curSegs = append(curSegs, seg)
	m.segments[meetingID] = curSegs
	m.items[idx].SegmentCount = len(curSegs)
	if seg.EndSec > m.items[idx].DurationSec {
		m.items[idx].DurationSec = seg.EndSec
	}
	if modelUsed != "" {
		m.items[idx].ASRModelUsed = modelUsed
	}
	m.items[idx].ASRError = ""
	m.items[idx].UpdatedAt = m.data.Now()
	err := m.saveLocked()
	m.mu.Unlock()
	if err == nil {
		m.data.changed("meeting")
	}
	return err
}

// TranscribeStreamingChunk persists a 10-second live recording chunk to disk (crash-safe)
// and transcribes it through the configured Streaming Speech Recognition Model.
func (m *Meetings) TranscribeStreamingChunk(
	ctx context.Context,
	meetingID string,
	seq int,
	audioData []byte,
	ext string,
	startSec, durSec float64,
	cfg SpeechASRConfig,
) (MeetingSegment, error) {
	if len(audioData) == 0 {
		return MeetingSegment{}, errors.New("empty audio chunk")
	}
	if ext == "" {
		ext = ".wav"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	filename := fmt.Sprintf("chunk_%04d%s", seq, ext)
	if adir := m.meetingAudioDir(meetingID); adir != "" {
		_ = os.WriteFile(filepath.Join(adir, filename), audioData, 0o644)
	}
	if !cfg.IsConfigured() {
		err := errors.New("尚未配置语音识别 / 流式语音识别模型，请在「设置 → 模型 → 服务商与认证」中配置")
		m.SetStatus(meetingID, "error", err.Error())
		return MeetingSegment{}, err
	}
	text, modelUsed, err := m.callCloudASR(ctx, audioData, filename, true, cfg)
	if err != nil {
		m.SetStatus(meetingID, "recording", err.Error())
		return MeetingSegment{}, err
	}
	endSec := startSec + durSec
	if durSec <= 0 {
		endSec = startSec + 10
	}
	seg := MeetingSegment{
		Seq:       seq,
		StartSec:  startSec,
		EndSec:    endSec,
		Text:      strings.TrimSpace(text),
		Streaming: true,
	}
	if seg.Text != "" {
		_ = m.AppendSegment(meetingID, seg, modelUsed)
	}
	return seg, nil
}

// TranscribeAudioFile copies an audio file into the meeting vault and transcribes it
// using the configured Speech Recognition Model (batch mode).
func (m *Meetings) TranscribeAudioFile(ctx context.Context, meetingID, audioFilePath string, cfg SpeechASRConfig) (MeetingRecord, error) {
	raw, err := os.ReadFile(strings.TrimSpace(audioFilePath))
	if err != nil {
		return MeetingRecord{}, err
	}
	baseName := filepath.Base(audioFilePath)
	ext := strings.ToLower(filepath.Ext(baseName))
	if ext == "" {
		ext = ".wav"
	}
	var relPath string
	if adir := m.meetingAudioDir(meetingID); adir != "" {
		dst := filepath.Join(adir, "full_audio"+ext)
		if wErr := os.WriteFile(dst, raw, 0o644); wErr == nil && m.dir != nil {
			relPath, _ = filepath.Rel(m.dir.Path(), dst)
		}
	}
	if !cfg.IsConfigured() {
		cErr := errors.New("尚未配置语音识别模型，请在「设置 → 模型 → 服务商与认证 → 语音识别与流式转写」中完成配置")
		m.SetStatus(meetingID, "error", cErr.Error())
		return MeetingRecord{}, cErr
	}

	m.SetStatus(meetingID, "transcribing", "")
	segs, modelUsed, err := m.callCloudASRDetailed(ctx, raw, baseName, false, cfg)
	if err != nil {
		m.SetStatus(meetingID, "error", err.Error())
		return MeetingRecord{}, err
	}

	m.mu.Lock()
	idx := slices.IndexFunc(m.items, func(it MeetingRecord) bool { return it.ID == meetingID })
	if idx < 0 {
		m.mu.Unlock()
		return MeetingRecord{}, errors.New("meeting not found")
	}
	m.segments[meetingID] = segs
	m.items[idx].SegmentCount = len(segs)
	if len(segs) > 0 && segs[len(segs)-1].EndSec > m.items[idx].DurationSec {
		m.items[idx].DurationSec = segs[len(segs)-1].EndSec
	}
	m.items[idx].ASRModelUsed = modelUsed
	m.items[idx].ASRError = ""
	if relPath != "" {
		m.items[idx].AudioRelPath = relPath
	}
	now := m.data.Now()
	m.items[idx].EndedAt = &now
	m.items[idx].Status = "ready"
	m.items[idx].UpdatedAt = now
	rec := m.items[idx]
	_ = m.saveLocked()
	m.mu.Unlock()
	m.data.changed("meeting")
	return rec, nil
}

func (m *Meetings) callCloudASR(ctx context.Context, audioData []byte, filename string, streaming bool, cfg SpeechASRConfig) (string, string, error) {
	segs, modelUsed, err := m.callCloudASRDetailed(ctx, audioData, filename, streaming, cfg)
	if err != nil {
		return "", modelUsed, err
	}
	var parts []string
	for _, s := range segs {
		if strings.TrimSpace(s.Text) != "" {
			parts = append(parts, strings.TrimSpace(s.Text))
		}
	}
	return strings.Join(parts, " "), modelUsed, nil
}

type openAIVerboseTranscription struct {
	Text     string  `json:"text"`
	Duration float64 `json:"duration,omitempty"`
	Segments []struct {
		Start float64 `json:"start"`
		End   float64 `json:"end"`
		Text  string  `json:"text"`
	} `json:"segments,omitempty"`
}

func (m *Meetings) callCloudASRDetailed(ctx context.Context, audioData []byte, filename string, streaming bool, cfg SpeechASRConfig) ([]MeetingSegment, string, error) {
	modelID := cfg.EffectiveBatchModel()
	if streaming {
		modelID = cfg.EffectiveStreamingModel()
	}
	if modelID == "" {
		return nil, "", errors.New("未填写语音识别模型名称")
	}

	prov := strings.ToLower(strings.TrimSpace(cfg.Provider))
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")

	// Google Gemini Multimodal Audio API path
	if prov == "gemini" || strings.Contains(strings.ToLower(baseURL), "generativelanguage.googleapis.com") {
		txt, err := m.callGeminiAudioASR(ctx, audioData, filename, modelID, baseURL, cfg.APIKey, cfg.Language)
		if err != nil {
			return nil, modelID, err
		}
		return splitTranscriptIntoSegments(txt), modelID, nil
	}

	// OpenAI-compatible `/audio/transcriptions` (supports OpenAI Whisper / gpt-4o-transcribe /
	// gpt-4o-mini-transcribe SSE streaming, Groq, SiliconFlow SenseVoiceSmall cloud API,
	// Aliyun DashScope compatible-mode, Volcengine gateway, and custom gateways).
	endpoint := baseURL
	if streaming && strings.TrimSpace(cfg.StreamingURL) != "" {
		endpoint = strings.TrimRight(strings.TrimSpace(cfg.StreamingURL), "/")
	}
	if endpoint == "" {
		endpoint = "https://api.openai.com/v1"
	}
	if !strings.HasSuffix(endpoint, "/audio/transcriptions") {
		endpoint += "/audio/transcriptions"
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		return nil, modelID, err
	}
	if _, err := fw.Write(audioData); err != nil {
		return nil, modelID, err
	}
	_ = mw.WriteField("model", modelID)
	lang := strings.ToLower(strings.TrimSpace(cfg.Language))
	if lang != "" && lang != "auto" {
		_ = mw.WriteField("language", lang)
	}
	// Request SSE streaming when streaming mode uses OpenAI gpt-4o*-transcribe or dedicated StreamingURL.
	useSSEStream := streaming && (strings.Contains(strings.ToLower(modelID), "transcribe") || strings.TrimSpace(cfg.StreamingURL) != "")
	if useSSEStream {
		_ = mw.WriteField("stream", "true")
	} else if strings.Contains(strings.ToLower(modelID), "whisper") {
		_ = mw.WriteField("response_format", "verbose_json")
	}
	_ = mw.Close()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, modelID, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if appID := strings.TrimSpace(cfg.AppID); appID != "" {
		req.Header.Set("X-Api-App-Key", appID)
	}

	client := m.httpClient
	if client == nil {
		client = &http.Client{Timeout: 90 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, modelID, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, modelID, fmt.Errorf("语音识别接口 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(errRaw)))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		txt := parseSSETranscriptionStream(resp.Body)
		return splitTranscriptIntoSegments(txt), modelID, nil
	}

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, modelID, err
	}
	var parsed openAIVerboseTranscription
	if err := json.Unmarshal(rawResp, &parsed); err == nil {
		if len(parsed.Segments) > 0 {
			out := make([]MeetingSegment, 0, len(parsed.Segments))
			for i, sg := range parsed.Segments {
				t := strings.TrimSpace(sg.Text)
				if t == "" {
					continue
				}
				out = append(out, MeetingSegment{
					Seq:       i + 1,
					StartSec:  sg.Start,
					EndSec:    sg.End,
					Text:      t,
					Streaming: streaming,
				})
			}
			if len(out) > 0 {
				return out, modelID, nil
			}
		}
		if strings.TrimSpace(parsed.Text) != "" {
			return splitTranscriptIntoSegments(parsed.Text), modelID, nil
		}
	}
	// Fallback plain-text response
	plain := strings.TrimSpace(string(rawResp))
	return splitTranscriptIntoSegments(plain), modelID, nil
}

func parseSSETranscriptionStream(r io.Reader) string {
	scanner := bufio.NewScanner(r)
	var deltaBuf strings.Builder
	var doneText string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var evt struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
			Text  string `json:"text"`
		}
		if err := json.Unmarshal([]byte(payload), &evt); err == nil {
			if evt.Text != "" && (evt.Type == "transcript.text.done" || evt.Delta == "") {
				doneText = evt.Text
			} else if evt.Delta != "" {
				deltaBuf.WriteString(evt.Delta)
			}
		}
	}
	if strings.TrimSpace(doneText) != "" {
		return strings.TrimSpace(doneText)
	}
	return strings.TrimSpace(deltaBuf.String())
}

func (m *Meetings) callGeminiAudioASR(ctx context.Context, audioData []byte, filename, modelID, baseURL, apiKey, lang string) (string, error) {
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com/v1beta"
	}
	modelClean := strings.TrimPrefix(strings.TrimSpace(modelID), "google/")
	modelClean = strings.TrimPrefix(modelClean, "models/")
	if modelClean == "" {
		modelClean = "gemini-2.5-flash"
	}
	mimeType := "audio/wav"
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".mp3":
		mimeType = "audio/mp3"
	case ".m4a", ".mp4":
		mimeType = "audio/mp4"
	case ".webm":
		mimeType = "audio/webm"
	case ".ogg", ".opus":
		mimeType = "audio/ogg"
	case ".flac":
		mimeType = "audio/flac"
	}
	prompt := "请逐字准确转写这段会议语音内容，保留关键数字、日期与专有名词，只输出转写文本本身，不要添加额外解释。"
	if strings.EqualFold(lang, "en") {
		prompt = "Transcribe this meeting audio verbatim. Output only the transcript text."
	}
	reqPayload := map[string]any{
		"contents": []map[string]any{
			{
				"parts": []map[string]any{
					{"text": prompt},
					{
						"inline_data": map[string]any{
							"mime_type": mimeType,
							"data":      base64.StdEncoding.EncodeToString(audioData),
						},
					},
				},
			},
		},
	}
	rawJSON, _ := json.Marshal(reqPayload)
	endpoint := fmt.Sprintf("%s/models/%s:generateContent?key=%s", strings.TrimRight(baseURL, "/"), modelClean, strings.TrimSpace(apiKey))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawJSON))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	client := m.httpClient
	if client == nil {
		client = &http.Client{Timeout: 90 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("Gemini 音频识别 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}
	var parsed struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return "", err
	}
	var out []string
	for _, c := range parsed.Candidates {
		for _, p := range c.Content.Parts {
			if strings.TrimSpace(p.Text) != "" {
				out = append(out, strings.TrimSpace(p.Text))
			}
		}
	}
	return strings.Join(out, "\n"), nil
}

func splitTranscriptIntoSegments(text string) []MeetingSegment {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
	var chunks []string
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			chunks = append(chunks, ln)
		}
	}
	if len(chunks) == 1 && len([]rune(chunks[0])) > 120 {
		// Split long single-paragraph transcript along sentence boundaries for readable timeline cards.
		var cur []rune
		chunks = nil
		for _, r := range []rune(trimmed) {
			cur = append(cur, r)
			if (r == '。' || r == '！' || r == '？' || r == '.' || r == '!' || r == '?') && len(cur) >= 48 {
				chunks = append(chunks, strings.TrimSpace(string(cur)))
				cur = nil
			}
		}
		if len(cur) > 0 {
			chunks = append(chunks, strings.TrimSpace(string(cur)))
		}
	}
	out := make([]MeetingSegment, 0, len(chunks))
	sec := 0.0
	for i, c := range chunks {
		if c == "" {
			continue
		}
		dur := float64(max(6, len([]rune(c))/4))
		out = append(out, MeetingSegment{
			Seq:      i + 1,
			StartSec: sec,
			EndSec:   sec + dur,
			Text:     c,
		})
		sec += dur
	}
	return out
}

// FormatMeetingTimestamp formats seconds into MM:SS or HH:MM:SS.
func FormatMeetingTimestamp(sec float64) string {
	tot := max(0, int(sec+0.5))
	h := tot / 3600
	m := (tot % 3600) / 60
	s := tot % 60
	if h > 0 {
		return fmt.Sprintf("%02d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

// BuildTranscriptMarkdown renders timestamped segments into a unified transcript string.
func BuildTranscriptMarkdown(segs []MeetingSegment) string {
	var sb strings.Builder
	for _, sg := range segs {
		t := strings.TrimSpace(sg.Text)
		if t == "" {
			continue
		}
		sb.WriteString(fmt.Sprintf("[%s] %s\n", FormatMeetingTimestamp(sg.StartSec), t))
	}
	return strings.TrimSpace(sb.String())
}

var meetingTimestampCiteRe = regexp.MustCompile(`\[(\d{1,2}:\d{2}(?::\d{2})?)\]`)

// GenerateMinutesWithLLM summarizes a meeting's transcript into structured Markdown minutes + extracted action items.
func (m *Meetings) GenerateMinutesWithLLM(
	ctx context.Context,
	meetingID string,
	llmFn func(ctx context.Context, system, prompt string) (string, error),
) (MeetingRecord, error) {
	rec, segs, ok := m.Get(meetingID)
	if !ok {
		return MeetingRecord{}, errors.New("meeting not found")
	}
	transcript := BuildTranscriptMarkdown(segs)
	if transcript == "" {
		return rec, errors.New("会议暂无可用转写内容")
	}
	if llmFn == nil {
		return rec, errors.New("大模型服务尚未就绪")
	}

	m.SetStatus(meetingID, "summarizing", "")
	sysPrompt := "你是严谨的会议纪要助手。请基于带时间戳的会议逐字稿输出结构化 Markdown 纪要，并在末尾附上待办行动项 JSON 块。"
	userPrompt := fmt.Sprintf(
		"会议标题：%s\n会议逐字稿：\n%s\n\n"+
			"请严格按以下结构输出：\n"+
			"## 核心摘要\n用一段简洁文字概括会议背景、结论与核心进展。\n\n"+
			"## 关键决议与讨论要点\n- 用要点列出关键决议、数据与讨论结论，每条末尾标注对应时间戳（如 `([00:15])`）。\n\n"+
			"## 行动项与后续安排\n1. 列出明确的待办事项与负责人/时间节点。\n\n"+
			"最后在文末单独输出一个 ```actions-json 代码块（数组格式，每项含 title 与 priority: high|medium|low），例如：\n"+
			"```actions-json\n[{\"title\":\"今日 17:00 前发送补充协议定稿\",\"priority\":\"high\"}]\n```",
		rec.Title, transcript,
	)

	rawOut, err := llmFn(ctx, sysPrompt, userPrompt)
	if err != nil {
		m.SetStatus(meetingID, "error", err.Error())
		return MeetingRecord{}, err
	}

	minutesMD, actions := parseMinutesAndActionItems(rawOut)
	return m.SaveMinutes(meetingID, minutesMD, actions)
}

func parseMinutesAndActionItems(raw string) (string, []MeetingActionItem) {
	trimmed := strings.TrimSpace(raw)
	var actions []MeetingActionItem
	const fence = "```actions-json"
	if idx := strings.Index(trimmed, fence); idx >= 0 {
		rest := trimmed[idx+len(fence):]
		if endIdx := strings.Index(rest, "```"); endIdx >= 0 {
			jsonPart := strings.TrimSpace(rest[:endIdx])
			_ = json.Unmarshal([]byte(jsonPart), &actions)
			trimmed = strings.TrimSpace(trimmed[:idx] + rest[endIdx+3:])
		}
	}
	var cleanedActions []MeetingActionItem
	for _, a := range actions {
		a.Title = strings.TrimSpace(a.Title)
		if a.Title == "" {
			continue
		}
		if a.Priority == "" {
			a.Priority = "medium"
		}
		cleanedActions = append(cleanedActions, a)
	}
	return trimmed, cleanedActions
}

// SaveMinutes stores structured Markdown minutes and extracted action items on a meeting.
func (m *Meetings) SaveMinutes(meetingID, minutesMD string, actions []MeetingActionItem) (MeetingRecord, error) {
	m.mu.Lock()
	idx := slices.IndexFunc(m.items, func(it MeetingRecord) bool { return it.ID == meetingID })
	if idx < 0 {
		m.mu.Unlock()
		return MeetingRecord{}, errors.New("meeting not found")
	}
	m.items[idx].MinutesMD = strings.TrimSpace(minutesMD)
	if actions != nil {
		m.items[idx].ActionItems = slices.Clone(actions)
	}
	m.items[idx].Status = "ready"
	m.items[idx].ASRError = ""
	m.items[idx].UpdatedAt = m.data.Now()
	rec := m.items[idx]
	err := m.saveLocked()
	m.mu.Unlock()
	if err == nil {
		m.data.changed("meeting")
	}
	return rec, err
}

// PromoteActionToTodo creates a real Todo in Data.Todos from a meeting's extracted action item.
func (m *Meetings) PromoteActionToTodo(meetingID string, actionIdx int) (Todo, error) {
	rec, _, ok := m.Get(meetingID)
	if !ok {
		return Todo{}, errors.New("meeting not found")
	}
	if actionIdx < 0 || actionIdx >= len(rec.ActionItems) {
		return Todo{}, errors.New("action item index out of range")
	}
	act := rec.ActionItems[actionIdx]
	if act.Added && m.data != nil && m.data.Todos != nil {
		for _, td := range m.data.Todos.List(FilterAll) {
			if td.ID == act.TodoID {
				return td, nil
			}
		}
	}
	if m.data == nil || m.data.Todos == nil {
		return Todo{}, errors.New("todos store unavailable")
	}
	added, _, err := m.data.Todos.Add(NewTodo{Title: act.Title})
	if err != nil || len(added) == 0 {
		if err == nil {
			err = errors.New("failed to add todo")
		}
		return Todo{}, err
	}
	td := added[0]
	if act.Priority != "" {
		_, _ = m.data.Todos.SetScheduleMeta(td.ID, nil, nil, "", act.Priority, nil)
	}

	m.mu.Lock()
	for i := range m.items {
		if m.items[i].ID == meetingID && actionIdx < len(m.items[i].ActionItems) {
			m.items[i].ActionItems[actionIdx].Added = true
			m.items[i].ActionItems[actionIdx].TodoID = td.ID
			m.items[i].UpdatedAt = m.data.Now()
			_ = m.saveLocked()
			break
		}
	}
	m.mu.Unlock()
	m.data.changed("meeting")
	return td, nil
}

// AskQuestion runs an in-page Q&A turn grounded in the meeting's minutes and timestamped transcript.
func (m *Meetings) AskQuestion(
	ctx context.Context,
	meetingID, question string,
	llmFn func(ctx context.Context, system, prompt string) (string, error),
) (MeetingQATurn, error) {
	q := strings.TrimSpace(question)
	if q == "" {
		return MeetingQATurn{}, errors.New("问题不能为空")
	}
	rec, segs, ok := m.Get(meetingID)
	if !ok {
		return MeetingQATurn{}, errors.New("meeting not found")
	}
	if llmFn == nil {
		return MeetingQATurn{}, errors.New("大模型服务尚未就绪")
	}

	turn := MeetingQATurn{
		ID:        NewID("mqa"),
		Question:  q,
		Status:    "pending",
		CreatedAt: m.data.Now(),
	}
	m.mu.Lock()
	for i := range m.items {
		if m.items[i].ID == meetingID {
			m.items[i].QA = append(m.items[i].QA, turn)
			_ = m.saveLocked()
			break
		}
	}
	m.mu.Unlock()
	m.data.changed("meeting")

	sys := "你是会议纪要问答助手。请严格依据会议纪要与发言逐字稿回答用户问题，引用关键原话时带上 `[MM:SS]` 时间戳。"
	prompt := fmt.Sprintf(
		"会议标题：%s\n\n已整理会议纪要：\n%s\n\n原始逐字稿：\n%s\n\n用户提问：%s",
		rec.Title, rec.MinutesMD, BuildTranscriptMarkdown(segs), q,
	)
	ans, err := llmFn(ctx, sys, prompt)

	var cites []string
	seenCite := map[string]bool{}
	for _, match := range meetingTimestampCiteRe.FindAllStringSubmatch(ans, -1) {
		if len(match) > 1 && !seenCite[match[1]] {
			seenCite[match[1]] = true
			cites = append(cites, match[1])
		}
	}

	m.mu.Lock()
	for i := range m.items {
		if m.items[i].ID == meetingID {
			for j := range m.items[i].QA {
				if m.items[i].QA[j].ID == turn.ID {
					if err != nil {
						m.items[i].QA[j].Status = "error"
						m.items[i].QA[j].Error = err.Error()
					} else {
						m.items[i].QA[j].Status = "ready"
						m.items[i].QA[j].Answer = strings.TrimSpace(ans)
						m.items[i].QA[j].Citations = cites
					}
					turn = m.items[i].QA[j]
					break
				}
			}
			_ = m.saveLocked()
			break
		}
	}
	m.mu.Unlock()
	m.data.changed("meeting")
	return turn, err
}

// Delete removes a meeting record and its stored audio files.
func (m *Meetings) Delete(meetingID string) error {
	m.mu.Lock()
	idx := slices.IndexFunc(m.items, func(it MeetingRecord) bool { return it.ID == meetingID })
	if idx < 0 {
		m.mu.Unlock()
		return nil
	}
	m.items = append(m.items[:idx], m.items[idx+1:]...)
	delete(m.segments, meetingID)
	err := m.saveLocked()
	m.mu.Unlock()
	if m.dir != nil && m.dir.Path() != "" {
		_ = os.RemoveAll(filepath.Join(m.dir.Path(), "meetings_audio", meetingID))
	}
	if err == nil {
		m.data.changed("meeting")
	}
	return err
}

package shell

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/imbridge"
	"agentlite/internal/memory"
)

// ==================== ONE CHANNEL HUB PER SHELL ====================
//
// Every messaging platform runs on one imbridge.ChannelHub and one handler,
// handleChannelMessage. Settings are the only input: applyChannels reads them
// and brings the running channels in line.

const (
	channelPairingTTL   = 10 * time.Minute
	channelApplyWait    = 3 * time.Second
	channelStopWait     = 2 * time.Second
	channelPollEvery    = 200 * time.Millisecond
	channelEnvsKept     = 300
	channelConfirmTTL   = 2 * time.Minute // as long as the desktop card waits
	channelApprovalText = 1200            // runes a phone prompt shows in full
)

// channelPlatforms are the platforms in the order the UI lists them.
var channelPlatforms = []string{
	imbridge.PlatformTelegram, imbridge.PlatformFeishu, imbridge.PlatformWeChat,
	imbridge.PlatformDingTalk, imbridge.PlatformDiscord, imbridge.PlatformEmail,
}

type channelHubExt struct {
	applyMu sync.Mutex // one change at a time

	mu     sync.Mutex
	hub    *imbridge.ChannelHub
	closed bool
	// paused platforms stay off whatever the settings say, until they are
	// configured again (stopFeishuBridge, stopTelegramBridge).
	paused map[string]bool
	// legacy is the Feishu callback listener without app credentials. The hub
	// needs an app; this one only fills the desktop inbox.
	legacy    *imbridge.FeishuBridge
	legacyCfg imbridge.FeishuConfig
	started   bool

	waiting map[string]int                      // by project: channel turns that take the coordinator's next reply
	envs    map[string]imbridge.InboundEnvelope // by binding key and by inbox ExternalID: where to answer
	envKeys []string                            // envs, oldest first
	hinted  map[string]bool                     // conversations told about /use
	replied map[string]time.Time                // by inbox ExternalID: replies already sent on
	pairing map[string]*channelPairing          // by platform; main thread only
}

var (
	chanHubMu  sync.Mutex
	chanHubMap = map[*Shell]*channelHubExt{}
)

func chanHub(s *Shell) *channelHubExt {
	chanHubMu.Lock()
	defer chanHubMu.Unlock()
	ext := chanHubMap[s]
	if ext == nil {
		ext = &channelHubExt{paused: map[string]bool{}, waiting: map[string]int{},
			envs: map[string]imbridge.InboundEnvelope{}, hinted: map[string]bool{},
			replied: map[string]time.Time{}, pairing: map[string]*channelPairing{}}
		chanHubMap[s] = ext
	}
	return ext
}

func (s *Shell) channelStateDir() string {
	if strings.TrimSpace(s.agentDir) == "" {
		return "" // memory only
	}
	return filepath.Join(s.agentDir, "channels")
}

// channelHub returns the shell's hub, making it on first use; nil after quit.
func (s *Shell) channelHub() *imbridge.ChannelHub {
	ext := chanHub(s)
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if ext.hub == nil && !ext.closed {
		ext.hub = imbridge.NewChannelHub(imbridge.PipelineConfig{
			StateDir:   s.channelStateDir(),
			PairingTTL: channelPairingTTL,
			Handler: func(ctx context.Context, env imbridge.InboundEnvelope, turn *imbridge.Turn) (string, error) {
				return s.handleChannelMessage(ctx, env, turn)
			},
		})
		s.watchInboxReplies(ext)
	}
	return ext.hub
}

// runningHub returns the hub if there is one already.
func (s *Shell) runningHub() *imbridge.ChannelHub {
	ext := chanHub(s)
	ext.mu.Lock()
	defer ext.mu.Unlock()
	return ext.hub
}

func hasFeishuApp(c imbridge.FeishuConfig) bool {
	return strings.TrimSpace(c.AppID) != "" && strings.TrimSpace(c.AppSecret) != ""
}

// feishuUsesWS mirrors the bridge: the long connection unless told otherwise.
func feishuUsesWS(c imbridge.FeishuConfig) bool {
	return hasFeishuApp(c) && !strings.EqualFold(strings.TrimSpace(c.TransportMode), "webhook")
}

func channelsConfigOf(st Settings) imbridge.ChannelsConfig {
	return imbridge.ChannelsConfig{Telegram: st.Telegram, Feishu: st.Feishu, WeChat: st.WeChat,
		DingTalk: st.DingTalk, Discord: st.Discord, Email: st.EmailChannel}
}

func anyChannelEnabled(c imbridge.ChannelsConfig) bool {
	return c.Telegram.Enabled || c.Feishu.Enabled || c.WeChat.Enabled || c.DingTalk.Enabled || c.Discord.Enabled || c.Email.Enabled
}

// startChannels brings up every enabled channel at launch, off the main
// thread: a window should not wait for a network.
func (s *Shell) startChannels() {
	if s == nil || s.settings == nil {
		return
	}
	ext := chanHub(s)
	ext.mu.Lock()
	again := ext.started
	ext.started = true
	ext.mu.Unlock()
	if again || !anyChannelEnabled(channelsConfigOf(s.settings.get())) {
		return
	}
	go func() {
		if err := s.applyChannelsNow(); err != nil {
			s.onMain(func() {
				s.toast(s.tr("消息渠道启动失败：", "A messaging channel failed to start: ") + err.Error())
			})
		} else {
			s.onMain(func() {})
		}
	}()
}

// applyChannels applies the saved settings and returns what kept a channel
// from starting. It is called on the main thread, so it stops waiting (not
// applying) after a few seconds; what fails later shows in the status.
func (s *Shell) applyChannels() error {
	if s == nil || s.settings == nil {
		return nil
	}
	return waitBriefly(s.applyChannelsNow)
}

func waitBriefly(fn func() error) error {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(channelApplyWait):
		return nil
	}
}

func (s *Shell) applyChannelsNow() error {
	ext := chanHub(s)
	ext.applyMu.Lock()
	defer ext.applyMu.Unlock()

	// Read under applyMu, so the last change saved is the last one applied.
	cfg := channelsConfigOf(s.settings.get())
	ext.mu.Lock()
	closed, had := ext.closed, ext.hub != nil
	off := func(p string, on *bool) { *on = *on && !ext.paused[p] }
	off(imbridge.PlatformTelegram, &cfg.Telegram.Enabled)
	off(imbridge.PlatformFeishu, &cfg.Feishu.Enabled)
	off(imbridge.PlatformWeChat, &cfg.WeChat.Enabled)
	off(imbridge.PlatformDingTalk, &cfg.DingTalk.Enabled)
	off(imbridge.PlatformDiscord, &cfg.Discord.Enabled)
	off(imbridge.PlatformEmail, &cfg.Email.Enabled)
	ext.mu.Unlock()
	if closed {
		return nil
	}

	fsCfg := cfg.Feishu
	if !hasFeishuApp(fsCfg) {
		cfg.Feishu.Enabled = false
	} else {
		fsCfg.Enabled = false
	}
	legacyErr := s.applyLegacyFeishu(ext, fsCfg)

	var hubErr error
	if had || anyChannelEnabled(cfg) {
		hub := s.channelHub()
		if hub == nil {
			return nil
		}
		hubErr = hub.Apply(context.Background(), cfg)
		if eb, ok := hub.Channel(imbridge.PlatformEmail).(*imbridge.EmailBridge); ok {
			eb.OnDraft(func(d imbridge.EmailDraft) {
				s.onMain(func() {
					s.consoleToast(fmt.Sprintf(s.tr("有一封给 %s 的邮件回复等待你确认发送", "An email reply to %s awaits your confirmation"), d.To))
				})
			})
		}
	}
	s.syncFeishuBridge(ext)
	if legacyErr != nil {
		legacyErr = fmt.Errorf("%s: %w", imbridge.PlatformFeishu, legacyErr)
	}
	return errors.Join(legacyErr, hubErr)
}

// applyLegacyFeishu runs, restarts or stops the callback listener that has no
// app behind it. The caller holds applyMu.
func (s *Shell) applyLegacyFeishu(ext *channelHubExt, cfg imbridge.FeishuConfig) error {
	want := cfg.Enabled && strings.TrimSpace(cfg.ListenAddr) != ""
	ext.mu.Lock()
	old, oldCfg := ext.legacy, ext.legacyCfg
	ext.mu.Unlock()
	if old != nil {
		if want && old.Status().Running && oldCfg.ListenAddr == cfg.ListenAddr && oldCfg.WebhookURL == cfg.WebhookURL &&
			oldCfg.VerificationToken == cfg.VerificationToken && oldCfg.EncryptKey == cfg.EncryptKey &&
			slices.Equal(oldCfg.AllowedOpenIDs, cfg.AllowedOpenIDs) {
			return nil
		}
		_ = old.Close()
	}
	var br *imbridge.FeishuBridge
	var err error
	if want {
		br = imbridge.NewFeishuBridge(cfg)
		if err = br.Start(context.Background(), s.handleIncomingFeishuMessage); err != nil {
			br = nil
		}
	}
	ext.mu.Lock()
	ext.legacy, ext.legacyCfg = br, cfg
	ext.mu.Unlock()
	return err
}

// syncFeishuBridge points s.feishuBridge, which the inbox answers through, at
// the bridge that runs now.
func (s *Shell) syncFeishuBridge(ext *channelHubExt) {
	ext.mu.Lock()
	br, hub := ext.legacy, ext.hub
	ext.mu.Unlock()
	if hub != nil {
		if fb, ok := hub.Channel(imbridge.PlatformFeishu).(*imbridge.FeishuBridge); ok {
			br = fb
		}
	}
	s.feishuMu.Lock()
	old := s.feishuBridge
	s.feishuBridge = br
	s.feishuMu.Unlock()
	if old != nil && old != br {
		_ = old.Close() // safe to repeat
	}
}

func (s *Shell) setChannelPaused(platform string, paused bool) {
	ext := chanHub(s)
	ext.mu.Lock()
	ext.paused[platform] = paused
	ext.mu.Unlock()
}

// stopChannel turns one platform off and leaves the others running. While the
// app quits it ends them all.
func (s *Shell) stopChannel(platform string) {
	if s == nil {
		return
	}
	if s.quitting {
		s.closeChannels()
		return
	}
	s.setChannelPaused(platform, true)
	_ = s.applyChannels()
}

// restartChannel starts a platform afresh, for when something outside its
// settings changed (a new WeChat login).
func (s *Shell) restartChannel(platform string) error {
	return channelError(waitBriefly(func() error {
		s.setChannelPaused(platform, true)
		_ = s.applyChannelsNow()
		s.setChannelPaused(platform, false)
		return s.applyChannelsNow()
	}), platform)
}

// saveChannel stores a changed channel and applies it.
func (s *Shell) saveChannel(platform string, change func(x *Settings)) error {
	if s.settings != nil {
		s.settings.update(change)
	}
	s.setChannelPaused(platform, false)
	err := channelError(s.applyChannels(), platform)
	s.refreshChannelStatusSoon()
	s.invalidate()
	return err
}

// closeChannels ends every channel for good. Quitting waits only briefly:
// messages not dealt with stay unconfirmed and come again.
func (s *Shell) closeChannels() {
	ext := chanHub(s)
	ext.mu.Lock()
	hub, legacy, was := ext.hub, ext.legacy, ext.closed
	ext.closed, ext.hub, ext.legacy = true, nil, nil
	ext.mu.Unlock()
	if was {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if legacy != nil {
			_ = legacy.Close()
		}
		if hub != nil {
			_ = hub.Close()
		}
	}()
	select {
	case <-done:
	case <-time.After(channelStopWait):
	}
	s.feishuMu.Lock()
	s.feishuBridge = nil
	s.feishuMu.Unlock()
}

// channelError picks platform's part out of what Apply returned, so saving
// one channel does not report another one's trouble.
func channelError(err error, platform string) error {
	if err == nil {
		return nil
	}
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range j.Unwrap() {
			if e = channelError(e, platform); e != nil {
				return e
			}
		}
		return nil
	}
	if strings.HasPrefix(err.Error(), platform+": ") {
		return errors.Unwrap(err)
	}
	return nil
}

// channelStatus is a platform's state; ok is false while it is off.
func (s *Shell) channelStatus(platform string) (imbridge.ChannelStatus, bool) {
	if hub := s.runningHub(); hub != nil {
		for _, st := range hub.Status() {
			if st.Platform == platform {
				return st, true
			}
		}
	}
	if platform == imbridge.PlatformFeishu {
		if b := s.feishuBridgeStatus(); b.Running {
			return imbridge.ChannelStatus{Platform: platform, Running: true, Connected: true, LastError: b.LastError}, true
		}
	}
	return imbridge.ChannelStatus{}, false
}

// refreshChannelStatusSoon redraws after a change, when connecting has had
// time to work out or fail.
func (s *Shell) refreshChannelStatusSoon() {
	if s.panel == nil {
		return
	}
	for _, d := range []time.Duration{1500 * time.Millisecond, 6 * time.Second} {
		time.AfterFunc(d, func() { s.onMain(func() {}) })
	}
}

// ==================== WHERE A CONVERSATION LIVES ====================

// channelThread is the topic that has a binding of its own. Every new email
// starts a thread, so there the sender counts.
func channelThread(platform, threadID string) string {
	if platform == imbridge.PlatformEmail {
		return ""
	}
	return strings.TrimSpace(threadID)
}

// channelKey names a conversation in ClaudeProjectConfig.BoundChannels:
// "<platform>:<chat>", with "#<thread>" for a topic.
func channelKey(platform, chatID, threadID string) string {
	k := platform + ":" + strings.TrimSpace(chatID)
	if t := channelThread(platform, threadID); t != "" {
		k += "#" + t
	}
	return k
}

func splitChannelKey(key string) (platform, chatID, threadID string) {
	platform, rest, _ := strings.Cut(key, ":")
	if platform == imbridge.PlatformEmail {
		return platform, rest, ""
	}
	chatID, threadID, _ = strings.Cut(rest, "#")
	return platform, chatID, threadID
}

// rememberChannelEnv keeps how to answer a conversation outside a turn.
func (s *Shell) rememberChannelEnv(env imbridge.InboundEnvelope) {
	env.Attachments, env.Text, env.QuoteText = nil, "", ""
	ext := chanHub(s)
	ext.mu.Lock()
	defer ext.mu.Unlock()
	keys := []string{channelKey(env.Platform, env.ChatID, env.ThreadID)}
	if env.MessageID != "" {
		keys = append(keys, env.Platform+":"+env.MessageID)
	}
	for _, k := range keys {
		if i := slices.Index(ext.envKeys, k); i >= 0 {
			ext.envKeys = slices.Delete(ext.envKeys, i, i+1)
		}
		ext.envKeys = append(ext.envKeys, k)
		ext.envs[k] = env
	}
	for len(ext.envKeys) > channelEnvsKept {
		delete(ext.envs, ext.envKeys[0])
		ext.envKeys = ext.envKeys[1:]
	}
}

// ==================== INBOUND: ONE HANDLER FOR ALL PLATFORMS ====================

// channelTurn is the part of imbridge.Turn a handler uses.
type channelTurn interface {
	Touch()
	ToolStarted() func()
	Stream(text string)
	Reply(text string) imbridge.SendResult
	Approve(ctx context.Context, p imbridge.ApprovalPrompt) (imbridge.ApprovalDecision, error)
}

// handleChannelMessage answers one admitted message: a slash command, a
// message for the bound project's coordinator, or an item for the inbox.
func (s *Shell) handleChannelMessage(ctx context.Context, env imbridge.InboundEnvelope, turn channelTurn) (string, error) {
	ctx = env.Context(ctx)
	said := env.Text
	for _, a := range env.Attachments {
		said += "\n" + a.Transcript
	}
	if err := imbridge.ValidateRemoteScheduleCommand(env.Platform, said); err != nil {
		return "", err
	}
	s.rememberChannelEnv(env)

	r := s.planChannelMessage(ctx, env.Platform, env.ChatID, env.ThreadID, channelCommandText(env))
	switch {
	case r.project == "" && r.handled:
		return r.reply, nil
	case r.project == "":
		return s.channelToInbox(env)
	}
	if r.reply != "" {
		turn.Reply(r.reply)
	}
	prompt := r.prompt
	if !r.command {
		prompt = channelPrompt(env)
	}
	return s.runCoordinatorTurn(ctx, env, turn, r.project, prompt)
}

// channelCommandText is what may hold a command. A first email carries its
// subject in front.
func channelCommandText(env imbridge.InboundEnvelope) string {
	text := strings.TrimSpace(env.Text)
	if env.Platform == imbridge.PlatformEmail && strings.HasPrefix(text, "Subject: ") {
		if _, body, ok := strings.Cut(text, "\n\n"); ok && strings.HasPrefix(strings.TrimSpace(body), "/") {
			return strings.TrimSpace(body)
		}
	}
	return text
}

// channelPrompt is a message in words, with what it quotes and carries.
func channelPrompt(env imbridge.InboundEnvelope) string {
	var parts []string
	if q := strings.TrimSpace(env.QuoteText); q != "" {
		parts = append(parts, "[引用的消息]\n> "+strings.ReplaceAll(q, "\n", "\n> "))
	}
	text := strings.TrimSpace(env.Text)
	if name := oneLine(env.SenderName, 40); env.IsGroup && name != "" {
		text = strings.TrimSpace(name + ": " + text)
	}
	if text != "" {
		parts = append(parts, text)
	}
	for _, a := range env.Attachments {
		if t := strings.TrimSpace(a.Transcript); t != "" {
			parts = append(parts, "[语音转写] "+t)
			continue
		}
		note := fmt.Sprintf("[附件 %s: %s（只有名称，内容没有传入）]", a.Kind, cmp.Or(oneLine(a.Name, 120), "未命名"))
		parts = append(parts, note)
	}
	return strings.Join(parts, "\n\n")
}

// channelToInbox files a message of an unbound conversation. The first one
// gets a hint how to talk to a project instead.
func (s *Shell) channelToInbox(env imbridge.InboundEnvelope) (string, error) {
	if s.data == nil || s.data.Inbox == nil {
		return "", errors.New(s.tr("桌面端收件箱不可用", "the desktop inbox is unavailable"))
	}
	text := channelPrompt(env)
	if text == "" {
		return "", nil
	}
	item := s.buildIMInboxItem(env.Platform, env.MessageID, env.ChatID, cmp.Or(oneLine(env.SenderName, 80), env.SenderID), text)
	item.FromAgentID = env.SenderID
	if env.MessageID == "" {
		item.ExternalID = "" // nothing to tell repeats by
	}
	if _, err := s.data.Inbox.Add(item); err != nil {
		return "", err
	}
	s.onMain(func() {
		s.consoleToast(fmt.Sprintf(s.tr("收到%s消息，已加入「需要我」与收件箱", "%s message routed to My Attention & Inbox"), s.channelName(env.Platform)))
	})
	if env.Platform == imbridge.PlatformEmail {
		return "", nil
	}
	ext := chanHub(s)
	key := channelKey(env.Platform, env.ChatID, env.ThreadID)
	ext.mu.Lock()
	told := ext.hinted[key]
	ext.hinted[key] = true
	ext.mu.Unlock()
	if told {
		return "", nil
	}
	return "📥 已收进桌面端收件箱。\n发送 /projects 查看项目，/use <项目名> 可让该项目主控直接在这里回复。", nil
}

func (s *Shell) channelName(platform string) string {
	switch platform {
	case imbridge.PlatformTelegram:
		return "Telegram"
	case imbridge.PlatformFeishu:
		return s.tr("飞书", "Feishu")
	case imbridge.PlatformWeChat:
		return s.tr("微信", "WeChat")
	case imbridge.PlatformDingTalk:
		return s.tr("钉钉", "DingTalk")
	case imbridge.PlatformDiscord:
		return "Discord"
	case imbridge.PlatformEmail:
		return s.tr("邮件", "Email")
	}
	return platform
}

// uiDo runs fn on the main thread and waits for it, or for ctx. fn may still
// run later when ctx ended first, so it must not touch what the caller reads
// after an error.
func (s *Shell) uiDo(ctx context.Context, fn func()) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.panel == nil {
		s.runOnUI(fn)
		return nil
	}
	done := make(chan struct{})
	s.panel.Update(func() {
		if gid := currentGoroutineID(); gid != 0 {
			s.uiGID.Store(gid) // runOnUI inside fn runs in place
		}
		defer close(done)
		fn()
	})
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// coordinatorView is how far a coordinator's turn has come.
type coordinatorView struct {
	running  bool
	tool     bool   // one runs, or a person is asked
	text     string // the reply so far
	errText  string
	progress int // grows with everything that happens
	confirms []*confirmCard
}

// viewCoordinator looks at what followed the last user message after marker.
// Main thread only.
func (s *Shell) viewCoordinator(sessID string, marker int) *coordinatorView {
	v := &coordinatorView{running: s.isSessionRunningLocked(sessID)}
	msgs := s.sessionMsgsLocked(sessID)
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil {
			continue
		}
		if m.id <= marker || m.role == roleUser {
			break
		}
		v.progress += 1 + len(m.text) + len(m.steps)
		if m.confirm != nil && m.confirm.state == confirmPending {
			v.confirms = append(v.confirms, m.confirm)
			v.tool = true
		}
		for _, st := range m.steps {
			v.progress += len(st.text)
			if st.done {
				v.progress++
			} else if st.kind != "think" {
				v.tool = true
			}
		}
		switch {
		case m.role == roleAgent && v.text == "":
			v.text = strings.TrimSpace(m.text)
		case m.role == roleNotice && m.isErr && v.errText == "":
			v.errText = strings.TrimSpace(m.text)
		}
	}
	return v
}

// runCoordinatorTurn hands prompt to a project's coordinator, streams what it
// writes into turn and returns the reply. ctx ending leaves the coordinator
// at work; its reply is then pushed like any other.
func (s *Shell) runCoordinatorTurn(ctx context.Context, env imbridge.InboundEnvelope, turn channelTurn, projectID, prompt string) (string, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	ext := chanHub(s)
	ext.mu.Lock()
	ext.waiting[projectID]++
	ext.mu.Unlock()
	defer func() {
		ext.mu.Lock()
		if ext.waiting[projectID]--; ext.waiting[projectID] <= 0 {
			delete(ext.waiting, projectID)
		}
		ext.mu.Unlock()
	}()

	type start struct {
		sessID string
		marker int
		queued bool
	}
	at := &start{}
	if err := s.uiDo(ctx, func() {
		if c := s.EnsureProjectCoordinatorSession(projectID); c != nil {
			at.sessID, at.marker, at.queued = c.ID, s.nextMsgID(), s.isSessionRunningLocked(c.ID)
		}
	}); err != nil {
		return "", err
	}
	if at.sessID == "" {
		return "", errors.New("项目主控未就绪")
	}
	if err := s.SendToProjectCoordinator(projectID, prompt, false); err != nil {
		return "", fmt.Errorf("发送到项目主控失败：%w", err)
	}

	asked := map[*confirmCard]context.CancelFunc{}
	var toolDone func()
	defer func() {
		if toolDone != nil {
			toolDone()
		}
	}()
	progress, shown := -1, ""
	tick := time.NewTicker(channelPollEvery)
	defer tick.Stop()
	for {
		var v *coordinatorView
		if err := s.uiDo(ctx, func() { v = s.viewCoordinator(at.sessID, at.marker) }); err != nil {
			return "", err
		}
		if !v.running {
			if v.text == "" && v.errText != "" {
				return "", errors.New(v.errText)
			}
			return v.text, nil // empty, or NO_REPLY, sends nothing
		}
		if v.progress != progress {
			progress = v.progress
			turn.Touch()
		}
		if v.tool && toolDone == nil {
			toolDone = turn.ToolStarted()
		} else if !v.tool && toolDone != nil {
			toolDone()
			toolDone = nil
		}
		// While an earlier turn finishes, the text is still that one's.
		if !at.queued && v.text != "" && v.text != shown {
			shown = v.text
			turn.Stream(shown)
		}
		for cc, stop := range asked {
			if !slices.Contains(v.confirms, cc) {
				stop() // answered on the desktop, or out of time
				delete(asked, cc)
			}
		}
		for _, cc := range v.confirms {
			if asked[cc] == nil {
				actx, stop := context.WithCancel(ctx)
				asked[cc] = stop
				go s.relayConfirm(actx, env, turn, cc)
			}
		}
		select {
		case <-ctx.Done():
			return "", context.Cause(ctx)
		case <-tick.C:
		}
	}
}

// ==================== APPROVALS FROM THE PHONE ====================

// remoteApprovalPrompt turns a desktop confirm card into a question for the
// phone. ok is false for what only the desktop may allow: anything but a tool
// permission check, tools that reach the user's screen, terminal or
// schedules, and commands too long to be read in full.
func remoteApprovalPrompt(cc *confirmCard, now time.Time) (p imbridge.ApprovalPrompt, ok bool) {
	title := strings.TrimSpace(cc.req.Title)
	tool, isCheck := strings.CutPrefix(title, "权限确认 · ")
	if !isCheck {
		tool, isCheck = strings.CutPrefix(title, "Permission Check · ")
	}
	if !isCheck {
		return p, false
	}
	name := normalizedToolName(strings.Fields(tool + " ?")[0])
	for _, local := range []string{"terminal", "desktop", "browser", "schedule", "script"} {
		if strings.Contains(strings.ToLower(name), local) {
			return p, false
		}
	}
	var detail []string
	for _, d := range append(slices.Clone(cc.req.Items), cc.req.Detail) {
		if d = strings.TrimSpace(d); d != "" && !slices.Contains(detail, d) {
			detail = append(detail, d)
		}
	}
	body := strings.Join(detail, "\n")
	low := strings.ToLower(body)
	if strings.Contains(low, "check_script") || imbridge.ValidateRemoteScheduleCommand("im", title+"\n"+body) != nil ||
		len([]rune(body)) > channelApprovalText {
		return p, false
	}
	return imbridge.ApprovalPrompt{Title: title, Detail: body, ExpiresAt: now.Add(channelConfirmTTL)}, true
}

// relayConfirm asks a paired owner on the phone about a confirm card of their
// turn. Everybody else is told that the desktop has to answer.
func (s *Shell) relayConfirm(ctx context.Context, env imbridge.InboundEnvelope, turn channelTurn, cc *confirmCard) {
	prompt, ok := remoteApprovalPrompt(cc, time.Now())
	if ok {
		hub := s.runningHub()
		ok = hub != nil && hub.State(env.Platform, env.AccountID).IsOwner(env.SenderID)
	}
	if ok {
		d, err := turn.Approve(ctx, prompt)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			if d == imbridge.ApprovalApproved || d == imbridge.ApprovalDenied {
				_ = s.uiDo(ctx, func() { s.answerConfirm(cc, d == imbridge.ApprovalApproved) })
			}
			return
		}
	}
	turn.Reply("🔐 有一项操作需要在桌面端确认：" + oneLine(cc.req.Title, 120))
}

// ==================== OUTBOUND ====================

// channelTarget is the envelope that reaches the conversation of a binding
// key now. known is false when nobody wrote from there since the launch.
func (s *Shell) channelTarget(key string) (env imbridge.InboundEnvelope, known bool) {
	ext := chanHub(s)
	ext.mu.Lock()
	env, known = ext.envs[key]
	ext.mu.Unlock()
	if !known {
		p, chat, thread := splitChannelKey(key)
		env = imbridge.InboundEnvelope{Platform: p, ChatID: chat, ThreadID: thread,
			IsGroup: p == imbridge.PlatformDingTalk && strings.HasPrefix(chat, "cid")}
	}
	return env, known
}

// postToChannel sends text to env's conversation through the hub. It never
// falls back to another place: what cannot be delivered is logged.
func (s *Shell) postToChannel(env imbridge.InboundEnvelope, text string) error {
	hub := s.runningHub()
	var ch imbridge.Channel
	if hub != nil {
		ch = hub.Channel(env.Platform)
	}
	if ch == nil {
		return fmt.Errorf("%s is not connected", env.Platform)
	}
	env.AccountID = ch.Account()
	return hub.Send(env, text).Err
}

// pushToChannel sends a notice nobody asked for just now, so it does not
// quote an old message.
func (s *Shell) pushToChannel(key, text string) {
	env, known := s.channelTarget(key)
	if known {
		if hub := s.runningHub(); hub != nil && !hub.Allowed(env) {
			return // no longer admitted
		}
		meta := map[string]string{}
		for k, v := range env.RawMeta {
			if env.Platform != imbridge.PlatformTelegram || k != "message_id" {
				meta[k] = v
			}
		}
		env.RawMeta = meta
		if env.Platform == imbridge.PlatformDiscord || env.Platform == imbridge.PlatformFeishu && env.ThreadID == "" {
			env.MessageID = ""
		}
	}
	go func() {
		if err := s.postToChannel(env, text); err != nil {
			log.Printf("[channels] push to %s: %v", env.Platform, err)
		}
	}()
}

// watchInboxReplies sends on what the user answers in the desktop inbox. The
// inbox view does so itself for Feishu. ext.mu is held.
func (s *Shell) watchInboxReplies(ext *channelHubExt) {
	if s.data == nil || s.data.Inbox == nil {
		return
	}
	for _, it := range s.data.Inbox.List("", "") {
		if it.RepliedAt != nil {
			ext.replied[it.ExternalID] = *it.RepliedAt
		}
	}
	s.data.OnChange(func(app string) {
		if app != "inbox" {
			return
		}
		var out []apps.InboxItem
		ext.mu.Lock()
		for _, it := range s.data.Inbox.List("", "") {
			p, _, _ := strings.Cut(it.ExternalID, ":")
			if it.RepliedAt == nil || p == imbridge.PlatformFeishu || !slices.Contains(channelPlatforms, p) || ext.replied[it.ExternalID].Equal(*it.RepliedAt) {
				continue
			}
			ext.replied[it.ExternalID] = *it.RepliedAt
			out = append(out, it)
		}
		ext.mu.Unlock()
		for _, it := range out {
			go s.sendInboxReply(it)
		}
	})
}

func (s *Shell) sendInboxReply(it apps.InboxItem) {
	env, known := s.channelTarget(it.ExternalID)
	if !known {
		p, _, _ := strings.Cut(it.ExternalID, ":")
		env, _ = s.channelTarget(channelKey(p, it.ThreadID, ""))
	}
	if err := s.postToChannel(env, it.ReplyBody); err != nil {
		s.onMain(func() {
			s.consoleToast(fmt.Sprintf(s.tr("%s回复发送失败：%v", "%s reply failed: %v"), s.channelName(env.Platform), err))
		})
	}
}

// projectChannelTargets lists the conversations a project's notices go to. A
// "<platform>:*" binding stands for the chats known on that platform, never
// for a group webhook, and leaves out chats bound to another project.
func (s *Shell) projectChannelTargets(projectID string, bound []string) []string {
	slug := memory.SanitizeSlug(projectID)
	var out []string
	add := func(key string) {
		if !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	for _, key := range bound {
		p, chat, _ := splitChannelKey(key)
		if chat == "" || !slices.Contains(channelPlatforms, p) {
			continue
		}
		if chat != "*" {
			add(key)
			continue
		}
		cands := s.listedChannelChats(p)
		ext := chanHub(s)
		ext.mu.Lock()
		for k, env := range ext.envs {
			if env.Platform == p && k == channelKey(p, env.ChatID, env.ThreadID) {
				cands = append(cands, k)
			}
		}
		ext.mu.Unlock()
		slices.Sort(cands)
		for _, k := range cands {
			kp, kc, kt := splitChannelKey(k)
			if kc != "" && s.boundProject(kp, kc, kt) == slug {
				add(k)
			}
		}
	}
	return out
}

// listedChannelChats are the chats the settings name outright.
func (s *Shell) listedChannelChats(platform string) []string {
	if s.settings == nil {
		return nil
	}
	st := s.settings.get()
	var ids []string
	switch platform {
	case imbridge.PlatformTelegram:
		ids = st.Telegram.AllowedChatIDs
	case imbridge.PlatformFeishu:
		ids = []string{st.Feishu.DefaultChatID}
	case imbridge.PlatformWeChat:
		ids = st.WeChat.AllowedUserIDs
	case imbridge.PlatformDingTalk:
		ids = st.DingTalk.AllowedChatIDs
	case imbridge.PlatformDiscord:
		ids = st.Discord.AllowedChannelIDs
	}
	var out []string
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			out = append(out, channelKey(platform, id, ""))
		}
	}
	return out
}

// ==================== PAIRING & BLOCKED SENDERS ====================

// openChannelPairing opens a one-time six-digit pairing on platform.
func (s *Shell) openChannelPairing(platform string) (code string, expires time.Time, err error) {
	hub := s.channelHub()
	if hub == nil {
		return "", time.Time{}, errors.New("the app is quitting")
	}
	expires = time.Now().Add(channelPairingTTL)
	code, err = hub.GeneratePairingCode(platform)
	return code, expires, err
}

// channelPairingOpen reports whether a code is still waiting for its use. A
// stranger's message gets past the hub's door only as a possible code.
func (s *Shell) channelPairingOpen(platform string) bool {
	hub := s.runningHub()
	return hub != nil && hub.Allowed(imbridge.InboundEnvelope{Platform: platform, AccountID: "\x00probe",
		ChatID: "\x00probe", SenderID: "\x00probe", Text: "000000"})
}

// channelState is the pairing state of a platform's account; nil while the
// account is unknown because the channel is off.
func (s *Shell) channelState(platform string) *imbridge.StateStore {
	hub := s.runningHub()
	if hub == nil {
		return nil
	}
	if ch := hub.Channel(platform); ch != nil {
		return hub.State(platform, ch.Account())
	}
	if platform == imbridge.PlatformWeChat {
		return hub.State(platform, imbridge.NewWeixinBridge(imbridge.WeChatConfig{}).Account())
	}
	return nil
}

// channelOwners lists the people paired on a channel.
func (s *Shell) channelOwners(platform string) []string {
	if st := s.channelState(platform); st != nil {
		return st.Owners()
	}
	return nil
}

func (s *Shell) removeChannelOwner(platform, id string) error {
	if st := s.channelState(platform); st != nil {
		return st.RemoveOwner(id)
	}
	return nil
}

// blockedChannelSenders lists who was turned away on platform and would be
// again.
func (s *Shell) blockedChannelSenders(platform string) []imbridge.BlockedSender {
	hub := s.runningHub()
	if hub == nil {
		return nil
	}
	var out []imbridge.BlockedSender
	for _, b := range hub.Blocked() {
		if b.Platform == platform && !hub.Allowed(imbridge.InboundEnvelope{Platform: b.Platform, AccountID: b.Account,
			ChatID: b.ChatID, SenderID: b.SenderID, IsGroup: b.IsGroup}) {
			out = append(out, b)
		}
	}
	return out
}

// channelAllowLists points at a platform's allowlists in x; chats is nil
// where only people are listed. scoped says that groups are limited already.
func channelAllowLists(x *Settings, platform string) (users, chats *[]string, scoped bool) {
	switch platform {
	case imbridge.PlatformTelegram:
		return &x.Telegram.AllowedUserIDs, &x.Telegram.AllowedChatIDs, len(x.Telegram.AllowedChatIDs) > 0
	case imbridge.PlatformFeishu:
		return &x.Feishu.AllowedOpenIDs, nil, false
	case imbridge.PlatformWeChat:
		return &x.WeChat.AllowedUserIDs, nil, false
	case imbridge.PlatformDingTalk:
		return &x.DingTalk.AllowedUserIDs, &x.DingTalk.AllowedChatIDs, len(x.DingTalk.AllowedChatIDs) > 0
	case imbridge.PlatformDiscord:
		return &x.Discord.AllowedUserIDs, &x.Discord.AllowedChannelIDs, len(x.Discord.AllowedChannelIDs)+len(x.Discord.AllowedGuildIDs) > 0
	case imbridge.PlatformEmail:
		return &x.EmailChannel.AllowedSenders, nil, false
	}
	return nil, nil, false
}

// allowPlan is the smallest change to the allowlists that admits b. Where
// only chats are listed, everybody in them may write; listing a person there
// would shut the others out, so the chat is listed instead.
func allowPlan(st Settings, b imbridge.BlockedSender) (user, chat string) {
	users, chats, scoped := channelAllowLists(&st, b.Platform)
	if users == nil {
		return "", ""
	}
	if chats == nil || !scoped {
		return b.SenderID, ""
	}
	if !b.IsGroup {
		if len(*users) == 0 && b.ChatID != "" {
			return "", b.ChatID
		}
		return b.SenderID, ""
	}
	if !slices.Contains(*chats, b.ChatID) {
		chat = b.ChatID
	}
	if len(*users) > 0 && !slices.Contains(*users, b.SenderID) {
		user = b.SenderID
	}
	return user, chat
}

func withID(list []string, id string) []string {
	id = strings.TrimSpace(id)
	if id == "" || slices.Contains(list, id) {
		return list
	}
	return append(slices.Clone(list), id)
}

// allowBlockedSender admits b from now on.
func (s *Shell) allowBlockedSender(b imbridge.BlockedSender) error {
	if s.settings == nil {
		return nil
	}
	user, chat := allowPlan(s.settings.get(), b)
	s.addAllowDraft(b.Platform, user, chat)
	return s.saveChannel(b.Platform, func(x *Settings) {
		users, chats, _ := channelAllowLists(x, b.Platform)
		if users != nil {
			*users = withID(*users, user)
		}
		if chats != nil {
			*chats = withID(*chats, chat)
		}
	})
}

package imbridge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// ChannelsConfig is the settings of every channel. A channel runs when its
// Enabled is set.
type ChannelsConfig struct {
	Telegram TelegramConfig     `json:"telegram"`
	Feishu   FeishuConfig       `json:"feishu"`
	WeChat   WeChatConfig       `json:"wechat"`
	DingTalk DingTalkConfig     `json:"dingtalk"`
	Discord  DiscordConfig      `json:"discord"`
	Email    EmailChannelConfig `json:"email"`
}

// Manager runs the channels, one per platform, on one Pipeline.
type Manager struct {
	*Pipeline

	applyMu sync.Mutex // one change at a time; starting and stopping may wait
	mu      sync.Mutex
	entries map[string]*managed
	closed  bool
}

// ChannelHub is Manager.
type ChannelHub = Manager

type managed struct {
	ch       Channel
	cfg      any
	startErr error
}

// NewChannelHub returns a hub without channels; Apply adds them.
func NewChannelHub(cfg PipelineConfig) *ChannelHub {
	return &Manager{Pipeline: NewPipeline(cfg), entries: map[string]*managed{}}
}

// plan is what a platform's settings come down to.
type plan struct {
	platform  string
	on        bool
	cfg       any
	statePath string
	access    AccessPolicy
	make      func() Channel
}

func (m *Manager) plans(c ChannelsConfig) []plan {
	if c.WeChat.CredentialsPath == "" && m.cfg.StateDir != "" {
		c.WeChat.CredentialsPath = filepath.Join(m.cfg.StateDir, "weixin_credentials.json")
	}
	senders := make([]string, len(c.Email.AllowedSenders))
	for i, s := range c.Email.AllowedSenders {
		senders[i] = strings.ToLower(strings.TrimSpace(s))
	}
	return []plan{
		{PlatformTelegram, c.Telegram.Enabled, c.Telegram, c.Telegram.StatePath,
			AccessPolicy{Users: c.Telegram.AllowedUserIDs, Chats: c.Telegram.AllowedChatIDs},
			func() Channel { return NewTelegramBridge(c.Telegram) }},
		{PlatformFeishu, c.Feishu.Enabled, c.Feishu, c.Feishu.StatePath,
			AccessPolicy{Users: c.Feishu.AllowedOpenIDs},
			func() Channel { return NewFeishuBridge(c.Feishu) }},
		{PlatformWeChat, c.WeChat.Enabled, c.WeChat, "",
			AccessPolicy{Users: c.WeChat.AllowedUserIDs},
			func() Channel { return NewWeixinBridge(c.WeChat) }},
		{PlatformDingTalk, c.DingTalk.Enabled, c.DingTalk, "",
			AccessPolicy{Users: c.DingTalk.AllowedUserIDs, Chats: c.DingTalk.AllowedChatIDs},
			func() Channel { return NewDingTalkBridge(c.DingTalk) }},
		{PlatformDiscord, c.Discord.Enabled, c.Discord, "",
			AccessPolicy{Users: c.Discord.AllowedUserIDs, Chats: c.Discord.AllowedChannelIDs, Guilds: c.Discord.AllowedGuildIDs},
			func() Channel { return NewDiscordBridge(c.Discord) }},
		{PlatformEmail, c.Email.Enabled, c.Email, c.Email.StatePath,
			AccessPolicy{Users: senders},
			func() Channel { return NewEmailBridge(c.Email) }},
	}
}

// Apply brings the running channels in line with c: new ones start, changed
// ones restart, disabled ones stop. A channel that cannot start does not keep
// the others from it; its error is in the result and in Status. A channel
// that failed to start before is tried again.
func (m *Manager) Apply(ctx context.Context, c ChannelsConfig) error {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	var errs []error
	for _, p := range m.plans(c) {
		m.mu.Lock()
		old, closed := m.entries[p.platform], m.closed
		m.mu.Unlock()
		if closed {
			return errors.New("the channel hub is closed")
		}
		if p.on && old != nil && old.startErr == nil && reflect.DeepEqual(old.cfg, p.cfg) && old.ch.ChannelStatus().Running {
			continue
		}
		if old != nil {
			m.stop(p.platform, old)
		}
		if !p.on {
			continue
		}
		ch := p.make()
		m.AddChannel(ch, p.access, p.statePath)
		// Channels outlive the call that starts them.
		err := ch.StartChannel(context.WithoutCancel(ctx), m.Pipeline)
		m.mu.Lock()
		m.entries[p.platform] = &managed{ch: ch, cfg: p.cfg, startErr: err}
		m.mu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.platform, err))
		}
	}
	return errors.Join(errs...)
}

func (m *Manager) stop(platform string, e *managed) {
	_ = e.ch.Close()
	m.RemoveChannel(e.ch)
	m.mu.Lock()
	delete(m.entries, platform)
	m.mu.Unlock()
}

// Channel returns a platform's running channel, nil when it is off. Its
// concrete type has what only that platform can do (a WeChat login, email
// drafts).
func (m *Manager) Channel(platform string) Channel {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e := m.entries[platform]; e != nil {
		return e.ch
	}
	return nil
}

// Status lists the enabled channels.
func (m *Manager) Status() []ChannelStatus {
	m.mu.Lock()
	entries := make([]*managed, 0, len(m.entries))
	for _, e := range m.entries {
		entries = append(entries, e)
	}
	m.mu.Unlock()
	out := make([]ChannelStatus, 0, len(entries))
	for _, e := range entries {
		s := e.ch.ChannelStatus()
		if e.startErr != nil {
			s.LastError = cmp.Or(s.LastError, e.startErr.Error())
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b ChannelStatus) int { return strings.Compare(a.Platform, b.Platform) })
	return out
}

// Close stops every channel, then the turns still running.
func (m *Manager) Close() error {
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	m.closed = true
	entries := m.entries
	m.entries = map[string]*managed{}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, e := range entries {
		wg.Go(func() { _ = e.ch.Close() })
	}
	wg.Wait()
	m.Pipeline.Close()
	return nil
}

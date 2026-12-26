package imbridge

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
)

// Platform names, as used in InboundEnvelope.Platform and WithRemoteOrigin.
const (
	PlatformTelegram = "telegram"
	PlatformFeishu   = "feishu"
	PlatformWeChat   = "wechat"
	PlatformDingTalk = "dingtalk"
	PlatformDiscord  = "discord"
	PlatformEmail    = "email"
)

// AttachmentKind is what an attachment is.
type AttachmentKind string

const (
	AttachmentImage   AttachmentKind = "image"
	AttachmentAudio   AttachmentKind = "audio"
	AttachmentVideo   AttachmentKind = "video"
	AttachmentFile    AttachmentKind = "file"
	AttachmentSticker AttachmentKind = "sticker"
)

// Attachment is a file that came with a message, or that is to be sent.
type Attachment struct {
	Kind       AttachmentKind `json:"kind"`
	Name       string         `json:"name,omitempty"`
	MimeType   string         `json:"mime_type,omitempty"`
	Data       []byte         `json:"-"`
	LocalPath  string         `json:"local_path,omitempty"`
	Transcript string         `json:"transcript,omitempty"`
	// Error says why the content is missing (too large, download failed).
	Error string `json:"error,omitempty"`
}

// attachmentNote names attachments in words, for a message without text.
func attachmentNote(atts []Attachment) string {
	var out []string
	for _, a := range atts {
		if a.Transcript != "" {
			out = append(out, a.Transcript)
		} else {
			out = append(out, "["+string(a.Kind)+": "+a.Name+"]")
		}
	}
	return strings.Join(out, "\n")
}

// InboundEnvelope is a message from any channel, in one shape.
type InboundEnvelope struct {
	Platform    string            `json:"platform"`
	AccountID   string            `json:"account_id"`
	ChatID      string            `json:"chat_id"`
	ThreadID    string            `json:"thread_id,omitempty"`
	MessageID   string            `json:"message_id"`
	SenderID    string            `json:"sender_id"`
	SenderName  string            `json:"sender_name,omitempty"`
	IsGroup     bool              `json:"is_group,omitempty"`
	IsMention   bool              `json:"is_mention,omitempty"`
	QuoteText   string            `json:"quote_text,omitempty"`
	Text        string            `json:"text"`
	Attachments []Attachment      `json:"attachments,omitempty"`
	RawMeta     map[string]string `json:"raw_meta,omitempty"`
	ReceivedAt  time.Time         `json:"received_at"`
}

// Context tags parent with the message's channel, so tools run on its behalf
// cannot pass the desktop-only gates.
func (e InboundEnvelope) Context(parent context.Context) context.Context {
	return WithRemoteOrigin(parent, e.Platform)
}

// LaneKey is the conversation the message belongs to. Turns of one lane run
// in order; lanes run side by side.
func (e InboundEnvelope) LaneKey() string {
	return strings.Join([]string{e.Platform, e.AccountID, e.ChatID, e.ThreadID}, "\x00")
}

// metaGuildID is the RawMeta key of a Discord server.
const metaGuildID = "guild_id"

// Delivery hands one message from a channel to the pipeline.
type Delivery struct {
	Envelope InboundEnvelope
	// IDs are the message ids to deduplicate on (nil: Envelope.MessageID).
	// A message merged from several carries them all.
	IDs []string
	// Resolve, when set, fetches what the message refers to (files, the quoted
	// message). It runs only after the sender was admitted.
	Resolve func(ctx context.Context, env *InboundEnvelope)
	// Done, when set, is called once. handled is false when the message was
	// not dealt with and must come again (the app is stopping).
	Done func(handled bool)
}

// Sink is where channels put what they receive; Pipeline is the one used in
// production.
type Sink interface {
	// Deliver takes a message. It does not wait for the turn.
	Deliver(d Delivery)
	// Approve takes a pressed approval button, and says how it went in a few
	// words for the platform's toast.
	Approve(cb ApprovalCallback) (string, error)
	// State is the channel's store.
	State(platform, account string) *StateStore
	// Allowed reports whether a sender could be admitted; channels ask before
	// spending requests on a message.
	Allowed(env InboundEnvelope) bool
}

// Channel is one connected account of one platform.
type Channel interface {
	Platform() string
	// Account identifies the account without being a secret.
	Account() string
	// StartChannel connects and delivers to sink until ctx ends or Close.
	StartChannel(ctx context.Context, sink Sink) error
	Close() error
	// SendReply answers env, in its chat and thread.
	SendReply(ctx context.Context, env InboundEnvelope, text string) SendResult
	// ChannelStatus reports whether it is connected.
	ChannelStatus() ChannelStatus
}

// ChannelStatus is a channel's state for the UI.
type ChannelStatus struct {
	Platform  string `json:"platform"`
	Account   string `json:"account"`
	Running   bool   `json:"running"`
	Connected bool   `json:"connected"`
	LastError string `json:"last_error,omitempty"`
}

// DraftChannel is a channel that can show a reply while it is written.
type DraftChannel interface {
	// OpenDraft returns nil when drafts are off for this account.
	OpenDraft(env InboundEnvelope) *Draft
}

// ApprovalChannel is a channel with approval buttons. Others get a text
// prompt answered with "/approve <id>" or "/deny <id>".
type ApprovalChannel interface {
	SendApproval(ctx context.Context, env InboundEnvelope, p ApprovalPrompt) SendResult
	// SettleApproval replaces the buttons with the decision.
	SettleApproval(ctx context.Context, env InboundEnvelope, messageID string, p ApprovalPrompt, d ApprovalDecision)
}

// WorkingChannel is a channel that can show the bot is busy (typing, a
// reaction). The returned func ends it.
type WorkingChannel interface {
	BeginWorking(ctx context.Context, env InboundEnvelope) (end func())
}

// noRemoteApproval is a channel whose sender identity is too weak to approve
// a tool call with.
type noRemoteApproval interface{ noRemoteApproval() }

// ApprovalPrompt asks a remote user to allow an action.
type ApprovalPrompt struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Detail    string    `json:"detail,omitempty"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// ApprovalDecision is the answer to an ApprovalPrompt.
type ApprovalDecision string

const (
	ApprovalApproved ApprovalDecision = "approve"
	ApprovalDenied   ApprovalDecision = "deny"
	ApprovalExpired  ApprovalDecision = "expired"
)

// ApprovalCallback is a pressed approval button.
type ApprovalCallback struct {
	Platform  string           `json:"platform"`
	AccountID string           `json:"account_id"`
	ChatID    string           `json:"chat_id"`
	MessageID string           `json:"message_id,omitempty"`
	SenderID  string           `json:"sender_id"`
	PromptID  string           `json:"prompt_id"`
	Decision  ApprovalDecision `json:"decision"`
}

// Errors of the approval flow.
var (
	ErrApprovalUnknown     = errors.New("this approval request is no longer open")
	ErrApprovalForbidden   = errors.New("you cannot answer this approval request")
	ErrApprovalUnsupported = errors.New("this channel cannot approve actions; approve on the desktop")
)

// AccessPolicy lists who may use a channel. Paired owners are always
// admitted; with nothing listed and nobody paired, everyone is refused.
//
// In a direct chat the sender must be in Users, or the chat in Chats. In a
// group, Chats and Guilds (when set) limit where the bot answers and Users
// (when set) whom; a group in no list answers only listed Users and owners.
type AccessPolicy struct {
	Users  []string
	Chats  []string
	Guilds []string
}

func (a AccessPolicy) allows(env InboundEnvelope, owner bool) bool {
	if owner {
		return true
	}
	user := env.SenderID != "" && slices.Contains(a.Users, env.SenderID)
	chat := env.ChatID != "" && slices.Contains(a.Chats, env.ChatID)
	if !env.IsGroup {
		return user || chat
	}
	if g := env.RawMeta[metaGuildID]; g != "" && slices.Contains(a.Guilds, g) {
		chat = true
	}
	if len(a.Chats)+len(a.Guilds) == 0 {
		return user
	}
	return chat && (user || len(a.Users) == 0)
}

func cleanIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// BlockedSender is somebody the access check turned away, so the UI can
// offer to allow them.
type BlockedSender struct {
	Platform string    `json:"platform"`
	Account  string    `json:"account"`
	ChatID   string    `json:"chat_id"`
	SenderID string    `json:"sender_id"`
	Name     string    `json:"name,omitempty"`
	IsGroup  bool      `json:"is_group,omitempty"`
	At       time.Time `json:"at"`
}

const blockedKeep = 20

// Handler answers one message. The returned text is the reply ("" or a
// silence marker sends nothing). ctx carries the remote origin, and ends when
// the turn is stopped.
type Handler func(ctx context.Context, env InboundEnvelope, turn *Turn) (string, error)

// PipelineConfig sets up a Pipeline. Zero durations take the defaults.
type PipelineConfig struct {
	Handler Handler
	// StateDir holds one state file per channel ("": memory only).
	StateDir string
	Logf     func(format string, args ...any)

	IdleTimeout time.Duration // a turn without activity (5m)
	ToolTimeout time.Duration // the same while a tool runs (15m)
	StopGrace   time.Duration // for a stopped handler to return (5s)
	PairingTTL  time.Duration // life of a pairing code (10m)
	LaneBacklog int           // messages waiting in one conversation (50)
	Now         func() time.Time
}

// Pipeline is the one way from a channel to the agent: access, deduplication,
// an ordered lane per conversation, the remote guard, the watchdog, and an
// ordered outbox on the way back.
type Pipeline struct {
	cfg    PipelineConfig
	ctx    context.Context
	cancel context.CancelFunc
	lanes  *laneSet
	outbox *laneSet

	mu        sync.Mutex
	policies  map[string]AccessPolicy // by platform+account
	states    map[string]*StateStore  // by file, or by platform+account in memory
	statePath map[string]string
	inflight  map[string]*[]func(bool) // by message id: who else waits for its end
	channels  map[string]Channel
	pairing   map[string]*pairing // by platform
	approvals map[string]*approval
	blocked   []BlockedSender
	stateErr  error
}

type pairing struct {
	code     string
	expires  time.Time
	failures int
}

type approval struct {
	env    InboundEnvelope
	prompt ApprovalPrompt
	answer chan ApprovalDecision
}

const (
	maxPairingFailures = 5
	maxTextLen         = 200_000
)

// NewPipeline returns a running pipeline without channels.
func NewPipeline(cfg PipelineConfig) *Pipeline {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&cfg.IdleTimeout, 5*time.Minute)
	def(&cfg.ToolTimeout, 15*time.Minute)
	def(&cfg.StopGrace, 5*time.Second)
	def(&cfg.PairingTTL, 10*time.Minute)
	if cfg.LaneBacklog <= 0 {
		cfg.LaneBacklog = 50
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Pipeline{
		cfg: cfg, ctx: ctx, cancel: cancel,
		lanes: newLaneSet(), outbox: newLaneSet(),
		policies: map[string]AccessPolicy{}, states: map[string]*StateStore{},
		statePath: map[string]string{}, inflight: map[string]*[]func(bool){},
		channels: map[string]Channel{}, pairing: map[string]*pairing{},
		approvals: map[string]*approval{},
	}
}

func accountKey(platform, account string) string { return platform + "\x00" + account }

// AddChannel registers a channel, who may use it, and optionally its own
// state file ("": one under StateDir).
func (p *Pipeline) AddChannel(ch Channel, access AccessPolicy, statePath string) {
	access.Users, access.Chats, access.Guilds = cleanIDs(access.Users), cleanIDs(access.Chats), cleanIDs(access.Guilds)
	k := accountKey(ch.Platform(), ch.Account())
	p.mu.Lock()
	defer p.mu.Unlock()
	p.channels[k] = ch
	p.policies[k] = access
	p.statePath[k] = strings.TrimSpace(statePath)
}

// RemoveChannel takes a channel out; its senders are refused from then on.
func (p *Pipeline) RemoveChannel(ch Channel) {
	k := accountKey(ch.Platform(), ch.Account())
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.channels[k] == ch {
		delete(p.channels, k)
		delete(p.policies, k)
	}
}

// Close stops every turn. Messages not dealt with stay uncommitted.
func (p *Pipeline) Close() {
	p.cancel()
	p.lanes.close()
	// What just finished still notes its message as handled. Longer than
	// this only a send that hangs takes, and it is not worth waiting for.
	limit := time.Now().Add(p.cfg.StopGrace + 2*time.Second)
	p.lanes.wait(time.Until(limit))
	p.outbox.close()
	p.outbox.wait(time.Until(limit))
}

// State returns the channel's store, opening it on first use.
func (p *Pipeline) State(platform, account string) *StateStore {
	k := accountKey(platform, account)
	p.mu.Lock()
	defer p.mu.Unlock()
	path := p.statePath[k]
	if path == "" {
		path = stateFileFor(p.cfg.StateDir, platform, account)
	}
	// One store per file for good: a turn of a channel that was restarted
	// still writes to the store its successor reads.
	if path != "" {
		k = path
	}
	if s := p.states[k]; s != nil {
		return s
	}
	s, err := OpenStateStore(path)
	if err != nil {
		// Without its state the channel still works, for listed senders only.
		p.stateErr = err
		p.cfg.Logf("[imbridge] %s state: %v", platform, err)
		s, _ = OpenStateStore("")
	}
	p.states[k] = s
	return s
}

// Allowed reports whether env's sender passes the access check. A message
// that could be a pairing code passes too while one is open.
func (p *Pipeline) Allowed(env InboundEnvelope) bool {
	return p.admitted(env) || p.pairingCandidate(env)
}

func (p *Pipeline) admitted(env InboundEnvelope) bool {
	p.mu.Lock()
	policy, known := p.policies[accountKey(env.Platform, env.AccountID)]
	p.mu.Unlock()
	if !known {
		return false
	}
	return policy.allows(env, p.State(env.Platform, env.AccountID).IsOwner(env.SenderID))
}

// ---------- Owner pairing ----------

var pairingTextRE = regexp.MustCompile(`^(?:/(?:pair|start)\s+)?(\d{6})$`)

// GeneratePairingCode opens a one-time pairing for platform and returns its
// six-digit code. The first person to send it in a direct chat becomes an
// owner. It ends on use, after PairingTTL, or after five wrong codes; a new
// code replaces the old one.
func (p *Pipeline) GeneratePairingCode(platform string) (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	code := fmt.Sprintf("%06d", n.Int64())
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pairing[platform] = &pairing{code: code, expires: p.cfg.Now().Add(p.cfg.PairingTTL)}
	return code, nil
}

// CancelPairing closes an open pairing.
func (p *Pipeline) CancelPairing(platform string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.pairing, platform)
}

func (p *Pipeline) openPairingLocked(platform string) *pairing {
	pr := p.pairing[platform]
	if pr != nil && p.cfg.Now().After(pr.expires) {
		delete(p.pairing, platform)
		return nil
	}
	return pr
}

func (p *Pipeline) pairingCandidate(env InboundEnvelope) bool {
	if env.IsGroup || env.SenderID == "" || !pairingTextRE.MatchString(strings.TrimSpace(env.Text)) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.openPairingLocked(env.Platform) != nil
}

// TryPairSender pairs env's sender when its text is the open pairing code,
// and saves them as an owner. It reports whether they were paired.
func (p *Pipeline) TryPairSender(env InboundEnvelope) (bool, error) {
	m := pairingTextRE.FindStringSubmatch(strings.TrimSpace(env.Text))
	if m == nil || env.IsGroup || env.SenderID == "" {
		return false, nil
	}
	p.mu.Lock()
	pr := p.openPairingLocked(env.Platform)
	if pr == nil {
		p.mu.Unlock()
		return false, nil
	}
	if subtle.ConstantTimeCompare([]byte(m[1]), []byte(pr.code)) != 1 {
		if pr.failures++; pr.failures >= maxPairingFailures {
			delete(p.pairing, env.Platform)
		}
		p.mu.Unlock()
		return false, nil
	}
	delete(p.pairing, env.Platform) // one use, whatever happens next
	p.mu.Unlock()
	if err := p.State(env.Platform, env.AccountID).AddOwner(env.SenderID); err != nil {
		return false, fmt.Errorf("save paired owner: %w", err)
	}
	return true, nil
}

// Blocked lists recent senders the access check turned away, newest first.
func (p *Pipeline) Blocked() []BlockedSender {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.blocked)
}

func (p *Pipeline) noteBlocked(env InboundEnvelope) {
	b := BlockedSender{Platform: env.Platform, Account: env.AccountID, ChatID: env.ChatID, SenderID: env.SenderID,
		Name: cutRunes(env.SenderName, 80), IsGroup: env.IsGroup, At: p.cfg.Now()}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.blocked = slices.DeleteFunc(p.blocked, func(x BlockedSender) bool {
		return x.Platform == b.Platform && x.Account == b.Account && x.ChatID == b.ChatID && x.SenderID == b.SenderID
	})
	p.blocked = slices.Insert(p.blocked, 0, b)
	p.blocked = p.blocked[:min(len(p.blocked), blockedKeep)]
}

// ---------- Inbound ----------

var approvalTextRE = regexp.MustCompile(`(?i)^/(approve|deny)\s+([0-9a-f]{8,32})$`)

// Deliver implements Sink.
func (p *Pipeline) Deliver(d Delivery) {
	done := d.Done
	if done == nil {
		done = func(bool) {}
	}
	env := d.Envelope
	if p.ctx.Err() != nil {
		done(false)
		return
	}
	if env.ReceivedAt.IsZero() {
		env.ReceivedAt = p.cfg.Now()
	}
	// 1. Access, before anything else is spent on the message.
	if !p.admitted(env) {
		if p.pairingCandidate(env) {
			ok, err := p.TryPairSender(env)
			switch {
			case err != nil:
				p.cfg.Logf("[imbridge] %s pairing: %v", env.Platform, err)
				p.notify(env, "⚠️ Pairing failed on the desktop. (配对失败)")
			case ok:
				p.notify(env, "✅ Paired. You can talk to Agent Lite here now. (配对成功)")
			}
		} else {
			p.noteBlocked(env)
		}
		done(true) // strangers get no answer, and no second look
		return
	}
	if env.IsGroup && !env.IsMention {
		done(true)
		return
	}
	// 2. Deduplicate against handled and running messages.
	ids := d.IDs
	if len(ids) == 0 && env.MessageID != "" {
		ids = []string{env.MessageID}
	}
	st := p.State(env.Platform, env.AccountID)
	if !p.claim(env, st, ids, done) {
		return
	}
	// 3. An approval typed as text must not wait behind the turn that asked.
	if m := approvalTextRE.FindStringSubmatch(strings.TrimSpace(env.Text)); m != nil {
		msg, err := p.Approve(ApprovalCallback{Platform: env.Platform, AccountID: env.AccountID, ChatID: env.ChatID,
			SenderID: env.SenderID, PromptID: strings.ToLower(m[2]), Decision: ApprovalDecision(strings.ToLower(m[1]))})
		if err != nil {
			msg = "⚠️ " + err.Error()
		}
		p.notify(env, msg)
		p.settle(env, st, ids, true, done)
		return
	}
	// 4. The conversation's lane.
	ok := p.lanes.submit(env.LaneKey(), p.cfg.LaneBacklog, func() {
		p.settle(env, st, ids, p.runTurn(env, d.Resolve), done)
	})
	if !ok {
		stopping := p.ctx.Err() != nil
		if !stopping {
			p.notify(env, "⚠️ Too many messages are waiting; this one was skipped. (排队消息过多，已跳过)")
		}
		p.settle(env, st, ids, !stopping, done)
	}
}

func inflightKey(env InboundEnvelope, id string) string {
	return accountKey(env.Platform, env.AccountID) + "\x00" + id
}

// claim takes ids for a turn. It reports false when all of them were handled
// before, or are being handled now; then done is called once that is over.
func (p *Pipeline) claim(env InboundEnvelope, st *StateStore, ids []string, done func(bool)) bool {
	if len(ids) == 0 {
		return true
	}
	p.mu.Lock()
	fresh := false
	var running *[]func(bool)
	for _, id := range ids {
		if w := p.inflight[inflightKey(env, id)]; w != nil {
			running = w
		} else if !st.Seen(id) {
			fresh = true
		}
	}
	if fresh {
		waiters := new([]func(bool))
		for _, id := range ids {
			if k := inflightKey(env, id); p.inflight[k] == nil {
				p.inflight[k] = waiters
			}
		}
	} else if running != nil {
		*running = append(*running, done)
	}
	p.mu.Unlock()
	if !fresh && running == nil {
		done(true)
	}
	return fresh
}

// settle ends a message: remembered as seen only when it was handled.
func (p *Pipeline) settle(env InboundEnvelope, st *StateStore, ids []string, handled bool, done func(bool)) {
	if handled {
		if err := st.MarkSeen(ids...); err != nil {
			p.cfg.Logf("[imbridge] %s state: %v", env.Platform, err)
		}
	}
	p.mu.Lock()
	var waiting []func(bool)
	for _, id := range ids {
		k := inflightKey(env, id)
		if w := p.inflight[k]; w != nil {
			waiting = append(waiting, *w...)
			*w = nil
		}
		delete(p.inflight, k)
	}
	p.mu.Unlock()
	done(handled)
	for _, d := range waiting {
		d(handled)
	}
}

type turnResult struct {
	text string
	err  error
}

var (
	errTurnIdle = errors.New("the turn made no progress and was stopped")
	errPanicked = errors.New("internal error")
)

// runTurn runs the handler for one message. It reports false when the app
// stopped before the message was dealt with.
func (p *Pipeline) runTurn(env InboundEnvelope, resolve func(context.Context, *InboundEnvelope)) (handled bool) {
	if p.ctx.Err() != nil {
		return false
	}
	ctx, cancel := context.WithCancelCause(env.Context(p.ctx))
	defer cancel(nil)
	t := &Turn{p: p, env: env, now: p.cfg.Now}
	t.Touch()

	results := make(chan turnResult, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				p.cfg.Logf("[imbridge] %s turn panicked: %v\n%s", env.Platform, r, debug.Stack())
				results <- turnResult{err: errPanicked}
			}
		}()
		results <- p.handle(ctx, env, t, resolve)
	}()

	tick := time.NewTicker(max(min(p.cfg.IdleTimeout, p.cfg.ToolTimeout)/20, time.Millisecond))
	defer tick.Stop()
	var res turnResult
wait:
	for {
		select {
		case res = <-results:
			break wait
		case <-p.ctx.Done():
			res.err = context.Canceled
		case <-tick.C:
			if !t.stalled(p.cfg.IdleTimeout, p.cfg.ToolTimeout) {
				continue
			}
			res.err = errTurnIdle
		}
		// Stopped from outside: give the handler a moment, then leave it
		// behind so the conversation goes on.
		cancel(res.err)
		grace := time.NewTimer(p.cfg.StopGrace)
		select {
		case <-results:
		case <-grace.C:
			p.cfg.Logf("[imbridge] %s turn ignored its stop", env.Platform)
		}
		grace.Stop()
		break wait
	}
	t.close()
	if p.ctx.Err() != nil {
		return false
	}
	cancel(nil)
	p.finish(env, t, res)
	return true
}

func (p *Pipeline) handle(ctx context.Context, env InboundEnvelope, t *Turn, resolve func(context.Context, *InboundEnvelope)) turnResult {
	if resolve != nil {
		resolve(ctx, &env)
		t.Touch()
	}
	env.Text = cutRunes(env.Text, maxTextLen)
	// The guard looks at everything the user said, a transcript included.
	said := env.Text
	for _, a := range env.Attachments {
		said += "\n" + a.Transcript
	}
	if err := ValidateRemoteScheduleCommand(env.Platform, said); err != nil {
		return turnResult{err: err}
	}
	if strings.TrimSpace(said) == "" && len(env.Attachments) == 0 {
		return turnResult{}
	}
	if p.cfg.Handler == nil {
		return turnResult{err: errors.New("no agent is connected")}
	}
	if w, ok := p.channel(env).(WorkingChannel); ok {
		if end := w.BeginWorking(ctx, env); end != nil {
			defer end()
		}
	}
	text, err := p.cfg.Handler(ctx, env, t)
	return turnResult{text, err}
}

// finish sends what the turn ended with.
func (p *Pipeline) finish(env InboundEnvelope, t *Turn, res turnResult) {
	text := strings.TrimSpace(res.text)
	if res.err != nil {
		if errors.Is(res.err, context.Canceled) {
			text = ""
		} else {
			text = "⚠️ " + cutRunes(res.err.Error(), 500)
		}
	}
	draft := t.takeDraft()
	silent := text == "" || IsSilentReply(text)
	if silent && draft == nil {
		return
	}
	r := p.post(env, func(ctx context.Context) SendResult {
		if draft == nil {
			return p.sendWithRetry(ctx, env, text)
		}
		if silent {
			draft.Discard(ctx)
			return sentResult("")
		}
		return draft.Finish(ctx, text)
	})
	if r.Err != nil {
		p.cfg.Logf("[imbridge] %s reply %s: %v", env.Platform, r.Outcome, r.Err)
	}
}

func (p *Pipeline) channel(env InboundEnvelope) Channel {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.channels[accountKey(env.Platform, env.AccountID)]
}

// ---------- Outbound ----------

const (
	sendTimeout  = 2 * time.Minute
	sendAttempts = 3
)

// post runs send in the conversation's outbox and waits for it, so messages
// of one conversation leave in the order they were posted.
func (p *Pipeline) post(env InboundEnvelope, send func(ctx context.Context) SendResult) SendResult {
	ch := make(chan SendResult, 1)
	ok := p.outbox.submit(env.LaneKey(), 0, func() {
		r := failedResult(errPanicked)
		defer func() {
			if x := recover(); x != nil {
				p.cfg.Logf("[imbridge] %s send panicked: %v", env.Platform, x)
				r = SendResult{Outcome: SendOutcomeUnknown, Err: errPanicked}
			}
			ch <- r
		}()
		ctx, cancel := context.WithTimeout(p.ctx, sendTimeout)
		defer cancel()
		r = send(ctx)
	})
	if !ok {
		return failedResult(notSent(context.Canceled))
	}
	return <-ch
}

// notify posts a notice without waiting for it.
func (p *Pipeline) notify(env InboundEnvelope, text string) {
	go p.post(env, func(ctx context.Context) SendResult { return p.sendWithRetry(ctx, env, text) })
}

// sendWithRetry repeats only a send that certainly did not go out.
func (p *Pipeline) sendWithRetry(ctx context.Context, env InboundEnvelope, text string) SendResult {
	ch := p.channel(env)
	if ch == nil {
		return failedResult(fmt.Errorf("%s is not connected", env.Platform))
	}
	for i := 1; ; i++ {
		r := ch.SendReply(ctx, env, text)
		if i >= sendAttempts || !r.Retryable() {
			return r
		}
		wait := expBackoff(i, time.Second, 8*time.Second)
		var ae *apiError
		if errors.As(r.Err, &ae) && ae.RetryAfter > 0 {
			wait = min(ae.RetryAfter, time.Minute)
		}
		if !sleepContext(ctx, wait) {
			return r
		}
	}
}

// Send posts text to env's conversation outside a turn, in order with
// everything else sent there. A silence marker is swallowed.
func (p *Pipeline) Send(env InboundEnvelope, text string) SendResult {
	if strings.TrimSpace(text) == "" || IsSilentReply(text) {
		return sentResult("")
	}
	return p.post(env, func(ctx context.Context) SendResult { return p.sendWithRetry(ctx, env, text) })
}

// ---------- Approvals ----------

// RequestApproval asks in env's conversation and waits for the answer, for
// ctx to end, or for the prompt to expire. Every way out but a pressed
// "approve" from the person who started the turn (or an owner) is a refusal.
func (p *Pipeline) RequestApproval(ctx context.Context, env InboundEnvelope, prompt ApprovalPrompt) (ApprovalDecision, error) {
	ch := p.channel(env)
	if ch == nil {
		return ApprovalDenied, fmt.Errorf("%s is not connected", env.Platform)
	}
	if _, weak := ch.(noRemoteApproval); weak {
		return ApprovalDenied, ErrApprovalUnsupported
	}
	var id [8]byte
	_, _ = rand.Read(id[:])
	prompt.ID = hex.EncodeToString(id[:])
	if prompt.ExpiresAt.IsZero() {
		prompt.ExpiresAt = p.cfg.Now().Add(10 * time.Minute)
	}
	a := &approval{env: env, prompt: prompt, answer: make(chan ApprovalDecision, 1)}
	p.mu.Lock()
	p.approvals[prompt.ID] = a
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.approvals, prompt.ID)
		p.mu.Unlock()
	}()

	ac, buttons := ch.(ApprovalChannel)
	r := p.post(env, func(ctx context.Context) SendResult {
		if buttons {
			return ac.SendApproval(ctx, env, prompt)
		}
		return p.sendWithRetry(ctx, env, approvalText(prompt))
	})
	if r.Outcome == SendOutcomeFailed {
		return ApprovalDenied, fmt.Errorf("ask for approval: %w", r.Err)
	}
	expire := time.NewTimer(prompt.ExpiresAt.Sub(p.cfg.Now()))
	defer expire.Stop()
	d, err := ApprovalExpired, error(nil)
	select {
	case d = <-a.answer:
	case <-expire.C:
	case <-ctx.Done():
		d, err = ApprovalDenied, ctx.Err()
	case <-p.ctx.Done():
		return ApprovalDenied, context.Canceled
	}
	if buttons && r.MessageID != "" {
		go p.post(env, func(ctx context.Context) SendResult {
			ac.SettleApproval(ctx, env, r.MessageID, prompt, d)
			return sentResult("")
		})
	}
	return d, err
}

func approvalText(a ApprovalPrompt) string {
	s := "🔐 " + a.Title
	if a.Detail != "" {
		s += "\n\n" + cutRunes(a.Detail, 1500)
	}
	return s + "\n\n/approve " + a.ID + "\n/deny " + a.ID
}

func decisionLabel(d ApprovalDecision) string {
	switch d {
	case ApprovalApproved:
		return "✅ Approved (已批准)"
	case ApprovalDenied:
		return "🚫 Denied (已拒绝)"
	}
	return "⌛ Expired (已过期)"
}

// Approve implements Sink. The answer counts only from the same chat, from
// the person whose turn asked or from a paired owner, who must still be
// admitted.
func (p *Pipeline) Approve(cb ApprovalCallback) (string, error) {
	if cb.Decision != ApprovalApproved && cb.Decision != ApprovalDenied {
		return "", ErrApprovalUnknown
	}
	p.mu.Lock()
	a := p.approvals[cb.PromptID]
	p.mu.Unlock()
	if a == nil || a.env.Platform != cb.Platform || a.env.AccountID != cb.AccountID {
		return "", ErrApprovalUnknown
	}
	who := a.env
	who.SenderID = cb.SenderID
	owner := p.State(cb.Platform, cb.AccountID).IsOwner(cb.SenderID)
	if cb.SenderID == "" || cb.ChatID != a.env.ChatID || !p.admitted(who) || (cb.SenderID != a.env.SenderID && !owner) {
		return "", ErrApprovalForbidden
	}
	if p.cfg.Now().After(a.prompt.ExpiresAt) {
		return "", ErrApprovalUnknown
	}
	select {
	case a.answer <- cb.Decision:
		return decisionLabel(cb.Decision), nil
	default:
		return "", ErrApprovalUnknown // answered already
	}
}

// approvalData packs a decision into button data (Telegram allows 64 bytes).
func approvalData(id string, d ApprovalDecision) string { return "al:" + string(d) + ":" + id }

func parseApprovalData(s string) (id string, d ApprovalDecision, ok bool) {
	rest, ok := strings.CutPrefix(s, "al:")
	if !ok {
		return "", "", false
	}
	dec, id, ok := strings.Cut(rest, ":")
	return id, ApprovalDecision(dec), ok && id != ""
}

// ---------- Turn ----------

// Turn is a running answer. The handler reports progress on it, which keeps
// the watchdog quiet.
type Turn struct {
	p   *Pipeline
	env InboundEnvelope
	now func() time.Time

	mu     sync.Mutex
	last   time.Time
	tools  int
	closed bool
	draft  *Draft
	noLive bool
}

// Touch says the turn is making progress.
func (t *Turn) Touch() {
	t.mu.Lock()
	t.last = t.now()
	t.mu.Unlock()
}

// ToolStarted says a tool runs, which may stay quiet for longer. The returned
// func ends it.
func (t *Turn) ToolStarted() func() {
	t.mu.Lock()
	t.tools++
	t.last = t.now()
	t.mu.Unlock()
	return sync.OnceFunc(func() {
		t.mu.Lock()
		t.tools--
		t.last = t.now()
		t.mu.Unlock()
	})
}

func (t *Turn) stalled(idle, tool time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	limit := idle
	if t.tools > 0 {
		limit = tool
	}
	return t.now().Sub(t.last) > limit
}

// Stream shows text, the whole reply so far, as a live draft where the
// channel has one. It never blocks on the network.
func (t *Turn) Stream(text string) {
	t.Touch()
	if maybeSilentPrefix(text) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed || t.noLive {
		return
	}
	if t.draft == nil {
		dc, ok := t.p.channel(t.env).(DraftChannel)
		if ok {
			t.draft = dc.OpenDraft(t.env)
		}
		if t.draft == nil {
			t.noLive = true
			return
		}
	}
	t.draft.Update(text)
}

// Reply posts an extra message before the turn ends.
func (t *Turn) Reply(text string) SendResult {
	t.Touch()
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if closed {
		return failedResult(notSent(errors.New("the turn has ended")))
	}
	return t.p.Send(t.env, text)
}

// Approve asks the user to allow an action, and waits. Waiting for a person
// is not a stall.
func (t *Turn) Approve(ctx context.Context, prompt ApprovalPrompt) (ApprovalDecision, error) {
	defer t.ToolStarted()()
	return t.p.RequestApproval(ctx, t.env, prompt)
}

func (t *Turn) close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
}

func (t *Turn) takeDraft() *Draft {
	t.mu.Lock()
	defer t.mu.Unlock()
	d := t.draft
	t.draft = nil
	return d
}

// ---------- Lanes ----------

// laneSet runs jobs in order within a key and side by side across keys. A
// key's goroutine ends when it has nothing left.
type laneSet struct {
	wg     sync.WaitGroup
	mu     sync.Mutex
	q      map[string][]func()
	closed bool
}

func newLaneSet() *laneSet { return &laneSet{q: map[string][]func(){}} }

// submit queues f. It reports false when the set is closed or limit (0: none)
// jobs are waiting already.
func (l *laneSet) submit(key string, limit int, f func()) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	q, running := l.q[key]
	if l.closed || limit > 0 && len(q) >= limit {
		return false
	}
	l.q[key] = append(q, f)
	if !running {
		l.wg.Go(func() { l.run(key) })
	}
	return true
}

func (l *laneSet) run(key string) {
	for {
		l.mu.Lock()
		q := l.q[key]
		if len(q) == 0 {
			delete(l.q, key)
			l.mu.Unlock()
			return
		}
		f := q[0]
		l.q[key] = q[1:]
		l.mu.Unlock()
		func() {
			// Jobs recover on their own; this keeps a lane alive regardless.
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[imbridge] lane job panicked: %v\n%s", r, debug.Stack())
				}
			}()
			f()
		}()
	}
}

// wait returns once the lanes, closed before, are empty, or after d.
func (l *laneSet) wait(d time.Duration) {
	done := make(chan struct{})
	go func() {
		l.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
	}
}

// close refuses new jobs. Queued ones still run: they see their context ended.
func (l *laneSet) close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
}

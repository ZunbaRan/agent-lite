package imbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPipelineRefusesStrangersByDefault(t *testing.T) {
	got := make(chan InboundEnvelope, 4)
	p, ch := testPipeline(t, PipelineConfig{Handler: collect(got)}, AccessPolicy{})
	var done atomic.Int32
	resolved := false
	p.Deliver(Delivery{Envelope: dm("1", "stranger", "hi"),
		Resolve: func(context.Context, *InboundEnvelope) { resolved = true },
		Done:    func(ok bool) { done.Add(1) }})
	never(t, got, "message from a stranger")
	if done.Load() != 1 || resolved {
		t.Fatalf("done=%d resolved=%v; want the message confirmed and nothing fetched for it", done.Load(), resolved)
	}
	if len(ch.texts()) != 0 {
		t.Fatalf("answered a stranger: %q", ch.texts())
	}
	if b := p.Blocked(); len(b) != 1 || b[0].SenderID != "stranger" {
		t.Fatalf("blocked = %+v", b)
	}
	// A channel nobody registered admits nobody.
	if p.Allowed(InboundEnvelope{Platform: "other", SenderID: "x"}) {
		t.Fatal("unknown channel admitted a sender")
	}
}

func TestAccessPolicy(t *testing.T) {
	group := func(chat, sender, guild string) InboundEnvelope {
		return InboundEnvelope{IsGroup: true, ChatID: chat, SenderID: sender, RawMeta: map[string]string{metaGuildID: guild}}
	}
	direct := InboundEnvelope{ChatID: "d", SenderID: "u"}
	for name, c := range map[string]struct {
		a     AccessPolicy
		env   InboundEnvelope
		owner bool
		want  bool
	}{
		"nothing listed":              {AccessPolicy{}, direct, false, false},
		"owner":                       {AccessPolicy{}, direct, true, true},
		"listed user":                 {AccessPolicy{Users: []string{"u"}}, direct, false, true},
		"listed direct chat":          {AccessPolicy{Chats: []string{"d"}}, direct, false, true},
		"nothing listed, group":       {AccessPolicy{}, group("g", "u", ""), false, false},
		"listed user, any group":      {AccessPolicy{Users: []string{"u"}}, group("g", "u", ""), false, true},
		"listed group, any member":    {AccessPolicy{Chats: []string{"g"}}, group("g", "x", ""), false, true},
		"listed user, other group":    {AccessPolicy{Users: []string{"u"}, Chats: []string{"g"}}, group("h", "u", ""), false, false},
		"other user, listed group":    {AccessPolicy{Users: []string{"u"}, Chats: []string{"g"}}, group("g", "x", ""), false, false},
		"listed guild":                {AccessPolicy{Guilds: []string{"G"}}, group("g", "x", "G"), false, true},
		"other guild":                 {AccessPolicy{Guilds: []string{"G"}}, group("g", "x", "H"), false, false},
		"guild list, stranger's chat": {AccessPolicy{Guilds: []string{"G"}}, direct, false, false},
		"empty ids match nothing":     {AccessPolicy{Users: []string{""}}, InboundEnvelope{}, false, false},
	} {
		if got := c.a.allows(c.env, c.owner); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func TestOwnerPairing(t *testing.T) {
	dir := t.TempDir()
	got := make(chan InboundEnvelope, 4)
	p, ch := testPipeline(t, PipelineConfig{Handler: collect(got), StateDir: dir}, AccessPolicy{})
	code, err := p.GeneratePairingCode("fake")
	if err != nil || len(code) != 6 {
		t.Fatalf("code %q, %v", code, err)
	}
	// Not from a group, where others read along.
	g := dm("0", "mallory", code)
	g.IsGroup, g.IsMention = true, true
	p.Deliver(Delivery{Envelope: g})
	if ok, _ := p.TryPairSender(g); ok {
		t.Fatal("paired from a group")
	}
	p.Deliver(Delivery{Envelope: dm("1", "leo", "/pair "+code)})
	eventually(t, "the welcome", func() bool { return len(ch.texts()) == 1 })
	never(t, got, "turn for the pairing code")

	p.Deliver(Delivery{Envelope: dm("2", "leo", "hello")})
	if env := recv(t, got, "the owner's message"); env.Text != "hello" {
		t.Fatalf("got %+v", env)
	}
	// One use only.
	if ok, _ := p.TryPairSender(dm("3", "mallory", code)); ok {
		t.Fatal("a code worked twice")
	}

	// Saved for the owner alone, and there after a restart.
	path := p.State("fake", "acct").Path()
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", fi, err)
	}
	p2, _ := testPipeline(t, PipelineConfig{Handler: collect(got), StateDir: dir}, AccessPolicy{})
	p2.Deliver(Delivery{Envelope: dm("4", "leo", "again")})
	recv(t, got, "the owner's message after a restart")
}

func TestPairingCodeCannotBeGuessedOrReusedLate(t *testing.T) {
	now := time.Now()
	p, _ := testPipeline(t, PipelineConfig{Now: func() time.Time { return now }}, AccessPolicy{})
	code, _ := p.GeneratePairingCode("fake")
	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	for range maxPairingFailures {
		if ok, _ := p.TryPairSender(dm("", "mallory", wrong)); ok {
			t.Fatal("paired with a wrong code")
		}
	}
	if ok, _ := p.TryPairSender(dm("", "leo", code)); ok {
		t.Fatal("the code outlived five wrong guesses")
	}
	code, _ = p.GeneratePairingCode("fake")
	now = now.Add(11 * time.Minute)
	if ok, _ := p.TryPairSender(dm("", "leo", code)); ok {
		t.Fatal("an expired code worked")
	}
	if p.Allowed(dm("", "leo", code)) {
		t.Fatal("no pairing is open, yet a code is let through")
	}
}

func TestPipelineOrdersALaneAndRunsLanesSideBySide(t *testing.T) {
	order := make(chan string, 10)
	release := make(chan struct{})
	p, ch := testPipeline(t, PipelineConfig{Handler: func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		order <- env.Text
		if env.Text == "a1" {
			<-release
		}
		return "re " + env.Text, nil
	}}, AccessPolicy{Users: []string{"a", "b"}})
	for i := 1; i <= 3; i++ {
		p.Deliver(Delivery{Envelope: dm(fmt.Sprint(i), "a", fmt.Sprintf("a%d", i))})
	}
	if s := recv(t, order, "a1"); s != "a1" {
		t.Fatal(s)
	}
	p.Deliver(Delivery{Envelope: dm("b", "b", "b1")})
	topic := dm("t", "a", "topic")
	topic.ThreadID = "7"
	p.Deliver(Delivery{Envelope: topic})
	others := []string{recv(t, order, "another lane"), recv(t, order, "another lane")}
	slices.Sort(others)
	if !slices.Equal(others, []string{"b1", "topic"}) {
		t.Fatalf("other lanes ran %q while a1 was busy", others)
	}
	close(release)
	if a, b := recv(t, order, "a2"), recv(t, order, "a3"); a != "a2" || b != "a3" {
		t.Fatalf("order %s %s", a, b)
	}
	eventually(t, "all replies", func() bool { return len(ch.texts()) == 5 })
	var lane []string
	for _, s := range ch.texts() {
		if strings.HasPrefix(s, "re a") {
			lane = append(lane, s)
		}
	}
	if !slices.Equal(lane, []string{"re a1", "re a2", "re a3"}) {
		t.Fatalf("replies out of order: %q", lane)
	}
}

func TestPipelineSurvivesAPanic(t *testing.T) {
	p, ch := testPipeline(t, PipelineConfig{Handler: func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		if env.Text == "boom" {
			panic("secret detail")
		}
		return "fine", nil
	}}, AccessPolicy{Users: []string{"u"}})
	var handled atomic.Bool
	p.Deliver(Delivery{Envelope: dm("1", "u", "boom"), Done: func(ok bool) { handled.Store(ok) }})
	p.Deliver(Delivery{Envelope: dm("2", "u", "next")})
	eventually(t, "both answers", func() bool { return len(ch.texts()) == 2 })
	got := ch.texts()
	if !strings.HasPrefix(got[0], "⚠️") || strings.Contains(got[0], "secret detail") || got[1] != "fine" {
		t.Fatalf("answers %q", got)
	}
	if !handled.Load() {
		t.Fatal("a message that panics must not come back for ever")
	}
}

func TestPipelineWatchdog(t *testing.T) {
	late := make(chan struct{})
	p, ch := testPipeline(t, PipelineConfig{IdleTimeout: 60 * time.Millisecond, ToolTimeout: 10 * time.Second, StopGrace: 20 * time.Millisecond,
		Handler: func(ctx context.Context, env InboundEnvelope, turn *Turn) (string, error) {
			switch env.Text {
			case "stuck": // and deaf to its context
				<-late
				return "too late", nil
			case "tool":
				end := turn.ToolStarted()
				time.Sleep(150 * time.Millisecond)
				end()
				return "tool done", nil
			case "busy":
				for range 10 {
					time.Sleep(15 * time.Millisecond)
					turn.Touch()
				}
				return "busy done", nil
			}
			return "", nil
		}}, AccessPolicy{Users: []string{"u"}})
	p.Deliver(Delivery{Envelope: dm("1", "u", "stuck")})
	p.Deliver(Delivery{Envelope: dm("2", "u", "tool")})
	p.Deliver(Delivery{Envelope: dm("3", "u", "busy")})
	eventually(t, "three answers", func() bool { return len(ch.texts()) == 3 })
	close(late)
	time.Sleep(20 * time.Millisecond)
	got := ch.texts()
	if len(got) != 3 || !strings.Contains(got[0], errTurnIdle.Error()) || got[1] != "tool done" || got[2] != "busy done" {
		t.Fatalf("answers %q", got)
	}
}

func TestPipelineSilentAndGuarded(t *testing.T) {
	ran := make(chan InboundEnvelope, 8)
	var origin string
	p, ch := testPipeline(t, PipelineConfig{Handler: func(ctx context.Context, env InboundEnvelope, turn *Turn) (string, error) {
		origin, _ = RemoteOrigin(ctx)
		turn.Stream("NO_RE")
		ran <- env
		return "**NO_REPLY**", nil
	}}, AccessPolicy{Users: []string{"u"}})
	p.Deliver(Delivery{Envelope: dm("1", "u", "anything new?")})
	recv(t, ran, "the turn")
	if origin != "fake" {
		t.Fatalf("remote origin %q", origin)
	}
	never(t, ran, "second turn")
	if len(ch.texts()) != 0 {
		t.Fatalf("silence was posted: %q", ch.texts())
	}
	// A desktop-only command never reaches the agent, spoken or typed.
	bad := "/schedule create check_script=rm"
	if ValidateRemoteScheduleCommand("fake", bad) == nil {
		t.Fatal("the test command is not one the guard blocks")
	}
	p.Deliver(Delivery{Envelope: dm("2", "u", bad)})
	voice := dm("3", "u", "")
	voice.Attachments = []Attachment{{Kind: AttachmentAudio, Transcript: bad}}
	p.Deliver(Delivery{Envelope: voice})
	eventually(t, "two refusals", func() bool { return len(ch.texts()) == 2 })
	never(t, ran, "guarded turn")
}

func TestPipelineCrashSafety(t *testing.T) {
	dir := t.TempDir()
	started := make(chan struct{})
	p, _ := testPipeline(t, PipelineConfig{StateDir: dir, Handler: func(ctx context.Context, _ InboundEnvelope, _ *Turn) (string, error) {
		close(started)
		<-ctx.Done()
		return "", ctx.Err()
	}}, AccessPolicy{Users: []string{"u"}})
	done := make(chan bool, 4)
	p.Deliver(Delivery{Envelope: dm("1", "u", "long"), Done: func(ok bool) { done <- ok }})
	p.Deliver(Delivery{Envelope: dm("2", "u", "queued"), Done: func(ok bool) { done <- ok }})
	recv(t, started, "the turn")
	p.Close()
	if recv(t, done, "first") || recv(t, done, "second") {
		t.Fatal("a message cut off by the app stopping was confirmed")
	}

	got := make(chan InboundEnvelope, 4)
	p2, _ := testPipeline(t, PipelineConfig{StateDir: dir, Handler: collect(got)}, AccessPolicy{Users: []string{"u"}})
	for range 2 { // redelivered, then a duplicate
		p2.Deliver(Delivery{Envelope: dm("1", "u", "long"), Done: func(ok bool) { done <- ok }})
		if !recv(t, done, "confirmation") {
			t.Fatal("not confirmed")
		}
	}
	recv(t, got, "the redelivered message")
	never(t, got, "duplicate")
}

func TestPipelineDuplicateOfARunningMessageWaitsForIt(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	p, _ := testPipeline(t, PipelineConfig{Handler: func(context.Context, InboundEnvelope, *Turn) (string, error) {
		started <- struct{}{}
		<-release
		return "", nil
	}}, AccessPolicy{Users: []string{"u"}})
	done := make(chan string, 2)
	p.Deliver(Delivery{Envelope: dm("1", "u", "x"), Done: func(ok bool) { done <- fmt.Sprint("first ", ok) }})
	recv(t, started, "the turn")
	p.Deliver(Delivery{Envelope: dm("1", "u", "x"), Done: func(ok bool) { done <- fmt.Sprint("second ", ok) }})
	never(t, done, "early confirmation")
	close(release)
	if a, b := recv(t, done, "first"), recv(t, done, "second"); a != "first true" || b != "second true" {
		t.Fatal(a, b)
	}
	never(t, started, "second turn")
}

func TestSendRetriesOnlyWhatDidNotGoOut(t *testing.T) {
	limited := failedResult(&apiError{Status: http.StatusTooManyRequests, RetryAfter: time.Millisecond})
	for name, c := range map[string]struct {
		first SendResult
		sends int
		want  SendOutcome
	}{
		"rate limited": {limited, 2, SendOutcomeSent},
		"timeout":      {resultOf("", context.DeadlineExceeded), 1, SendOutcomeUnknown},
		"refused":      {resultOf("", &apiError{Status: 400}), 1, SendOutcomeFailed},
		"server error": {resultOf("", &apiError{Status: 502}), 1, SendOutcomeUnknown},
	} {
		p, ch := testPipeline(t, PipelineConfig{}, AccessPolicy{})
		ch.results = []SendResult{c.first}
		r := p.Send(dm("", "u", ""), "hello")
		if r.Outcome != c.want || len(ch.texts()) != c.sends {
			t.Errorf("%s: %s after %d sends, want %s after %d", name, r.Outcome, len(ch.texts()), c.want, c.sends)
		}
	}
	// Part of a long message being out makes the whole uncertain.
	n := 0
	r := sendParts([]string{"a", "b"}, func(int, string) (string, error) {
		if n++; n == 2 {
			return "", &apiError{Status: 400}
		}
		return "id1", nil
	})
	if r.Outcome != SendOutcomeUnknown || r.MessageID != "id1" {
		t.Fatalf("half-sent: %+v", r)
	}
}

func TestApprovals(t *testing.T) {
	result := make(chan ApprovalDecision, 1)
	p, ch := testPipeline(t, PipelineConfig{IdleTimeout: 50 * time.Millisecond, Handler: func(ctx context.Context, _ InboundEnvelope, turn *Turn) (string, error) {
		d, err := turn.Approve(ctx, ApprovalPrompt{Title: "Run it?", Detail: "rm -rf build"})
		if err != nil {
			return "", err
		}
		result <- d
		return "", nil
	}}, AccessPolicy{Users: []string{"u", "v"}})
	ask := func(id string) string {
		t.Helper()
		n := len(ch.texts())
		p.Deliver(Delivery{Envelope: dm(id, "u", "do it")})
		eventually(t, "the prompt", func() bool { return len(ch.texts()) > n })
		s := ch.texts()[n]
		return strings.Fields(s[strings.Index(s, "/approve ")+9:])[0]
	}
	id := ask("1")
	cb := ApprovalCallback{Platform: "fake", AccountID: "acct", ChatID: "c-u", SenderID: "u", PromptID: id, Decision: ApprovalApproved}
	for name, change := range map[string]func(*ApprovalCallback){
		"another admitted user": func(c *ApprovalCallback) { c.SenderID = "v" },
		"a stranger":            func(c *ApprovalCallback) { c.SenderID = "x" },
		"nobody":                func(c *ApprovalCallback) { c.SenderID = "" },
		"another chat":          func(c *ApprovalCallback) { c.ChatID = "c-v" },
		"another platform":      func(c *ApprovalCallback) { c.Platform = "discord" },
		"a made-up id":          func(c *ApprovalCallback) { c.PromptID = "deadbeef" },
		"a made-up decision":    func(c *ApprovalCallback) { c.Decision = "maybe" },
	} {
		bad := cb
		change(&bad)
		if _, err := p.Approve(bad); err == nil {
			t.Errorf("%s could answer", name)
		}
	}
	time.Sleep(100 * time.Millisecond) // waiting for a person is no stall
	// Typed while the turn that asked is still running.
	p.Deliver(Delivery{Envelope: dm("2", "u", "/approve "+id)})
	if d := recv(t, result, "the decision"); d != ApprovalApproved {
		t.Fatal(d)
	}
	if _, err := p.Approve(cb); !errors.Is(err, ErrApprovalUnknown) {
		t.Fatalf("answered twice: %v", err)
	}

	d, err := p.RequestApproval(context.Background(), dm("", "u", ""), ApprovalPrompt{Title: "late", ExpiresAt: time.Now().Add(10 * time.Millisecond)})
	if d != ApprovalExpired || err != nil {
		t.Fatalf("expired prompt: %s %v", d, err)
	}
	// Email senders cannot approve.
	p.AddChannel(NewEmailBridge(EmailChannelConfig{Email: "bot@example.com"}), AccessPolicy{}, "")
	if _, err := p.RequestApproval(context.Background(), InboundEnvelope{Platform: PlatformEmail, AccountID: "bot@example.com"}, ApprovalPrompt{}); !errors.Is(err, ErrApprovalUnsupported) {
		t.Fatalf("email approval: %v", err)
	}
}

func TestStateStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "s.json")
	s, err := OpenStateStore(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.SetCursor("offset", "42")
	_ = s.AddOwner("leo")
	for i := range 5000 {
		if i%500 == 0 || i > 4990 {
			_ = s.MarkSeen(fmt.Sprint("m", i))
		}
	}
	again, _ := OpenStateStore(path)
	if again.Cursor("offset") != "42" || !again.IsOwner("leo") || !again.Seen("m4999") || again.Seen("m1") {
		t.Fatal("state did not survive")
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*"))
	if len(left) != 1 {
		t.Fatalf("temporary files left: %q", left)
	}
	// A broken file admits nobody, and is kept aside.
	_ = os.WriteFile(path, []byte(`{"owners":["leo"`), 0o600)
	broken, err := OpenStateStore(path)
	if err != nil || broken.IsOwner("leo") {
		t.Fatalf("broken state: %v", err)
	}
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Fatal(err)
	}
}

func TestOrderedCommitter(t *testing.T) {
	var got []string
	c := orderedCommitter{commit: func(s string) { got = append(got, s) }}
	a, b, d := c.Begin("1"), c.Begin("2"), c.Begin("3")
	b(true)
	if len(got) != 0 {
		t.Fatalf("committed %q past an unfinished message", got)
	}
	a(true)
	d(false)
	if !slices.Equal(got, []string{"2"}) || c.Pending() != 1 {
		t.Fatalf("got %q, pending %d", got, c.Pending())
	}
	c.Retire()
	d(true)
	if len(got) != 1 {
		t.Fatalf("a retired line moved the cursor: %q", got)
	}
}

func TestChannelHubAppliesSettings(t *testing.T) {
	f := newFakeAPI(t)
	f.on("/getUpdates", func(w http.ResponseWriter, _ apiCall) {
		time.Sleep(5 * time.Millisecond)
		writeJSON(w, 200, map[string]any{"ok": true, "result": []any{}})
	})
	h := NewChannelHub(PipelineConfig{StateDir: t.TempDir(), Logf: func(string, ...any) {}})
	cfg := ChannelsConfig{
		Telegram: TelegramConfig{Enabled: true, BotToken: "1:abcdef", BaseURL: f.URL},
		WeChat:   WeChatConfig{Enabled: true},
	}
	// WeChat is not logged in; Telegram runs all the same.
	if err := h.Apply(context.Background(), cfg); !errors.Is(err, ErrWeixinNotLoggedIn) {
		t.Fatalf("Apply: %v", err)
	}
	eventually(t, "Telegram", func() bool { return h.Channel(PlatformTelegram).ChannelStatus().Connected })
	st := h.Status()
	if len(st) != 2 || st[1].Platform != PlatformWeChat || st[1].LastError == "" || st[1].Running {
		t.Fatalf("status %+v", st)
	}
	first := h.Channel(PlatformTelegram)
	cfg.WeChat.Enabled = false
	if err := h.Apply(context.Background(), cfg); err != nil || h.Channel(PlatformTelegram) != first {
		t.Fatalf("an unchanged channel was restarted (%v)", err)
	}
	cfg.Telegram.Enabled = false
	if err := h.Apply(context.Background(), cfg); err != nil || first.ChannelStatus().Running || len(h.Status()) != 0 {
		t.Fatalf("a disabled channel still runs (%v)", err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if h.Apply(context.Background(), cfg) == nil {
		t.Fatal("a closed hub took settings")
	}
}

func TestEnvelopeJSONKeepsContentOut(t *testing.T) {
	raw, _ := json.Marshal(InboundEnvelope{Attachments: []Attachment{{Kind: AttachmentImage, Data: []byte("pixels")}}})
	if strings.Contains(string(raw), "cGl4ZWxz") {
		t.Fatalf("file content in JSON: %s", raw)
	}
}

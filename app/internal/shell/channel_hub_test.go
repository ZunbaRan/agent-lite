package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/imbridge"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
)

// ---------- QR codes ----------

// readQR decodes a symbol the way a scanner does: format bits, mask, blocks,
// error correction, bit stream.
func readQR(t *testing.T, q *qrMatrix) string {
	t.Helper()
	n := q.size
	// The format information next to the upper left finder, most significant first.
	coords := [][2]int{{0, 8}, {1, 8}, {2, 8}, {3, 8}, {4, 8}, {5, 8}, {7, 8}, {8, 8}, {8, 7}, {8, 5}, {8, 4}, {8, 3}, {8, 2}, {8, 1}, {8, 0}}
	format, second := 0, 0
	for i, c := range coords {
		format <<= 1
		if q.at(c[0], c[1]) {
			format |= 1
		}
		x, y := 8, n-1-i
		if i >= 7 {
			x, y = n-15+i, 8
		}
		second <<= 1
		if q.at(x, y) {
			second |= 1
		}
	}
	if format != second {
		t.Fatalf("format copies differ: %015b %015b", format, second)
	}
	format ^= 0b101010000010010
	rem := format
	for i := 14; i >= 10; i-- {
		if rem>>i&1 != 0 {
			rem ^= 0b10100110111 << (i - 10)
		}
	}
	if rem != 0 || format>>13 != 0b00 {
		t.Fatalf("format %015b is not a valid level M", format)
	}
	mask := format >> 10 & 7

	var bits []bool
	q.dataPath(func(x, y int) { bits = append(bits, q.at(x, y) != qrMasked(mask, x, y)) })
	words := make([]byte, len(bits)/8)
	for i := range words {
		for j := range 8 {
			words[i] <<= 1
			if bits[8*i+j] {
				words[i] |= 1
			}
		}
	}

	blocks, ecc := qrBlocks[q.version], qrEccPerBlock[q.version]
	total := len(words)
	long := total % blocks // the last blocks hold one more
	parts := make([][]byte, blocks)
	k := 0
	for i := range total/blocks - ecc + 1 {
		for b := range blocks {
			if i < total/blocks-ecc || b >= blocks-long {
				parts[b] = append(parts[b], words[k])
				k++
			}
		}
	}
	var data []byte
	for b := range blocks {
		data = append(data, parts[b]...)
	}
	for range ecc {
		for b := range blocks {
			parts[b] = append(parts[b], words[k])
			k++
		}
	}
	for b, p := range parts {
		root := byte(1)
		for i := range ecc {
			var syn byte
			for _, w := range p {
				syn = gfMul(syn, root) ^ w
			}
			if syn != 0 {
				t.Fatalf("block %d: syndrome %d is %d", b, i, syn)
			}
			root = gfMul(root, 2)
		}
	}

	pos := 0
	take := func(c int) (v int) {
		for range c {
			v = v<<1 | int(data[pos/8]>>(7-pos%8)&1)
			pos++
		}
		return v
	}
	if m := take(4); m != 4 {
		t.Fatalf("mode %d", m)
	}
	out := make([]byte, take(qrCountBits(q.version)))
	for i := range out {
		out[i] = byte(take(8))
	}
	return string(out)
}

func TestQRCodesDecode(t *testing.T) {
	texts := []string{"a", "https://liteapp.weixin.qq.com/q/7GiQu1?qrcode=0123456789abcdef&bot_type=3", "扫码登录"}
	for _, n := range []int{14, 15, 84, 122, 152, 180, 213, 700, 2331} {
		texts = append(texts, ("https://open.feishu.cn/page/launcher?user_code=" + strings.Repeat("aB3-", 600))[:n])
	}
	for _, want := range texts {
		q, err := encodeQR(want)
		if err != nil {
			t.Fatalf("%d bytes: %v", len(want), err)
		}
		if got := readQR(t, q); got != want {
			t.Fatalf("version %d: decoded %q, want %q", q.version, got, want)
		}
		img := qrPicture(q)
		for i := range img.Rect.Dx() { // the quiet zone scanners need
			for m := range qrQuiet {
				if img.GrayAt(i, m).Y != 0xFF || img.GrayAt(m, i).Y != 0xFF {
					t.Fatal("the quiet zone is not empty")
				}
			}
		}
	}
	// The capacity the standard gives for level M.
	for text, version := range map[string]int{strings.Repeat("x", 14): 1, strings.Repeat("x", 15): 2, strings.Repeat("x", 180): 9, strings.Repeat("x", 181): 10} {
		if q, err := encodeQR(text); err != nil || q.version != version {
			t.Fatalf("%d bytes: version %+v, want %d", len(text), q, version)
		}
	}
	if _, err := encodeQR(strings.Repeat("x", 2332)); !errors.Is(err, errQRTooLong) {
		t.Fatalf("too long: %v", err)
	}
}

// ---------- Fakes ----------

type seenCall struct {
	path string
	body map[string]any
}

// channelAPI stands for a platform's server and keeps what it was asked.
type channelAPI struct {
	*httptest.Server
	mu      sync.Mutex
	calls   []seenCall
	updates []map[string]any
}

func newChannelAPI(t *testing.T, answer func(path string, body map[string]any) any) *channelAPI {
	t.Helper()
	a := &channelAPI{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		_ = json.Unmarshal(raw, &body)
		a.mu.Lock()
		a.calls = append(a.calls, seenCall{r.URL.Path, body})
		a.mu.Unlock()
		v := answer(r.URL.Path, body)
		if v == nil {
			w.WriteHeader(http.StatusBadRequest)
			v = map[string]any{"code": 230002, "msg": "bot is not in the chat"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(a.Close)
	return a
}

func (a *channelAPI) sent(suffix string) (texts []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.calls {
		if strings.HasSuffix(c.path, suffix) {
			raw, _ := json.Marshal(c.body)
			texts = append(texts, string(raw))
		}
	}
	return texts
}

func newTelegramAPI(t *testing.T) *channelAPI {
	var a *channelAPI
	id := 1000
	a = newChannelAPI(t, func(path string, body map[string]any) any {
		ok := func(v any) any { return map[string]any{"ok": true, "result": v} }
		switch path[strings.LastIndex(path, "/"):] {
		case "/getMe":
			return ok(map[string]any{"id": 777, "is_bot": true, "username": "LiteBot", "first_name": "Lite"})
		case "/getUpdates":
			off, _ := body["offset"].(float64)
			out := []map[string]any{}
			a.mu.Lock()
			for _, u := range a.updates {
				if u["update_id"].(int) >= int(off) {
					out = append(out, u)
				}
			}
			a.mu.Unlock()
			if len(out) == 0 {
				time.Sleep(10 * time.Millisecond)
			}
			return ok(out)
		case "/sendMessage":
			a.mu.Lock()
			id++
			n := id
			a.mu.Unlock()
			return ok(map[string]any{"message_id": n})
		}
		return ok(true)
	})
	return a
}

func (a *channelAPI) say(update, from int, text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.updates = append(a.updates, map[string]any{"update_id": update, "message": map[string]any{
		"message_id": update, "text": text, "date": time.Now().Unix(),
		"from": map[string]any{"id": from, "first_name": fmt.Sprintf("User%d", from)},
		"chat": map[string]any{"id": from, "type": "private"}}})
}

// recordedTurn is a channelTurn that keeps what it is given.
type recordedTurn struct {
	mu       sync.Mutex
	streamed []string
	replies  []string
	approve  func(p imbridge.ApprovalPrompt) (imbridge.ApprovalDecision, error)
	prompts  []imbridge.ApprovalPrompt
}

func (r *recordedTurn) Touch()              {}
func (r *recordedTurn) ToolStarted() func() { return func() {} }
func (r *recordedTurn) Stream(text string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streamed = append(r.streamed, text)
}
func (r *recordedTurn) Reply(text string) imbridge.SendResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.replies = append(r.replies, text)
	return imbridge.SendResult{}
}
func (r *recordedTurn) Approve(ctx context.Context, p imbridge.ApprovalPrompt) (imbridge.ApprovalDecision, error) {
	r.mu.Lock()
	r.prompts = append(r.prompts, p)
	r.mu.Unlock()
	return r.approve(p)
}
func (r *recordedTurn) copy() (streamed, replies []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.streamed), slices.Clone(r.replies)
}

// newChannelEnv is a shell with memory and an agent runtime per session.
func newChannelEnv(t *testing.T) (*env, *ui.Tester, func() *agent.Fake) {
	t.Helper()
	e, ct := newConsoleViewsTestEnv(t)
	e.s.sessionDir = t.TempDir()
	coordinator := agent.NewFake()
	e.s.backendFactory = func(string, string, string) (agent.Backend, error) { return coordinator, nil }
	t.Cleanup(func() { e.s.closeChannels() })
	return e, ct, func() *agent.Fake { return coordinator }
}

func eventuallyUI(t *testing.T, s *Shell, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		done := false
		s.runOnUI(func() { s.runQueued(); done = ok() })
		if done {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func envFrom(platform, chat, thread, text string) imbridge.InboundEnvelope {
	return imbridge.InboundEnvelope{Platform: platform, AccountID: "acc", ChatID: chat, ThreadID: thread,
		SenderID: "u1", SenderName: "Lin", MessageID: "m-" + chat + thread, Text: text}
}

// ---------- One handler for six platforms ----------

func TestEveryPlatformSpeaksProjectCommands(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	for _, id := range []string{"alpha", "beta"} {
		if _, err := e.s.mem.CreateProjectSpace("proj-"+id, "Project "+id, "general", ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range channelPlatforms {
		t.Run(p, func(t *testing.T) {
			ask := func(thread, text string) string {
				t.Helper()
				reply, err := e.s.handleChannelMessage(context.Background(), envFrom(p, "c1", thread, text), &recordedTurn{})
				if err != nil {
					t.Fatalf("%q: %v", text, err)
				}
				return reply
			}
			if r := ask("", "/projects"); !strings.Contains(r, "Project alpha") || !strings.Contains(r, "Project beta") {
				t.Fatalf("/projects: %s", r)
			}
			if r := ask("", "/threads"); !strings.Contains(r, "/use") {
				t.Fatalf("/threads before binding: %s", r)
			}
			ask("", "/use alpha")
			if got := e.s.boundProject(p, "c1", ""); got != "proj-alpha" {
				t.Fatalf("bound to %q", got)
			}
			if r := ask("", "/threads"); !strings.Contains(r, "Project alpha") {
				t.Fatalf("/threads: %s", r)
			}
			for _, cmd := range []string{"/approve", "/reply", "/resolve"} {
				if r := ask("", cmd+" #9"); !strings.Contains(r, "#9") {
					t.Fatalf("%s #9: %s", cmd, r)
				}
			}
			// A topic has a binding of its own; an email's thread has not.
			ask("t7", "/use@LiteBot  beta")
			inTopic, inChat := e.s.boundProject(p, "c1", "t7"), e.s.boundProject(p, "c1", "")
			if p == imbridge.PlatformEmail {
				if inTopic != "proj-beta" || inChat != "proj-beta" {
					t.Fatalf("an email binds its sender: %q %q", inTopic, inChat)
				}
			} else if inTopic != "proj-beta" || inChat != "proj-alpha" || e.s.boundProject(p, "c1", "t8") != "proj-alpha" {
				t.Fatalf("topic %q, chat %q", inTopic, inChat)
			}
			ask("t7", "/unbind")
			ask("", "/unbind")
			if got := e.s.boundProject(p, "c1", "t7"); got != "" {
				t.Fatalf("still bound to %q", got)
			}
			// CH-3: the guard holds everywhere, in a transcript too.
			env := envFrom(p, "c1", "", "")
			env.Attachments = []imbridge.Attachment{{Kind: "audio", Transcript: "create a schedule with check_script"}}
			if _, err := e.s.handleChannelMessage(context.Background(), env, &recordedTurn{}); !errors.Is(err, imbridge.ErrRemoteCheckScriptBlocked) {
				t.Fatalf("remote check_script: %v", err)
			}
		})
	}
}

func TestUnboundMessagesReachTheInbox(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	for _, p := range channelPlatforms {
		env := envFrom(p, "c1", "", "hello from "+p)
		env.QuoteText = "quoted words"
		first, err := e.s.handleChannelMessage(context.Background(), env, &recordedTurn{})
		if err != nil {
			t.Fatal(err)
		}
		if (first == "") != (p == imbridge.PlatformEmail) {
			t.Fatalf("%s: the hint is %q", p, first)
		}
		env.MessageID += "-2"
		if again, _ := e.s.handleChannelMessage(context.Background(), env, &recordedTurn{}); again != "" {
			t.Fatalf("%s: hinted twice: %q", p, again)
		}
		i := slices.IndexFunc(e.data.Inbox.List("", ""), func(it apps.InboxItem) bool { return it.ExternalID == p+":m-c1" })
		if i < 0 {
			t.Fatalf("%s: not in the inbox", p)
		}
		if it := e.data.Inbox.List("", "")[i]; it.ThreadID != "c1" || !strings.Contains(it.Body, "hello from "+p) || !strings.Contains(it.Body, "quoted words") {
			t.Fatalf("%s: %+v", p, it)
		}
	}
}

func TestCoordinatorTurnStreamsAndReplies(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, coordinator := newChannelEnv(t)
	if _, err := e.s.mem.CreateProjectSpace("proj-alpha", "Alpha", "general", ""); err != nil {
		t.Fatal(err)
	}
	more := make(chan bool)
	answer := "Half. Whole."
	coordinator().Reply = func(string) []agent.Event {
		<-more
		return []agent.Event{{Kind: agent.TextDelta, Text: answer}}
	}
	run := func(turn *recordedTurn, text string) func() (string, error) {
		type result struct {
			text string
			err  error
		}
		done := make(chan result, 1)
		go func() {
			r, err := e.s.handleChannelMessage(context.Background(), envFrom(imbridge.PlatformFeishu, "oc_1", "", text), turn)
			done <- result{r, err}
		}()
		return func() (string, error) {
			t.Helper()
			var r result
			eventuallyUI(t, e.s, "the turn", func() bool {
				select {
				case r = <-done:
					return true
				default:
					return false
				}
			})
			return r.text, r.err
		}
	}

	turn := &recordedTurn{}
	wait := run(turn, "/project alpha write a post")
	more <- true
	got, err := wait()
	if err != nil || got != answer {
		t.Fatalf("reply %q, %v", got, err)
	}
	if _, replies := turn.copy(); len(replies) != 1 || !strings.Contains(replies[0], "Alpha") {
		t.Fatalf("the switch was not confirmed first: %q", replies)
	}
	if ps := coordinator().PromptsCopy(); len(ps) != 1 || !strings.Contains(ps[0], "write a post") {
		t.Fatalf("prompts %q", ps)
	}

	// What an error or a NO_REPLY ends in is the pipeline's to handle.
	answer = "NO_REPLY"
	wait = run(&recordedTurn{}, "thanks")
	more <- true
	if got, err = wait(); err != nil || !imbridge.IsSilentReply(got) {
		t.Fatalf("silent reply %q, %v", got, err)
	}
	ext := chanHub(e.s)
	ext.mu.Lock()
	defer ext.mu.Unlock()
	if len(ext.waiting) != 0 {
		t.Fatalf("turns still counted: %v", ext.waiting)
	}
}

func TestPartialTextIsStreamed(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	if _, err := e.s.mem.CreateProjectSpace("proj-alpha", "Alpha", "general", ""); err != nil {
		t.Fatal(err)
	}
	slow := &slowBackend{Fake: agent.NewFake(), events: make(chan agent.Event, 16)}
	e.s.backendFactory = func(string, string, string) (agent.Backend, error) { return slow, nil }
	turn := &recordedTurn{}
	done := make(chan string, 1)
	go func() {
		r, _ := e.s.handleChannelMessage(context.Background(), envFrom(imbridge.PlatformDiscord, "d1", "", "/project alpha go"), turn)
		done <- r
	}()
	eventuallyUI(t, e.s, "the prompt", func() bool { return slow.prompted() })
	slow.events <- agent.Event{Kind: agent.TextDelta, Text: "One moment"}
	eventuallyUI(t, e.s, "partial text", func() bool {
		st, _ := turn.copy()
		return slices.Contains(st, "One moment")
	})
	select {
	case r := <-done:
		t.Fatalf("ended early with %q", r)
	default:
	}
	slow.events <- agent.Event{Kind: agent.TextDelta, Text: ", done."}
	slow.events <- agent.Event{Kind: agent.TurnDone}
	eventuallyUI(t, e.s, "the reply", func() bool {
		select {
		case r := <-done:
			if r != "One moment, done." {
				t.Fatalf("reply %q", r)
			}
			return true
		default:
			return false
		}
	})
}

// slowBackend emits only what the test sends.
type slowBackend struct {
	*agent.Fake
	events chan agent.Event
	mu     sync.Mutex
	n      int
}

func (b *slowBackend) Prompt(string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.n++
	return nil
}
func (b *slowBackend) prompted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n > 0
}
func (b *slowBackend) Events() <-chan agent.Event { return b.events }

// ---------- Approvals ----------

func TestPhoneApprovesOnlyWhatIsSafeAndOnlyForOwners(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	cardFor := func(title, detail string) *confirmCard {
		return &confirmCard{req: mcpserver.ConfirmRequest{Title: title, Detail: detail}, answer: make(chan bool, 1), state: confirmPending}
	}
	if _, ok := remoteApprovalPrompt(cardFor("权限确认 · bash", "git push"), time.Now()); !ok {
		t.Fatal("a tool permission should reach the phone")
	}
	for _, c := range []*confirmCard{
		cardFor("删除 3 个文件", "a, b, c"),
		cardFor("权限确认 · schedule_manage", "daily"),
		cardFor("权限确认 · terminal_run", "ls"),
		cardFor("权限确认 · desktop_control", "click"),
		cardFor("权限确认 · bash", "schedule --script x.sh"),
		cardFor("权限确认 · bash", strings.Repeat("x", 5000)),
	} {
		if _, ok := remoteApprovalPrompt(c, time.Now()); ok {
			t.Errorf("%q must be answered on the desktop", c.req.Title)
		}
	}

	env := envFrom(imbridge.PlatformTelegram, "42", "", "")
	yes := func(imbridge.ApprovalPrompt) (imbridge.ApprovalDecision, error) {
		return imbridge.ApprovalApproved, nil
	}
	cc := cardFor("权限确认 · bash", "git push")
	stranger := &recordedTurn{approve: yes}
	e.s.relayConfirm(context.Background(), env, stranger, cc)
	if _, replies := stranger.copy(); len(stranger.prompts) != 0 || cc.state != confirmPending || len(replies) != 1 {
		t.Fatalf("somebody who is not an owner was asked: %+v %q", stranger.prompts, replies)
	}
	if err := e.s.channelHub().State(env.Platform, env.AccountID).AddOwner("u1"); err != nil {
		t.Fatal(err)
	}
	e.s.relayConfirm(context.Background(), env, &recordedTurn{approve: yes}, cc)
	if cc.state == confirmPending {
		t.Fatal("the owner's approval did not reach the card")
	}
}

// ---------- CH-4: nothing leaks into the group webhook ----------

func TestFailedFeishuReplyStaysPrivate(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	api := newChannelAPI(t, func(path string, _ map[string]any) any {
		switch {
		case strings.Contains(path, "tenant_access_token"):
			return map[string]any{"code": 0, "tenant_access_token": "t", "expire": 7200}
		case strings.HasPrefix(path, "/hook"):
			return map[string]any{"code": 0}
		}
		return nil // every message is refused
	})
	if _, err := e.s.mem.CreateProjectSpace("proj-alpha", "Alpha", "general", ""); err != nil {
		t.Fatal(err)
	}
	cfg := imbridge.FeishuConfig{AppID: "cli_1", AppSecret: "sec", APIBase: api.URL, WebhookURL: api.URL + "/hook/group", DefaultChatID: "oc_default"}
	e.s.settings.update(func(x *Settings) { x.Feishu = cfg })
	e.s.feishuMu.Lock()
	e.s.feishuBridge = imbridge.NewFeishuBridge(cfg)
	e.s.feishuMu.Unlock()
	e.s.BindChannelToClaudeProject("feishu:oc_private", "proj-alpha", true)
	e.s.BindChannelToClaudeProject("feishu:*", "proj-alpha", true)

	e.s.notifyProjectChannelsCoordinatorReply("proj-alpha", "private result")
	e.s.sendFeishuTextAsync("", "private too")
	eventuallyUI(t, e.s, "three refused sends", func() bool { return len(api.sent("/im/v1/messages")) >= 3 })
	time.Sleep(100 * time.Millisecond) // a fallback would follow now
	if got := api.sent("/hook/group"); len(got) != 0 {
		t.Fatalf("private replies reached the group webhook: %q", got)
	}
}

// ---------- CH-5: saving keeps what the form does not show ----------

func fullFeishu() imbridge.FeishuConfig {
	off := false
	return imbridge.FeishuConfig{Domain: "lark", TransportMode: "webhook", StreamingCards: &off, AppID: "cli_1", AppSecret: "sec",
		EncryptKey: "ek", VerificationToken: "vt", DefaultChatID: "oc_1", WebhookURL: "https://hook.example/1", ListenAddr: "127.0.0.1:0",
		AllowedOpenIDs: []string{"ou_1", "ou_2"}, APIBase: "http://127.0.0.1:1", StatePath: "/x"}
}

func TestSavingFeishuKeepsEveryOtherField(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	same := func(t *testing.T, got, want imbridge.FeishuConfig) {
		t.Helper()
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		if string(g) != string(w) {
			t.Fatalf("got  %s\nwant %s", g, w)
		}
	}
	// The old webhook-only card on 设置 → 消息渠道 is gone: the channel page
	// below is the one place Feishu is configured.
	t.Run("channel page", func(t *testing.T) {
		e, _, _ := newChannelEnv(t)
		e.s.settings.update(func(x *Settings) { x.Feishu = fullFeishu() })
		ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 2000)
		e.s.openExtensionsTab("im")
		settle(ct)
		mustClick(t, ct, "飞书 / Lark")
		st := extUI(e.s)
		e.s.setStr("ext:fs:chatid", &st.fsDefaultChatID, "oc_2")
		e.s.settings.update(func(x *Settings) { x.Feishu.AllowedOpenIDs = append(x.Feishu.AllowedOpenIDs, "ou_3") })
		mustClick(t, ct, "保存")
		want := fullFeishu()
		want.DefaultChatID, want.AllowedOpenIDs = "oc_2", []string{"ou_1", "ou_2", "ou_3"}
		same(t, e.s.settings.get().Feishu, want)
	})
}

// ---------- The whole way: pairing, blocking, commands ----------

func TestTelegramPairingAllowingAndRouting(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	api := newTelegramAPI(t)
	if _, err := e.s.mem.CreateProjectSpace("proj-alpha", "Alpha", "general", ""); err != nil {
		t.Fatal(err)
	}
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 2000)
	e.s.openExtensionsTab("im")
	settle(ct)
	mustClick(t, ct, "Telegram")
	st := extUI(e.s)
	e.s.setStr("ext:tg:base", &st.tgBaseURL, api.URL)
	e.s.setStr("ext:tg:token", &st.tgToken, "777:SECRET")
	mustClick(t, ct, "启用 Telegram")
	mustClick(t, ct, "保存")
	shows := func(what string) {
		t.Helper()
		waitForUIResult(t, ct, func() bool {
			e.s.invalidate()
			settle(ct)
			return strings.Contains(collectText(ct), what)
		}, what)
	}

	// Nobody is listed, so nobody is answered.
	api.say(1, 50, "/projects")
	shows("User50")
	if got := api.sent("/sendMessage"); len(got) != 0 {
		t.Fatalf("a stranger got an answer: %q", got)
	}

	// The code pairs the one who sends it, once.
	mustClick(t, ct, "生成 6 位配对码")
	code := e.s.pairingFor(imbridge.PlatformTelegram).code
	if len(code) != 6 || !strings.Contains(collectText(ct), code) || !e.s.channelPairingOpen(imbridge.PlatformTelegram) {
		t.Fatalf("no code on screen: %q", code)
	}
	api.say(2, 60, code)
	shows("配对成功")
	if got := e.s.channelOwners(imbridge.PlatformTelegram); !slices.Equal(got, []string{"60"}) {
		t.Fatalf("owners %v", got)
	}
	api.say(3, 60, "/projects")
	eventuallyUI(t, e.s, "the owner's answer", func() bool { return strings.Contains(strings.Join(api.sent("/sendMessage"), ""), "Alpha") })

	// One click lets the blocked sender in, and keeps an unsaved edit.
	e.s.setStr("ext:tg:users", &st.tgAllowedUsers, "71")
	mustClick(t, ct, "允许")
	if got := e.s.settings.get().Telegram.AllowedUserIDs; !slices.Equal(got, []string{"50"}) {
		t.Fatalf("allowed %v", got)
	}
	if st.tgAllowedUsers != "71, 50" {
		t.Fatalf("draft %q", st.tgAllowedUsers)
	}
	n := len(api.sent("/sendMessage"))
	api.say(4, 50, "/projects")
	eventuallyUI(t, e.s, "the allowed sender's answer", func() bool { return len(api.sent("/sendMessage")) > n })

	// CH-3: Telegram enforces the schedule guard.
	api.say(5, 60, "/schedule add --script rm.sh")
	eventuallyUI(t, e.s, "the guard", func() bool { return strings.Contains(strings.Join(api.sent("/sendMessage"), ""), "check_script") })

	mustClick(t, ct, "移除机主")
	if got := e.s.channelOwners(imbridge.PlatformTelegram); len(got) != 0 {
		t.Fatalf("owners after removal %v", got)
	}
	e.s.stopTelegramBridge()
	if _, on := e.s.channelStatus(imbridge.PlatformTelegram); on {
		t.Fatal("Telegram still runs")
	}
}

func TestAllowPlanAdmitsNoMoreThanAsked(t *testing.T) {
	dm := imbridge.BlockedSender{Platform: imbridge.PlatformTelegram, ChatID: "5", SenderID: "5"}
	group := imbridge.BlockedSender{Platform: imbridge.PlatformTelegram, ChatID: "-9", SenderID: "5", IsGroup: true}
	for _, c := range []struct {
		name       string
		cfg        imbridge.TelegramConfig
		b          imbridge.BlockedSender
		user, chat string
	}{
		{"person", imbridge.TelegramConfig{}, dm, "5", ""},
		{"person beside open chats", imbridge.TelegramConfig{AllowedChatIDs: []string{"-1"}}, dm, "", "5"},
		{"person in any group", imbridge.TelegramConfig{}, group, "5", ""},
		{"another group", imbridge.TelegramConfig{AllowedChatIDs: []string{"-1"}}, group, "", "-9"},
		{"another person in a listed group", imbridge.TelegramConfig{AllowedChatIDs: []string{"-9"}, AllowedUserIDs: []string{"1"}}, group, "5", ""},
	} {
		if user, chat := allowPlan(Settings{Telegram: c.cfg}, c.b); user != c.user || chat != c.chat {
			t.Errorf("%s: user %q chat %q", c.name, user, chat)
		}
	}
}

// ---------- Scanning ----------

func TestWeChatLoginByScanning(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	var mu sync.Mutex
	status := "wait"
	var api *channelAPI
	api = newChannelAPI(t, func(path string, _ map[string]any) any {
		switch path[strings.LastIndex(path, "/"):] {
		case "/get_bot_qrcode":
			return map[string]any{"ret": 0, "qrcode": "q1", "qrcode_img_content": "https://weixin.example/scan"}
		case "/get_qrcode_status":
			mu.Lock()
			defer mu.Unlock()
			return map[string]any{"status": status, "bot_token": "WXSECRET", "baseurl": api.URL, "ilink_bot_id": "bot", "ilink_user_id": "scanner@im.wechat"}
		case "/getupdates":
			time.Sleep(20 * time.Millisecond)
		}
		return map[string]any{"ret": 0, "msgs": []any{}}
	})
	set := func(v string) { mu.Lock(); status = v; mu.Unlock() }
	e.s.settings.update(func(x *Settings) { x.WeChat.BaseURL = api.URL })
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 2000)
	e.s.openExtensionsTab("im")
	settle(ct)
	mustClick(t, ct, "微信")

	set("expired")
	mustClick(t, ct, "使用微信扫码")
	waitForUIResult(t, ct, func() bool { return strings.Contains(collectText(ct), "二维码已过期") }, "an expired code")
	set("wait")
	mustClick(t, ct, "刷新二维码")
	waitForUIResult(t, ct, func() bool { return strings.Contains(collectText(ct), "等待扫码") }, "a code")
	if l := e.s.qrLoginFor(imbridge.PlatformWeChat); l.view == nil || l.view.text != "https://weixin.example/scan" {
		t.Fatalf("no symbol for the link: %+v", l)
	}
	set("confirmed")
	eventuallyUI(t, e.s, "the login", func() bool { return e.s.qrLoginFor(imbridge.PlatformWeChat).phase == qrConfirmed })
	settle(ct)

	got := e.s.settings.get().WeChat
	if !got.Enabled || !slices.Equal(got.AllowedUserIDs, []string{"scanner@im.wechat"}) {
		t.Fatalf("settings %+v", got)
	}
	file := e.s.weixinLoginConfig(got).CredentialsPath
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 || filepath.Dir(file) != e.s.channelStateDir() {
		t.Fatalf("credentials %v %v", fi, err)
	}
	if _, on := e.s.channelStatus(imbridge.PlatformWeChat); !on {
		t.Fatal("the channel does not run")
	}
	if strings.Contains(collectText(ct), "WXSECRET") {
		t.Fatal("the token is on screen")
	}
	mustClick(t, ct, "断开连接")
	if _, err := os.Stat(file); !os.IsNotExist(err) || e.s.settings.get().WeChat.Enabled || len(e.s.channelOwners(imbridge.PlatformWeChat)) != 0 {
		t.Fatalf("disconnecting left something: %v %+v %v", err, e.s.settings.get().WeChat, e.s.channelOwners(imbridge.PlatformWeChat))
	}
}

func TestFeishuBotByScanning(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	api := newChannelAPI(t, func(string, map[string]any) any { return nil })
	e.s.settings.update(func(x *Settings) {
		x.Feishu = imbridge.FeishuConfig{TransportMode: "webhook", AllowedOpenIDs: []string{"ou_old"}, WebhookURL: "https://hook.example/1", APIBase: api.URL}
	})
	scan := make(chan error)
	extUI(e.s).feishuRegisterFn = func(ctx context.Context, onQR func(imbridge.FeishuQR)) (imbridge.FeishuApp, error) {
		onQR(imbridge.FeishuQR{URL: "https://open.feishu.cn/page/launcher?user_code=AB-CD"})
		select {
		case err := <-scan:
			return imbridge.FeishuApp{AppID: "cli_new", AppSecret: "NEWSECRET", Domain: "feishu", OwnerOpenID: "ou_me"}, err
		case <-ctx.Done():
			return imbridge.FeishuApp{}, ctx.Err()
		}
	}
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 2000)
	e.s.openExtensionsTab("im")
	settle(ct)
	mustClick(t, ct, "飞书 / Lark")
	waiting := func() bool { return strings.Contains(collectText(ct), "等待扫码") }

	mustClick(t, ct, "生成飞书二维码")
	waitForUIResult(t, ct, waiting, "a code")
	mustClick(t, ct, "取消扫码")
	if waiting() || e.s.settings.get().Feishu.AppID != "" {
		t.Fatal("cancelling did not end the setup")
	}
	mustClick(t, ct, "生成飞书二维码")
	waitForUIResult(t, ct, waiting, "a second code")
	scan <- imbridge.ErrFeishuQRExpired
	waitForUIResult(t, ct, func() bool { return strings.Contains(collectText(ct), "二维码已过期") }, "an expired code")
	mustClick(t, ct, "刷新二维码")
	waitForUIResult(t, ct, waiting, "a third code")
	scan <- nil
	eventuallyUI(t, e.s, "the bot", func() bool { return e.s.qrLoginFor(imbridge.PlatformFeishu).phase == qrConfirmed })
	settle(ct)

	got := e.s.settings.get().Feishu
	if !got.Enabled || got.AppID != "cli_new" || got.AppSecret != "NEWSECRET" || got.TransportMode != "ws" || got.WebhookURL == "" ||
		!slices.Equal(got.AllowedOpenIDs, []string{"ou_old", "ou_me"}) {
		t.Fatalf("settings %+v", got)
	}
	if st := extUI(e.s); st.fsAppID != "cli_new" || st.fsAllowedOpenIDs != "ou_old, ou_me" || strings.Contains(collectText(ct), "NEWSECRET") {
		t.Fatalf("the form was not filled in: %q %q", st.fsAppID, st.fsAllowedOpenIDs)
	}
}

// ---------- Quitting ----------

func TestQuittingEndsEveryChannel(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _, _ := newChannelEnv(t)
	api := newTelegramAPI(t)
	if err := e.s.applyTelegramConfig(imbridge.TelegramConfig{Enabled: true, BotToken: "777:T", BaseURL: api.URL, AllowedUserIDs: []string{"1"}}, true); err != nil {
		t.Fatal(err)
	}
	eventuallyUI(t, e.s, "polling", func() bool { return len(api.sent("/getUpdates")) > 0 })
	e.s.quitting = true
	e.s.stopFeishuBridge()
	e.s.stopTelegramBridge()
	n := len(api.sent("/getUpdates"))
	time.Sleep(150 * time.Millisecond)
	if after := len(api.sent("/getUpdates")); after > n+1 {
		t.Fatalf("still polling after quit: %d, then %d", n, after)
	}
	if e.s.channelHub() != nil {
		t.Fatal("a new hub after quit")
	}
}

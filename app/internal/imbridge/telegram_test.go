package imbridge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const tgToken = "777:AAverysecrettoken"

// fakeTelegram serves updates as Telegram does: those from the offset on.
type fakeTelegram struct {
	*fakeAPI
	mu      sync.Mutex
	updates []map[string]any
	offset  int64
	nextID  atomic.Int64
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	f := &fakeTelegram{fakeAPI: newFakeAPI(t)}
	ok := func(v any) map[string]any { return map[string]any{"ok": true, "result": v} }
	f.json("/getMe", ok(map[string]any{"id": 777, "is_bot": true, "username": "LiteBot", "first_name": "Lite"}))
	for _, m := range []string{"/sendChatAction", "/answerCallbackQuery", "/deleteMessage", "/deleteWebhook", "/editMessageText"} {
		f.json(m, ok(true))
	}
	f.on("/sendMessage", func(w http.ResponseWriter, _ apiCall) {
		writeJSON(w, 200, ok(map[string]any{"message_id": 1000 + f.nextID.Add(1)}))
	})
	f.on("/getUpdates", func(w http.ResponseWriter, c apiCall) {
		off, _ := c.Body["offset"].(float64)
		f.mu.Lock()
		f.offset = int64(off)
		out := []map[string]any{}
		for _, u := range f.updates {
			if int64(u["update_id"].(int)) >= f.offset {
				out = append(out, u)
			}
		}
		f.mu.Unlock()
		if len(out) == 0 {
			time.Sleep(5 * time.Millisecond)
		}
		writeJSON(w, 200, ok(out))
	})
	return f
}

func (f *fakeTelegram) push(us ...map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, us...)
}

func (f *fakeTelegram) confirmed() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.offset
}

func (f *fakeTelegram) bridge(cfg TelegramConfig) *TelegramBridge {
	cfg.BotToken, cfg.BaseURL = tgToken, f.URL
	b := NewTelegramBridge(cfg)
	b.backoffMin, b.backoffMax = time.Millisecond, 5*time.Millisecond
	b.albumWait, b.draftEvery = 40*time.Millisecond, time.Millisecond
	return b
}

type tgm = map[string]any

func tgUser(id int) tgm { return tgm{"id": id, "first_name": "U"} }

func tgMsg(update, id, from int, text string, more tgm) tgm {
	m := tgm{"message_id": id, "from": tgUser(from), "chat": tgm{"id": from, "type": "private"}, "text": text}
	for k, v := range more {
		m[k] = v
	}
	return tgm{"update_id": update, "message": m}
}

func TestTelegramNeverShowsItsToken(t *testing.T) {
	b := NewTelegramBridge(TelegramConfig{BotToken: tgToken, BaseURL: "http://127.0.0.1:1", AllowedUserIDs: []string{"1"}})
	b.backoffMin = time.Hour
	_, err := b.TestConnection(context.Background())
	_, err2 := b.SendMessage(context.Background(), "1", "x")
	_, _, err3 := b.GetUpdates(context.Background(), 0, 0)
	for _, e := range []error{err, err2, err3} {
		if e == nil || strings.Contains(e.Error(), "secret") {
			t.Fatalf("error %v", e)
		}
	}
	_ = b.Start(context.Background(), nil)
	defer b.Close()
	eventually(t, "an error", func() bool { return b.Status().LastError != "" })
	if s := b.Status().LastError; strings.Contains(s, "secret") {
		t.Fatal(s)
	}
	// Echoed by the server, too.
	f := newFakeAPI(t)
	f.on("/getMe", func(w http.ResponseWriter, _ apiCall) {
		writeJSON(w, 404, tgm{"ok": false, "error_code": 404, "description": "no bot" + tgToken})
	})
	b2 := NewTelegramBridge(TelegramConfig{BotToken: tgToken, BaseURL: f.URL})
	_, _ = b2.TestConnection(context.Background())
	if s := b2.Status().LastError; s == "" || strings.Contains(s, "secret") {
		t.Fatal(s)
	}
}

func TestTelegramLegacyStartIsFailClosed(t *testing.T) {
	f := newFakeTelegram(t)
	f.push(tgMsg(5, 1, 42, "hello", nil))
	b := f.bridge(TelegramConfig{})
	got := make(chan TelegramInboundMessage, 1)
	if err := b.Start(context.Background(), func(m TelegramInboundMessage) { got <- m }); err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	eventually(t, "the refused update to be confirmed", func() bool { return f.confirmed() == 6 })
	never(t, got, "message without an allowlist")
	if s := b.Status().LastError; !strings.Contains(s, "42") {
		t.Fatalf("the status should name the refused chat: %q", s)
	}
}

func TestTelegramTopicsMentionsAndReplies(t *testing.T) {
	f := newFakeTelegram(t)
	forum := tgm{"id": -100, "type": "supergroup", "is_forum": true}
	topic := func(id int, more tgm) tgm {
		m := tgm{"chat": forum, "message_thread_id": id, "is_topic_message": true,
			"reply_to_message": tgm{"message_id": id, "from": tgUser(777), "forum_topic_created": tgm{"name": "T"}}}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	mention := []tgm{{"type": "mention", "offset": 3, "length": 8}}
	f.push(
		// In a topic nobody spoke to the bot, though the topic "reply" is to it.
		tgMsg(1, 11, 5, "just chatting", topic(9, nil)),
		// The offset counts UTF-16 units: the emoji is two.
		tgMsg(2, 12, 5, "😀 @LiteBot hi", topic(9, tgm{"entities": mention})),
		tgMsg(3, 13, 5, "and you?", tgm{"chat": forum, "message_thread_id": 77,
			"reply_to_message": tgm{"message_id": 8, "from": tgm{"id": 777, "is_bot": true}, "text": "I said"}}),
		tgMsg(4, 14, 5, "to another bot", tgm{"chat": forum, "reply_to_message": tgm{"message_id": 8, "from": tgUser(778)}}),
		tgm{"update_id": 5, "message": tgm{"message_id": 15, "from": tgm{"id": 5, "is_bot": true}, "chat": tgm{"id": 5, "type": "private"}, "text": "I am a bot"}},
	)
	got := make(chan InboundEnvelope, 8)
	b := f.bridge(TelegramConfig{})
	startOn(t, b, AccessPolicy{Users: []string{"5"}}, func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		got <- env
		return "answer", nil
	})
	envs := map[string]InboundEnvelope{}
	for range 2 {
		e := recv(t, got, "a message")
		envs[e.RawMeta["message_id"]] = e
	}
	never(t, got, "message not meant for the bot")
	if e := envs["12"]; e.ThreadID != "9" || e.ChatID != "-100" || e.Text != "😀 hi" || e.QuoteText != "" {
		t.Fatalf("topic message %+v", e)
	}
	if e := envs["13"]; e.ThreadID != "" || e.QuoteText != "I said" {
		t.Fatalf("a reply chain is no topic: %+v", e)
	}
	eventually(t, "two answers", func() bool { return len(f.got("/sendMessage")) == 2 })
	threads := map[any]any{}
	for _, c := range f.got("/sendMessage") {
		threads[c.Body["reply_parameters"].(tgm)["message_id"]] = c.Body["message_thread_id"]
	}
	if threads[12.0] != 9.0 || threads[13.0] != nil {
		t.Fatalf("answers went to %v", threads)
	}
	req := f.got("/getUpdates")[0].Body["allowed_updates"]
	if raw, _ := json.Marshal(req); string(raw) != `["message","callback_query","message_reaction"]` {
		t.Fatalf("allowed_updates %s", raw)
	}
}

func TestTelegramGroupsOfUntrustedInviters(t *testing.T) {
	f := newFakeTelegram(t)
	add := func(update, chat, by int) tgm {
		return tgMsg(update, update, by, "", tgm{"chat": tgm{"id": chat, "type": "group"}, "new_chat_members": []tgm{tgUser(777)}})
	}
	say := func(update, chat int) tgm {
		return tgMsg(update, update, 5, "/go@LiteBot", tgm{"chat": tgm{"id": chat, "type": "group"},
			"entities": []tgm{{"type": "bot_command", "offset": 0, "length": 11}}})
	}
	f.push(add(1, -1, 666), say(2, -1), add(3, -2, 5), say(4, -2), say(5, -3))
	got := make(chan InboundEnvelope, 8)
	startOn(t, f.bridge(TelegramConfig{}), AccessPolicy{Users: []string{"5"}}, collect(got))
	chats := []string{recv(t, got, "a message").ChatID, recv(t, got, "a message").ChatID}
	slices.Sort(chats)
	if !slices.Equal(chats, []string{"-2", "-3"}) {
		t.Fatalf("answered in %q", chats)
	}
	never(t, got, "message from a group a stranger set up")
}

func TestTelegramAlbumsAndFiles(t *testing.T) {
	f := newFakeTelegram(t)
	f.on("/getFile", func(w http.ResponseWriter, c apiCall) {
		writeJSON(w, 200, tgm{"ok": true, "result": tgm{"file_path": "files/" + c.Body["file_id"].(string)}})
	})
	for _, id := range []string{"p1", "p2", "v"} {
		f.on("GET /files/"+id, func(w http.ResponseWriter, _ apiCall) { _, _ = w.Write([]byte("data-" + id)) })
	}
	photo := func(id string) tgm {
		return tgm{"media_group_id": "g", "text": "", "photo": []tgm{{"file_id": "small"}, {"file_id": id}}}
	}
	second := photo("p2")
	second["caption"] = "two pictures"
	f.push(tgMsg(1, 1, 5, "", photo("p1")), tgMsg(2, 2, 5, "", second),
		tgMsg(3, 3, 6, "", tgm{"voice": tgm{"file_id": "v", "mime_type": "audio/ogg"}}),
		tgMsg(4, 4, 7, "", tgm{"document": tgm{"file_id": "huge", "file_size": 21 << 20, "file_name": "../../etc/passwd"}}))
	got := make(chan InboundEnvelope, 8)
	startOn(t, f.bridge(TelegramConfig{}), AccessPolicy{Users: []string{"5", "6", "7"}}, collect(got))
	by := map[string]InboundEnvelope{}
	for range 3 {
		e := recv(t, got, "a message")
		by[e.SenderID] = e
	}
	never(t, got, "second half of an album")
	if e := by["5"]; e.Text != "two pictures" || len(e.Attachments) != 2 || string(e.Attachments[0].Data) != "data-p1" || string(e.Attachments[1].Data) != "data-p2" {
		t.Fatalf("album %+v", e)
	}
	if a := by["6"].Attachments; len(a) != 1 || a[0].Kind != AttachmentAudio || string(a[0].Data) != "data-v" {
		t.Fatalf("voice %+v", a)
	}
	a := by["7"].Attachments[0]
	if a.Error == "" || a.Data != nil || strings.ContainsAny(a.Name, "/\\") {
		t.Fatalf("huge file %+v", a)
	}
	for _, c := range f.got("/getFile") {
		if c.Body["file_id"] == "huge" || c.Body["file_id"] == "small" {
			t.Fatalf("asked for %v", c.Body["file_id"])
		}
	}
	eventually(t, "all confirmed", func() bool { return f.confirmed() == 5 })
}

func TestTelegramOffsetFollowsHandledMessages(t *testing.T) {
	f := newFakeTelegram(t)
	f.push(tgMsg(10, 1, 5, "slow", nil), tgMsg(11, 1, 6, "quick", nil))
	release, quick := make(chan struct{}), make(chan struct{})
	b := f.bridge(TelegramConfig{PollIntervalSec: 1})
	var runs atomic.Int32
	startOn(t, b, AccessPolicy{Users: []string{"5", "6"}}, func(_ context.Context, env InboundEnvelope, _ *Turn) (string, error) {
		runs.Add(1)
		if env.Text == "slow" {
			<-release
		} else {
			close(quick)
		}
		return "", nil
	})
	recv(t, quick, "the quick message")
	polls := len(f.got("/getUpdates"))
	eventually(t, "more polls during the turn", func() bool { return len(f.got("/getUpdates")) >= polls+1 })
	if o := f.confirmed(); o > 10 {
		t.Fatalf("offset %d confirms a message still being handled", o)
	}
	close(release)
	eventually(t, "both confirmed", func() bool { return f.confirmed() == 12 })
	if runs.Load() != 2 {
		t.Fatalf("%d turns for two messages", runs.Load())
	}
}

func TestTelegramPollErrors(t *testing.T) {
	answer := func(code int, more tgm) func(http.ResponseWriter, apiCall) {
		return func(w http.ResponseWriter, _ apiCall) {
			time.Sleep(time.Millisecond)
			writeJSON(w, code, tgm{"ok": false, "error_code": code, "description": http.StatusText(code), "parameters": more})
		}
	}
	t.Run("401 stops", func(t *testing.T) {
		f := newFakeTelegram(t)
		f.on("/getUpdates", answer(401, nil))
		b := f.bridge(TelegramConfig{})
		_ = b.Start(context.Background(), nil)
		eventually(t, "the loop to stop", func() bool { return !b.Status().Running })
		if n := len(f.got("/getUpdates")); n != 1 || b.Status().LastError == "" {
			t.Fatalf("%d polls, status %+v", n, b.Status())
		}
	})
	t.Run("409 explains and goes on", func(t *testing.T) {
		f := newFakeTelegram(t)
		f.on("/getUpdates", answer(409, nil))
		b := f.bridge(TelegramConfig{DeleteWebhook: true})
		_ = b.Start(context.Background(), nil)
		defer b.Close()
		eventually(t, "retries", func() bool { return len(f.got("/getUpdates")) >= 3 })
		if s := b.Status(); !s.Running || !strings.Contains(s.LastError, "another program") {
			t.Fatalf("status %+v", s)
		}
		if len(f.got("/deleteWebhook")) != 1 {
			t.Fatal("the webhook was not removed")
		}
	})
	t.Run("429 waits as told", func(t *testing.T) {
		f := newFakeTelegram(t)
		f.on("/getUpdates", answer(429, tgm{"retry_after": 30}))
		b := f.bridge(TelegramConfig{})
		_ = b.Start(context.Background(), nil)
		eventually(t, "a poll", func() bool { return len(f.got("/getUpdates")) == 1 })
		time.Sleep(40 * time.Millisecond)
		if n := len(f.got("/getUpdates")); n != 1 {
			t.Fatalf("%d polls inside retry_after", n)
		}
		_ = b.Close()
	})
	t.Run("quick restarts", func(t *testing.T) {
		b := newFakeTelegram(t).bridge(TelegramConfig{})
		for range 20 {
			_ = b.Start(context.Background(), nil)
			go b.Close()
		}
		_ = b.Close()
		_ = b.Start(context.Background(), nil)
		defer b.Close()
		eventually(t, "it to run", func() bool { return b.ChannelStatus().Connected || b.Start(context.Background(), nil) != nil })
	})
}

func TestTelegramStreamsADraft(t *testing.T) {
	f := newFakeTelegram(t)
	b := f.bridge(TelegramConfig{})
	d := b.StreamMessage("5", TelegramSendOptions{ThreadID: 9})
	d.Update("Hel")
	eventually(t, "the draft", func() bool { return len(f.got("/sendMessage")) == 1 })
	d.Update("Hello **wor")
	eventually(t, "an edit", func() bool { return len(f.got("/editMessageText")) >= 1 })
	r := d.Finish(context.Background(), "Hello **world**")
	if r.Outcome != SendOutcomeSent || len(f.got("/sendMessage")) != 1 {
		t.Fatalf("%+v after %d sends", r, len(f.got("/sendMessage")))
	}
	first := f.got("/sendMessage")[0].Body
	if first["message_thread_id"] != 9.0 || !strings.HasPrefix(first["text"].(string), "Hel") {
		t.Fatalf("draft %v", first)
	}
	edits := f.got("/editMessageText")
	last := edits[len(edits)-1].Body
	if last["text"] != "Hello <b>world</b>" || last["parse_mode"] != "HTML" || last["message_id"] != 1001.0 {
		t.Fatalf("final edit %v", last)
	}
	d.Update("late")
	time.Sleep(10 * time.Millisecond)
	if len(f.got("/editMessageText")) != len(edits) {
		t.Fatal("an update after the end was shown")
	}

	// A reply that outgrows one message goes on in a second.
	d = b.StreamMessage("5", TelegramSendOptions{})
	d.Update("start")
	eventually(t, "the second draft", func() bool { return len(f.got("/sendMessage")) == 2 })
	if r := d.Finish(context.Background(), strings.Repeat("word ", 1200)); r.Outcome != SendOutcomeSent || len(f.got("/sendMessage")) != 3 {
		t.Fatalf("%+v after %d sends", r, len(f.got("/sendMessage")))
	}
	// A turn that ends in silence takes its draft back.
	d = b.StreamMessage("5", TelegramSendOptions{})
	d.Update("thinking")
	eventually(t, "the third draft", func() bool { return len(f.got("/sendMessage")) == 4 })
	d.Discard(context.Background())
	if len(f.got("/deleteMessage")) != 1 {
		t.Fatal("the draft was left behind")
	}
}

func TestTelegramRichFallsBackToPlain(t *testing.T) {
	f := newFakeTelegram(t)
	f.on("/sendMessage", func(w http.ResponseWriter, c apiCall) {
		if c.Body["parse_mode"] != nil {
			writeJSON(w, 400, tgm{"ok": false, "error_code": 400, "description": "Bad Request: can't parse entities: x"})
			return
		}
		writeJSON(w, 200, tgm{"ok": true, "result": tgm{"message_id": 7}})
	})
	id, err := f.bridge(TelegramConfig{}).SendMessage(context.Background(), "5", "**bold**")
	calls := f.got("/sendMessage")
	if err != nil || id != 7 || len(calls) != 2 || calls[1].Body["text"] != "**bold**" {
		t.Fatalf("id %d, err %v, calls %d", id, err, len(calls))
	}
	// A refusal for another reason is reported, not repeated.
	f.on("/sendMessage", func(w http.ResponseWriter, _ apiCall) {
		writeJSON(w, 403, tgm{"ok": false, "error_code": 403, "description": "Forbidden: bot was blocked by the user"})
	})
	r := f.bridge(TelegramConfig{}).SendMessageWith(context.Background(), "5", "**bold**", TelegramSendOptions{})
	var ae *apiError
	if r.Outcome != SendOutcomeFailed || !errors.As(r.Err, &ae) || len(f.got("/sendMessage")) != 3 {
		t.Fatalf("%+v", r)
	}
}

func TestTelegramApprovalButtons(t *testing.T) {
	f := newFakeTelegram(t)
	b := f.bridge(TelegramConfig{PollIntervalSec: 1})
	decided := make(chan ApprovalDecision, 1)
	startOn(t, b, AccessPolicy{Users: []string{"5"}}, func(ctx context.Context, _ InboundEnvelope, turn *Turn) (string, error) {
		d, err := turn.Approve(ctx, ApprovalPrompt{Title: "Delete?", Detail: "```\nrm\n```"})
		decided <- d
		return "", err
	})
	f.push(tgMsg(1, 1, 5, "clean up", nil))
	eventually(t, "the buttons", func() bool { return len(f.got("/sendMessage")) == 1 })
	kb := f.got("/sendMessage")[0].Body["reply_markup"].(tgm)["inline_keyboard"].([]any)[0].([]any)
	data := kb[0].(tgm)["callback_data"].(string)
	if len(data) > 64 {
		t.Fatalf("callback data of %d bytes", len(data))
	}
	press := func(update, from int) tgm {
		return tgm{"update_id": update, "callback_query": tgm{"id": "q", "from": tgUser(from), "data": data,
			"message": tgm{"message_id": 1001, "chat": tgm{"id": 5, "type": "private"}}}}
	}
	f.push(press(2, 666))
	eventually(t, "the stranger's answer", func() bool { return len(f.got("/answerCallbackQuery")) == 1 })
	never(t, decided, "decision by a stranger")
	f.push(press(3, 5))
	if d := recv(t, decided, "the decision"); d != ApprovalApproved {
		t.Fatal(d)
	}
	eventually(t, "the buttons to go", func() bool { return len(f.got("/editMessageText")) == 1 })
}

func TestTelegramReactions(t *testing.T) {
	f := newFakeTelegram(t)
	b := f.bridge(TelegramConfig{AllowedUserIDs: []string{"5"}})
	got := make(chan TelegramReaction, 2)
	b.OnReaction = func(r TelegramReaction) { got <- r }
	react := func(u, from int) tgm {
		return tgm{"update_id": u, "message_reaction": tgm{"chat": tgm{"id": from, "type": "private"}, "message_id": 3,
			"user": tgUser(from), "new_reaction": []tgm{{"type": "emoji", "emoji": "👍"}}}}
	}
	f.push(react(1, 6), react(2, 5))
	_ = b.Start(context.Background(), nil)
	defer b.Close()
	if r := recv(t, got, "a reaction"); r.SenderID != 5 || !slices.Equal(r.Emojis, []string{"👍"}) {
		t.Fatalf("%+v", r)
	}
	never(t, got, "stranger's reaction")
}

func TestTelegramHTML(t *testing.T) {
	for md, want := range map[string]string{
		"a **b** *c* ~~d~~ `e<f`":           "a <b>b</b> <i>c</i> <s>d</s> <code>e&lt;f</code>",
		"# Title #":                         "<b>Title</b>",
		"- one\n* two":                      "• one\n• two",
		"[x](https://e.com/a?b=1&c=2)":      `<a href="https://e.com/a?b=1&amp;c=2">x</a>`,
		"[x](javascript:alert(1))":          "[x](javascript:alert(1))",
		"```go\nif a < b {}\n```":           `<pre><code class="language-go">if a &lt; b {}</code></pre>`,
		"> quoted **x**\n> more":            "<blockquote>quoted <b>x</b>\nmore</blockquote>",
		"snake_case_name and __init__.py":   "snake_case_name and __init__.py",
		"2 * 3 * 4":                         "2 * 3 * 4",
		"**bold *nested* end**":             "<b>bold <i>nested</i> end</b>",
		"unclosed **bold":                   "unclosed **bold",
		"`**not bold**`":                    "<code>**not bold**</code>",
		`\*literal\*`:                       "*literal*",
		"```\nnever closed <b>":             "<pre>never closed &lt;b&gt;</pre>",
		"| a | b |\n|---|---|\n| 1 | <2> |": "<pre>| a | b |\n|---|---|\n| 1 | &lt;2&gt; |</pre>",
	} {
		if got, _ := telegramHTML(md); got != want {
			t.Errorf("%q\n got %q\nwant %q", md, got, want)
		}
	}
	if _, rich := telegramHTML("plain a<b text"); rich {
		t.Error("plain text needs no formatting")
	}
}

func TestTelegramTurnStreamsLive(t *testing.T) {
	f := newFakeTelegram(t)
	step := make(chan struct{})
	b := f.bridge(TelegramConfig{PollIntervalSec: 1})
	startOn(t, b, AccessPolicy{Users: []string{"5"}}, func(_ context.Context, env InboundEnvelope, turn *Turn) (string, error) {
		turn.Stream("NO") // could still become NO_REPLY
		if env.Text == "quiet" {
			return "NO_REPLY", nil
		}
		turn.Stream("Now I")
		<-step
		turn.Stream("Now I know")
		return "Now I know it.", nil
	})
	f.push(tgMsg(1, 1, 5, "go", nil))
	eventually(t, "the draft", func() bool { return len(f.got("/sendMessage")) == 1 })
	if s := f.got("/sendMessage")[0].Body["text"].(string); !strings.HasPrefix(s, "Now I") {
		t.Fatalf("draft %q", s)
	}
	close(step)
	eventually(t, "the final text", func() bool {
		e := f.got("/editMessageText")
		return len(e) > 0 && e[len(e)-1].Body["text"] == "Now I know it."
	})
	f.push(tgMsg(2, 2, 5, "quiet", nil))
	eventually(t, "the quiet turn", func() bool { return f.confirmed() == 3 })
	if n := len(f.got("/sendMessage")); n != 1 {
		t.Fatalf("%d messages for one answer", n)
	}
	off := false
	if f.bridge(TelegramConfig{StreamingDrafts: &off}).OpenDraft(InboundEnvelope{}) != nil {
		t.Fatal("drafts are switched off")
	}
}

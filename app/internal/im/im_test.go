package im_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentlite/internal/im"
	"agentlite/internal/passport"
	"agentlite/internal/serve"
)

// ---------- Helpers ----------

// front is a real server behind a listener that can go down and that keeps
// what clients sent.
type front struct {
	srv  *serve.Server
	web  *httptest.Server
	down atomic.Bool

	mu   sync.Mutex
	sent strings.Builder
}

func (f *front) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.down.Load() {
		panic(http.ErrAbortHandler) // the connection breaks
	}
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.sent.WriteString(r.URL.String() + "\n" + string(raw) + "\n")
	f.mu.Unlock()
	r.Body = io.NopCloser(bytes.NewReader(raw))
	f.srv.Handler().ServeHTTP(w, r)
}

func (f *front) traffic() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sent.String()
}

func newFront(t *testing.T, name string, lanOnly, secure bool) *front {
	t.Helper()
	srv, err := serve.New(serve.Options{DataDir: t.TempDir(), Listen: "127.0.0.1:0", Name: name, FakeAgent: true, LANOnly: lanOnly, Logf: func(string, ...any) {}})
	if err != nil {
		t.Fatal(err)
	}
	f := &front{srv: srv}
	if secure {
		f.web = httptest.NewTLSServer(f)
	} else {
		f.web = httptest.NewServer(f)
	}
	t.Cleanup(func() {
		f.web.Close()
		_ = srv.Stop()
	})
	return f
}

func (f *front) id() string { return f.srv.Meta().ServerID }

func person(t *testing.T, name, handle string) *passport.Passport {
	t.Helper()
	dir := t.TempDir()
	if _, err := passport.LoadOrCreate(dir); err != nil {
		t.Fatal(err)
	}
	pp, err := passport.SaveProfile(dir, name, handle, "")
	if err != nil {
		t.Fatal(err)
	}
	return pp
}

// account gives pp an account on f.
func (f *front) account(t *testing.T, pp *passport.Passport) im.HostConn {
	t.Helper()
	res, err := f.srv.EnsureLocalAdmin(serve.LocalAdmin{
		DisplayName: pp.DisplayName, Handle: pp.PreferredHandle, DeviceID: pp.DeviceID, DeviceName: "test", PersonID: pp.PersonID, DevicePubKey: pp.DevicePub,
	})
	if err != nil {
		t.Fatal(err)
	}
	return im.HostConn{ServerID: f.id(), BaseURL: f.web.URL, Token: res.Token, UID: res.UID, Handle: res.Handle, DisplayName: res.DisplayName, PersonID: pp.PersonID}
}

// device is a person's app.
func device(t *testing.T, pp *passport.Passport, primary *im.HostConn, peers ...im.HostConn) *im.Service {
	t.Helper()
	s, err := im.NewService(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.SetLocalPassport(pp.PersonID, pp.PreferredHandle, pp.DisplayName, pp.AvatarColor)
	s.SetHosts(primary, peers)
	return s
}

func syncAll(t *testing.T, devices ...*im.Service) {
	t.Helper()
	for _, d := range devices {
		if err := d.SyncAll(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func say(t *testing.T, s *im.Service, convID string, req im.SendMessageRequest) im.Message {
	t.Helper()
	m, err := s.SendMessage(context.Background(), convID, req)
	if err != nil {
		t.Fatalf("SendMessage(%+v): %v", req, err)
	}
	return m
}

func messages(t *testing.T, s *im.Service, convID, lane string) []im.Message {
	t.Helper()
	list, err := s.ListMessages(convID, lane, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func contact(t *testing.T, s *im.Service, query string) im.Contact {
	t.Helper()
	c, ok, err := s.ResolveContact(query)
	if err != nil || !ok {
		t.Fatalf("ResolveContact(%q) = %v, %v", query, ok, err)
	}
	return c
}

// pair is two people on one team server with an open DM.
type pair struct {
	team            *front
	luPP, meiPP     *passport.Passport
	luHost, meiHost im.HostConn
	lu, mei         *im.Service
	dm              im.Conversation
}

func newPair(t *testing.T) *pair {
	t.Helper()
	p := &pair{team: newFront(t, "Team", false, false), luPP: person(t, "Lu", "lu"), meiPP: person(t, "Mei", "mei")}
	p.luHost, p.meiHost = p.team.account(t, p.luPP), p.team.account(t, p.meiPP)
	p.lu, p.mei = device(t, p.luPP, &p.luHost), device(t, p.meiPP, &p.meiHost)
	syncAll(t, p.lu)
	var err error
	if p.dm, err = p.lu.OpenOrCreateDM(context.Background(), "@mei", ""); err != nil {
		t.Fatal(err)
	}
	syncAll(t, p.mei)
	return p
}

// ---------- Knocks ----------

func TestKnockSealing(t *testing.T) {
	pp := person(t, "Lu", "lu")
	now := time.Now()
	req, key, err := im.NewKnockRequest(pp, "srv-1", now)
	if err != nil {
		t.Fatal(err)
	}
	info, err := im.VerifyKnockRequest(req, "srv-1", now)
	if err != nil || info.PersonID != pp.PersonID {
		t.Fatalf("VerifyKnockRequest = %+v, %v", info, err)
	}
	if _, err := im.VerifyKnockRequest(req, "srv-2", now); err == nil {
		t.Error("a knock verifies at another host")
	}
	if _, err := im.VerifyKnockRequest(req, "srv-1", now.Add(time.Hour)); err == nil {
		t.Error("an old knock verifies")
	}
	other, otherKey, err := im.NewKnockRequest(pp, "srv-1", now)
	if err != nil {
		t.Fatal(err)
	}
	swapped := req
	swapped.EphemeralX25519 = other.EphemeralX25519
	if _, err := im.VerifyKnockRequest(swapped, "srv-1", now); err == nil {
		t.Error("a knock verifies with another key")
	}
	swapped.Nonce = other.Nonce
	if _, err := im.VerifyKnockRequest(swapped, "srv-1", now); err == nil {
		t.Error("a knock verifies with another nonce")
	}

	rec := im.ContactKnockRecord{ID: "knock-1"}
	if rec.HostX25519, rec.SealedToken, rec.SealNonce, err = im.SealKnockToken(rec.ID, req.EphemeralX25519, "secret"); err != nil {
		t.Fatal(err)
	}
	if tok, err := im.OpenKnockToken(key, rec); err != nil || tok != "secret" {
		t.Fatalf("OpenKnockToken = %q, %v", tok, err)
	}
	if _, err := im.OpenKnockToken(otherKey, rec); err == nil {
		t.Error("another key opens the token")
	}
	rec.ID = "knock-2"
	if _, err := im.OpenKnockToken(key, rec); err == nil {
		t.Error("the token opens under another knock")
	}
}

func TestLANKnockAndDualHostRouting(t *testing.T) {
	ctx := context.Background()
	luPP, meiPP := person(t, "Lu", "lu"), person(t, "Mei", "mei")

	// Mei's own LAN host.
	lan := newFront(t, "Mei's Mac", true, true)
	fp := passport.CertFingerprint(lan.web.Certificate().Raw)
	if _, _, err := lan.srv.UpsertLocalOwnerForIM(meiPP.PersonID, "mei", "Mei"); err != nil {
		t.Fatal(err)
	}

	lu := device(t, luPP, nil)
	lu.UpsertDiscoveredLANPeer(meiPP.PersonID, "mei", "Mei", "192.168.1.9:19882", lan.id(), fp)
	lu.UpsertDiscoveredLANPeer(luPP.PersonID, "lu", "Lu", "192.168.1.8:19882", "self", "")
	if list, err := lu.ListContacts(); err != nil || len(list) != 1 || list[0].Trust != im.TrustDiscovered {
		t.Fatalf("contacts = %+v, %v", list, err)
	}

	wrong := "sha256:" + strings.Repeat("0", 64)
	if _, err := lu.KnockLANContact(ctx, lan.web.URL, wrong, luPP, "", "", ""); !errors.Is(err, im.ErrHostOffline) {
		t.Fatalf("a knock past the wrong pin: %v", err)
	}
	knock := func() im.ContactKnockRecord {
		t.Helper()
		rec, err := lu.KnockLANContact(ctx, lan.web.URL, fp, luPP, "hi, it's Lu", "", "")
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	rec := knock()
	if c := contact(t, lu, "@mei"); c.Trust != im.TrustPendingOut || c.KnockID != rec.ID {
		t.Fatalf("after knocking: %+v", c)
	}
	if got, err := lu.PollOutboundKnocks(ctx); err != nil || len(got) != 0 {
		t.Fatalf("pending poll = %+v, %v", got, err)
	}
	if _, err := lan.srv.DecideIMKnock(rec.ID, false); err != nil {
		t.Fatal(err)
	}
	if got, err := lu.PollOutboundKnocks(ctx); err != nil || len(got) != 0 {
		t.Fatalf("denied poll = %+v, %v", got, err)
	}
	if c := contact(t, lu, "@mei"); c.Trust != im.TrustDiscovered {
		t.Fatalf("after a denial: %+v", c)
	}

	if _, err := lan.srv.DecideIMKnock(knock().ID, true); err != nil {
		t.Fatal(err)
	}
	got, err := lu.PollOutboundKnocks(ctx)
	if err != nil || len(got) != 1 || got[0].Token == "" || got[0].PersonID != meiPP.PersonID || got[0].TLSFingerprint != fp {
		t.Fatalf("approved poll = %+v, %v", got, err)
	}
	if again, err := lu.PollOutboundKnocks(ctx); err != nil || len(again) != 0 {
		t.Fatalf("an approval came twice: %+v, %v", again, err)
	}
	syncAll(t, lu)
	if c := contact(t, lu, meiPP.PersonID); c.Trust != im.TrustAccepted || c.Route != "lan" || c.LANServerID != lan.id() {
		t.Fatalf("LAN contact = %+v", c)
	}

	// Now both are on a team server too: one contact, routed through it.
	team := newFront(t, "Team", false, false)
	luTeam := team.account(t, luPP)
	team.account(t, meiPP)
	_, peers := lu.Hosts()
	lu.SetHosts(&luTeam, peers)
	syncAll(t, lu)
	list, err := lu.ListContacts()
	if err != nil || len(list) != 1 || list[0].Route != "server" || list[0].ServerID != team.id() || list[0].LANServerID != lan.id() {
		t.Fatalf("contacts on two hosts = %+v, %v", list, err)
	}
	viaTeam, err := lu.OpenOrCreateDM(ctx, "@mei", "")
	if err != nil || viaTeam.HomeServerID != team.id() || viaTeam.HomeRoute != "server" {
		t.Fatalf("DM = %+v, %v", viaTeam, err)
	}

	// The team server goes away: the LAN takes over.
	team.down.Store(true)
	if err := lu.SyncAll(ctx); !errors.Is(err, im.ErrHostOffline) {
		t.Fatalf("sync with the team server down: %v", err)
	}
	if c := contact(t, lu, "@mei"); c.Route != "lan" {
		t.Fatalf("route with the team server down = %+v", c)
	}
	viaLAN, err := lu.OpenOrCreateDM(ctx, "@mei", "")
	if err != nil || viaLAN.HomeServerID != lan.id() || viaLAN.HomeRoute != "lan" {
		t.Fatalf("DM with the team server down = %+v, %v", viaLAN, err)
	}
	if m := say(t, lu, viaLAN.ID, im.SendMessageRequest{Body: "over the LAN"}); m.Seq != 1 || m.DeliveryState != "" {
		t.Fatalf("message = %+v", m)
	}
	group, err := lu.CreateGroup(ctx, "LAN party", lan.id(), []string{"@mei"}, nil)
	if err != nil || group.HomeServerID != lan.id() || len(group.Members) != 2 {
		t.Fatalf("LAN group = %+v, %v", group, err)
	}

	// With both down, the DM that exists can still be opened and written to.
	lan.down.Store(true)
	conv, err := lu.OpenOrCreateDM(ctx, "@mei", "")
	if err != nil || conv.ID != viaTeam.ID {
		t.Fatalf("DM with everything down = %+v, %v", conv, err)
	}
}

// ---------- Messages ----------

func TestOfflineOutbox(t *testing.T) {
	ctx := context.Background()
	p := newPair(t)
	var got []im.Message
	p.mei.SetOnIncomingMessages(func(_ im.Conversation, msgs []im.Message) { got = append(got, msgs...) })

	p.team.down.Store(true)
	one := say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "one"})
	say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "two"})
	if one.DeliveryState != "queued" || one.MsgID == "" || one.SenderName != "Lu" {
		t.Fatalf("provisional message = %+v", one)
	}
	if list := messages(t, p.lu, p.dm.ID, ""); len(list) != 2 || list[1].Body != "two" || list[1].DeliveryState != "queued" {
		t.Fatalf("offline list = %+v", list)
	}
	if _, err := p.lu.SendMessage(ctx, p.dm.ID, im.SendMessageRequest{Body: "auto", SenderKind: im.SenderAssistant}); !errors.Is(err, im.ErrHostOffline) {
		t.Fatalf("an assistant's message while offline: %v", err)
	}

	// Back online: what is queued goes before what is sent now.
	p.team.down.Store(false)
	three := say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "three"})
	if three.Seq != 3 {
		t.Fatalf("third message has seq %d", three.Seq)
	}
	again := say(t, p.lu, p.dm.ID, im.SendMessageRequest{MsgID: one.MsgID, Body: "one"})
	if again.Seq != 1 {
		t.Fatalf("sending a msg_id again gave seq %d", again.Seq)
	}
	syncAll(t, p.lu, p.mei, p.mei)
	for name, s := range map[string]*im.Service{"lu": p.lu, "mei": p.mei} {
		list := messages(t, s, p.dm.ID, "chat")
		if len(list) != 3 {
			t.Fatalf("%s has %+v", name, list)
		}
		for i, want := range []string{"one", "two", "three"} {
			if list[i].Body != want || list[i].DeliveryState != "" || list[i].Seq != int64(i+1) {
				t.Errorf("%s: message %d = %+v", name, i, list[i])
			}
		}
	}
	if len(got) != 3 {
		t.Fatalf("mei was told of %d messages", len(got))
	}
}

func TestQueuedMessagesGoOutWithASync(t *testing.T) {
	p := newPair(t)
	p.team.down.Store(true)
	say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "later"})
	p.team.down.Store(false)
	if err := p.lu.SyncHost(context.Background(), p.team.id(), p.dm.ID); err != nil {
		t.Fatal(err)
	}
	if list := messages(t, p.lu, p.dm.ID, ""); len(list) != 1 || list[0].Seq != 1 || list[0].DeliveryState != "" {
		t.Fatalf("after the sync: %+v", list)
	}
}

func TestMarkReadOffline(t *testing.T) {
	p := newPair(t)
	last := say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "read me"})
	syncAll(t, p.mei)
	if c, _, _ := p.mei.GetConversation(p.dm.ID); c.UnreadCount != 1 {
		t.Fatalf("unread = %d", c.UnreadCount)
	}
	p.team.down.Store(true)
	if err := p.mei.MarkRead(context.Background(), p.dm.ID, last.Seq); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := p.mei.GetConversation(p.dm.ID); c.UnreadCount != 0 {
		t.Fatalf("unread after reading offline = %d", c.UnreadCount)
	}
	p.team.down.Store(false)
	syncAll(t, p.mei)
	// Another device of Mei's learns it from the server.
	other := device(t, p.meiPP, &p.meiHost)
	syncAll(t, other)
	if c, ok, _ := other.GetConversation(p.dm.ID); !ok || c.UnreadCount != 0 || c.ReadSeq != last.Seq {
		t.Fatalf("on another device: %+v", c)
	}
}

func TestHopLimitThroughTheClient(t *testing.T) {
	p := newPair(t)
	msg := say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "start"})
	for hop := 1; hop <= im.MaxHop; hop++ {
		who := []*im.Service{p.lu, p.mei}[hop%2]
		msg = say(t, who, p.dm.ID, im.SendMessageRequest{Body: "auto", SenderKind: im.SenderAssistant, Lane: im.LaneExchange, ReplyTo: msg.MsgID})
		if msg.Hop != hop {
			t.Fatalf("hop = %d, want %d", msg.Hop, hop)
		}
	}
	_, err := p.lu.SendMessage(context.Background(), p.dm.ID, im.SendMessageRequest{Body: "auto", SenderKind: im.SenderAssistant, ReplyTo: msg.MsgID})
	var he *im.HostError
	if !errors.As(err, &he) || he.Status != http.StatusUnprocessableEntity {
		t.Fatalf("one hop too many: %v", err)
	}
}

func TestExchangeSummariesCollapse(t *testing.T) {
	p := newPair(t)
	summary := func(state string) {
		say(t, p.lu, p.dm.ID, im.SendMessageRequest{Kind: im.MsgExchangeSummary, SenderKind: im.SenderAssistant, Body: state,
			Exchange: &im.ExchangeMeta{ExchangeID: "ex-1", Goal: "lunch", State: state}})
	}
	summary(im.ExchangeOpen)
	syncAll(t, p.mei)
	say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "meanwhile"})
	summary(im.ExchangeSettled)
	syncAll(t, p.mei)
	list := messages(t, p.mei, p.dm.ID, "chat")
	if len(list) != 2 || list[0].Exchange == nil || list[0].Exchange.State != im.ExchangeSettled || list[1].Body != "meanwhile" {
		t.Fatalf("timeline = %+v", list)
	}
}

func TestGroupsBotsAndFilters(t *testing.T) {
	ctx := context.Background()
	p := newPair(t)
	p.mei.SetExposedBots([]im.ExposedBotCard{{BotID: "bot-1", Name: "Coder", Handle: "coder"}})
	syncAll(t, p.mei, p.lu)
	mei := contact(t, p.lu, "Mei")
	if len(mei.ExposedBots) != 1 {
		t.Fatalf("mei's contact = %+v", mei)
	}
	group, err := p.lu.CreateGroup(ctx, "Launch", "", []string{mei.Key}, []im.Member{{Kind: "bot", UID: mei.ServerUID, BotID: "bot-1"}})
	if err != nil || len(group.Members) != 3 {
		t.Fatalf("CreateGroup = %+v, %v", group, err)
	}
	if m := say(t, p.lu, group.ID, im.SendMessageRequest{Body: "hello"}); len(m.WakeTargets) != 0 {
		t.Fatalf("wakes %v", m.WakeTargets)
	}
	if m := say(t, p.lu, group.ID, im.SendMessageRequest{Body: "@coder go", Mentions: []string{"@coder"}}); len(m.WakeTargets) != 1 {
		t.Fatalf("wakes %v", m.WakeTargets)
	}
	if _, err := p.lu.OpenOrCreateDM(ctx, "@mei", "bot-1"); err != nil {
		t.Fatal(err)
	}
	for filter, want := range map[string]int{"": 3, "all": 3, "people": 1, "dm": 1, "bots": 1, "groups": 1} {
		if list, err := p.lu.ListConversations(filter); err != nil || len(list) != want {
			t.Errorf("ListConversations(%q) = %d, %v; want %d", filter, len(list), err, want)
		}
	}
	if group, err = p.lu.UpdateGroupMembers(ctx, group.ID, im.UpdateMembersRequest{RemoveUIDs: []string{mei.ServerUID}}); err != nil || len(group.Members) != 1 {
		t.Fatalf("UpdateGroupMembers = %+v, %v", group, err)
	}

	if err := p.lu.SetContactTrust(mei.Key, im.TrustBlocked); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := p.lu.GetConversation(p.dm.ID); !c.Muted {
		t.Error("the DM with a blocked contact is not muted")
	}
	if _, err := p.lu.OpenOrCreateDM(ctx, mei.Key, ""); err == nil {
		t.Error("a DM with a blocked contact was opened")
	}
}

// ---------- Whisper Secretary ----------

func TestWhisperDraftsStayLocalAndGoStale(t *testing.T) {
	ctx := context.Background()
	p := newPair(t)
	const secret = "WHISPER-SECRET"
	calls := 0
	p.mei.SetTriageDraftFunc(func(_ context.Context, _ im.Conversation, unread []im.Message) (string, string, string, string, error) {
		calls++
		return im.TriageDecide, fmt.Sprintf("%s %d unread", secret, len(unread)), secret + " reply", secret + " fact", nil
	})

	say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "周五几点开会？"})
	syncAll(t, p.mei)
	snap, err := p.mei.RunTriage(ctx, p.dm.ID)
	if err != nil || calls != 1 || snap.DecideCount != 1 || len(snap.Items) != 1 || snap.Items[0].Outdated || snap.Items[0].ConvTitle != "Lu" {
		t.Fatalf("triage = %+v, %v (%d calls)", snap, err, calls)
	}
	c, _, err := p.mei.GetConversation(p.dm.ID)
	if err != nil || !c.HasDraft || c.UnreadCount != 1 || c.ReadSeq != 0 {
		t.Fatalf("triage changed what is read: %+v, %v", c, err)
	}
	if _, err := p.mei.RunTriage(ctx, ""); err != nil || calls != 1 {
		t.Fatalf("the same messages were triaged twice (%d calls), %v", calls, err)
	}

	say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "改到周六可以吗？"})
	syncAll(t, p.mei)
	stale, ok, err := p.mei.GetWhisperDraft(p.dm.ID)
	if err != nil || !ok || !stale.Outdated || stale.BasedOnSeq != 1 {
		t.Fatalf("draft after a new message = %+v, %v", stale, err)
	}
	if snap, err = p.mei.RunTriage(ctx, p.dm.ID); err != nil || calls != 2 || snap.Items[0].Outdated || snap.Items[0].BasedOnSeq != 2 {
		t.Fatalf("second triage = %+v, %v", snap, err)
	}
	// A slow writer cannot put the older draft back.
	if err := p.mei.SaveWhisperDraft(stale); err != nil {
		t.Fatal(err)
	}
	if d, _, _ := p.mei.GetWhisperDraft(p.dm.ID); d.BasedOnSeq != 2 {
		t.Fatalf("an older draft replaced a newer one: %+v", d)
	}

	if err := p.mei.DismissWhisperDraft(p.dm.ID); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := p.mei.GetConversation(p.dm.ID); c.HasDraft {
		t.Error("a dismissed draft still shows")
	}
	if snap, err = p.mei.GetSecretarySnapshot(); err != nil || len(snap.Items) != 0 {
		t.Fatalf("snapshot after dismissing = %+v, %v", snap, err)
	}

	say(t, p.mei, p.dm.ID, im.SendMessageRequest{Body: "我看一下"})
	syncAll(t, p.mei, p.lu)
	if strings.Contains(p.team.traffic(), secret) {
		t.Fatal("a whispered draft was sent to the server")
	}
	if _, ok, _ := p.lu.GetWhisperDraft(p.dm.ID); ok {
		t.Fatal("the other side has the draft")
	}
}

func TestTriageWithoutAModelAndFailures(t *testing.T) {
	ctx := context.Background()
	p := newPair(t)
	say(t, p.lu, p.dm.ID, im.SendMessageRequest{Body: "are you around?"})
	syncAll(t, p.mei)
	p.mei.SetTriageDraftFunc(func(context.Context, im.Conversation, []im.Message) (string, string, string, string, error) {
		return "", "", "", "", errors.New("model down")
	})
	if snap, err := p.mei.RunTriage(ctx, p.dm.ID); err == nil || len(snap.Items) != 0 {
		t.Fatalf("a failed triage = %+v, %v", snap, err)
	}
	p.mei.SetTriageDraftFunc(nil)
	snap, err := p.mei.RunTriage(ctx, p.dm.ID)
	if err != nil || snap.ReplyCount != 1 || snap.Items[0].Summary != "Lu: are you around?" || snap.Items[0].DraftReply != "" {
		t.Fatalf("fallback triage = %+v, %v", snap, err)
	}
}

func TestShouldFlagMessageL0(t *testing.T) {
	dm := im.Conversation{ID: "dm-1", Kind: im.ConvDM}
	group := im.Conversation{ID: "g-1", Kind: im.ConvGroup}
	muted := dm
	muted.Muted = true
	text := func(body string) im.Message {
		return im.Message{Lane: im.LaneChat, Kind: im.MsgText, SenderUID: "u-2", SenderPersonID: "p-2", Body: body}
	}
	with := func(m im.Message, edit func(*im.Message)) im.Message { edit(&m); return m }
	for _, tc := range []struct {
		name    string
		conv    im.Conversation
		msg     im.Message
		focused string
		want    bool
	}{
		{"dm", dm, text("the build is green"), "", true},
		{"group chatter", group, text("the build is green"), "", false},
		{"group question", group, text("谁在？"), "", true},
		{"mention", group, text("@leo fyi"), "", true},
		{"mention before Chinese", group, text("@leo看这里"), "", true},
		{"longer handle", group, text("@leonard fyi"), "", false},
		{"scheduling", group, text("明天开会"), "", true},
		{"collab card", group, with(text(""), func(m *im.Message) { m.Collab = &im.CollabCard{Title: "Plan"} }), "", true},
		{"own uid", dm, with(text("hi"), func(m *im.Message) { m.SenderUID = "u-1" }), "", false},
		{"own person", dm, with(text("hi"), func(m *im.Message) { m.SenderPersonID = "p-1" }), "", false},
		{"exchange lane", dm, with(text("hi"), func(m *im.Message) { m.Lane = im.LaneExchange }), "", false},
		{"system", dm, with(text("hi"), func(m *im.Message) { m.Kind = im.MsgSystem }), "", false},
		{"pass", dm, text("[PASS]"), "", false},
		{"muted", muted, text("hi?"), "", false},
		{"focused", dm, text("hi?"), "dm-1", false},
		{"ok", dm, text("OK!"), "", false},
		{"好的", dm, text("好的。"), "", false},
		{"收到", dm, text("收到"), "", false},
		{"嗯", dm, text("嗯"), "", false},
		{"👍", dm, text("👍"), "", false},
		{"👌", dm, text("👌"), "", false},
	} {
		if got := im.ShouldFlagMessageL0(tc.conv, tc.msg, "u-1", "p-1", "leo", tc.focused); got != tc.want {
			t.Errorf("%s: flagged = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestBusyAndConsults(t *testing.T) {
	s := device(t, person(t, "Lu", "lu"), nil)
	if s.GetBusyConfig().Enabled {
		t.Fatal("busy by default")
	}
	if err := s.SetBusyConfig(im.BusyAutoReplyConfig{Enabled: true, StatusNote: "deep work", Until: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if b := s.GetBusyConfig(); !b.Enabled || b.StatusNote != "deep work" {
		t.Fatalf("busy = %+v", b)
	}
	if err := s.SetBusyConfig(im.BusyAutoReplyConfig{Enabled: true, Until: time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if s.GetBusyConfig().Enabled {
		t.Error("still busy after Until")
	}

	for _, q := range []string{"free on Friday?", "free on Saturday?"} {
		if err := s.PutLiaisonConsult(im.LiaisonConsultPrompt{ExchangeID: "ex-1", Question: q}); err != nil {
			t.Fatal(err)
		}
	}
	if list, err := s.ListLiaisonConsults(); err != nil || len(list) != 1 || list[0].Question != "free on Saturday?" {
		t.Fatalf("consults = %+v, %v", list, err)
	}
	if err := s.DeleteLiaisonConsult("ex-1"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.ListLiaisonConsults(); err != nil || len(list) != 0 {
		t.Fatalf("consults after deletion = %+v, %v", list, err)
	}
}

// ---------- Races ----------

func TestConcurrentUse(t *testing.T) {
	ctx := context.Background()
	p := newPair(t)
	var told atomic.Int64
	p.mei.SetOnIncomingMessages(func(c im.Conversation, msgs []im.Message) {
		told.Add(int64(len(msgs)))
		_, _ = p.mei.RunTriage(ctx, c.ID)
	})
	p.mei.SetOnChange(func() { _, _ = p.mei.ListConversations("") })

	const n = 12
	var wg sync.WaitGroup
	run := func(fn func(i int) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range n {
				if err := fn(i); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	run(func(i int) error {
		_, err := p.lu.SendMessage(ctx, p.dm.ID, im.SendMessageRequest{Body: fmt.Sprintf("question %d?", i)})
		return err
	})
	for range 2 {
		run(func(int) error { return p.mei.SyncAll(ctx) })
	}
	run(func(i int) error {
		p.mei.SetFocusedConversation("")
		p.mei.SetExposedBots([]im.ExposedBotCard{{BotID: "bot-1", Name: fmt.Sprintf("Bot %d", i), Handle: "bot"}})
		_, err := p.mei.ListContacts()
		return err
	})
	run(func(int) error { _, err := p.mei.GetSecretarySnapshot(); return err })
	wg.Wait()

	syncAll(t, p.mei)
	if got := len(messages(t, p.mei, p.dm.ID, "chat")); got != n {
		t.Fatalf("mei has %d of %d messages", got, n)
	}
	if told.Load() != n {
		t.Fatalf("mei was told of %d of %d messages", told.Load(), n)
	}
}

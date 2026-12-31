package serve

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/im"
	"agentlite/internal/passport"
)

// onBothHosts runs a test on a team server and on a LAN host.
func onBothHosts(t *testing.T, fn func(t *testing.T, srv *Server)) {
	t.Run("team", func(t *testing.T) { fn(t, newTestServer(t, t.TempDir())) })
	t.Run("lan", func(t *testing.T) { fn(t, newLANServer(t, "Leo's Mac")) })
}

func imUserOf(t *testing.T, srv *Server, by control.ServerRedeemResponse, name, handle string) control.ServerRedeemResponse {
	t.Helper()
	code := mustInvite(t, srv, InviteRequest{CreatedBy: by.UID})
	return redeem(t, srv, control.ServerRedeemRequest{Code: code, DisplayName: name, Handle: handle})
}

func imDo(t *testing.T, srv *Server, who control.ServerRedeemResponse, method, path string, in, out any) {
	t.Helper()
	if out != nil {
		reflect.ValueOf(out).Elem().SetZero() // the answer leaves out empty fields
	}
	if st := call(t, nil, method, srv.LocalURL()+"/v2/im"+path, who.Token, in, out); st != http.StatusOK {
		t.Fatalf("%s %s as @%s: HTTP %d", method, path, who.Handle, st)
	}
}

func imWant(t *testing.T, srv *Server, who control.ServerRedeemResponse, status int, method, path string, in any) {
	t.Helper()
	if st := call(t, nil, method, srv.LocalURL()+"/v2/im"+path, who.Token, in, nil); st != status {
		t.Fatalf("%s %s as @%s: HTTP %d, want %d", method, path, who.Handle, st, status)
	}
}

func imConvOf(t *testing.T, srv *Server, who control.ServerRedeemResponse, convID string) im.Conversation {
	t.Helper()
	var list im.ConversationsResponse
	imDo(t, srv, who, http.MethodGet, "/conversations", nil, &list)
	for _, c := range list.Conversations {
		if c.ID == convID {
			return c
		}
	}
	t.Fatalf("@%s does not see conversation %s", who.Handle, convID)
	return im.Conversation{}
}

func TestIMDirectMessages(t *testing.T) {
	onBothHosts(t, func(t *testing.T, srv *Server) {
		leo := hostOf(t, srv)
		mei := imUserOf(t, srv, leo, "Mei", "mei")
		eve := imUserOf(t, srv, leo, "Eve", "eve")
		w := watch(t, srv, mei.Token)

		var dm, again im.Conversation
		imDo(t, srv, leo, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerUID: "@mei"}, &dm)
		imDo(t, srv, mei, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerUID: leo.UID}, &again)
		if dm.ID == "" || again.ID != dm.ID {
			t.Fatalf("a DM is not idempotent: %q and %q", dm.ID, again.ID)
		}
		if dm.Title != "Mei" || again.Title != "Leo" {
			t.Fatalf("titles = %q, %q; want the other side's name", dm.Title, again.Title)
		}
		eventually(t, "mei to hear of the DM", func() bool { return w.sawChange(wire.KindIM, dm.ID) })
		imWant(t, srv, leo, http.StatusBadRequest, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerUID: leo.UID})

		path := "/conversations/" + dm.ID
		var first, repeat im.Message
		send := im.SendMessageRequest{MsgID: "m-1", Body: "hello"}
		imDo(t, srv, leo, http.MethodPost, path+"/messages", send, &first)
		imDo(t, srv, leo, http.MethodPost, path+"/messages", send, &repeat)
		if first.Seq != 1 || repeat.Seq != 1 || first.Hop != 0 || first.SenderKind != im.SenderPerson {
			t.Fatalf("message = %+v, repeated = %+v", first, repeat)
		}
		if n := countRows(t, srv, `SELECT COUNT(*) FROM im_messages`); n != 1 {
			t.Fatalf("%d rows for one msg_id", n)
		}
		imWant(t, srv, mei, http.StatusConflict, http.MethodPost, path+"/messages", send)

		if c := imConvOf(t, srv, mei, dm.ID); c.UnreadCount != 1 || c.LastPreview != "hello" {
			t.Fatalf("mei sees %+v", c)
		}
		if c := imConvOf(t, srv, leo, dm.ID); c.UnreadCount != 0 || c.ReadSeq != 1 {
			t.Fatalf("leo sees %+v", c)
		}
		imDo(t, srv, mei, http.MethodPost, path+"/read", im.ReadReceiptRequest{ReadSeq: 99}, nil)
		if c := imConvOf(t, srv, mei, dm.ID); c.UnreadCount != 0 || c.ReadSeq != 1 {
			t.Fatalf("after reading, mei sees %+v", c)
		}

		for _, m := range []string{http.MethodGet, http.MethodPost} {
			imWant(t, srv, eve, http.StatusForbidden, m, path+"/messages", send)
		}
		imWant(t, srv, control.ServerRedeemResponse{}, http.StatusUnauthorized, http.MethodGet, "/conversations", nil)
		imWant(t, srv, leo, http.StatusBadRequest, http.MethodPatch, path+"/members", im.UpdateMembersRequest{AddUIDs: []string{eve.UID}})
	})
}

func TestIMHopLimit(t *testing.T) {
	onBothHosts(t, func(t *testing.T, srv *Server) {
		leo := hostOf(t, srv)
		mei := imUserOf(t, srv, leo, "Mei", "mei")
		var dm im.Conversation
		imDo(t, srv, leo, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerUID: mei.UID}, &dm)
		path := "/conversations/" + dm.ID + "/messages"

		var msg im.Message
		imDo(t, srv, leo, http.MethodPost, path, im.SendMessageRequest{Body: "go", Hop: 3}, &msg)
		if msg.Hop != 0 {
			t.Fatalf("a person's hop = %d", msg.Hop)
		}
		for hop := 1; hop <= im.MaxHop; hop++ {
			who := []control.ServerRedeemResponse{leo, mei}[hop%2]
			// The claimed hop is always 0: the server goes by the parent.
			imDo(t, srv, who, http.MethodPost, path, im.SendMessageRequest{Body: "auto", SenderKind: im.SenderAssistant, Lane: im.LaneExchange, ReplyTo: msg.MsgID}, &msg)
			if msg.Hop != hop || msg.SenderBotID != "liaison" {
				t.Fatalf("message = %+v, want hop %d", msg, hop)
			}
		}
		auto := im.SendMessageRequest{Body: "auto", SenderKind: im.SenderAssistant, ReplyTo: msg.MsgID}
		imWant(t, srv, leo, http.StatusUnprocessableEntity, http.MethodPost, path, auto)
		auto.ReplyTo = "m-unknown"
		imWant(t, srv, leo, http.StatusBadRequest, http.MethodPost, path, auto)
		// A person starts over.
		imDo(t, srv, mei, http.MethodPost, path, im.SendMessageRequest{Body: "ok", ReplyTo: msg.MsgID}, &msg)
		if msg.Hop != 0 {
			t.Fatalf("a person's reply has hop %d", msg.Hop)
		}
	})
}

func TestIMGroupsAndBots(t *testing.T) {
	onBothHosts(t, func(t *testing.T, srv *Server) {
		leo := hostOf(t, srv)
		mei := imUserOf(t, srv, leo, "Mei", "mei")
		eve := imUserOf(t, srv, leo, "Eve", "eve")
		imDo(t, srv, mei, http.MethodPut, "/directory/bots", im.PublishBotsRequest{Bots: []im.ExposedBotCard{
			{BotID: "bot-1", Name: "Coder", Handle: "@Coder"}, {BotID: "bot-2", Name: "Writer", Handle: "writer"},
		}}, nil)

		var dir im.DirectoryResponse
		imDo(t, srv, leo, http.MethodGet, "/directory", nil, &dir)
		if dir.LANOnly != srv.opts.LANOnly || len(dir.People) != 3 {
			t.Fatalf("directory = %+v", dir)
		}
		for _, p := range dir.People {
			if p.IsSelf != (p.UID == leo.UID) {
				t.Errorf("is_self of @%s = %v", p.Handle, p.IsSelf)
			}
			if p.UID == mei.UID && (len(p.ExposedBots) != 2 || p.ExposedBots[0].Handle != "coder" || p.ExposedBots[0].OwnerName != "Mei") {
				t.Errorf("mei's bots = %+v", p.ExposedBots)
			}
		}

		seat := func(uid, bot string) im.Member { return im.Member{Kind: "bot", UID: uid, BotID: bot} }
		imWant(t, srv, leo, http.StatusForbidden, http.MethodPost, "/conversations",
			im.CreateConversationRequest{Kind: "group", MemberUIDs: []string{mei.UID}, BotSeats: []im.Member{seat(mei.UID, "bot-secret")}})
		var g im.Conversation
		imDo(t, srv, leo, http.MethodPost, "/conversations", im.CreateConversationRequest{
			Kind: "group", Title: "Launch", MemberUIDs: []string{"@mei"}, BotSeats: []im.Member{seat(mei.UID, "bot-1"), seat(mei.UID, "bot-2")},
		}, &g)
		if len(g.Members) != 4 {
			t.Fatalf("members = %+v", g.Members)
		}
		path := "/conversations/" + g.ID

		var msg im.Message
		imDo(t, srv, leo, http.MethodPost, path+"/messages", im.SendMessageRequest{Body: "morning all"}, &msg)
		if len(msg.WakeTargets) != 0 {
			t.Fatalf("an unaddressed message wakes %v", msg.WakeTargets)
		}
		imDo(t, srv, leo, http.MethodPost, path+"/messages", im.SendMessageRequest{Body: "@coder please look"}, &msg)
		coder := seat(mei.UID, "bot-1").SeatKey()
		if len(msg.WakeTargets) != 1 || msg.WakeTargets[0] != coder {
			t.Fatalf("wake targets = %v, want %s", msg.WakeTargets, coder)
		}
		reply := im.SendMessageRequest{Body: "@writer done", SenderKind: im.SenderBot, SenderBotID: "bot-1", ReplyTo: msg.MsgID}
		imWant(t, srv, leo, http.StatusForbidden, http.MethodPost, path+"/messages", reply) // not leo's Bot
		imDo(t, srv, mei, http.MethodPost, path+"/messages", reply, &msg)
		if msg.Hop != 1 || msg.SenderName != "Coder" || len(msg.WakeTargets) != 0 {
			t.Fatalf("bot message = %+v", msg)
		}

		// Eve joins with nothing unread; when Mei goes, so do her Bots.
		imDo(t, srv, leo, http.MethodPatch, path+"/members", im.UpdateMembersRequest{AddUIDs: []string{eve.UID}}, nil)
		if c := imConvOf(t, srv, eve, g.ID); c.UnreadCount != 0 {
			t.Fatalf("a newcomer has %d unread", c.UnreadCount)
		}
		imDo(t, srv, leo, http.MethodPatch, path+"/members", im.UpdateMembersRequest{RemoveUIDs: []string{mei.UID}}, &g)
		if len(g.Members) != 2 {
			t.Fatalf("members after removal = %+v", g.Members)
		}
		imWant(t, srv, mei, http.StatusForbidden, http.MethodGet, path+"/messages", nil)

		// A DM with a Bot wakes it without a mention, and is not the DM with
		// its owner.
		var bot, person im.Conversation
		imDo(t, srv, leo, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerUID: mei.UID, PeerBotID: "bot-1"}, &bot)
		imDo(t, srv, leo, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerUID: mei.UID}, &person)
		if bot.ID == person.ID || bot.Title != "Coder" {
			t.Fatalf("bot DM = %+v", bot)
		}
		imDo(t, srv, leo, http.MethodPost, "/conversations/"+bot.ID+"/messages", im.SendMessageRequest{Body: "hi"}, &msg)
		if len(msg.WakeTargets) != 1 || msg.WakeTargets[0] != coder {
			t.Fatalf("bot DM wakes %v", msg.WakeTargets)
		}
	})
}

func TestIMExchangeSummaryIsOnePill(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	leo := hostOf(t, srv)
	mei := imUserOf(t, srv, leo, "Mei", "mei")
	var dm im.Conversation
	imDo(t, srv, leo, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerUID: mei.UID}, &dm)
	path := "/conversations/" + dm.ID + "/messages"
	for _, state := range []string{im.ExchangeOpen, im.ExchangeSettled} {
		imDo(t, srv, leo, http.MethodPost, path, im.SendMessageRequest{
			Kind: im.MsgExchangeSummary, SenderKind: im.SenderAssistant,
			Exchange: &im.ExchangeMeta{ExchangeID: "ex-1", Goal: "find a time", State: state},
		}, nil)
	}
	imDo(t, srv, leo, http.MethodPost, path, im.SendMessageRequest{Lane: im.LaneExchange, ExchangeID: "ex-1", SenderKind: im.SenderAssistant, Body: "detail"}, nil)

	var got im.MessagesResponse
	imDo(t, srv, mei, http.MethodGet, path+"?lane=chat", nil, &got)
	if len(got.Messages) != 1 || got.Messages[0].Seq != 2 || got.Messages[0].Exchange == nil || got.Messages[0].Exchange.State != im.ExchangeSettled {
		t.Fatalf("chat lane = %+v", got.Messages)
	}
	if got.LastSeq != 3 {
		t.Fatalf("last_seq = %d", got.LastSeq)
	}
	imDo(t, srv, mei, http.MethodGet, path+"?lane=exchange&exchange_id=ex-1", nil, &got)
	if len(got.Messages) != 1 || got.Messages[0].Body != "detail" {
		t.Fatalf("exchange lane = %+v", got.Messages)
	}
	if c := imConvOf(t, srv, mei, dm.ID); c.UnreadCount != 1 {
		t.Fatalf("unread = %d, want the one pill", c.UnreadCount)
	}
}

func TestIMKnock(t *testing.T) {
	onBothHosts(t, func(t *testing.T, srv *Server) {
		mei := newPassport(t)
		uid, token, err := srv.UpsertLocalOwnerForIM(mei.PersonID, "mei", "Mei")
		if err != nil {
			t.Fatal(err)
		}
		owner := control.ServerRedeemResponse{UID: uid, Token: token, Handle: "mei"}
		uid2, token2, err := srv.UpsertLocalOwnerForIM(mei.PersonID, "mei", "Mei Lin")
		if err != nil || uid2 != uid || token2 == token {
			t.Fatalf("a second UpsertLocalOwnerForIM = %q, %v", uid2, err)
		}
		imWant(t, srv, owner, http.StatusUnauthorized, http.MethodGet, "/knocks", nil)
		owner.Token = token2
		w := watch(t, srv, owner.Token)

		lu := newPassport(t)
		anon := control.ServerRedeemResponse{}
		bad, _, err := im.NewKnockRequest(lu, "another-server", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		imWant(t, srv, anon, http.StatusUnauthorized, http.MethodPost, "/knock", bad)

		req, key, err := im.NewKnockRequest(lu, srv.Meta().ServerID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req.DisplayName, req.Handle = "Lu", "mei" // the handle is taken
		var rec im.ContactKnockRecord
		imDo(t, srv, anon, http.MethodPost, "/knock", req, &rec)
		if rec.Status != im.KnockPending || rec.PersonID != lu.PersonID {
			t.Fatalf("knock = %+v", rec)
		}
		imWant(t, srv, anon, http.StatusConflict, http.MethodPost, "/knock", req) // a replay
		eventually(t, "the owner to hear the knock", func() bool { return w.sawChange(wire.KindIMKnocks, rec.ID) })

		list, err := srv.ListIMKnocks()
		if err != nil || len(list) != 1 {
			t.Fatalf("ListIMKnocks = %+v, %v", list, err)
		}
		done, err := srv.DecideIMKnock(rec.ID, true)
		if err != nil || done.Status != im.KnockApproved || done.SealedToken != "" {
			t.Fatalf("DecideIMKnock = %+v, %v", done, err)
		}
		if _, err := srv.DecideIMKnock(rec.ID, false); err == nil {
			t.Fatal("an approved knock was denied")
		}

		imDo(t, srv, anon, http.MethodGet, "/knock/"+rec.ID, nil, &rec)
		guestToken, err := im.OpenKnockToken(key, rec)
		if err != nil {
			t.Fatal(err)
		}
		guest := control.ServerRedeemResponse{UID: rec.IssuedUID, Handle: rec.IssuedHandle, Token: guestToken}
		if rec.IssuedHandle == "mei" || rec.IssuedUID == uid {
			t.Fatalf("the guest got the owner's account: %+v", rec)
		}
		imWant(t, srv, guest, http.StatusForbidden, http.MethodGet, "/knocks", nil)
		var dm im.Conversation
		imDo(t, srv, guest, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerPersonID: mei.PersonID}, &dm)
		if dm.Title != "Mei Lin" {
			t.Fatalf("dm = %+v", dm)
		}

		// The same person again, decided over HTTP: the same account, and the
		// first token still works.
		req, _, err = im.NewKnockRequest(lu, srv.Meta().ServerID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		imDo(t, srv, anon, http.MethodPost, "/knock", req, &rec)
		imWant(t, srv, guest, http.StatusForbidden, http.MethodPost, "/knocks/"+rec.ID+"/decide", im.ContactKnockDecision{Approve: true})
		imDo(t, srv, owner, http.MethodPost, "/knocks/"+rec.ID+"/decide", im.ContactKnockDecision{Approve: true}, &rec)
		if rec.IssuedUID != guest.UID {
			t.Fatalf("a second knock made a second account: %+v", rec)
		}
		imDo(t, srv, guest, http.MethodGet, "/conversations", nil, nil)
	})
}

func TestIMKnockNeverTakesTheAdminHandle(t *testing.T) {
	srv := newLANServer(t, "Host")
	req, _, err := im.NewKnockRequest(newPassport(t), srv.Meta().ServerID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req.DisplayName, req.Handle = "Admin", "admin"
	var rec im.ContactKnockRecord
	imDo(t, srv, control.ServerRedeemResponse{}, http.MethodPost, "/knock", req, &rec)
	if rec, err = srv.DecideIMKnock(rec.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := passport.NormalizeHandle(rec.IssuedHandle); !ok || rec.IssuedHandle == SuperAdminHandle {
		t.Fatalf("issued handle = %q", rec.IssuedHandle)
	}
}

func TestIMConcurrentSends(t *testing.T) {
	onBothHosts(t, func(t *testing.T, srv *Server) {
		leo := hostOf(t, srv)
		mei := imUserOf(t, srv, leo, "Mei", "mei")
		var dm im.Conversation
		imDo(t, srv, leo, http.MethodPost, "/conversations", im.CreateConversationRequest{Kind: "dm", PeerUID: mei.UID}, &dm)
		url := srv.LocalURL() + "/v2/im/conversations/" + dm.ID + "/messages"

		const each = 10
		var wg sync.WaitGroup
		for _, who := range []control.ServerRedeemResponse{leo, mei} {
			for i := range each {
				wg.Add(1)
				go func() {
					defer wg.Done()
					body := fmt.Sprintf(`{"msg_id":"%s-%d","body":"hi"}`, who.Handle, i)
					req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
					if err != nil {
						t.Error(err)
						return
					}
					req.Header.Set("Authorization", "Bearer "+who.Token)
					resp, err := http.DefaultClient.Do(req)
					if err != nil {
						t.Error(err)
						return
					}
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						t.Errorf("HTTP %d", resp.StatusCode)
					}
				}()
			}
		}
		wg.Wait()
		var got im.MessagesResponse
		imDo(t, srv, leo, http.MethodGet, "/conversations/"+dm.ID+"/messages", nil, &got)
		if len(got.Messages) != 2*each || got.LastSeq != 2*each {
			t.Fatalf("%d messages, last_seq %d", len(got.Messages), got.LastSeq)
		}
		for i, m := range got.Messages {
			if m.Seq != int64(i+1) {
				t.Fatalf("message %d has seq %d", i, m.Seq)
			}
		}
	})
}

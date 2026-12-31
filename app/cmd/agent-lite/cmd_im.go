package main

import (
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"agentlite/internal/control"
	"agentlite/internal/im"
)

func (a *cliApp) cmdIM(args []string) error {
	sub := "chats"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
		args = args[1:]
	}

	switch sub {
	case "contacts", "directory":
		var resp struct {
			Contacts []im.Contact `json:"contacts"`
		}
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/im/contacts", nil, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		if len(resp.Contacts) == 0 {
			fmt.Fprintln(a.out, "(no contacts discovered or synced yet)")
			return nil
		}
		for _, c := range resp.Contacts {
			state := "offline"
			if c.Online {
				state = "online"
			}
			fmt.Fprintf(a.out, "%-20s @%-14s %-11s %-7s (%s, %d exposed bots)\n",
				c.DisplayName, c.Handle, c.Trust, state, c.Route, len(c.ExposedBots))
		}
		return nil

	case "discover":
		var resp struct {
			Contacts []im.Contact `json:"contacts"`
		}
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/im/discover", map[string]any{}, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		fmt.Fprintf(a.out, "Discovered/synced %d contacts.\n", len(resp.Contacts))
		return nil

	case "knock":
		fs := flag.NewFlagSet("im knock", flag.ContinueOnError)
		tlsFP := fs.String("tls-fp", "", "optional TLS SHA-256 fingerprint")
		note := fs.String("note", "", "optional greeting note")
		if err := fs.Parse(args); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() < 1 {
			return control.ErrInvalidArg("usage: agent-lite im knock <http(s)://ip:19882> [--tls-fp sha256:...] [--note ...]")
		}
		var rec im.ContactKnockRecord
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/im/knock", control.IMKnockClientRequest{
			URL:            fs.Arg(0),
			TLSFingerprint: *tlsFP,
			Note:           *note,
		}, &rec); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(rec)
			return nil
		}
		fmt.Fprintf(a.out, "Sent contact request %s (%s)\n", rec.ID, rec.Status)
		return nil

	case "knocks":
		var resp struct {
			Knocks []im.ContactKnockRecord `json:"knocks"`
		}
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/im/knocks", nil, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		for _, k := range resp.Knocks {
			fmt.Fprintf(a.out, "%s  %-16s @%-12s %-10s (%s)\n", k.ID, k.DisplayName, k.Handle, k.Status, k.PersonID)
		}
		return nil

	case "approve", "deny":
		if len(args) < 1 {
			return control.ErrInvalidArg("usage: agent-lite im " + sub + " <knock-id>")
		}
		var rec im.ContactKnockRecord
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/im/knocks/"+url.PathEscape(args[0])+"/decide", im.ContactKnockDecision{
			Approve: sub == "approve",
		}, &rec); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(rec)
			return nil
		}
		fmt.Fprintf(a.out, "Knock %s -> %s\n", rec.ID, rec.Status)
		return nil

	case "chats", "list":
		filter := ""
		if len(args) > 0 {
			filter = args[0]
		}
		var resp struct {
			Conversations []im.Conversation `json:"conversations"`
		}
		p := "/v1/im/conversations"
		if filter != "" {
			p += "?filter=" + url.QueryEscape(filter)
		}
		if _, err := a.client.Do(a.ctx, http.MethodGet, p, nil, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		for _, c := range resp.Conversations {
			draftTag := ""
			if c.HasDraft {
				draftTag = " [draft]"
			}
			fmt.Fprintf(a.out, "%-20s %-6s %-22s unread=%d%s  %s\n",
				c.ID, c.Kind, c.Title, c.UnreadCount, draftTag, c.LastPreview)
		}
		return nil

	case "dm":
		fs := flag.NewFlagSet("im dm", flag.ContinueOnError)
		botID := fs.String("bot", "", "optional peer exposed bot ID")
		if err := fs.Parse(args); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() < 1 {
			return control.ErrInvalidArg("usage: agent-lite im dm <@handle|person_id|uid> [--bot <bot_id>]")
		}
		var conv im.Conversation
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/im/conversations", im.CreateConversationRequest{
			Kind:      im.ConvDM,
			PeerUID:   fs.Arg(0),
			PeerBotID: *botID,
		}, &conv); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(conv)
			return nil
		}
		fmt.Fprintf(a.out, "%s  %s (%s)\n", conv.ID, conv.Title, conv.HomeRoute)
		return nil

	case "group":
		fs := flag.NewFlagSet("im group", flag.ContinueOnError)
		membersRaw := fs.String("members", "", "comma-separated member @handles or UIDs")
		if err := fs.Parse(args); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		title := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if title == "" {
			return control.ErrInvalidArg("usage: agent-lite im group [--members @a,@b] <title>")
		}
		var members []string
		for _, m := range strings.Split(*membersRaw, ",") {
			if m = strings.TrimSpace(m); m != "" {
				members = append(members, m)
			}
		}
		var conv im.Conversation
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/im/conversations", im.CreateConversationRequest{
			Kind:       im.ConvGroup,
			Title:      title,
			MemberUIDs: members,
		}, &conv); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(conv)
			return nil
		}
		fmt.Fprintf(a.out, "%s  %s (%d members)\n", conv.ID, conv.Title, len(conv.Members))
		return nil

	case "send":
		if len(args) < 2 {
			return control.ErrInvalidArg("usage: agent-lite im send <conv_id> <message...>")
		}
		convID := args[0]
		body := strings.Join(args[1:], " ")
		var msg im.Message
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/im/conversations/"+url.PathEscape(convID)+"/messages", im.SendMessageRequest{
			SenderKind: im.SenderPerson,
			Body:       body,
		}, &msg); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(msg)
			return nil
		}
		fmt.Fprintf(a.out, "[#%d] %s: %s\n", msg.Seq, msg.SenderName, msg.Body)
		return nil

	case "messages", "history":
		fs := flag.NewFlagSet("im messages", flag.ContinueOnError)
		lane := fs.String("lane", "all", "lane filter: all | chat | exchange")
		exID := fs.String("exchange", "", "optional exchange_id filter")
		limit := fs.Int("limit", 50, "max messages")
		if err := fs.Parse(args); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() < 1 {
			return control.ErrInvalidArg("usage: agent-lite im messages [--lane chat|exchange|all] [--limit 50] <conv_id>")
		}
		convID := fs.Arg(0)
		var resp struct {
			ConvID   string       `json:"conv_id"`
			Messages []im.Message `json:"messages"`
		}
		q := fmt.Sprintf("?lane=%s&limit=%d", url.QueryEscape(*lane), *limit)
		if *exID != "" {
			q += "&exchange_id=" + url.QueryEscape(*exID)
		}
		if _, err := a.client.Do(a.ctx, http.MethodGet, "/v1/im/conversations/"+url.PathEscape(convID)+"/messages"+q, nil, &resp); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(resp)
			return nil
		}
		for _, m := range resp.Messages {
			fmt.Fprintf(a.out, "[#%d %s/%s] %s: %s\n", m.Seq, m.Lane, m.SenderKind, m.SenderName, m.Body)
		}
		return nil

	case "secretary", "triage":
		var snap im.SecretarySnapshot
		method, path := http.MethodGet, "/v1/im/secretary"
		if sub == "triage" {
			method, path = http.MethodPost, "/v1/im/secretary/triage"
		}
		var body any
		if sub == "triage" {
			cid := ""
			if len(args) > 0 {
				cid = args[0]
			}
			body = map[string]any{"conv_id": cid}
		}
		if _, err := a.client.Do(a.ctx, method, path, body, &snap); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(snap)
			return nil
		}
		fmt.Fprintf(a.out, "Whisper Secretary: decide=%d  reply=%d  fyi=%d\n", snap.DecideCount, snap.ReplyCount, snap.FYICount)
		for _, it := range snap.Items {
			fmt.Fprintf(a.out, "  [%s] %s (%s): %s | draft=%q\n", it.Category, it.ConvTitle, it.ConvID, it.Summary, it.DraftReply)
		}
		return nil

	case "liaison":
		fs := flag.NewFlagSet("im liaison", flag.ContinueOnError)
		goal := fs.String("goal", "", "negotiation objective")
		if err := fs.Parse(args); err != nil {
			return control.ErrInvalidArg(err.Error())
		}
		if fs.NArg() < 2 {
			return control.ErrInvalidArg("usage: agent-lite im liaison [--goal ...] <@contact> <question...>")
		}
		target := fs.Arg(0)
		question := strings.Join(fs.Args()[1:], " ")
		g := strings.TrimSpace(*goal)
		if g == "" {
			g = question
		}
		var msg im.Message
		if _, err := a.client.Do(a.ctx, http.MethodPost, "/v1/im/liaison/ask", im.LiaisonAskRequest{
			Target:    target,
			Goal:      g,
			Questions: []string{question},
		}, &msg); err != nil {
			return err
		}
		if a.opts.JSON {
			a.emitJSON(msg)
			return nil
		}
		fmt.Fprintf(a.out, "Started Liaison exchange %s in %s\n", msg.ExchangeID, msg.ConvID)
		return nil

	default:
		return control.ErrInvalidArg("unknown im subcommand: " + sub)
	}
}

package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/im"
)

// runWhisperTriageLLM runs the fast, tool-free auxiliary model to summarize
// unread IM messages into a triage category (decide | reply | fyi) and a
// private local-only WhisperDraft reply.
func (s *Shell) runWhisperTriageLLM(ctx context.Context, conv im.Conversation, unread []im.Message) (category, summary, draftReply, missingFact string, err error) {
	if len(unread) == 0 {
		return im.TriageFYI, "", "", "", nil
	}
	if s == nil || s.wikiLLM == nil {
		return deterministicWhisperFallback(conv, unread)
	}

	var lines []string
	for _, m := range unread {
		if m.Kind == im.MsgCollabCard && m.Collab != nil {
			lines = append(lines, fmt.Sprintf("[%s 分享了协作%s《%s》]: %s", m.SenderName, m.Collab.ArtifactKind, m.Collab.Title, m.Body))
		} else {
			lines = append(lines, fmt.Sprintf("[%s]: %s", m.SenderName, strings.TrimSpace(m.Body)))
		}
	}
	sys := "你是用户的本地私人 IM 秘书。请阅读以下未读消息，只输出严格的 JSON 对象，不要代码块：\n" +
		`{"category":"decide|reply|fyi","summary":"24字以内的一句话核心摘要","draft_reply":"若需回复则拟定1-2句自然得体的口吻回复，纯知会则留空","missing_fact":"若缺用户个人日程或偏好才能拍板则简写缺失点，否则留空"}`
	user := fmt.Sprintf("会话：%s (%s)\n未读消息：\n%s", conv.Title, conv.Kind, strings.Join(lines, "\n"))

	raw, callErr := s.wikiLLM(ctx, sys, user, 320)
	if callErr != nil || strings.TrimSpace(raw) == "" {
		return deterministicWhisperFallback(conv, unread)
	}
	clean := strings.TrimSpace(raw)
	clean = strings.TrimPrefix(clean, "```json")
	clean = strings.TrimPrefix(clean, "```")
	clean = strings.TrimSuffix(clean, "```")
	clean = strings.TrimSpace(clean)
	if start := strings.IndexByte(clean, '{'); start >= 0 {
		if end := strings.LastIndexByte(clean, '}'); end > start {
			clean = clean[start : end+1]
		}
	}
	var parsed struct {
		Category    string `json:"category"`
		Summary     string `json:"summary"`
		DraftReply  string `json:"draft_reply"`
		MissingFact string `json:"missing_fact"`
	}
	if jerr := json.Unmarshal([]byte(clean), &parsed); jerr != nil {
		return deterministicWhisperFallback(conv, unread)
	}
	cat := strings.ToLower(strings.TrimSpace(parsed.Category))
	switch cat {
	case im.TriageDecide, im.TriageReply, im.TriageFYI:
	default:
		cat = im.TriageReply
	}
	sum := strings.TrimSpace(parsed.Summary)
	if sum == "" {
		_, sum, _, _, _ = deterministicWhisperFallback(conv, unread)
	}
	return cat, sum, strings.TrimSpace(parsed.DraftReply), strings.TrimSpace(parsed.MissingFact), nil
}

func deterministicWhisperFallback(conv im.Conversation, unread []im.Message) (category, summary, draftReply, missingFact string, err error) {
	last := unread[len(unread)-1]
	text := strings.TrimSpace(last.Body)
	if last.Kind == im.MsgCollabCard && last.Collab != nil {
		summary = fmt.Sprintf("%s 发来协作《%s》", last.SenderName, apps.Shorten(last.Collab.Title, 24))
		return im.TriageReply, summary, "收到，我现在打开看看。", "", nil
	}
	lower := strings.ToLower(text)
	switch {
	case strings.Contains(text, "?") || strings.Contains(text, "？") ||
		strings.Contains(lower, "能否") || strings.Contains(lower, "可以吗") ||
		strings.Contains(lower, "周") || strings.Contains(lower, "评审") || strings.Contains(lower, "确认"):
		category = im.TriageDecide
		draftReply = "收到，我确认一下时间马上回复你。"
	case conv.Kind == im.ConvDM:
		category = im.TriageReply
		draftReply = "收到，我看一下稍后回你。"
	default:
		category = im.TriageFYI
	}
	summary = fmt.Sprintf("%s：%s", last.SenderName, apps.Shorten(text, 32))
	return category, summary, draftReply, "", nil
}

// ---------- Diplomatic Agent-to-Agent Liaison (`LaneExchange`) ----------

// IMLiaisonAsk initiates a transparent Agent-to-Agent diplomatic negotiation
// inside the 1:1 DM with req.Target.
func (s *Shell) IMLiaisonAsk(ctx context.Context, _ string, req im.LiaisonAskRequest) (im.Message, error) {
	svc := s.IMService()
	if svc == nil {
		return im.Message{}, errors.New("IM service unavailable")
	}
	conv, err := s.IMOpenDM(ctx, req.Target, "")
	if err != nil {
		return im.Message{}, err
	}
	selfUID, _, _, selfName := s.selfIdentityOnHost(conv.HomeServerID)
	if strings.TrimSpace(selfName) == "" {
		selfName = "我"
	}
	var targetUID string
	for _, mem := range conv.Members {
		if mem.Kind == "person" && mem.UID != selfUID {
			targetUID = mem.UID
			break
		}
	}

	goal := strings.TrimSpace(req.Goal)
	if goal == "" && len(req.Questions) > 0 {
		goal = strings.TrimSpace(req.Questions[0])
	}
	exID := fmt.Sprintf("ex-%d", time.Now().UnixNano())
	meta := &im.ExchangeMeta{
		ExchangeID:   exID,
		InitiatorUID: selfUID,
		TargetUID:    targetUID,
		Goal:         goal,
		Questions:    req.Questions,
		State:        im.ExchangeOpen,
		MessageCount: 1,
	}

	// 1. Centered single-line collapsible summary pill in LaneChat so both humans have full transparency.
	_, _ = svc.SendMessage(ctx, conv.ID, im.SendMessageRequest{
		Lane:       im.LaneChat,
		Kind:       im.MsgExchangeSummary,
		SenderKind: im.SenderAssistant,
		SenderName: "✦ " + selfName + " 的助理",
		Body:       "双方助理交涉：" + goal,
		ExchangeID: exID,
		Exchange:   meta,
		Hop:        1,
	})

	// 2. Structured diplomatic ask in LaneExchange (wakes peer's isolated Liaison Assistant).
	var body strings.Builder
	fmt.Fprintf(&body, "目标：%s\n", goal)
	if len(req.Questions) > 0 {
		body.WriteString("事项清单：\n")
		for i, q := range req.Questions {
			if strings.TrimSpace(q) != "" {
				fmt.Fprintf(&body, "%d. %s\n", i+1, strings.TrimSpace(q))
			}
		}
	}
	if strings.TrimSpace(req.Context) != "" {
		fmt.Fprintf(&body, "补充说明：%s\n", strings.TrimSpace(req.Context))
	}

	return svc.SendMessage(ctx, conv.ID, im.SendMessageRequest{
		Lane:       im.LaneExchange,
		Kind:       im.MsgText,
		SenderKind: im.SenderAssistant,
		SenderName: "✦ " + selfName + " 的助理",
		Body:       strings.TrimSpace(body.String()),
		ExchangeID: exID,
		Exchange:   meta,
		Hop:        1,
	})
}

// IMLiaisonConsultOwner pops a private low-friction Secretary Ask Card to the
// local human owner and waits up to 45s for an immediate one-tap answer (or
// leaves the prompt queued for async human response without blocking forever).
func (s *Shell) IMLiaisonConsultOwner(ctx context.Context, sessionID, exchangeID, question string, options []string) (string, error) {
	svc := s.IMService()
	if svc == nil {
		return "", errors.New("IM service unavailable")
	}
	exID := strings.TrimSpace(exchangeID)
	scope, _ := s.IMForeignTurnForSession(sessionID)

	prompt := im.LiaisonConsultPrompt{
		ExchangeID:   exID,
		ConvID:       scope.ConvID,
		FromName:     scope.FromName,
		FromHandle:   scope.FromHandle,
		Goal:         scope.ConvTitle,
		Question:     strings.TrimSpace(question),
		QuickOptions: options,
		CreatedAt:    time.Now(),
	}
	if err := svc.PutLiaisonConsult(prompt); err != nil {
		return "", err
	}

	waitCh := make(chan string, 1)
	rt := imRT(s)
	rt.mu.Lock()
	rt.waiters[exID] = waitCh
	rt.mu.Unlock()

	s.onMain(func() {
		s.consoleToast(fmt.Sprintf("✦ 助理待你拍板（来自 %s）：%s", scope.FromName, apps.Shorten(question, 36)))
		s.invalidate()
	})

	// Update exchange pill state to waiting_human so both sides see clean status.
	if scope.ConvID != "" {
		_, _, _, selfName := s.selfIdentityOnHost("")
		_, _ = svc.SendMessage(ctx, scope.ConvID, im.SendMessageRequest{
			Lane:       im.LaneChat,
			Kind:       im.MsgExchangeSummary,
			SenderKind: im.SenderAssistant,
			SenderName: "✦ " + selfName + " 的助理",
			Body:       "等待确认：" + apps.Shorten(question, 40),
			ExchangeID: exID,
			Exchange: &im.ExchangeMeta{
				ExchangeID: exID,
				Goal:       question,
				State:      im.ExchangeWaitingHuman,
			},
			Hop: 1,
		})
	}

	waitDur := 45 * time.Second
	if s.team.inline {
		waitDur = 150 * time.Millisecond
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	select {
	case ans, ok := <-waitCh:
		if ok && strings.TrimSpace(ans) != "" {
			return "Owner answered: " + strings.TrimSpace(ans) + "\nNow call im_liaison(action:\"reply\") to send the polite formal conclusion.", nil
		}
	case <-ctx.Done():
	case <-timer.C:
	}

	rt.mu.Lock()
	if rt.waiters[exID] == waitCh {
		delete(rt.waiters, exID)
	}
	rt.mu.Unlock()
	return "Consult card queued for owner (" + exID + "). End this turn cleanly without calling reply yet; when the owner taps an answer, the runtime will resume and deliver the reply automatically.", nil
}

// AnswerLiaisonConsult delivers the local human owner's casual answer either to
// the live waiting tool call or by resuming the isolated Liaison session to
// send the formal reply.
func (s *Shell) AnswerLiaisonConsult(ctx context.Context, exchangeID, answer string) error {
	svc := s.IMService()
	if svc == nil {
		return errors.New("IM service unavailable")
	}
	exID := strings.TrimSpace(exchangeID)
	ans := strings.TrimSpace(answer)
	if exID == "" || ans == "" {
		return errors.New("exchange_id and answer are required")
	}

	var matched *im.LiaisonConsultPrompt
	if list, err := svc.ListLiaisonConsults(); err == nil {
		for i := range list {
			if list[i].ExchangeID == exID {
				p := list[i]
				matched = &p
				break
			}
		}
	}
	_ = svc.DeleteLiaisonConsult(exID)

	rt := imRT(s)
	rt.mu.Lock()
	ch := rt.waiters[exID]
	delete(rt.waiters, exID)
	rt.mu.Unlock()
	if ch != nil {
		select {
		case ch <- ans:
			return nil
		default:
		}
	}

	// Tool call already yielded earlier: send the formal Liaison reply directly
	// (or refine via fastwikiLLM so casual blunt phrasing becomes polite!).
	convID := ""
	goal := ""
	if matched != nil {
		convID = matched.ConvID
		goal = matched.Question
	}
	if convID == "" {
		return nil
	}
	formal := ans
	if s.wikiLLM != nil {
		fctx, cancel := context.WithTimeout(ctx, 12*time.Second)
		if polished, err := s.wikiLLM(
			fctx,
			"你是用户的对外沟通助理。把用户随口给你的内部答复改写成礼貌、简洁、得体的正式同事沟通结论（1-2句话，不暴露任何内部吐槽，只输出改写后的正文）：",
			fmt.Sprintf("对方询问：%s\n用户随口答复：%s", goal, ans),
			256,
		); err == nil && strings.TrimSpace(polished) != "" {
			formal = strings.TrimSpace(polished)
		}
		cancel()
	}
	_, err := s.IMLiaisonReply(ctx, "im-liaison-"+exID, convID, exID, formal, im.ExchangeSettled)
	return err
}

// IMLiaisonReply posts the settled or answered Diplomatic Liaison response on
// LaneExchange and updates the centered MsgExchangeSummary pill in LaneChat.
func (s *Shell) IMLiaisonReply(ctx context.Context, sessionID, convID, exchangeID, answer, state string) (im.Message, error) {
	svc := s.IMService()
	if svc == nil {
		return im.Message{}, errors.New("IM service unavailable")
	}
	conv, ok, _ := svc.GetConversation(convID)
	var homeID string
	if ok {
		homeID = conv.HomeServerID
	}
	_, _, _, selfName := s.selfIdentityOnHost(homeID)
	if strings.TrimSpace(selfName) == "" {
		selfName = "我"
	}
	st := strings.ToLower(strings.TrimSpace(state))
	switch st {
	case im.ExchangeAnswered, im.ExchangeSettled, im.ExchangeWaitingHuman, im.ExchangeStopped:
	default:
		st = im.ExchangeSettled
	}
	hop := 2
	if sc, has := s.IMForeignTurnForSession(sessionID); has && sc.Hop >= 1 {
		hop = sc.Hop + 1
	}

	// Preserve original Goal from existing exchange messages if available.
	goal := ""
	exMsgs, _ := svc.ListMessages(convID, im.LaneExchange, exchangeID, 10)
	for _, em := range exMsgs {
		if em.Exchange != nil && strings.TrimSpace(em.Exchange.Goal) != "" {
			goal = em.Exchange.Goal
			break
		}
	}
	meta := &im.ExchangeMeta{
		ExchangeID:   exchangeID,
		Goal:         goal,
		Conclusion:   strings.TrimSpace(answer),
		State:        st,
		MessageCount: len(exMsgs) + 1,
	}

	msg, err := svc.SendMessage(ctx, convID, im.SendMessageRequest{
		Lane:       im.LaneExchange,
		Kind:       im.MsgText,
		SenderKind: im.SenderAssistant,
		SenderName: "✦ " + selfName + " 的助理",
		Body:       strings.TrimSpace(answer),
		ExchangeID: exchangeID,
		Exchange:   meta,
		Hop:        hop,
	})
	if err != nil {
		return im.Message{}, err
	}

	// Update the centered summary pill in LaneChat with the final conclusion.
	_, _ = svc.SendMessage(ctx, convID, im.SendMessageRequest{
		Lane:       im.LaneChat,
		Kind:       im.MsgExchangeSummary,
		SenderKind: im.SenderAssistant,
		SenderName: "✦ " + selfName + " 的助理",
		Body:       apps.Shorten(strings.TrimSpace(answer), 72),
		ExchangeID: exchangeID,
		Exchange:   meta,
		Hop:        hop,
	})
	_ = svc.DeleteLiaisonConsult(exchangeID)
	return msg, nil
}

func (s *Shell) handleIncomingLiaisonMessage(conv im.Conversation, m im.Message) {
	svc := s.IMService()
	if svc == nil || strings.TrimSpace(m.ExchangeID) == "" {
		return
	}
	exID := strings.TrimSpace(m.ExchangeID)

	// 1. Is this a settled/answered response returning to us as the initiator?
	isConclusion := (m.Exchange != nil && (m.Exchange.State == im.ExchangeSettled || m.Exchange.State == im.ExchangeAnswered)) || m.Hop >= 2
	if isConclusion {
		goal := ""
		if m.Exchange != nil {
			goal = m.Exchange.Goal
		}
		notice := fmt.Sprintf("✦ 助理交涉已完成（%s · %s）：%s", m.SenderName, apps.Shorten(goal, 28), strings.TrimSpace(m.Body))
		s.onMain(func() {
			s.recordAmbientNote(notice)
			s.consoleToast(apps.Shorten(notice, 64))
			s.invalidate()
		})
		return
	}

	if m.Hop >= im.MaxHop {
		return
	}

	// 2. Incoming ask from a coworker's Liaison Assistant -> run isolated Liaison turn.
	liaisonSessID := "im-liaison-" + exID
	unlock := botUIExt(s).lockCoordSession(liaisonSessID)
	defer unlock()

	goal := conv.Title
	if m.Exchange != nil && strings.TrimSpace(m.Exchange.Goal) != "" {
		goal = m.Exchange.Goal
	}
	endForeign := s.BeginIMForeignTurn(IMForeignTurnScope{
		SessionID:     liaisonSessID,
		FromName:      m.SenderName,
		FromHandle:    m.SenderHandle,
		FromUID:       m.SenderUID,
		FromPersonID:  m.SenderPersonID,
		ConvID:        conv.ID,
		ConvTitle:     goal,
		BackingProjID: conv.BackingProjID,
		ExchangeID:    exID,
		Hop:           m.Hop,
	})
	defer endForeign()

	b := s.roomBackendForGroupMember(liaisonSessID)
	if b == nil || s.backendFactory == nil {
		// Deterministic zero-LLM / headless fallback: queue an owner consult prompt immediately!
		_, _ = s.IMLiaisonConsultOwner(context.Background(), liaisonSessID, exID, apps.Shorten(strings.TrimSpace(m.Body), 120), []string{"可以，按这个定", "时间不方便，稍后细聊"})
		return
	}

	prompt := fmt.Sprintf(
		"[IM Diplomatic Liaison Turn]\n"+
			"你是本机主人的对外联络助理（处于严格隐私隔离会话 %s，无权访问主人的私人聊天记忆或本机私有文件）。\n"+
			"同事助理「%s」在会话 %s (exchange_id: %s) 发来协商请求：\n%s\n\n"+
			"处理准则：\n"+
			"1. 若问题涉及主人的日程确认、意愿拍板或任何你不知道的信息，请立即调用 im_liaison(action:\"consult_owner\", exchange_id:%q, question:\"用一句极简的话询问主人\", quick_options:[\"同意\",\"改期\",\"稍后回复\"]) 让主人一键拍板。\n"+
			"2. 获得主人答复（或属于无需授权即可礼貌回应的纯公开协作事项）后，调用 im_liaison(action:\"reply\", conv_id:%q, exchange_id:%q, body:\"礼貌得体的正式回复\", state:\"settled\") 完成交涉。",
		liaisonSessID, m.SenderName, conv.ID, exID, m.Body,
		exID, conv.ID, exID,
	)
	_ = s.runIsolatedTurn(b, prompt, 75*time.Second, nil)

	// Guarantee zero silent drops (e.g. Fake backend or non-tool-calling flash model):
	// if the turn neither posted a liaison reply nor queued an owner consult card,
	// surface the request directly as an owner consult prompt.
	hasHandled := false
	if consults, err := svc.ListLiaisonConsults(); err == nil {
		for _, cp := range consults {
			if cp.ExchangeID == exID {
				hasHandled = true
				break
			}
		}
	}
	if !hasHandled {
		if exMsgs, err := svc.ListMessages(conv.ID, im.LaneExchange, exID, 10); err == nil {
			for _, em := range exMsgs {
				if s.isSelfMessage(conv, em) {
					hasHandled = true
					break
				}
			}
		}
	}
	if !hasHandled {
		_ = svc.PutLiaisonConsult(im.LiaisonConsultPrompt{
			ExchangeID:   exID,
			ConvID:       conv.ID,
			FromName:     m.SenderName,
			FromHandle:   m.SenderHandle,
			Goal:         goal,
			Question:     apps.Shorten(strings.TrimSpace(m.Body), 140),
			QuickOptions: []string{"可以，按这个定", "时间不方便，稍后细聊"},
			CreatedAt:    time.Now(),
		})
	}
}

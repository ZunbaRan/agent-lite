package shell

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"agentlite/internal/apps"
	"agentlite/internal/imbridge"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
)

// ==================== CLAUDE PROJECT MOBILE IM CHANNEL BRIDGE ====================
//
// Connects every messaging channel (Telegram, Feishu/Lark, WeChat, DingTalk,
// Discord, email) directly to a Claude Project's Main Chat
// (Coordinator) and Task Sub-Threads so the user can drop links/tasks from their
// phone on a walk and approve "Waiting on you" threads remotely:
//
//   /projects               — list projects & waiting/working thread counts
//   /use <project>          — bind this chat to <project>'s Main Chat Coordinator
//   /project <proj> [msg]   — bind (or one-shot send [msg]) to <proj>'s Coordinator
//   /unbind                 — unbind chat (return to normal Inbox triage)
//   /threads                — list numbered active threads (#1, #2...) in bound project
//   /btw <task>             — spin off an independent sub-thread in bound project
//   /approve <#N|id>        — send "approve" to sub-thread #N
//   /reply <#N|id> <text>   — reply directly in sub-thread #N
//   /resolve <#N|id>        — mark sub-thread #N as resolved

type projectChannelExt struct {
	mu sync.Mutex
	// Last numbered thread list per channelKey ("feishu:oc_xxx" -> []sessionID)
	lastThreadOrder map[string][]string
}

var (
	projChanMu  sync.Mutex
	projChanMap = map[*Shell]*projectChannelExt{}
)

func projChan(s *Shell) *projectChannelExt {
	projChanMu.Lock()
	defer projChanMu.Unlock()
	if st, ok := projChanMap[s]; ok {
		return st
	}
	st := &projectChannelExt{
		lastThreadOrder: map[string][]string{},
	}
	projChanMap[s] = st
	return st
}

// ==================== TELEGRAM LIFECYCLE (ON THE CHANNEL HUB) ====================

// initTelegramBridge starts the enabled channels at launch, unless
// initFeishuBridge did already: they share one hub.
func (s *Shell) initTelegramBridge() { s.startChannels() }

func (s *Shell) stopTelegramBridge() { s.stopChannel(imbridge.PlatformTelegram) }

// applyTelegramConfig stores cfg (when save is set) and applies the saved
// settings to the hub.
func (s *Shell) applyTelegramConfig(cfg imbridge.TelegramConfig, save bool) error {
	cfg.BotToken = strings.TrimSpace(cfg.BotToken)
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	return s.saveChannel(imbridge.PlatformTelegram, func(x *Settings) {
		if save {
			x.Telegram = cfg
		}
	})
}

// sendFeishuTextAsync posts to one Feishu chat; without a chat, to the
// default one. A failed send is logged and goes nowhere else: the custom-bot
// webhook belongs to a group that must not see project replies.
func (s *Shell) sendFeishuTextAsync(chatID, text string) {
	if chatID = strings.TrimSpace(chatID); chatID == "" && s.settings != nil {
		chatID = strings.TrimSpace(s.settings.get().Feishu.DefaultChatID)
	}
	if chatID == "" || strings.TrimSpace(text) == "" {
		return
	}
	s.feishuMu.Lock()
	br := s.feishuBridge
	s.feishuMu.Unlock()
	if br == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := br.SendText(ctx, "chat_id", chatID, text); err != nil {
			log.Printf("[channels] feishu send: %v", err)
		}
	}()
}

// ==================== BINDING & INBOUND ROUTING ====================

// BindChannelToClaudeProject binds or unbinds a channel key (e.g. "feishu:oc_1",
// "feishu:*", "telegram:12345", "telegram:*") to projectID.
func (s *Shell) BindChannelToClaudeProject(channelKey, projectID string, bind bool) {
	channelKey = strings.TrimSpace(channelKey)
	slug := memory.SanitizeSlug(projectID)
	if channelKey == "" || slug == "" {
		return
	}
	// Ensure a channelKey is bound to at most one project at a time.
	if bind && s.mem != nil {
		for _, pm := range s.mem.ListProjects(true) {
			if pm.ID == slug {
				continue
			}
			other := s.GetClaudeProjectConfig(pm.ID)
			if slices.Contains(other.BoundChannels, channelKey) {
				_, _ = s.UpdateClaudeProjectConfig(pm.ID, func(c *ClaudeProjectConfig) {
					c.BoundChannels = slices.DeleteFunc(c.BoundChannels, func(x string) bool { return x == channelKey })
				})
			}
		}
	}
	_, _ = s.UpdateClaudeProjectConfig(slug, func(c *ClaudeProjectConfig) {
		c.BoundChannels = slices.DeleteFunc(c.BoundChannels, func(x string) bool { return x == channelKey })
		if bind {
			c.BoundChannels = append(c.BoundChannels, channelKey)
		}
	})
}

// BoundProjectForChannel resolves the bound project slug for (platform, chatID),
// checking exact "<platform>:<chatID>" first, then wildcard "<platform>:*".
func (s *Shell) BoundProjectForChannel(platform, chatID string) string {
	return s.boundProject(platform, chatID, "")
}

// boundProject resolves the project of a conversation: its topic's own
// binding, then its chat's, then the platform's default.
func (s *Shell) boundProject(platform, chatID, threadID string) string {
	if s == nil || s.mem == nil {
		return ""
	}
	keys := []string{channelKey(platform, chatID, threadID), channelKey(platform, chatID, ""), platform + ":*"}
	best, slug := len(keys), ""
	for _, pm := range s.mem.ListProjects(false) {
		for _, ch := range s.GetClaudeProjectConfig(pm.ID).BoundChannels {
			if i := slices.Index(keys, strings.TrimSpace(ch)); i >= 0 && i < best {
				best, slug = i, pm.ID
			}
		}
	}
	return slug
}

func (s *Shell) resolveProjectByQuery(q string) (memory.ProjectMeta, bool) {
	q = strings.TrimSpace(q)
	if q == "" || s == nil || s.mem == nil {
		return memory.ProjectMeta{}, false
	}
	low := strings.ToLower(q)
	slugQ := memory.SanitizeSlug(q)
	projects := s.mem.ListProjects(false)
	for _, p := range projects {
		if strings.EqualFold(p.ID, q) || (slugQ != "" && p.ID == slugQ) || strings.EqualFold(p.Title, q) {
			return p, true
		}
	}
	for _, p := range projects {
		if strings.Contains(strings.ToLower(p.Title), low) || strings.Contains(strings.ToLower(p.ID), low) {
			return p, true
		}
	}
	return memory.ProjectMeta{}, false
}

// channelRoute says what becomes of a channel message.
type channelRoute struct {
	handled bool   // false: not for a project (inbox)
	reply   string // what to answer; before the turn when project is set
	project string // the coordinator that takes prompt
	prompt  string
	command bool // prompt was cut out of a command
}

// RouteChannelMessageToClaudeProject intercepts slash commands (/projects, /use,
// /threads, /btw, /approve, /reply, /resolve) and routes plain messages when the
// IM chat is bound to a Claude Project. Returns true if handled. The
// coordinator's own reply comes later, as a push to the bound channels.
func (s *Shell) RouteChannelMessageToClaudeProject(
	platform, chatID, sender, rawText string,
	replyFn func(string),
) bool {
	if err := imbridge.ValidateRemoteScheduleCommand(platform, rawText); err != nil {
		replyFn("⚠️ " + err.Error())
		return true
	}
	r := s.planChannelMessage(imbridge.WithRemoteOrigin(context.Background(), platform), platform, chatID, "", rawText)
	if r.reply != "" {
		replyFn(r.reply)
	}
	if r.project != "" {
		if err := s.SendToProjectCoordinator(r.project, r.prompt, false); err != nil {
			replyFn("发送到项目主控失败：" + err.Error())
		}
	}
	return r.handled
}

// splitChannelCommand cuts "/cmd@bot rest" into its lower-case command and
// the rest; cmd is "" for a plain message.
func splitChannelCommand(text string) (cmd, rest string) {
	if !strings.HasPrefix(text, "/") {
		return "", text
	}
	cmd = text
	if i := strings.IndexFunc(text, unicode.IsSpace); i >= 0 {
		cmd, rest = text[:i], strings.TrimSpace(text[i:])
	}
	cmd, _, _ = strings.Cut(cmd, "@")
	return strings.ToLower(cmd), rest
}

// planChannelMessage runs the slash commands of a conversation and says where
// everything else goes. ctx carries the remote origin.
func (s *Shell) planChannelMessage(ctx context.Context, platform, chatID, threadID, rawText string) (route channelRoute) {
	txt := strings.TrimSpace(rawText)
	if s == nil || s.mem == nil {
		return channelRoute{}
	}
	chanKey := channelKey(platform, chatID, threadID)
	boundProj := s.boundProject(platform, chatID, threadID)
	cmd, rest := splitChannelCommand(txt)
	answer := func(reply string) channelRoute { return channelRoute{handled: true, reply: reply} }

	// 1. /projects — list available Claude Projects
	if cmd == "/projects" {
		projects := s.mem.ListProjects(false)
		if len(projects) == 0 {
			return answer("当前还没有项目。可在桌面端新建项目后使用 /use <项目名> 绑定。")
		}
		var sb strings.Builder
		sb.WriteString("📁 Agent Lite 项目列表：\n")
		for _, p := range projects {
			cfg := s.GetClaudeProjectConfig(p.ID)
			wCnt, rCnt := 0, 0
			for _, th := range cfg.Threads {
				if th.Status == ProjThreadWaiting {
					wCnt++
				} else if th.Status == ProjThreadWorking {
					rCnt++
				}
			}
			mark := "  "
			if p.ID == boundProj {
				mark = "👉 "
			}
			fmt.Fprintf(&sb, "%s%s (%s)", mark, p.Title, p.ID)
			if wCnt > 0 || rCnt > 0 {
				fmt.Fprintf(&sb, " · %d待拍板/%d运行中", wCnt, rCnt)
			}
			sb.WriteByte('\n')
		}
		sb.WriteString("\n发送 /use <项目名> 即可将当前聊天直连该项目主控（Main Chat）。")
		return answer(sb.String())
	}

	// 2. /use <project> or /project <project> [msg]
	if cmd == "/use" || cmd == "/project" {
		if rest == "" {
			return answer("用法：" + cmd + " <项目名>。发送 /projects 查看全部项目。")
		}
		projToken := rest
		followMsg := ""
		if cmd == "/project" {
			if _, whole := s.resolveProjectByQuery(rest); !whole {
				if sp := strings.IndexFunc(rest, unicode.IsSpace); sp > 0 {
					if _, ok := s.resolveProjectByQuery(rest[:sp]); ok {
						projToken = rest[:sp]
						followMsg = strings.TrimSpace(rest[sp:])
					}
				}
			}
		}
		pm, ok := s.resolveProjectByQuery(projToken)
		if !ok {
			return answer(fmt.Sprintf("未找到项目 %q，可发送 /projects 查看全部项目。", projToken))
		}
		s.BindChannelToClaudeProject(chanKey, pm.ID, true)
		if followMsg != "" {
			return channelRoute{handled: true, project: pm.ID, prompt: followMsg, command: true,
				reply: fmt.Sprintf("✓ 已切换至项目「%s」主控并派发指令。", pm.Title)}
		}
		return answer(fmt.Sprintf("✓ 已将当前会话直连项目「%s」主控（Main Chat）。\n现在直接发消息或链接将由项目主控协调；可用 /threads 查看子线程、/btw 拆新线程、/approve #1 批复。", pm.Title))
	}

	// 3. /unbind
	if cmd == "/unbind" {
		if boundProj == "" {
			return answer("当前会话没有绑定项目。")
		}
		for _, k := range []string{chanKey, channelKey(platform, chatID, ""), platform + ":*"} {
			s.BindChannelToClaudeProject(k, boundProj, false)
		}
		if next := s.boundProject(platform, chatID, threadID); next != "" {
			return answer(fmt.Sprintf("已解除项目 %s 的绑定；此会话现在沿用项目 %s 的默认绑定，再次发送 /unbind 可一并解除。", boundProj, next))
		}
		return answer("已解除项目主控直连，恢复常规收件箱模式。")
	}

	if boundProj == "" {
		switch cmd {
		case "/threads", "/btw", "/fork", "/approve", "/reply", "/resolve":
			return answer("当前会话还没有绑定项目。发送 /projects 查看项目，再用 /use <项目名> 绑定。")
		}
		return channelRoute{}
	}

	// 4. Commands inside a bound Claude Project: /threads, /btw, /approve, /reply, /resolve
	switch cmd {
	case "/threads":
		list, err := s.ListProjectThreads(ctx, "", boundProj, false)
		if err != nil {
			return answer("读取子线程失败：" + err.Error())
		}
		var order []string
		var sb strings.Builder
		pm, _ := s.mem.GetProject(boundProj)
		title := boundProj
		if pm.Title != "" {
			title = pm.Title
		}
		fmt.Fprintf(&sb, "🧵 项目「%s」活跃子线程：\n", title)
		idx := 0
		appendBucket := func(hdr string, items []mcpserver.ProjectThreadItem) {
			if len(items) == 0 {
				return
			}
			sb.WriteString("\n" + hdr + "\n")
			for _, it := range items {
				idx++
				order = append(order, it.SessionID)
				sub := it.WaitReason
				if sub == "" {
					sub = it.LastSummary
				}
				fmt.Fprintf(&sb, "#%d %s %s", idx, targetEmoji(it.Target), it.Title)
				if sub != "" {
					fmt.Fprintf(&sb, "\n   ↳ %s", oneLine(sub, 90))
				}
				sb.WriteByte('\n')
			}
		}
		appendBucket("● 等待你拍板 (Waiting on you):", list.Waiting)
		appendBucket("◌ 运行中 (Working):", list.Working)
		appendBucket("○ 空闲 (Idle):", list.Idle)
		if idx == 0 {
			sb.WriteString("暂无活跃子线程。直接发任务或 /btw <任务> 即可派发。")
		} else {
			sb.WriteString("\n回复 /approve #1 批准、/reply #1 <内容> 追加意见、或 /resolve #1 结项。")
		}
		ext := projChan(s)
		ext.mu.Lock()
		ext.lastThreadOrder[chanKey] = order
		ext.mu.Unlock()
		return answer(sb.String())

	case "/btw", "/fork":
		var fb string
		if err := s.uiDo(ctx, func() { _, fb = s.TryHandleProjectCoordinatorCommand(boundProj, strings.TrimSpace(cmd+" "+rest)) }); err != nil {
			return answer("执行失败：" + err.Error())
		}
		return answer(fb)

	case "/approve", "/reply", "/resolve":
		ref := rest
		body := ""
		if i := strings.IndexFunc(rest, unicode.IsSpace); i > 0 {
			ref, body = rest[:i], strings.TrimSpace(rest[i:])
		}
		if ref == "" {
			return answer("请指定子线程编号（如 /approve #1 或 /reply #1 修改标题）。")
		}
		targetSess := s.resolveChannelThreadRef(chanKey, boundProj, ref)
		if targetSess == "" {
			return answer(fmt.Sprintf("未找到子线程 %q，请先发 /threads 查看编号。", ref))
		}
		if cmd == "/resolve" {
			item, err := s.SetProjectThreadStatus(ctx, mcpserver.ProjectThreadStatusRequest{
				ProjectID: boundProj,
				SessionID: targetSess,
				Status:    ProjThreadResolved,
			})
			if err != nil {
				return answer("结项失败：" + err.Error())
			}
			return answer(fmt.Sprintf("✓ 已结项归档子线程「%s」。", item.Title))
		}
		done, failed := "✓ 已回复子线程「%s」，正在继续处理。", "回复失败："
		if cmd == "/approve" {
			done, failed = "✓ 已向子线程「%s」发送批准指令。", "发送失败："
			body = cmp.Or(body, "approve")
		}
		if body == "" {
			return answer("用法：/reply #1 <回复内容>")
		}
		item, err := s.SendProjectThreadMessage(ctx, mcpserver.ProjectThreadSendRequest{
			ProjectID: boundProj,
			SessionID: targetSess,
			Prompt:    body,
		})
		if err != nil {
			return answer(failed + err.Error())
		}
		return answer(fmt.Sprintf(done, item.Title))
	}

	// 5. Plain text message on a bound channel -> straight into Project Main Chat (Coordinator)!
	return channelRoute{handled: true, project: boundProj, prompt: txt}
}

func (s *Shell) resolveChannelThreadRef(chanKey, projectID, ref string) string {
	ref = strings.TrimSpace(strings.TrimPrefix(ref, "#"))
	if ref == "" {
		return ""
	}
	if n, err := strconv.Atoi(ref); err == nil && n >= 1 {
		ext := projChan(s)
		ext.mu.Lock()
		order := slices.Clone(ext.lastThreadOrder[chanKey])
		ext.mu.Unlock()
		if len(order) == 0 {
			if list, err := s.ListProjectThreads(context.Background(), "", projectID, false); err == nil {
				for _, it := range list.Waiting {
					order = append(order, it.SessionID)
				}
				for _, it := range list.Working {
					order = append(order, it.SessionID)
				}
				for _, it := range list.Idle {
					order = append(order, it.SessionID)
				}
			}
		}
		if n <= len(order) {
			return order[n-1]
		}
	}
	cfg := s.GetClaudeProjectConfig(projectID)
	if _, ok := cfg.Threads[ref]; ok {
		return ref
	}
	for id, th := range cfg.Threads {
		if strings.Contains(strings.ToLower(th.Title), strings.ToLower(ref)) {
			return id
		}
	}
	return ""
}

// ==================== OUTBOUND PROACTIVE PUSH TO IM CHANNELS ====================

func (s *Shell) notifyProjectChannelsCoordinatorReply(projectID, reply string) {
	if imbridge.IsSilentReply(reply) {
		return
	}
	ext := chanHub(s)
	ext.mu.Lock()
	taken := ext.waiting[memory.SanitizeSlug(projectID)] > 0
	ext.mu.Unlock()
	if taken {
		return // answers a channel's own turn, which delivers it there
	}
	cfg := s.GetClaudeProjectConfig(projectID)
	if len(cfg.BoundChannels) == 0 {
		return
	}
	title := projectID
	if s.mem != nil {
		if pm, err := s.mem.GetProject(projectID); err == nil && pm.Title != "" {
			title = pm.Title
		}
	}
	text := fmt.Sprintf("📋 [%s · 主控]\n%s", title, truncateRunes(strings.TrimSpace(reply), 1500, "\n…"))
	s.broadcastToBoundProjectChannels(projectID, cfg.BoundChannels, text)
}

func (s *Shell) notifyProjectChannelsThreadEvent(projectID, threadTitle, sessID, status, waitReason, summary string) {
	cfg := s.GetClaudeProjectConfig(projectID)
	if len(cfg.BoundChannels) == 0 {
		return
	}
	projTitle := projectID
	if s.mem != nil {
		if pm, err := s.mem.GetProject(projectID); err == nil && pm.Title != "" {
			projTitle = pm.Title
		}
	}
	var text string
	if status == ProjThreadWaiting {
		detail := waitReason
		if detail == "" {
			detail = summary
		}
		text = fmt.Sprintf("● [%s · 需要你拍板]\n线程：%s\n待确认：%s\n\n(发送 /threads 查看编号，或用 /approve #1 / /reply #1 直接批复)", projTitle, threadTitle, detail)
	} else {
		text = fmt.Sprintf("✓ [%s · 子线程完成]\n线程：%s\n摘要：%s", projTitle, threadTitle, summary)
	}
	s.broadcastToBoundProjectChannels(projectID, cfg.BoundChannels, text)
}

func (s *Shell) broadcastToBoundProjectChannels(projectID string, bound []string, text string) {
	hub := s.runningHub()
	for _, key := range s.projectChannelTargets(projectID, bound) {
		platform, chatID, _ := splitChannelKey(key)
		switch {
		case hub != nil && hub.Channel(platform) != nil:
			s.pushToChannel(key, text)
		case platform == imbridge.PlatformFeishu:
			s.sendFeishuTextAsync(chatID, text)
		}
	}
}

func (s *Shell) buildIMInboxItem(platform, msgID, chatID, sender, text string) apps.NewInboxItem {
	return apps.NewInboxItem{
		ExternalID:  platform + ":" + msgID,
		Kind:        apps.InboxTriage,
		Title:       oneLine(text, 56),
		Body:        text,
		Source:      strings.ToUpper(platform) + " · " + chatID,
		FromAgentID: sender,
		FromName:    sender,
		ThreadID:    chatID,
		MessageKind: "chat",
	}
}

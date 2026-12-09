package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/a2a"
	"agentlite/internal/apps"
)

func TestAgentNameNotificationsPermissionAndLAN_A2A_Inbox(t *testing.T) {
	e := newEnv(t)

	// 1. Custom Agent Name in Settings reflects in Settings & Panel header & A2A identity.
	sf := e.s.openFragment("builtin:settings", nil, "test")
	st := ui.NewTester(sf.view, 400, 620)
	settle(st)
	if err := st.Click("助理名称"); err != nil {
		t.Fatalf("focus agent name input: %v (texts=%q)", err, st.Texts())
	}
	// Replace text via setting update + verify UI + A2A identity sync.
	e.s.settings.update(func(x *Settings) { x.AgentName = "小陆的助理" })
	e.s.syncA2AIdentity()
	if got := e.s.settings.get().EffectiveAgentName(); got != "小陆的助理" {
		t.Fatalf("EffectiveAgentName=%q want 小陆的助理", got)
	}
	pt := ui.NewTester(e.s.PanelView, 400, 620)
	settle(pt)
	if !pt.HasText("小陆的助理") {
		t.Fatalf("expected custom Agent Name in panel header; texts=%q", pt.Texts())
	}

	// 2. Permissions card includes Notifications as 4th permission.
	pf := e.s.openFragment("builtin:permissions", nil, "test")
	pft := ui.NewTester(pf.view, 392, 540)
	settle(pft)
	pJoined := strings.Join(pft.Texts(), " | ")
	if !strings.Contains(pJoined, "通知权限") || !strings.Contains(pJoined, "0/4") {
		t.Fatalf("expected 4th Notifications permission (0/4); texts=%q", pJoined)
	}

	// 3. Splash cards for Inbox & LAN A2A follow Card 1 -> Card 2 without any back-to-splash button.
	for _, tc := range []struct {
		appID  string
		target string
	}{
		{"inbox", "builtin:inbox"},
		{"a2a", "builtin:a2a"},
	} {
		sp := e.s.openAppManual(tc.appID, "user")
		if sp.id != "splash:"+tc.appID {
			t.Fatalf("openAppManual(%q)=%q", tc.appID, sp.id)
		}
		spt := ui.NewTester(sp.view, 376, 536)
		settle(spt)
		spec, _ := e.s.splashSpecFor(sp.id)
		if err := spt.Click(spec.CTALabel); err != nil {
			t.Fatalf("click splash CTA %q: %v", spec.CTALabel, err)
		}
		spt.Frame()
		if e.s.frags.byID(tc.target) == nil {
			t.Fatalf("expected Card 2 %s to open from %s", tc.target, sp.id)
		}
	}

	// 4. Live LAN A2A: defaults to enabled, starts cleanly on ephemeral port + peer node sends message -> lands in Inbox -> opens Card 3 sidecar!
	if !e.s.settings.get().EffectiveA2AEnabled() {
		t.Fatalf("expected LAN A2A to default to enabled")
	}
	status, err := e.s.SetA2AEnabled(true, 0)
	if err != nil {
		t.Fatalf("SetA2AEnabled: %v", err)
	}
	defer e.s.stopA2A()
	if !status.Running || status.Identity.AgentName != "小陆的助理" {
		t.Fatalf("unexpected local A2A status: %+v", status)
	}

	peer := a2a.NewNode("ag-colleague", "老王的助理", "0.8.2")
	if err := peer.Start(0); err != nil {
		t.Fatalf("start peer: %v", err)
	}
	defer peer.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, _, err := peer.Send(ctx, status.ListenAddr, "周会同步", "明天上午 10 点一起测局域网 A2A", "question", "", ""); err != nil {
		t.Fatalf("peer.Send -> local: %v", err)
	}

	// Verify message landed in local Inbox!
	items := e.data.Inbox.List(apps.InboxA2A, apps.InboxPending)
	if len(items) != 1 || items[0].FromName != "老王的助理" || items[0].Title != "周会同步" {
		t.Fatalf("expected incoming A2A message in Inbox, got %+v", items)
	}

	// Clicking the Inbox item opens Card 3 (independent detail sidecar "inbox_item").
	ibx := e.s.openFragment("builtin:inbox", nil, "test")
	it := ui.NewTester(ibx.view, 408, 540)
	settle(it)
	if err := it.Click("周会同步"); err != nil {
		t.Fatalf("click inbox item: %v (texts=%q)", err, it.Texts())
	}
	it.Frame()
	if kind, id, _ := e.s.SidecarOpen(); kind != "inbox_item" || id != items[0].ID {
		t.Fatalf("expected inbox_item sidecar, got kind=%q id=%q", kind, id)
	}

	// Clicking peer in builtin:a2a opens Card 3 (independent peer messaging sidecar "a2a_peer").
	a2af := e.s.openFragment("builtin:a2a", nil, "test")
	at := ui.NewTester(a2af.view, 418, 560)
	settle(at)
	if err := at.Click("老王的助理"); err != nil {
		t.Fatalf("click peer in A2A card: %v (texts=%q)", err, at.Texts())
	}
	at.Frame()
	if kind, _, _ := e.s.SidecarOpen(); kind != "a2a_peer" {
		t.Fatalf("expected a2a_peer sidecar, got %q", kind)
	}
}

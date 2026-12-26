package botroom

import (
	"reflect"
	"testing"

	"agentlite/internal/botroster"
)

func TestExtractRoomMentions_LongestNameWithoutSeparator(t *testing.T) {
	r, _, m := setupRoomTestEnv(t)

	rock, err := r.Create(botroster.CreateBotRequest{Name: "磐石", WorkDir: "/tmp/proj-m"})
	if err != nil {
		t.Fatalf("Create 磐石: %v", err)
	}
	rock2, err := r.Create(botroster.CreateBotRequest{Name: "磐石二号", WorkDir: "/tmp/proj-m"})
	if err != nil {
		t.Fatalf("Create 磐石二号: %v", err)
	}
	fe, err := r.Create(botroster.CreateBotRequest{Name: "前端Bot", Handle: "fe", WorkDir: "/tmp/proj-m"})
	if err != nil {
		t.Fatalf("Create fe: %v", err)
	}
	outsider, err := r.Create(botroster.CreateBotRequest{Name: "旁观者", WorkDir: "/tmp/proj-m"})
	if err != nil {
		t.Fatalf("Create outsider: %v", err)
	}

	grp, err := m.CreateGroup(CreateGroupRequest{
		Name:       "磐石群",
		Mode:       ModeAdmin,
		AdminBotID: "main",
		MemberIDs:  []string{"main", rock.ID, rock2.ID, fe.ID},
	})
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	m.mu.Lock()
	g := m.groups[grp.ID]
	m.mu.Unlock()
	if g == nil {
		t.Fatalf("group %s not loaded", grp.ID)
	}

	cases := []struct {
		name string
		text string
		want []string
	}{
		{"cjk name glued to text", "@磐石你看下这个报错", []string{rock.ID}},
		{"longer name wins", "@磐石二号你来", []string{rock2.ID}},
		{"both in one message", "@磐石二号 和 @磐石看下", []string{rock2.ID, rock.ID}},
		{"fullwidth marker", "＠磐石二号，辛苦", []string{rock2.ID}},
		{"display name with latin tail glued to cjk", "@前端Bot看下样式", []string{fe.ID}},
		{"handle case-insensitive", "@FE please check", []string{fe.ID}},
		{"handle must not match inside a longer latin word", "@feature flag is on", nil},
		{"non-member is ignored", "@旁观者 看下", nil},
		{"duplicates collapse", "@磐石 @磐石 @磐石", []string{rock.ID}},
		{"no mention", "大家看下", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := m.extractRoomMentions(g, tc.text)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("extractRoomMentions(%q) = %v, want %v (outsider=%s)", tc.text, got, tc.want, outsider.ID)
			}
		})
	}

	// The wake path uses the same resolution.
	inv, err := m.PostUserInvite(grp.ID, "Lu", "@磐石你看下")
	if err != nil {
		t.Fatalf("PostUserInvite: %v", err)
	}
	if !reflect.DeepEqual(inv.WakeTargets, []string{rock.ID}) {
		t.Fatalf("WakeTargets = %v, want [%s]", inv.WakeTargets, rock.ID)
	}
}

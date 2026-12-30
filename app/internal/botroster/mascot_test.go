package botroster

import (
	"slices"
	"testing"
	"time"
)

func TestMascotDefaultsAndChoice(t *testing.T) {
	seen := map[string]bool{}
	for range 200 {
		id := NewBotID()
		m := DefaultMascot(id)
		if m != DefaultMascot(id) || m == MascotNova || NormalizeMascot(m) != m {
			t.Fatalf("default of %s is %q", id, m)
		}
		seen[m] = true
	}
	if len(seen) != len(Mascots)-1 {
		t.Errorf("defaults use %d of %d characters", len(seen), len(Mascots)-1)
	}

	dir, priv := t.TempDir(), t.TempDir()
	r, err := Open(Options{StateDir: dir, PrivateBotsRoot: priv, MainName: "Chief"})
	if err != nil {
		t.Fatal(err)
	}
	if main, ok := r.Get(MainBotID, true); !ok || main.MascotKind() != MascotNova {
		t.Fatalf("the Chief is %q", main.MascotKind())
	}
	bot, err := r.Create(CreateBotRequest{Name: "Archie", Handle: "arch", Mascot: " Crane "})
	if err != nil || bot.MascotKind() != "crane" {
		t.Fatalf("created with %q, err %v", bot.MascotKind(), err)
	}
	fox, unknown := "fox", "dragon"
	if _, err := r.Update(bot.ID, UpdateBotPatch{Mascot: &fox}); err != nil {
		t.Fatal(err)
	}
	r, err = Open(Options{StateDir: dir, PrivateBotsRoot: priv, MainName: "Chief"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Get(bot.ID, true); got.MascotKind() != "fox" {
		t.Fatalf("after a restart it is %q", got.MascotKind())
	}
	if got, err := r.Update(bot.ID, UpdateBotPatch{Mascot: &unknown}); err != nil || got.MascotKind() != DefaultMascot(bot.ID) {
		t.Fatalf("an unknown character gives %q, err %v", got.MascotKind(), err)
	}
}

// A Bot that nobody chose a character for keeps the one it had when there were
// only eight.
func TestOlderBotsKeepTheirDefaultMascot(t *testing.T) {
	first := []string{"nova", "owl", "hound", "otter", "fox", "angler", "cubit", "crane"}
	if len(Mascots) != 12 || !slices.Equal(Mascots[:firstMascots], first) {
		t.Fatalf("mascots are %q", Mascots)
	}
	before := mascotsGrewAt.Add(-time.Hour)
	// As the release with eight characters gave them.
	for id, want := range map[string]string{"bot-1a2b3c4d": "otter", "bot-deadbeef": "otter", "bot-00000001": "hound", "bot-cafe0123": "otter"} {
		if got := (BotProfile{ID: id, CreatedAt: before}).MascotKind(); got != want {
			t.Errorf("%s was %s and is now %s", id, want, got)
		}
	}
	newer := 0
	for range 200 {
		id := NewBotID()
		if !slices.Contains(first, (BotProfile{ID: id, CreatedAt: mascotsGrewAt}).MascotKind()) {
			newer++
		}
	}
	if newer == 0 {
		t.Error("new Bots never get a new character")
	}
}

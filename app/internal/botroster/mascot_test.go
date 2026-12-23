package botroster

import "testing"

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

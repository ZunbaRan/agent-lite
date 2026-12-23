package botroster

import (
	"hash/fnv"
	"slices"
	"strings"
)

// MascotNova is the Chief's own character.
const MascotNova = "nova"

// Mascots lists the avatar characters in display order.
var Mascots = []string{MascotNova, "owl", "hound", "otter", "fox", "angler", "cubit", "crane"}

// NormalizeMascot returns raw as one of Mascots, or "" for no choice.
func NormalizeMascot(raw string) string {
	m := strings.ToLower(strings.TrimSpace(raw))
	if slices.Contains(Mascots, m) {
		return m
	}
	return ""
}

// DefaultMascot is the character of a Bot that nobody chose one for: always
// the same one for the same ID, and never the Chief's.
func DefaultMascot(botID string) string {
	id := strings.TrimSpace(botID)
	if id == "" || id == MainBotID {
		return MascotNova
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	rest := Mascots[1:]
	return rest[h.Sum32()%uint32(len(rest))]
}

// MascotKind is the character to draw for p: the chosen one, else its default.
func (p BotProfile) MascotKind() string {
	if m := NormalizeMascot(p.Mascot); m != "" {
		return m
	}
	return DefaultMascot(p.ID)
}

package botroster

import (
	"fmt"
	"strings"
)

// AddrKind identifies the namespace of a logical thread address.
type AddrKind string

const (
	AddrKindMain       AddrKind = "main"
	AddrKindForeground AddrKind = "foreground"
	AddrKindTask       AddrKind = "task"
	AddrKindRoom       AddrKind = "room"
)

// ParsedAddress represents a validated logical address decoupled from volatile
// physical sessionId files.
type ParsedAddress struct {
	Raw    string
	Kind   AddrKind
	BotID  string
	WorkID string
	RoomID string
}

// FormatForegroundAddr returns the canonical foreground logical address for botID.
func FormatForegroundAddr(botID string) string {
	id := strings.TrimSpace(botID)
	if id == "" || id == MainBotID {
		return MainBotID
	}
	return "foreground:" + id
}

// FormatTaskAddr returns the isolated background task logical address.
func FormatTaskAddr(workID string) string {
	return "task:" + strings.TrimSpace(workID)
}

// FormatRoomAddr returns a Bot's private room-scoped session logical address.
func FormatRoomAddr(roomID, botID string) string {
	return "room:" + strings.TrimSpace(roomID) + ":" + strings.TrimSpace(botID)
}

// ParseLogicalAddress parses "main", "foreground:<botId>", "task:<workId>",
// or "room:<roomId>:<botId>".
func ParseLogicalAddress(addr string) (ParsedAddress, error) {
	raw := strings.TrimSpace(addr)
	if raw == "" {
		return ParsedAddress{}, fmt.Errorf("empty logical address")
	}
	if raw == MainBotID || raw == "foreground:main" {
		return ParsedAddress{
			Raw:   MainBotID,
			Kind:  AddrKindMain,
			BotID: MainBotID,
		}, nil
	}
	if strings.HasPrefix(raw, "foreground:") {
		botID := strings.TrimSpace(strings.TrimPrefix(raw, "foreground:"))
		if botID == "" {
			return ParsedAddress{}, fmt.Errorf("invalid foreground address %q: missing botId", addr)
		}
		if botID == MainBotID {
			return ParsedAddress{Raw: MainBotID, Kind: AddrKindMain, BotID: MainBotID}, nil
		}
		return ParsedAddress{
			Raw:   "foreground:" + botID,
			Kind:  AddrKindForeground,
			BotID: botID,
		}, nil
	}
	if strings.HasPrefix(raw, "task:") {
		workID := strings.TrimSpace(strings.TrimPrefix(raw, "task:"))
		if workID == "" {
			return ParsedAddress{}, fmt.Errorf("invalid task address %q: missing workId", addr)
		}
		return ParsedAddress{
			Raw:    "task:" + workID,
			Kind:   AddrKindTask,
			WorkID: workID,
		}, nil
	}
	if strings.HasPrefix(raw, "room:") {
		rest := strings.TrimPrefix(raw, "room:")
		parts := strings.Split(rest, ":")
		if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
			return ParsedAddress{}, fmt.Errorf("invalid room address %q: want room:<roomId>:<botId>", addr)
		}
		return ParsedAddress{
			Raw:    "room:" + strings.TrimSpace(parts[0]) + ":" + strings.TrimSpace(parts[1]),
			Kind:   AddrKindRoom,
			RoomID: strings.TrimSpace(parts[0]),
			BotID:  strings.TrimSpace(parts[1]),
		}, nil
	}
	return ParsedAddress{}, fmt.Errorf("unrecognized logical address %q", addr)
}

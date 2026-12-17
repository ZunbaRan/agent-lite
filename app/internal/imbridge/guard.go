package imbridge

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// ErrRemoteCheckScriptBlocked is returned whenever a remote IM bridge context
// attempts to create, edit, or dry-run a check_script automation without local
// desktop user confirmation.
var ErrRemoteCheckScriptBlocked = errors.New("remote IM bridge cannot create, edit, or dry-run check_script schedules without desktop confirmation")

type remoteOriginKey struct{}

// WithRemoteOrigin tags ctx with a trusted remote IM channel identifier
// (e.g. "feishu" or "telegram") so downstream tools enforce desktop-only confirmation gates.
func WithRemoteOrigin(ctx context.Context, channel string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch == "" {
		ch = "im"
	}
	return context.WithValue(ctx, remoteOriginKey{}, ch)
}

// RemoteOrigin reports the remote IM channel bound to ctx, if any.
func RemoteOrigin(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	ch, ok := ctx.Value(remoteOriginKey{}).(string)
	if !ok || strings.TrimSpace(ch) == "" {
		return "", false
	}
	return ch, true
}

// GuardCheckScriptContext blocks check_script creation, editing, or dry-run
// execution whenever ctx originates from a remote IM bridge.
func GuardCheckScriptContext(ctx context.Context) error {
	if ch, ok := RemoteOrigin(ctx); ok {
		return fmt.Errorf("%w (origin=%s)", ErrRemoteCheckScriptBlocked, ch)
	}
	return nil
}

// ValidateRemoteScheduleCommand inspects an inbound Feishu or Telegram command
// payload and rejects any direct remote attempt to create, update, or dry-run
// a check_script schedule.
func ValidateRemoteScheduleCommand(channel, text string) error {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return nil
	}
	hasSchedule := strings.Contains(low, "schedule") || strings.HasPrefix(low, "/schedule") || strings.Contains(low, "schedule_manage")
	hasScript := strings.Contains(low, "check_script") ||
		strings.Contains(low, "check-script") ||
		strings.Contains(low, "--script") ||
		strings.Contains(low, "test_script") ||
		strings.Contains(low, "schedules/test")
	if hasSchedule && hasScript {
		ch := strings.TrimSpace(channel)
		if ch == "" {
			ch = "im"
		}
		return fmt.Errorf("%w (channel=%s)", ErrRemoteCheckScriptBlocked, ch)
	}
	return nil
}

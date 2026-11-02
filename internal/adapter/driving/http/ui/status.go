package ui

import (
	"context"
	"strings"
)

// statusTone maps a state word to its veil. Every state also carries the word
// itself, so the color is never the only signal.
func statusTone(state string) string {
	switch state {
	case "ready", "active", "sent", "synced", "reachable", "accepted":
		return "bw-veil-success"
	case "pending", "processing", "updating", "drift", "invited", "not_queued", "provisioning", "never_signed_in":
		return "bw-veil-info"
	case "suspended", "unhealthy", "incompatible", "attention":
		return "bw-veil-warning"
	case "error", "failed", "unreachable", "no_active_owner":
		return "bw-veil-danger"
	default:
		if strings.HasPrefix(state, "error ") {
			return "bw-veil-danger"
		}
		return "bw-veil-neutral"
	}
}

// statusLabel translates a state word. An application error carries its code,
// which is shown as is.
func statusLabel(ctx context.Context, state string) string {
	if code, ok := strings.CutPrefix(state, "error "); ok {
		return t(ctx, "status.error_code", code)
	}
	if state == "" {
		state = "unknown"
	}
	return t(ctx, "status."+state)
}

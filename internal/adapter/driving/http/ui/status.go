package ui

import "strings"

// statusTone maps a state word to its veil. Every state also carries the word
// itself, so the color is never the only signal.
func statusTone(state string) string {
	switch state {
	case "ready", "active", "sent", "synced", "reachable", "accepted":
		return "bw-veil-success"
	case "pending", "processing", "updating", "drift", "invited", "not_queued", "provisioning":
		return "bw-veil-info"
	case "suspended", "unhealthy", "incompatible", "attention":
		return "bw-veil-warning"
	case "error", "failed", "unreachable":
		return "bw-veil-danger"
	default:
		if strings.HasPrefix(state, "error ") {
			return "bw-veil-danger"
		}
		return "bw-veil-neutral"
	}
}

// statusLabel turns a stored state into sentence-case copy.
func statusLabel(state string) string {
	if state == "" {
		return "Unknown"
	}
	state = strings.ReplaceAll(state, "_", " ")
	return strings.ToUpper(state[:1]) + state[1:]
}

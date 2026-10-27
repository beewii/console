package domain

import "strings"

// Access email states, as the outbox records them. NotQueued covers an account
// whose message was never queued or has been purged after delivery.
const (
	AccessEmailNotQueued  = "not_queued"
	AccessEmailPending    = "pending"
	AccessEmailProcessing = "processing"
	AccessEmailSent       = "sent"
	AccessEmailFailed     = "failed"
)

// CanRequeueAccessEmail reports whether an access email may be sent again: the
// account is active, has never signed in, and no delivery is under way.
func CanRequeueAccessEmail(account Account) bool {
	return account.Status == StatusActive && !account.FirstLoginCompleted &&
		account.AccessEmail != AccessEmailPending && account.AccessEmail != AccessEmailProcessing
}

// AccountTeam is one team membership of an account, named with its
// organization so a person's page can list it without further reads.
type AccountTeam struct {
	OrganizationID   string
	OrganizationSlug string
	OrganizationName string
	TeamID           string
	TeamSlug         string
	TeamName         string
	Status           Status
}

// Person names someone without exposing their address, for readers that may
// see who manages an organization but not how to reach them.
type Person struct {
	UserID      string
	DisplayName string
}

// NormalizeEmail returns the form account addresses are stored in, or a
// validation error.
func NormalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" || len(email) > 320 || !strings.Contains(email, "@") || strings.IndexFunc(email, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", &ValidationError{Field: "email", Message: "must be a normalized email address"}
	}
	return email, nil
}

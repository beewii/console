package domain

import (
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode"
)

// ErrLastAdmin protects the instance's last admin:platform holder, whatever
// source grants it.
var ErrLastAdmin = errors.New("platform keeps at least one admin:platform")

// The sources of a platform grant. Configuration and the identity provider
// are read-only here: only a console grant is the team's to change.
const (
	SourceConfig  = "config"
	SourceIdP     = "idp"
	SourceConsole = "console"
)

// The platform audit actions of the team's own acts. Their subject is the
// member's principal ID, never an address.
const (
	ActionMemberGranted     = "platform_member.granted"
	ActionMemberRoleChanged = "platform_member.role_changed"
	ActionMemberRevoked     = "platform_member.revoked"
)

// Grant is the platform role one source gives a member. Role is the role's
// reference, and RoleName the current name of a custom role, empty for a
// built-in one. GrantedBy is the current address of the person who made a
// console grant, empty for the other sources, when that person has no
// address, or when they are gone, which GrantorGone tells.
type Grant struct {
	Source, Role, RoleName, GrantedBy string
	GrantorGone                       bool
	GrantedAt                         time.Time
}

// Member is a principal holding at least one platform grant. Pending means
// nobody has signed in with its address yet; LastSignInAt is then zero.
type Member struct {
	PrincipalID, Email string
	Grants             []Grant
	Pending            bool
	LastSignInAt       time.Time
}

// ConsoleGrant returns the member's console grant, the only one the team
// may change or revoke.
func (m Member) ConsoleGrant() (Grant, bool) {
	for _, grant := range m.Grants {
		if grant.Source == SourceConsole {
			return grant, true
		}
	}
	return Grant{}, false
}

// TeamEvent is one platform_member record of the access journal. Actor and
// Subject are the current addresses of the principals, read when the journal
// is: the audit itself keeps identifiers only. Either is empty for a principal
// without an address or since deleted. Unattributed means the record names no
// actor: the configuration acted, or the actor's principal is gone.
// SubjectGone means the subject's principal is deleted.
type TeamEvent struct {
	Action, Actor, Subject    string
	Unattributed, SubjectGone bool
	OccurredAt                time.Time
}

// NormalizeMemberEmail returns the address a team member is added by, as
// principals store it: a bare mailbox, as CONSOLE_PLATFORM_ADMIN_EMAILS
// requires, so that a verified sign-in can match it and a notice reach it.
func NormalizeMemberEmail(email string) (string, error) {
	email, err := normalizeEmail("email", email)
	if err != nil {
		return "", err
	}
	parsed, parseErr := mail.ParseAddress(email)
	_, host, _ := strings.Cut(email, "@")
	// A single-label domain or a domain literal routes nowhere a notice can go.
	if parseErr != nil || parsed.Name != "" || parsed.Address != email || strings.Contains(email, `"`) ||
		strings.ContainsFunc(email, func(r rune) bool { return unicode.IsSpace(r) }) ||
		!strings.Contains(strings.Trim(host, "."), ".") || strings.HasPrefix(host, "[") {
		return "", &ValidationError{Field: "email", Message: "must be a bare email address"}
	}
	return email, nil
}

// NormalizeConfirmation returns an address typed to confirm an act on a
// member, normalized as sign-in stores a verified address, so that the store
// can compare it with any address a member holds.
func NormalizeConfirmation(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return "", &ValidationError{Field: "confirm", Message: "must repeat the member's address"}
	}
	return email, nil
}

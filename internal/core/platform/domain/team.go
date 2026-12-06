package domain

import (
	"errors"
	"time"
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

// Grant is the platform role one source gives a member. GrantedBy is the
// current address of the person who made a console grant, empty for the
// other sources or when that person is gone.
type Grant struct {
	Source, Role, GrantedBy string
	GrantedAt               time.Time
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
// is: the audit itself keeps identifiers only. Either is empty for nobody, or
// a principal since deleted.
type TeamEvent struct {
	Action, Actor, Subject string
	OccurredAt             time.Time
}

// NormalizeMemberEmail returns the address a team member is added by, as
// principals store it.
func NormalizeMemberEmail(email string) (string, error) {
	return normalizeEmail("email", email)
}

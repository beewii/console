package httpadapter

import (
	"strings"
	"time"

	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// eventNames resolves the identifiers an audit record carries into the names a
// reader recognizes. A missing name falls back to a neutral word rather than
// an identifier.
type eventNames struct {
	people        map[string]string
	organizations map[string]string
}

func newEventNames(accounts []tenantdomain.Account, organizations []tenantdomain.Organization) eventNames {
	names := eventNames{people: map[string]string{}, organizations: map[string]string{}}
	for _, account := range accounts {
		names.people[account.UserID] = accountName(account)
	}
	for _, organization := range organizations {
		names.organizations[organization.ID] = organization.Name
	}
	return names
}

func accountName(account tenantdomain.Account) string {
	if account.DisplayName != "" {
		return account.DisplayName
	}
	return account.Email
}

func memberName(member tenantdomain.OrganizationMember) string {
	if member.DisplayName != "" {
		return member.DisplayName
	}
	return member.Email
}

func (n eventNames) person(userID string) string {
	if name, ok := n.people[userID]; ok {
		return name
	}
	return "a person"
}

func (n eventNames) organization(organizationID string) string {
	if name, ok := n.organizations[organizationID]; ok {
		return name
	}
	return "an organization"
}

func (n eventNames) actor(event tenantdomain.Event) string {
	switch {
	case event.ActorURI != "":
		return "The control plane"
	case event.ActorUserID != "":
		if name, ok := n.people[event.ActorUserID]; ok {
			return name
		}
	}
	return "Someone"
}

// sentence writes one audit record as a sentence. Records carry no previous
// or new value, so a change is named without its direction.
func (n eventNames) sentence(event tenantdomain.Event) string {
	actor := n.actor(event)
	first, second, _ := strings.Cut(event.SubjectID, ":")
	switch event.Action {
	case tenantdomain.EventOrganizationCreated:
		return actor + " created " + n.organization(event.SubjectID)
	case tenantdomain.EventOrganizationStatusChanged:
		return actor + " changed the status of " + n.organization(event.SubjectID)
	case tenantdomain.EventMembershipGranted:
		return actor + " added " + n.person(second) + " to " + n.organization(first)
	case tenantdomain.EventMembershipRoleChanged:
		return actor + " changed the role of " + n.person(second) + " in " + n.organization(first)
	case tenantdomain.EventMembershipStatusChanged:
		return actor + " changed the access of " + n.person(second) + " to " + n.organization(first)
	case tenantdomain.EventAccountCreated:
		return actor + " created an account for " + n.person(event.SubjectID)
	case tenantdomain.EventAccountStatusChanged:
		return actor + " changed the account status of " + n.person(event.SubjectID)
	case tenantdomain.EventAccountTenantRoleChanged:
		return actor + " changed the workspace role of " + n.person(event.SubjectID)
	case tenantdomain.EventTeamCreated:
		return actor + " created a team"
	case tenantdomain.EventTeamUpdated:
		return actor + " renamed a team"
	case tenantdomain.EventTeamStatusChanged:
		return actor + " changed the status of a team"
	case tenantdomain.EventTeamDeleted:
		return actor + " deleted a team"
	case tenantdomain.EventTeamMembershipCreated, tenantdomain.EventTeamMembershipGranted:
		return actor + " added " + n.person(second) + " to a team"
	case tenantdomain.EventTeamMembershipUpdated, tenantdomain.EventTeamMembershipStatusChanged:
		return actor + " changed the team membership of " + n.person(second)
	}
	return actor + " made a change"
}

// concerns reports whether an event is about the person: their account,
// one of their memberships, or one of their team memberships.
func eventConcerns(event tenantdomain.Event, userID string) bool {
	switch event.SubjectType {
	case tenantdomain.SubjectAccount:
		return event.SubjectID == userID
	case tenantdomain.SubjectOrganizationMembership, tenantdomain.SubjectTeamMembership:
		return strings.HasSuffix(event.SubjectID, ":"+userID)
	}
	return false
}

// eventKinds are the activity filters, keyed by the subject types they cover.
var eventKinds = []struct{ Key, Label string }{
	{"", "All"},
	{"account", "Accounts"},
	{"organization", "Organizations"},
	{"organization_membership", "Memberships"},
	{"team", "Teams"},
}

func eventMatchesKind(event tenantdomain.Event, kind string) bool {
	switch kind {
	case "":
		return true
	case "team":
		return event.SubjectType == tenantdomain.SubjectTeam || event.SubjectType == tenantdomain.SubjectTeamMembership
	}
	return string(event.SubjectType) == kind
}

type activityDay struct {
	Label string
	Items []activityItem
}

type activityItem struct {
	Sentence string
	// Via names a non-person actor, such as a provisioning client, so the
	// record stays attributable.
	Via string
	At  time.Time
}

// groupByDay keeps the events' order and starts a group at each UTC day.
func groupByDay(events []tenantdomain.Event, names eventNames, now time.Time) []activityDay {
	var days []activityDay
	for _, event := range events {
		label := dayLabel(event.OccurredAt, now)
		if len(days) == 0 || days[len(days)-1].Label != label {
			days = append(days, activityDay{Label: label})
		}
		days[len(days)-1].Items = append(days[len(days)-1].Items, activityItem{Sentence: names.sentence(event), Via: event.ActorURI, At: event.OccurredAt})
	}
	return days
}

func dayLabel(at, now time.Time) string {
	at, now = at.UTC(), now.UTC()
	day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch today.Sub(day) {
	case 0:
		return "Today"
	case 24 * time.Hour:
		return "Yesterday"
	}
	return at.Format("Mon 2 Jan 2006")
}

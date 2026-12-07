package httpadapter

import (
	"context"
	"strconv"
	"strings"
	"time"

	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// platformActorURI marks a tenant audit record written from the administrator
// shell; the administrator's identity stays in the platform audit.
const platformActorURI = "urn:console:actor:platform"

// pluginActorPrefix starts the URI of a platform plugin that ran a tenancy
// command. A platform plugin stays invisible to tenants, so the record reads
// as the platform operator's; the platform audit names the plugin.
const pluginActorPrefix = "urn:console:actor:plugin:"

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

func (n eventNames) person(ctx context.Context, userID string) string {
	if name, ok := n.people[userID]; ok {
		return name
	}
	return t(ctx, "activity.unknown_person")
}

func (n eventNames) organization(ctx context.Context, organizationID string) string {
	if name, ok := n.organizations[organizationID]; ok {
		return name
	}
	return t(ctx, "activity.unknown_organization")
}

func (n eventNames) actor(ctx context.Context, event tenantdomain.Event) string {
	switch {
	case event.ActorURI == platformActorURI, strings.HasPrefix(event.ActorURI, pluginActorPrefix):
		return t(ctx, "activity.actor_platform")
	case event.ActorURI != "":
		return t(ctx, "activity.actor_control_plane")
	case event.ActorUserID != "":
		if name, ok := n.people[event.ActorUserID]; ok {
			return name
		}
	}
	return t(ctx, "activity.actor_someone")
}

// sentence writes one audit record as a sentence. Records carry no previous
// or new value, so a change is named without its direction.
func (n eventNames) sentence(ctx context.Context, event tenantdomain.Event) string {
	actor := n.actor(ctx, event)
	first, second, _ := strings.Cut(event.SubjectID, ":")
	switch event.Action {
	case tenantdomain.EventTenantUpdated, tenantdomain.EventTenantRecordUpdated:
		return t(ctx, "activity.tenant_updated", actor)
	case tenantdomain.EventOrganizationCreated:
		return t(ctx, "activity.organization_created", actor, n.organization(ctx, event.SubjectID))
	case tenantdomain.EventOrganizationStatusChanged:
		return t(ctx, "activity.organization_status_changed", actor, n.organization(ctx, event.SubjectID))
	case tenantdomain.EventMembershipGranted:
		return t(ctx, "activity.membership_granted", actor, n.person(ctx, second), n.organization(ctx, first))
	case tenantdomain.EventMembershipRoleChanged:
		return t(ctx, "activity.membership_role_changed", actor, n.person(ctx, second), n.organization(ctx, first))
	case tenantdomain.EventMembershipStatusChanged:
		return t(ctx, "activity.membership_status_changed", actor, n.person(ctx, second), n.organization(ctx, first))
	case tenantdomain.EventAccountCreated:
		return t(ctx, "activity.account_created", actor, n.person(ctx, event.SubjectID))
	case tenantdomain.EventAccountStatusChanged:
		return t(ctx, "activity.account_status_changed", actor, n.person(ctx, event.SubjectID))
	case tenantdomain.EventAccountTenantRoleChanged:
		return t(ctx, "activity.account_role_changed", actor, n.person(ctx, event.SubjectID))
	case tenantdomain.EventAccountUpdated:
		return t(ctx, "activity.account_updated", actor, n.person(ctx, event.SubjectID))
	case tenantdomain.EventContactDesignated:
		return t(ctx, "activity.contact_designated", actor, n.person(ctx, event.SubjectID))
	case tenantdomain.EventContactUpdated:
		return t(ctx, "activity.contact_updated", actor, n.person(ctx, event.SubjectID))
	case tenantdomain.EventContactWithdrawn:
		return t(ctx, "activity.contact_withdrawn", actor, n.person(ctx, event.SubjectID))
	case tenantdomain.EventTeamCreated:
		return t(ctx, "activity.team_created", actor)
	case tenantdomain.EventTeamUpdated:
		return t(ctx, "activity.team_updated", actor)
	case tenantdomain.EventTeamStatusChanged:
		return t(ctx, "activity.team_status_changed", actor)
	case tenantdomain.EventTeamDeleted:
		return t(ctx, "activity.team_deleted", actor)
	case tenantdomain.EventTeamMembershipCreated, tenantdomain.EventTeamMembershipGranted:
		return t(ctx, "activity.team_membership_granted", actor, n.person(ctx, second))
	case tenantdomain.EventTeamMembershipUpdated, tenantdomain.EventTeamMembershipStatusChanged:
		return t(ctx, "activity.team_membership_changed", actor, n.person(ctx, second))
	}
	return t(ctx, "activity.other", actor)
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
// Label is a message key.
var eventKinds = []struct{ Key, Label string }{
	{"", "activity.kind.all"},
	{"account", "activity.kind.accounts"},
	{"organization", "activity.kind.organizations"},
	{"organization_membership", "activity.kind.memberships"},
	{"team", "activity.kind.teams"},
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
func groupByDay(ctx context.Context, events []tenantdomain.Event, names eventNames, now time.Time) []activityDay {
	var days []activityDay
	for _, event := range events {
		label := dayLabel(ctx, event.OccurredAt, now)
		if len(days) == 0 || days[len(days)-1].Label != label {
			days = append(days, activityDay{Label: label})
		}
		via := event.ActorURI
		if strings.HasPrefix(via, pluginActorPrefix) {
			via = platformActorURI
		}
		days[len(days)-1].Items = append(days[len(days)-1].Items, activityItem{Sentence: names.sentence(ctx, event), Via: via, At: event.OccurredAt})
	}
	return days
}

// dayLabel names a day in the request language. Weekday and month names come
// from the catalogs, since time.Format only writes English.
func dayLabel(ctx context.Context, at, now time.Time) string {
	at, now = at.UTC(), now.UTC()
	day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch today.Sub(day) {
	case 0:
		return t(ctx, "date.today")
	case 24 * time.Hour:
		return t(ctx, "date.yesterday")
	}
	return t(ctx, "date.day", t(ctx, "date.weekday."+strconv.Itoa(int(at.Weekday()))), at.Day(), t(ctx, "date.month."+strconv.Itoa(int(at.Month()))), strconv.Itoa(at.Year()))
}

package httpadapter

import (
	"github.com/a-h/templ"
	"github.com/axadrn/shadcn-templ/v2/components/badge"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

type tenantsState struct {
	Tenants       []authdomain.TenantAccess
	PlatformAdmin bool
}

// View state is passed as one value per page so a template never has to decide
// what the viewer may do. The handler answers that once, from the permissions.

type organizationsState struct {
	Organizations []tenantdomain.Organization
	// Administrative shows the tenant console entry. It follows the tenant
	// role, which is why a tenant owner sees the link on pages that are
	// otherwise organization-scoped.
	Administrative bool
}

type organizationState struct {
	Access         tenantdomain.OrganizationAccess
	Administrative bool
	CanManage      bool
	CanManageTeams bool
	// Launches replaces the setup steps when applications are declared and
	// the tenant host is known. Settings links are present for tenant owners.
	// LauncherUnavailable reports that they could not be read.
	Launches            []appsyncdomain.Launch
	LauncherUnavailable bool
}

type teamsState struct {
	Organization tenantdomain.Organization
	Teams        []tenantdomain.Team
	Writable     bool
}

// teamState splits writability because teams and their memberships can have
// different owners.
type teamState struct {
	Organization    tenantdomain.Organization
	Team            tenantdomain.Team
	Members         []tenantdomain.TeamMember
	Candidates      []tenantdomain.OrganizationMember
	TeamWritable    bool
	MembersWritable bool
}

func (s teamState) Path() string { return teamPath(s.Organization, s.Team.Slug) }

// candidateLabel names an organization member in the add-member list. A
// suspended organization membership can still join a team, so it is marked.
func candidateLabel(member tenantdomain.OrganizationMember) string {
	label := member.Email
	if member.DisplayName != "" {
		label = member.DisplayName + " (" + member.Email + ")"
	}
	if member.Status != tenantdomain.StatusActive {
		label += " - " + string(member.Status)
	}
	return label
}

type adminOrganizationsState struct {
	Organizations []tenantdomain.Organization
	Writable      bool
}

type adminAccountsState struct {
	Accounts []tenantdomain.Account
	Writable bool
}

type membersState struct {
	Organization tenantdomain.Organization
	Members      []tenantdomain.OrganizationMember
	Writable     bool
	// Administrative selects the tenant console form action instead of the
	// organization one, because the two routes carry different authorization.
	Administrative bool
	ManageOwners   bool
}

func (s membersState) FormAction() string {
	if s.Administrative {
		return "/admin/organizations/" + s.Organization.Slug + "/members"
	}
	return "/o/" + s.Organization.Slug + "/members"
}

func forbiddenAdminPage() templ.Component {
	return noticePage("Not permitted", "Not permitted", "Your account does not hold the role this page requires.")
}
func forbiddenAdminMain() templ.Component {
	return noticeMain("Not permitted", "Not permitted", "Your account does not hold the role this page requires.")
}

const controlPlaneNotice = "This managed deployment lets the external control plane own tenancy state, so the application console is read-only."

func controlPlanePage() templ.Component {
	return noticePage("Managed elsewhere", "Managed by the control plane", controlPlaneNotice)
}
func controlPlaneMain() templ.Component {
	return noticeMain("Managed elsewhere", "Managed by the control plane", controlPlaneNotice)
}

const lastOwnerNotice = "This is the last remaining owner. Appoint another owner before removing this one."

func lastOwnerPage() templ.Component {
	return noticePage("Last owner", "Last owner", lastOwnerNotice)
}
func lastOwnerMain() templ.Component {
	return noticeMain("Last owner", "Last owner", lastOwnerNotice)
}

func conflictPage() templ.Component {
	return noticePage("Conflict", "Conflict", "That value is already taken in this tenant.")
}
func conflictMain() templ.Component {
	return noticeMain("Conflict", "Conflict", "That value is already taken in this tenant.")
}

func invalidRequestPage() templ.Component {
	return noticePage("Invalid request", "Invalid request", "The submitted values are not valid.")
}
func invalidRequestMain() templ.Component {
	return noticeMain("Invalid request", "Invalid request", "The submitted values are not valid.")
}

func invalidTenantPage() templ.Component {
	return noticePage("Tenant unavailable", "Tenant unavailable", "That tenant is suspended or is not linked to your account.")
}
func invalidTenantMain() templ.Component {
	return noticeMain("Tenant unavailable", "Tenant unavailable", "That tenant is suspended or is not linked to your account.")
}

// launchStatus is the card badge: ready once the tenant is synced into the
// application and observed there, updating while a change made outside the
// console waits for its reconciliation, pending before, or the error code of
// a failed sync, which does not prevent opening an application already
// synced.
func launchStatus(launch appsyncdomain.Launch) string {
	switch {
	case launch.Status.State == appsyncdomain.SyncError:
		return "error " + launch.Status.ErrorCode
	case launch.Status.Drift:
		return "updating"
	case launch.Status.Ready:
		return "ready"
	default:
		return string(appsyncdomain.SyncPending)
	}
}

func launchVariant(launch appsyncdomain.Launch) badge.Variant {
	switch {
	case launch.Status.State == appsyncdomain.SyncError:
		return badge.VariantDestructive
	case launch.Status.Drift:
		return badge.VariantSecondary
	case launch.Status.Ready:
		return badge.VariantOutline
	default:
		return badge.VariantSecondary
	}
}

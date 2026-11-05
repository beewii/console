package httpadapter

import (
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// currentAttr is the aria-current value of a filter link.
func currentAttr(current bool) string {
	if current {
		return "page"
	}
	return "false"
}

func peopleHref(status, query string) string {
	values := url.Values{}
	if status != "" {
		values.Set("status", status)
	}
	if query != "" {
		values.Set("q", query)
	}
	if len(values) == 0 {
		return "/admin/accounts"
	}
	return "/admin/accounts?" + values.Encode()
}

func accessHref(role string) string {
	if role == "" {
		return "/admin/access"
	}
	return "/admin/access?role=" + url.QueryEscape(role)
}

// signInLabel names where a person stands with signing in: accepted after a
// first sign-in, failed when the access email bounced, invited otherwise.
func signInLabel(account tenantdomain.Account) string {
	switch {
	case account.FirstLoginCompleted:
		return "accepted"
	case account.AccessEmail == tenantdomain.AccessEmailFailed:
		return "failed"
	}
	return "invited"
}

// peopleStateLabel names a person's state in the directory: a suspended person
// reads as suspended, whatever they did before.
func peopleStateLabel(account tenantdomain.Account) string {
	if account.Status == tenantdomain.StatusSuspended {
		return string(account.Status)
	}
	return signInLabel(account)
}

func workspaceRole(ctx context.Context, role tenantdomain.TenantRole) string {
	if role == tenantdomain.TenantRoleOwner {
		return t(ctx, "workspace_role.owner")
	}
	return t(ctx, "workspace_role.member")
}

// teamsIn lists the names of a person's teams in one organization.
func teamsIn(teams []tenantdomain.AccountTeam, organizationSlug string) string {
	var names []string
	for _, team := range teams {
		if team.OrganizationSlug == organizationSlug {
			names = append(names, team.TeamName)
		}
	}
	return strings.Join(names, ", ")
}

func joinComma(values []string) string { return strings.Join(values, ", ") }

// ctxUserID is the signed-in account in a template rendered for a request.
func ctxUserID(ctx context.Context) string {
	identity, _ := ctx.Value(identityKey).(authdomain.Identity)
	return identity.ID
}

func membersHref(organizationSlug, role string) string {
	if role == "" {
		return "/o/" + organizationSlug + "/members"
	}
	return "/o/" + organizationSlug + "/members?role=" + url.QueryEscape(role)
}

// canEditMember reports whether the viewer may change a member: never their
// own row, and an owner only with the permission to manage owners.
func canEditMember(writable, manageOwners bool, self string, member tenantdomain.OrganizationMember) bool {
	return writable && member.UserID != self && member.Status != tenantdomain.StatusDeleted &&
		(manageOwners || member.Role != tenantdomain.OrganizationRoleOwner)
}

// assignableRoles lists the roles the viewer may grant; the owner role needs
// manage_organization_owners.
func assignableRoles(manageOwners bool) []string {
	if manageOwners {
		return []string{"member", "admin", "owner"}
	}
	return []string{"member", "admin"}
}

// roleLabel is the capitalized name of an organization role; role. keys hold
// the lowercase form used inside sentences.
func roleLabel(ctx context.Context, role string) string {
	switch role {
	case "owner", "admin":
		return t(ctx, "role_label."+role)
	}
	return t(ctx, "role_label.member")
}

func roleHelp(ctx context.Context, role string) string {
	switch role {
	case "owner", "admin":
		return t(ctx, "role_help."+role)
	}
	return t(ctx, "role_help.member")
}

func memberTeamNames(teams []memberTeam) string {
	var names []string
	for _, entry := range teams {
		if entry.Member {
			names = append(names, entry.Team.Name)
		}
	}
	return strings.Join(names, ", ")
}

// personNames lists people by name; one without a name is counted, since
// their address is not shown here.
func personNames(ctx context.Context, people []tenantdomain.Person) string {
	var names []string
	var unnamed int
	for _, person := range people {
		if person.DisplayName == "" {
			unnamed++
			continue
		}
		names = append(names, person.DisplayName)
	}
	if unnamed > 0 {
		names = append(names, t(ctx, "count.unnamed_owners", unnamed))
	}
	return strings.Join(names, ", ")
}

func displayOr(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func atoiOr(value string, fallback int) int {
	if number, err := strconv.Atoi(value); err == nil {
		return number
	}
	return fallback
}

func tenantsHref(view, query string, page int) string {
	values := url.Values{}
	if view != "" {
		values.Set("view", view)
	}
	if query != "" {
		values.Set("q", query)
	}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	if len(values) == 0 {
		return "/platform/tenants"
	}
	return "/platform/tenants?" + values.Encode()
}

func tenantTabHref(tenantID, tab string) string {
	switch tab {
	case "":
		return "/platform/tenants/" + tenantID
	case "contacts":
		return "/platform/tenants/" + tenantID + "/contacts"
	}
	return "/platform/tenants/" + tenantID + "?tab=" + url.QueryEscape(tab)
}

// appState is one word for a tenant's state in one application.
func appState(status appsyncdomain.TenantAppStatus) string {
	switch {
	case status.State == appsyncdomain.SyncError:
		return "error"
	case status.Drift:
		return "drift"
	case status.Ready:
		return "ready"
	case status.State == appsyncdomain.SyncSynced:
		return "synced"
	}
	return "pending"
}

func eventAt(ctx context.Context, status appsyncdomain.TenantAppStatus) string {
	if status.LastEventType == "" {
		return ""
	}
	return t(ctx, "platform.event_at", utcTime(status.LastEventAt))
}

func bindingNames(bindings []appsyncdomain.Binding) string {
	names := make([]string, 0, len(bindings))
	for _, binding := range bindings {
		names = append(names, binding.ServiceID)
	}
	return strings.Join(names, ", ")
}

// regexpQuote escapes a slug for an HTML pattern attribute. Slugs hold only
// letters, digits, and hyphens, of which only the hyphen needs care.
func regexpQuote(value string) string { return regexp.QuoteMeta(value) }

// contactFunctionNames lists a contact's functions as one line of text.
func contactFunctionNames(ctx context.Context, functions []string) string {
	names := make([]string, 0, len(functions))
	for _, function := range functions {
		names = append(names, t(ctx, "contact.function."+function))
	}
	return strings.Join(names, ", ")
}

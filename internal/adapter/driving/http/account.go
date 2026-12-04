package httpadapter

import (
	"net/http"
	"strings"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

type yourAccessState struct {
	Orgs []yourOrg
	Apps []appsyncdomain.Launch
	// WorkspaceRole explains the Workspace navigation group.
	WorkspaceRole string
}

type yourOrg struct {
	Organization tenantdomain.Organization
	Role         string
	Teams        string
	Owners       string
}

// yourAccess explains what the viewer can open and why: each organization
// with the role and teams held there, and who manages it.
func (h *handler) yourAccess(w http.ResponseWriter, r *http.Request) {
	tenant, identity, actor := tenantFromRequest(r), identityFromRequest(r), actorFromRequest(r)
	accesses, err := h.tenancy.ListAccessibleOrganizations(r.Context(), tenant.ID, identity.ID)
	if err != nil {
		h.tenancyFailure(w, r, "list organizations", err)
		return
	}
	teams, err := h.tenancy.ListOwnTeams(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list own teams", err)
		return
	}
	state := yourAccessState{WorkspaceRole: workspaceRole(r.Context(), actor.TenantRole), Apps: h.launches(r, "")}
	for _, access := range accesses {
		owners, err := h.tenancy.ListOrganizationOwners(r.Context(), actor, access)
		if err != nil {
			h.tenancyFailure(w, r, "list organization owners", err)
			return
		}
		state.Orgs = append(state.Orgs, yourOrg{Organization: access.Organization, Role: string(access.Role), Teams: teamsIn(teams, access.Organization.Slug), Owners: personNames(r.Context(), owners)})
	}
	h.renderUser(w, r, http.StatusOK, h.userShell(r, "your-access", t(r.Context(), "your_access.title"), ui.Crumb{Label: t(r.Context(), "nav.group.you")}, ui.Crumb{Label: t(r.Context(), "your_access.title")}), yourAccessMain(state))
}

func (h *handler) profile(w http.ResponseWriter, r *http.Request) {
	identity := identityFromRequest(r)
	h.renderUser(w, r, http.StatusOK, h.userShell(r, "account", t(r.Context(), "nav.profile"), ui.Crumb{Label: t(r.Context(), "nav.group.you")}, ui.Crumb{Label: t(r.Context(), "nav.profile")}), profileMain(identity.DisplayName, identity.Email, workspaceRole(r.Context(), actorFromRequest(r).TenantRole)))
}

// searchResultLimit keeps the search dialog a short list; typing more
// narrows it.
const searchResultLimit = 8

// search returns the people the viewer manages whose name or address
// contains the query, as items for the search dialog. Pages and actions are
// rendered with the dialog itself. A tenant owner searches the workspace's
// accounts; an organization manager searches their organizations' members;
// without a tenant, nobody is searched.
func (h *handler) search(w http.ResponseWriter, r *http.Request) {
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	var commands []ui.Command
	if len(query) >= 2 {
		commands = h.searchPeople(r, query)
	}
	h.render(w, r, http.StatusOK, searchGroup(t(r.Context(), "nav.people"), commands))
}

func (h *handler) searchPeople(r *http.Request, query string) []ui.Command {
	tenant, identity, actor := tenantFromRequest(r), identityFromRequest(r), actorFromRequest(r)
	matches := func(name, email string) bool {
		return strings.Contains(strings.ToLower(name), query) || strings.Contains(strings.ToLower(email), query)
	}
	var commands []ui.Command
	if actor.TenantRole.Permits(tenantdomain.PermissionManageAccounts) {
		accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "search accounts", "error", err)
			return nil
		}
		for _, account := range accounts {
			if account.Status != tenantdomain.StatusDeleted && matches(account.DisplayName, account.Email) && len(commands) < searchResultLimit {
				commands = append(commands, ui.Command{Group: t(r.Context(), "nav.people"), Label: accountName(account), Href: "/admin/accounts/" + account.UserID})
			}
		}
		return commands
	}
	if tenant.ID == "" {
		return nil
	}
	accesses, err := h.tenancy.ListAccessibleOrganizations(r.Context(), tenant.ID, identity.ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "search organizations", "error", err)
		return nil
	}
	seen := map[string]bool{}
	for _, access := range accesses {
		if !access.Role.Permits(tenantdomain.PermissionManageOrganizationMembers) {
			continue
		}
		members, err := h.tenancy.ListOrganizationMembers(r.Context(), actor, access)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "search organization members", "error", err)
			continue
		}
		for _, member := range members {
			if !seen[member.UserID] && member.Status != tenantdomain.StatusDeleted && matches(member.DisplayName, member.Email) && len(commands) < searchResultLimit {
				seen[member.UserID] = true
				commands = append(commands, ui.Command{Group: t(r.Context(), "nav.people"), Label: t(r.Context(), "search.member_in", memberName(member), access.Organization.Name), Href: "/o/" + access.Organization.Slug + "/members/" + member.UserID})
			}
		}
	}
	return commands
}

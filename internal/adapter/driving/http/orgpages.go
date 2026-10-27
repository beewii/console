package httpadapter

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// The Organization group of the user shell: the pages of one organization for
// the people who manage its members. Every route resolves the organization
// through requireOrganizationPermission, so a non-member gets the ordinary 404.

func (h *handler) organizationShell(r *http.Request, section, title string) ui.Shell {
	access := organizationAccessFromRequest(r)
	crumbs := []ui.Crumb{{Label: access.Organization.Name, Href: "/o/" + access.Organization.Slug + "/overview"}}
	if title != access.Organization.Name {
		crumbs = append(crumbs, ui.Crumb{Label: title})
	}
	return h.userShell(r, section, title, crumbs...)
}

type orgOverviewState struct {
	Organization       tenantdomain.Organization
	Members, Suspended int
	Owners, Admins     []string
	Teams              int
	EmptyTeams         []tenantdomain.Team
	Signals            []ui.Signal
	ManageTeams        bool
}

func (h *handler) organizationOverview(w http.ResponseWriter, r *http.Request) {
	access, actor := organizationAccessFromRequest(r), actorFromRequest(r)
	members, err := h.tenancy.ListOrganizationMembers(r.Context(), actor, access)
	if err != nil {
		h.tenancyFailure(w, r, "list organization members", err)
		return
	}
	state := orgOverviewState{Organization: access.Organization, ManageTeams: h.teamConsole != nil && access.Role.Permits(tenantdomain.PermissionManageTeams)}
	for _, member := range members {
		switch {
		case member.Status == tenantdomain.StatusSuspended:
			state.Suspended++
		case member.Status != tenantdomain.StatusActive:
		case member.Role == tenantdomain.OrganizationRoleOwner:
			state.Members++
			state.Owners = append(state.Owners, memberName(member))
		case member.Role == tenantdomain.OrganizationRoleAdmin:
			state.Members++
			state.Admins = append(state.Admins, memberName(member))
		default:
			state.Members++
		}
	}
	if len(state.Owners) == 1 {
		state.Signals = append(state.Signals, ui.Signal{Tone: "warning", Title: t(r.Context(), "org.signal.single_owner.title"), Detail: t(r.Context(), "org.signal.single_owner.detail", state.Owners[0]), Next: t(r.Context(), "org.signal.single_owner.next"), Href: "/o/" + access.Organization.Slug + "/members?role=owner", Action: t(r.Context(), "nav.members")})
	}
	if state.ManageTeams {
		teams, err := h.teamConsole.ListTeams(r.Context(), actor, access)
		if err != nil {
			h.tenancyFailure(w, r, "list teams", err)
			return
		}
		for _, team := range teams {
			if team.Status == tenantdomain.StatusDeleted {
				continue
			}
			state.Teams++
			_, teamMembers, err := h.teamConsole.Team(r.Context(), actor, access, team.Slug)
			if err != nil {
				h.tenancyFailure(w, r, "read team", err)
				return
			}
			if len(teamMembers) == 0 {
				state.EmptyTeams = append(state.EmptyTeams, team)
			}
		}
		for _, team := range state.EmptyTeams {
			state.Signals = append(state.Signals, ui.Signal{Tone: "info", Title: t(r.Context(), "org.signal.empty_team.title", team.Name), Detail: t(r.Context(), "org.signal.empty_team.detail"), Next: t(r.Context(), "org.signal.empty_team.next"), Href: teamPath(access.Organization, team.Slug), Action: t(r.Context(), "org.signal.open")})
		}
	}
	h.renderUser(w, r, http.StatusOK, h.organizationShell(r, "org-overview", access.Organization.Name), orgOverviewMain(state))
}

type orgMembersState struct {
	Organization tenantdomain.Organization
	Members      []tenantdomain.OrganizationMember
	Writable     bool
	ManageOwners bool
	Self         string
	Role         string
	// Changed and Previous carry the last role change, so the page can offer
	// to undo it with the same route.
	Changed  *tenantdomain.OrganizationMember
	Previous string
}

func (h *handler) organizationMembers(w http.ResponseWriter, r *http.Request) {
	access, actor := organizationAccessFromRequest(r), actorFromRequest(r)
	members, err := h.tenancy.ListOrganizationMembers(r.Context(), actor, access)
	if err != nil {
		h.tenancyFailure(w, r, "list organization members", err)
		return
	}
	query := r.URL.Query()
	state := orgMembersState{
		Organization: access.Organization,
		Writable:     h.localResource("organization_membership") && access.Organization.Status != tenantdomain.StatusDeleted,
		ManageOwners: access.Role.Permits(tenantdomain.PermissionManageOrganizationOwners),
		Self:         actor.UserID,
		Role:         query.Get("role"),
	}
	for i, member := range members {
		if member.UserID == query.Get("changed") {
			state.Changed, state.Previous = &members[i], query.Get("previous")
		}
		if state.Role == "" || string(member.Role) == state.Role {
			state.Members = append(state.Members, member)
		}
	}
	if _, err := tenantdomain.ParseOrganizationRole(state.Previous); err != nil {
		state.Changed = nil
	}
	h.renderUser(w, r, http.StatusOK, h.organizationShell(r, "org-members", t(r.Context(), "nav.members")), orgMembersMain(state))
}

// setOrganizationMembership writes one membership. A role change returns to
// the members page with the previous role so it can be undone.
func (h *handler) setOrganizationMembership(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse membership form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	access := organizationAccessFromRequest(r)
	userID := r.PostFormValue("user_id")
	role := tenantdomain.OrganizationRole(r.PostFormValue("role"))
	status := tenantdomain.Status(r.PostFormValue("status"))
	if _, err := h.tenancy.SetOrganizationMembership(r.Context(), actorFromRequest(r), access, userID, role, status); err != nil {
		h.tenancyFailure(w, r, "set organization membership", err)
		return
	}
	target := returnPath(r, "/o/"+access.Organization.Slug+"/members")
	if previous := r.PostFormValue("previous_role"); previous != "" && previous != string(role) {
		target = "/o/" + access.Organization.Slug + "/members?" + url.Values{"changed": {userID}, "previous": {previous}}.Encode()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

type memberPanelState struct {
	Organization tenantdomain.Organization
	Member       tenantdomain.OrganizationMember
	Teams        []memberTeam
	Writable     bool
	TeamWritable bool
	ManageOwners bool
	Self         bool
}

type memberTeam struct {
	Team   tenantdomain.Team
	Member bool
}

// organizationMember is the member panel: role, teams, and suspension of one
// member, on its own URL so it can be opened directly.
func (h *handler) organizationMember(w http.ResponseWriter, r *http.Request) {
	access, actor := organizationAccessFromRequest(r), actorFromRequest(r)
	members, err := h.tenancy.ListOrganizationMembers(r.Context(), actor, access)
	if err != nil {
		h.tenancyFailure(w, r, "list organization members", err)
		return
	}
	state := memberPanelState{
		Organization: access.Organization,
		Writable:     h.localResource("organization_membership") && access.Organization.Status != tenantdomain.StatusDeleted,
		ManageOwners: access.Role.Permits(tenantdomain.PermissionManageOrganizationOwners),
	}
	found := false
	for _, member := range members {
		if member.UserID == r.PathValue("userID") {
			state.Member, found = member, true
		}
	}
	if !found {
		h.notFound(w, r)
		return
	}
	state.Self = state.Member.UserID == actor.UserID
	if h.teamConsole != nil && access.Role.Permits(tenantdomain.PermissionManageTeams) {
		state.TeamWritable = h.localResource("team_membership")
		teams, err := h.teamConsole.ListTeams(r.Context(), actor, access)
		if err != nil {
			h.tenancyFailure(w, r, "list teams", err)
			return
		}
		for _, team := range teams {
			if team.Status == tenantdomain.StatusDeleted {
				continue
			}
			_, teamMembers, err := h.teamConsole.Team(r.Context(), actor, access, team.Slug)
			if err != nil {
				h.tenancyFailure(w, r, "read team", err)
				return
			}
			entry := memberTeam{Team: team}
			for _, teamMember := range teamMembers {
				if teamMember.UserID == state.Member.UserID && teamMember.Status == tenantdomain.StatusActive {
					entry.Member = true
				}
			}
			state.Teams = append(state.Teams, entry)
		}
	}
	name := memberName(state.Member)
	shell := h.userShell(r, "org-members", name, ui.Crumb{Label: access.Organization.Name, Href: "/o/" + access.Organization.Slug + "/overview"}, ui.Crumb{Label: t(r.Context(), "nav.members"), Href: "/o/" + access.Organization.Slug + "/members"}, ui.Crumb{Label: name})
	h.renderUser(w, r, http.StatusOK, shell, memberPanelMain(state))
}

type addMemberState struct {
	Organization tenantdomain.Organization
	Email        string
	Candidate    *tenantdomain.Account
	AlreadyIn    bool
	NotFound     bool
	Invalid      bool
	Owners       []tenantdomain.Person
	ManageOwners bool
	Writable     bool
}

// organizationAddMember finds one account by its exact address. It never
// lists accounts, so an organization manager learns only whether the address
// they typed has an account.
func (h *handler) organizationAddMember(w http.ResponseWriter, r *http.Request) {
	access, actor := organizationAccessFromRequest(r), actorFromRequest(r)
	state := addMemberState{
		Organization: access.Organization,
		Email:        r.URL.Query().Get("email"),
		ManageOwners: access.Role.Permits(tenantdomain.PermissionManageOrganizationOwners),
		Writable:     h.localResource("organization_membership"),
	}
	status := http.StatusOK
	if state.Email != "" {
		candidate, err := h.tenancy.FindOrganizationCandidate(r.Context(), actor, access, state.Email)
		var validation *tenantdomain.ValidationError
		switch {
		case err == nil:
			state.Candidate = &candidate
			members, err := h.tenancy.ListOrganizationMembers(r.Context(), actor, access)
			if err != nil {
				h.tenancyFailure(w, r, "list organization members", err)
				return
			}
			for _, member := range members {
				if member.UserID == candidate.UserID && member.Status == tenantdomain.StatusActive {
					state.AlreadyIn = true
				}
			}
		case errors.Is(err, tenantdomain.ErrNotFound):
			state.NotFound = true
		case errors.As(err, &validation):
			state.Invalid, status = true, http.StatusBadRequest
		default:
			h.tenancyFailure(w, r, "find organization candidate", err)
			return
		}
		if state.NotFound {
			// Who to ask: a tenant owner creates accounts, the organization's
			// owners decide who joins.
			if state.Owners, err = h.tenancy.ListOrganizationOwners(r.Context(), actor, access); err != nil {
				h.tenancyFailure(w, r, "list organization owners", err)
				return
			}
		}
	}
	shell := h.userShell(r, "org-members", t(r.Context(), "org_member.add"), ui.Crumb{Label: access.Organization.Name, Href: "/o/" + access.Organization.Slug + "/overview"}, ui.Crumb{Label: t(r.Context(), "nav.members"), Href: "/o/" + access.Organization.Slug + "/members"}, ui.Crumb{Label: t(r.Context(), "org_member.add")})
	h.renderUser(w, r, status, shell, addMemberMain(state))
}

func (h *handler) organizationActivity(w http.ResponseWriter, r *http.Request) {
	access, actor := organizationAccessFromRequest(r), actorFromRequest(r)
	events, err := h.tenancy.ListOrganizationEvents(r.Context(), actor, access, auditPageSize)
	if err != nil {
		h.tenancyFailure(w, r, "list organization events", err)
		return
	}
	members, err := h.tenancy.ListOrganizationMembers(r.Context(), actor, access)
	if err != nil {
		h.tenancyFailure(w, r, "list organization members", err)
		return
	}
	accounts := make([]tenantdomain.Account, 0, len(members))
	for _, member := range members {
		accounts = append(accounts, tenantdomain.Account{UserID: member.UserID, Email: member.Email, DisplayName: member.DisplayName})
	}
	state := h.activityState(r, events, accounts, []tenantdomain.Organization{access.Organization}, "/o/"+access.Organization.Slug+"/activity")
	h.renderUser(w, r, http.StatusOK, h.organizationShell(r, "org-activity", t(r.Context(), "nav.activity")), activityMain(state, t(r.Context(), "org.activity.lead", access.Organization.Name)))
}

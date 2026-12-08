package httpadapter

import (
	"net/http"
	"strings"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

type homeState struct {
	FirstName string
	Apps      []appsyncdomain.Launch
	// AppsDeclared is false when the deployment declares no application, as
	// opposed to a tenant whose applications could not be read. A tenant the
	// base host could not name counts as unread: its launcher has no slug.
	AppsDeclared bool
	AppsUnread   bool
	Attention    []ui.Signal
	// AttentionHref leads to the full queue; empty for a plain member.
	AttentionHref string
	// Organizations is the viewer's membership count, shown to a member as the
	// entry to Your access.
	Organizations int
	Member        bool
	// Slots are the blocks plugins render into the home page.
	Slots []pluginBlock
}

// home is the full-screen entry of a tenant host: the applications first,
// then what the viewer's role asks them to handle.
func (h *handler) home(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	if tenant.ID == "" {
		if landing := h.platformLanding(r); landing != "" {
			http.Redirect(w, r, landing, http.StatusSeeOther)
			return
		}
		http.Redirect(w, r, "/tenants", http.StatusSeeOther)
		return
	}
	accesses, err := h.tenancy.ListAccessibleOrganizations(r.Context(), tenant.ID, identity.ID)
	if err != nil {
		h.tenancyFailure(w, r, "list organizations", err)
		return
	}
	shell := h.userShell(r, "home", t(r.Context(), "nav.home"))
	// Supervising the tenant is a separate surface: a tenant owner without a
	// membership still gets the home, anyone else without one gets nothing.
	if len(accesses) == 0 && !shell.Can.Workspace() {
		h.renderHome(w, r, http.StatusForbidden, shell, homeNoOrganization())
		return
	}
	state := homeState{FirstName: firstName(identity.DisplayName), Organizations: len(accesses), AppsDeclared: h.applications != nil}
	if state.AppsDeclared {
		state.Apps = h.launches(r, "")
		state.AppsUnread = state.Apps == nil
	}
	switch {
	case shell.Can.Workspace():
		state.Attention, state.AttentionHref = h.workspaceSignals(r, state.Apps), "/admin"
	case len(shell.Orgs) > 0:
		state.Attention, state.AttentionHref = h.organizationSignals(r, shell.Orgs), shell.Orgs[0].Href()
	default:
		state.Member = true
	}
	// An organization role counts on the page of one organization only: the
	// home names one when the visitor belongs to a single one.
	roles, organizationSlug := tenantRoles(r), ""
	if len(accesses) == 1 {
		if role, err := tenantdomain.ParseOrganizationRole(string(accesses[0].Role)); err == nil {
			roles, organizationSlug = append(roles, "organization:"+string(role)), accesses[0].Organization.Slug
		}
	}
	state.Slots = h.pluginSlots(r, pluginsdk.SlotTenantHome, roles, organizationSlug)
	h.renderHome(w, r, http.StatusOK, shell, homeMain(state))
}

// organizations predates the home page; the list now lives in Your access.
func (h *handler) organizations(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/account/access", http.StatusSeeOther)
}

// organization was the organization launcher. The launcher moved to the
// home page, so a manager lands on the organization overview and anyone else
// on the home page, after the same membership check as before.
func (h *handler) organization(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	access, err := h.tenancy.ResolveAccessibleOrganization(r.Context(), tenant.ID, identity.ID, r.PathValue("organizationSlug"))
	if err != nil {
		h.tenancyFailure(w, r, "resolve organization", err)
		return
	}
	http.Redirect(w, r, shellOrg(access, h.teamConsole != nil).Href(), http.StatusSeeOther)
}

func firstName(displayName string) string {
	name, _, _ := strings.Cut(strings.TrimSpace(displayName), " ")
	return name
}

// homeSignalLimit keeps the home page a door to the applications; the full
// queue is one click away.
const homeSignalLimit = 3

// workspaceSignals derives a tenant owner's queue from records the console
// already holds: failed access emails, people who never signed in,
// organizations with a single owner, and applications that failed to set the
// workspace up. Each signal is read only with the permission of the page it
// leads to.
func (h *handler) workspaceSignals(r *http.Request, launches []appsyncdomain.Launch) []ui.Signal {
	ctx, actor := r.Context(), actorFromRequest(r)
	var signals []ui.Signal
	if actor.TenantRole.Permits(tenantdomain.PermissionManageAccounts) {
		if accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor); err != nil {
			h.logger.ErrorContext(r.Context(), "list accounts for signals", "error", err)
		} else {
			var failed, waiting int
			for _, account := range accounts {
				if account.Status != tenantdomain.StatusActive || account.FirstLoginCompleted {
					continue
				}
				if account.AccessEmail == tenantdomain.AccessEmailFailed {
					failed++
				} else {
					waiting++
				}
			}
			if failed > 0 {
				signals = append(signals, ui.Signal{Tone: "danger", Title: t(ctx, "signal.email_failed.title", failed), Detail: t(ctx, "signal.email_failed.detail"), Next: t(ctx, "signal.email_failed.next"), Href: "/admin/accounts?status=email-failed", Action: t(ctx, "signal.action.review")})
			}
			if waiting > 0 {
				signals = append(signals, ui.Signal{Tone: "info", Title: t(ctx, "signal.waiting.title", waiting), Detail: t(ctx, "signal.waiting.detail"), Next: t(ctx, "signal.waiting.next"), Href: "/admin/accounts?status=invited", Action: t(ctx, "signal.action.view")})
			}
		}
	}
	if actor.TenantRole.Permits(tenantdomain.PermissionManageOrganizations) {
		organizations, err := h.tenancy.ListTenantOrganizations(r.Context(), actor)
		if err == nil {
			var memberships []tenantdomain.OrganizationMembership
			memberships, err = h.tenancy.ListTenantMemberships(r.Context(), actor)
			for _, organization := range organizations {
				if err == nil && organization.Status == tenantdomain.StatusActive && ownerCount(memberships, organization.ID) == 1 {
					signals = append(signals, ui.Signal{Tone: "warning", Title: t(ctx, "signal.single_owner.title", organization.Name), Detail: t(ctx, "signal.single_owner.detail"), Next: t(ctx, "signal.single_owner.next"), Href: "/admin/organizations/" + organization.Slug + "/members", Action: t(ctx, "signal.action.open")})
				}
			}
		}
		if err != nil {
			h.logger.ErrorContext(r.Context(), "list organizations for signals", "error", err)
		}
		for _, launch := range launches {
			if launch.Status.State == appsyncdomain.SyncError {
				signals = append(signals, ui.Signal{Tone: "danger", Title: t(ctx, "signal.app_error.title", launch.Name), Detail: t(ctx, "signal.app_error.detail"), Next: t(ctx, "signal.app_error.next"), Href: "/admin/applications", Action: t(ctx, "signal.action.view")})
			}
		}
	}
	return signals
}

// organizationSignals is the queue of an organization manager: their
// organizations with a single owner.
func (h *handler) organizationSignals(r *http.Request, orgs []ui.Org) []ui.Signal {
	ctx, tenant, identity, actor := r.Context(), tenantFromRequest(r), identityFromRequest(r), actorFromRequest(r)
	var signals []ui.Signal
	for _, org := range orgs {
		access, err := h.tenancy.ResolveAccessibleOrganization(r.Context(), tenant.ID, identity.ID, org.Slug)
		if err != nil {
			continue
		}
		owners, err := h.tenancy.ListOrganizationOwners(r.Context(), actor, access)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "list owners for signals", "error", err)
			continue
		}
		if len(owners) == 1 {
			signals = append(signals, ui.Signal{Tone: "warning", Title: t(ctx, "signal.single_owner.title", org.Name), Detail: t(ctx, "signal.single_owner.detail"), Next: t(ctx, "signal.single_owner.next_ask"), Href: "/o/" + org.Slug + "/members", Action: t(ctx, "signal.action.open")})
		}
	}
	return signals
}

func ownerCount(memberships []tenantdomain.OrganizationMembership, organizationID string) int {
	var count int
	for _, membership := range memberships {
		if membership.OrganizationID == organizationID && membership.Role == tenantdomain.OrganizationRoleOwner && membership.Status == tenantdomain.StatusActive {
			count++
		}
	}
	return count
}

func firstSignals(signals []ui.Signal, limit int) []ui.Signal {
	if len(signals) > limit {
		return signals[:limit]
	}
	return signals
}

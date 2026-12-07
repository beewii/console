package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// The administrator shell answers three questions: what needs action
// (Operations), where a customer stands (Tenants), and whether an application
// answers (Applications). Every read is the console's own record of a tenant or
// the application's own state. No page reads a tenant's contents or declared
// support reads, and the Contacts tab alone names people: owners and designated
// contacts, each read recorded. Other members appear only as counts, on the Follow-up
// tab and in the tenant list.

type platformManager interface {
	ListTenants(context.Context, platformdomain.Actor) ([]platformdomain.Tenant, error)
	Tenant(context.Context, platformdomain.Actor, string) (platformdomain.Tenant, error)
	CreateTenant(context.Context, platformdomain.Actor, platformdomain.CreateTenant) (platformdomain.Tenant, error)
	SetTenantStatus(context.Context, platformdomain.Actor, string, platformdomain.Status) error
	ScheduleTenantDeletion(context.Context, platformdomain.Actor, string, time.Duration) error
	CancelTenantDeletion(context.Context, platformdomain.Actor, string) error
	TenantDeletion(context.Context, platformdomain.Actor, string) (platformdomain.Deletion, error)
	TenantRecord(context.Context, platformdomain.Actor, string) (platformdomain.Record, error)
	UpdateRecord(context.Context, platformdomain.Actor, string, platformdomain.Record) error
	SetDomainStatus(context.Context, platformdomain.Actor, string, string, platformdomain.Status) error
	TenantDomains(context.Context, platformdomain.Actor, string) ([]platformdomain.Domain, error)
	TenantEvents(context.Context, platformdomain.Actor, string) ([]platformdomain.Event, error)
	AddressAvailable(context.Context, platformdomain.Actor, string) (bool, error)
	Contacts(context.Context, platformdomain.Actor, string) ([]platformdomain.Contact, error)
	AddContact(context.Context, platformdomain.Actor, string, platformdomain.NewContact) error
	AddOwner(context.Context, platformdomain.Actor, string, platformdomain.NewContact) error
	SetContactFunctions(context.Context, platformdomain.Actor, string, string, []string) error
	CorrectContact(context.Context, platformdomain.Actor, string, string, string, string) error
	SetContactStatus(context.Context, platformdomain.Actor, string, string, platformdomain.Status) error
	RequeueContactEmail(context.Context, platformdomain.Actor, string, string) error
	Team(context.Context, platformdomain.Actor) ([]platformdomain.Member, error)
	TeamEvents(context.Context, platformdomain.Actor) ([]platformdomain.TeamEvent, error)
	AssignableRoles(context.Context, platformdomain.Actor) ([]platformdomain.AssignableRole, error)
	AddMember(context.Context, platformdomain.Actor, string, string) error
	ChangeMemberRole(context.Context, platformdomain.Actor, string, string) error
	RevokeMember(context.Context, platformdomain.Actor, string, string) error
	RoleMatrix(context.Context, platformdomain.Actor) ([]platformdomain.RoleColumn, error)
	CreateRole(context.Context, platformdomain.Actor, string, string) (platformdomain.CustomRole, error)
	UpdateRole(context.Context, platformdomain.Actor, string, int64, string, string) error
	DeleteRole(context.Context, platformdomain.Actor, string) error
	SetRolePermission(context.Context, platformdomain.Actor, string, platformdomain.Permission, bool) error
	AuditEvents(context.Context, platformdomain.Actor, platformdomain.AuditFilter, int) (platformdomain.AuditPage, error)
	AuditExport(context.Context, platformdomain.Actor, platformdomain.AuditFilter) ([]platformdomain.AuditEvent, error)
	AuditActors(context.Context, platformdomain.Actor) ([]platformdomain.AuditActor, error)
}

// platformAccess resolves the platform roles a principal holds into the
// union of the permissions they grant, closed over the catalog's
// implications. A custom role grants the explicit permissions grants holds
// for its reference; an unknown role grants none.
type platformAccess interface {
	PlatformPermissions(roles []string, grants map[string][]string) []platformdomain.Permission
}

// platformPermissions are the platform permissions of the principal asking.
// Outside local administration, or without a resolver, nobody holds any.
func (h *handler) platformPermissions(r *http.Request) []platformdomain.Permission {
	identity := identityFromRequest(r)
	if !h.standalone || h.platformAccess == nil || len(identity.PlatformRoles) == 0 {
		return nil
	}
	return h.platformAccess.PlatformPermissions(identity.PlatformRoles, identity.PlatformRoleGrants)
}

// platformCan reports whether the principal asking holds permission.
func (h *handler) platformCan(r *http.Request, permission platformdomain.Permission) bool {
	return slices.Contains(h.platformPermissions(r), permission)
}

func (h *handler) platformActor(r *http.Request) platformdomain.Actor {
	identity := identityFromRequest(r)
	requestID, _ := r.Context().Value(requestIDKey).(string)
	grants := make(map[string][]platformdomain.Permission, len(identity.PlatformRoleGrants))
	for ref, keys := range identity.PlatformRoleGrants {
		for _, key := range keys {
			grants[ref] = append(grants[ref], platformdomain.Permission(key))
		}
	}
	return platformdomain.Actor{RequestID: requestID, PrincipalID: identity.PrincipalID, Roles: identity.PlatformRoles, RoleGrants: grants, Permissions: h.platformPermissions(r)}
}

// requirePlatformPermission serves next to a signed-in principal holding
// permission, and the platform 403 to anyone else. It never compares a role
// name.
func (h *handler) requirePlatformPermission(permission platformdomain.Permission, next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !h.platformCan(r, permission) {
			h.renderPageOrFragment(w, r, http.StatusForbidden, platformForbiddenPage(permission), platformForbiddenMain(permission))
			return
		}
		next(w, r)
	})
}

// platformLanding is the first platform page the principal asking may open,
// or empty when none is mounted for them.
func (h *handler) platformLanding(r *http.Request) string {
	switch {
	case h.platform != nil && h.platformCan(r, platformdomain.PermissionTenantsRead):
		return "/platform"
	case h.platform != nil && h.platformCan(r, platformdomain.PermissionApplicationsRead):
		return "/platform/applications"
	case h.platformPluginsConsole && h.platformCan(r, platformdomain.PermissionPluginsUse):
		return "/platform/plugins"
	case h.platform != nil && h.platformCan(r, platformdomain.PermissionTeamRead):
		return "/platform/team"
	case h.platform != nil && h.platformCan(r, platformdomain.PermissionAuditRead):
		return "/platform/audit"
	}
	return ""
}

// canCreateTenant reports whether tenant creation is offered: the viewer may
// create tenants and every bootstrap family is written locally.
func (h *handler) canCreateTenant(r *http.Request) bool {
	return h.platformCan(r, platformdomain.PermissionTenantsCreate) && h.localBootstrap()
}

// platformHome renders the Operations desk to a principal who may read
// tenants, and sends anyone else to the first platform page they may open.
func (h *handler) platformHome(w http.ResponseWriter, r *http.Request) {
	switch landing := h.platformLanding(r); landing {
	case "/platform":
		h.platformOperations(w, r)
	case "":
		h.renderPageOrFragment(w, r, http.StatusForbidden, platformForbiddenPage(""), platformForbiddenMain(""))
	default:
		http.Redirect(w, r, landing, http.StatusSeeOther)
	}
}

// tenantRow is one tenant with the console's record of it in every
// application.
type tenantRow struct {
	Tenant platformdomain.Tenant
	Apps   []appsyncdomain.TenantAppStatus
}

// Readiness classifies a tenant for the views and counts: deleted and
// suspended first, then attention when an application failed, drifted, or no
// owner can reach the tenant, then provisioning until every application has
// observed it, else ready.
func (row tenantRow) Readiness() string {
	switch row.Tenant.Status {
	case platformdomain.StatusDeleted:
		return "deleted"
	case platformdomain.StatusSuspended:
		return "suspended"
	}
	if row.Tenant.OwnerNeedsAttention() {
		return "attention"
	}
	ready := true
	for _, status := range row.Apps {
		if status.State == appsyncdomain.SyncError || status.Drift {
			return "attention"
		}
		ready = ready && status.Ready
	}
	if !ready {
		return "provisioning"
	}
	return "ready"
}

// tenantRows reads the tenants with their application statuses. A failed
// status read leaves the statuses out and reports it.
func (h *handler) tenantRows(r *http.Request) ([]tenantRow, bool, error) {
	tenants, err := h.platform.ListTenants(r.Context(), h.platformActor(r))
	if err != nil {
		return nil, false, err
	}
	rows := make([]tenantRow, 0, len(tenants))
	ids := make([]string, 0, len(tenants))
	for _, tenant := range tenants {
		rows = append(rows, tenantRow{Tenant: tenant})
		ids = append(ids, tenant.ID)
	}
	if h.applications == nil {
		return rows, false, nil
	}
	statuses, err := h.applications.TenantStatuses(r.Context(), ids)
	if err != nil {
		h.logger.WarnContext(r.Context(), "read tenant application status", "error", err)
		return rows, true, nil
	}
	for i := range rows {
		rows[i].Apps = statuses[rows[i].Tenant.ID]
	}
	return rows, false, nil
}

type operationsState struct {
	Can         ui.PlatformCan
	Create      bool
	Signals     []ui.Signal
	Apps        []appsyncdomain.AppState
	Counts      map[string]int
	Total       int
	Recent      []tenantRow
	Unavailable bool
}

// platformOperations is the operations desk: the queue of what needs action,
// the health of each application, and the tenants by state.
func (h *handler) platformOperations(w http.ResponseWriter, r *http.Request) {
	rows, unavailable, err := h.tenantRows(r)
	if err != nil {
		h.platformFailure(w, r, "list platform tenants", err)
		return
	}
	ctx, can := r.Context(), h.platformCanFor(r)
	state := operationsState{Can: can, Create: h.canCreateTenant(r), Apps: h.applicationOverview(ctx), Counts: map[string]int{}, Unavailable: unavailable}
	for _, app := range state.Apps {
		if app.Status != appsyncdomain.StatusReachable {
			signal := ui.Signal{Tone: "danger", Title: t(ctx, "platform.signal.app_down.title", app.App.Name, stateWord(ctx, string(app.Status))), Detail: t(ctx, "platform.signal.app_down.detail", app.Code), Next: t(ctx, "platform.signal.app_down.next")}
			if can.Applications {
				signal.Href, signal.Action = "/platform/applications/"+url.PathEscape(app.App.ID), t(ctx, "platform.signal.open")
			}
			state.Signals = append(state.Signals, signal)
		}
	}
	for _, row := range rows {
		readiness := row.Readiness()
		state.Counts[readiness]++
		if readiness != "deleted" {
			state.Total++
		}
		if readiness != "attention" {
			continue
		}
		state.Signals = append(state.Signals, tenantSignals(ctx, row, h.localResource("member"), can)...)
	}
	state.Recent = slices.Clone(rows)
	slices.SortFunc(state.Recent, func(a, b tenantRow) int { return b.Tenant.CreatedAt.Compare(a.Tenant.CreatedAt) })
	state.Recent = state.Recent[:min(5, len(state.Recent))]
	shell := h.platformShell(r, "operations", t(ctx, "nav.operations"), ui.Crumb{Label: t(ctx, "nav.operations")})
	shell.Attention = len(state.Signals)
	h.renderPlatform(w, r, http.StatusOK, shell, operationsMain(state))
}

// tenantSignals explains why a tenant needs attention, one signal per cause. An
// owner problem leads to the tenant's contacts when the console owns members, and
// otherwise waits for the control plane. A viewer who may not read contacts is
// led to the tenant page instead, and a next step is named only to a viewer
// who may take it.
func tenantSignals(ctx context.Context, row tenantRow, membersLocal bool, can ui.PlatformCan) []ui.Signal {
	href := "/platform/tenants/" + row.Tenant.ID
	contacts := tenantTabHref(row.Tenant.ID, "contacts")
	action := t(ctx, "platform.tenant.tab.contacts")
	if !can.Contacts {
		contacts, action = href, t(ctx, "platform.signal.open")
	}
	// The owner email step follows the contact forms: the control plane acts
	// when it owns members, contacts.manage resends, and correcting an owner's
	// address also needs owners.add.
	step := func(key string) string {
		switch {
		case !membersLocal:
			return t(ctx, "platform.signal.owner_email.next_control_plane")
		case can.ManageContacts && can.AddOwner:
			return t(ctx, key)
		case can.ManageContacts:
			return t(ctx, "platform.signal.owner_email.next_resend")
		}
		return ""
	}
	var signals []ui.Signal
	switch {
	case row.Tenant.OwnerState == platformdomain.OwnerMissing:
		var next string
		switch {
		case !membersLocal:
			next = t(ctx, "platform.signal.owner_missing.next_control_plane")
		case can.AddOwner:
			next = t(ctx, "platform.signal.owner_missing.next")
		}
		signals = append(signals, ui.Signal{Tone: "danger", Title: t(ctx, "platform.signal.owner_missing.title", row.Tenant.Name), Detail: t(ctx, "platform.signal.owner_missing.detail"), Next: next, Href: contacts, Action: action})
	case row.Tenant.OwnerNeedsAttention() && row.Tenant.OwnerEmailStatus == "failed":
		signals = append(signals, ui.Signal{Tone: "danger", Title: t(ctx, "platform.signal.email_failed.title", row.Tenant.Name), Detail: t(ctx, "platform.signal.email_failed.detail"), Next: step("platform.signal.email_failed.next"), Href: contacts, Action: action})
	case row.Tenant.OwnerNeedsAttention():
		signals = append(signals, ui.Signal{Tone: "danger", Title: t(ctx, "platform.signal.owner_inactive.title", row.Tenant.Name), Detail: t(ctx, "platform.signal.owner_inactive.detail"), Next: step("platform.signal.owner_inactive.next"), Href: contacts, Action: action})
	}
	for _, status := range row.Apps {
		switch {
		case status.State == appsyncdomain.SyncError:
			signals = append(signals, ui.Signal{Tone: "danger", Title: t(ctx, "platform.signal.refused.title", row.Tenant.Name, status.AppName), Detail: t(ctx, "platform.signal.refused.detail", status.ErrorCode), Next: t(ctx, "platform.signal.refused.next"), Href: href + "?tab=provisioning", Action: t(ctx, "platform.tenant.tab.provisioning")})
		case status.Drift:
			signals = append(signals, ui.Signal{Tone: "info", Title: t(ctx, "platform.signal.drift.title", row.Tenant.Name, status.AppName), Detail: t(ctx, "platform.signal.drift.detail", utcTime(status.LastEventAt)), Next: t(ctx, "platform.signal.drift.next"), Href: href + "?tab=provisioning", Action: t(ctx, "platform.tenant.tab.provisioning")})
		}
	}
	return signals
}

// tenantViews are the saved views of the tenant list; Label is a message key.
var tenantViews = []struct{ Key, Label string }{
	{"", "platform.tenants.view.all"},
	{"attention", "platform.tenants.view.attention"},
	{"provisioning", "platform.tenants.view.provisioning"},
	{"suspended", "platform.tenants.view.suspended"},
	{"deleted", "platform.tenants.view.deleted"},
}

// tenantPageSize is one page of the tenant list.
const tenantPageSize = 50

type tenantsPageState struct {
	Rows        []tenantRow
	View, Query string
	Counts      map[string]int
	Page, Pages int
	Create      bool
	Unavailable bool
	Total       int
}

func (h *handler) platformTenants(w http.ResponseWriter, r *http.Request) {
	rows, unavailable, err := h.tenantRows(r)
	if err != nil {
		h.platformFailure(w, r, "list platform tenants", err)
		return
	}
	query := r.URL.Query()
	state := tenantsPageState{View: query.Get("view"), Query: strings.TrimSpace(query.Get("q")), Counts: map[string]int{}, Create: h.canCreateTenant(r), Unavailable: unavailable, Total: len(rows)}
	needle := strings.ToLower(state.Query)
	var matched []tenantRow
	for _, row := range rows {
		readiness := row.Readiness()
		state.Counts[readiness]++
		if readiness != "deleted" {
			state.Counts[""]++
		}
		if state.View == "" && readiness == "deleted" || state.View != "" && readiness != state.View {
			continue
		}
		if needle != "" && !tenantMatches(row.Tenant, needle) {
			continue
		}
		matched = append(matched, row)
	}
	state.Pages = max(1, (len(matched)+tenantPageSize-1)/tenantPageSize)
	state.Page = min(max(1, atoiOr(query.Get("page"), 1)), state.Pages)
	start := (state.Page - 1) * tenantPageSize
	state.Rows = matched[start:min(start+tenantPageSize, len(matched))]
	h.renderPlatform(w, r, http.StatusOK, h.platformShell(r, "tenants", t(r.Context(), "nav.tenants"), ui.Crumb{Label: t(r.Context(), "nav.tenants")}), platformTenantsMain(state))
}

// tenantMatches reports whether a tenant's name, slug, domain, or reference
// contains a lowercase query.
func tenantMatches(tenant platformdomain.Tenant, needle string) bool {
	return strings.Contains(strings.ToLower(tenant.Name), needle) || strings.Contains(tenant.Slug, needle) || strings.Contains(tenant.Domain, needle) || strings.Contains(strings.ToLower(tenant.Reference), needle)
}

type tenantPageState struct {
	Row     tenantRow
	Record  platformdomain.Record
	Tab     string
	Domains []platformdomain.Domain
	Events  []platformdomain.Event
	Apps    map[string]appsyncdomain.App
	Created bool
	Notice  string
	// Can holds the platform acts of the viewer: a form is hidden when the
	// same act would be refused.
	Can             ui.PlatformCan
	TenantsWritable bool
	DomainsWritable bool
	// ContactsWritable follows the member resource, whichever act it allows.
	ContactsWritable bool
	Contacts         []platformdomain.Contact
	ContactError     string
	ContactForm      contactForm
	// Deletion is set on a deleted tenant. Now and PurgeAt date what the page says about
	// it: when the purge is held back, and the earliest purge a new deletion would get.
	Deletion platformdomain.Deletion
	Now      time.Time
	PurgeAt  time.Time
}

// tenantTabs are the tabs of a tenant page; Label is a message key.
var tenantTabs = []struct{ Key, Label string }{
	{"", "nav.overview"},
	{"contacts", "platform.tenant.tab.contacts"},
	{"follow-up", "platform.tenant.tab.follow_up"},
	{"provisioning", "platform.tenant.tab.provisioning"},
	{"domains", "platform.tenant.tab.domains"},
	{"activity", "nav.activity"},
}

func (h *handler) platformTenant(w http.ResponseWriter, r *http.Request) {
	tab := r.URL.Query().Get("tab")
	// The contacts tab names people: it asks for its own permission whichever
	// address opens it.
	if tab == "contacts" && !h.platformCan(r, platformdomain.PermissionContactsRead) {
		h.renderPageOrFragment(w, r, http.StatusForbidden, platformForbiddenPage(platformdomain.PermissionContactsRead), platformForbiddenMain(platformdomain.PermissionContactsRead))
		return
	}
	state, err := h.tenantPage(r, tab)
	if err != nil {
		h.platformFailure(w, r, "read platform tenant", err)
		return
	}
	h.renderTenantPage(w, r, http.StatusOK, state)
}

func (h *handler) renderTenantPage(w http.ResponseWriter, r *http.Request, status int, state tenantPageState) {
	shell := h.platformShell(r, "tenants", state.Row.Tenant.Name, ui.Crumb{Label: t(r.Context(), "nav.tenants"), Href: "/platform/tenants"}, ui.Crumb{Label: state.Row.Tenant.Name})
	h.renderPlatform(w, r, status, shell, tenantMain(state))
}

// platformTenantProvisioning renders only the provisioning section, for the
// page's polling while a new tenant is being set up.
func (h *handler) platformTenantProvisioning(w http.ResponseWriter, r *http.Request) {
	state, err := h.tenantPage(r, "provisioning")
	if err != nil {
		h.platformFailure(w, r, "read platform tenant", err)
		return
	}
	h.render(w, r, http.StatusOK, tenantProvisioning(state))
}

func (h *handler) tenantPage(r *http.Request, tab string) (tenantPageState, error) {
	actor := h.platformActor(r)
	tenant, err := h.platform.Tenant(r.Context(), actor, r.PathValue("tenantID"))
	if err != nil {
		return tenantPageState{}, err
	}
	query, now := r.URL.Query(), time.Now()
	state := tenantPageState{
		Row:              tenantRow{Tenant: tenant},
		Tab:              tab,
		Created:          query.Get("created") == "1",
		Notice:           query.Get("notice"),
		Can:              h.platformCanFor(r),
		TenantsWritable:  h.localResource("tenant"),
		DomainsWritable:  h.localResource("tenant_domain"),
		ContactsWritable: h.localResource("member"),
		Apps:             map[string]appsyncdomain.App{},
		Now:              now,
		PurgeAt:          now.Add(h.deletionRetention),
	}
	if tenant.Status == platformdomain.StatusDeleted {
		if state.Deletion, err = h.platform.TenantDeletion(r.Context(), actor, tenant.ID); err != nil {
			return tenantPageState{}, err
		}
	}
	if state.Record, err = h.platform.TenantRecord(r.Context(), actor, tenant.ID); err != nil {
		return tenantPageState{}, err
	}
	if h.applications != nil {
		statuses, err := h.applications.TenantStatuses(r.Context(), []string{tenant.ID})
		if err != nil {
			h.logger.WarnContext(r.Context(), "read tenant application status", "error", err)
		}
		state.Row.Apps = statuses[tenant.ID]
		for _, app := range h.applicationOverview(r.Context()) {
			state.Apps[app.App.ID] = app.App
		}
	}
	switch state.Tab {
	case "contacts":
		if state.Contacts, err = h.platform.Contacts(r.Context(), actor, tenant.ID); err != nil {
			return tenantPageState{}, err
		}
	case "domains":
		if state.Domains, err = h.platform.TenantDomains(r.Context(), actor, tenant.ID); err != nil {
			return tenantPageState{}, err
		}
	case "activity":
		if state.Events, err = h.platform.TenantEvents(r.Context(), actor, tenant.ID); err != nil {
			return tenantPageState{}, err
		}
	}
	return state, nil
}

func (h *handler) createTenantShell(r *http.Request) ui.PlatformShell {
	ctx := r.Context()
	return h.platformShell(r, "tenants", t(ctx, "search.action.create_tenant"), ui.Crumb{Label: t(ctx, "nav.tenants"), Href: "/platform/tenants"}, ui.Crumb{Label: t(ctx, "search.action.create_tenant")})
}

// platformAddress answers the slug field while the administrator types.
func (h *handler) platformAddress(w http.ResponseWriter, r *http.Request) {
	slug := r.URL.Query().Get("slug")
	if strings.TrimSpace(slug) == "" {
		h.render(w, r, http.StatusOK, addressStatus("", ""))
		return
	}
	available, err := h.platform.AddressAvailable(r.Context(), h.platformActor(r), slug)
	var validation *platformdomain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.render(w, r, http.StatusOK, addressStatus("invalid", t(r.Context(), "platform.new_tenant.slug_invalid")))
	case err != nil:
		h.logger.ErrorContext(r.Context(), "check tenant address", "error", err)
		h.render(w, r, http.StatusOK, addressStatus("", ""))
	case available:
		h.render(w, r, http.StatusOK, addressStatus("available", t(r.Context(), "platform.new_tenant.address_available")))
	default:
		h.render(w, r, http.StatusOK, addressStatus("taken", t(r.Context(), "platform.new_tenant.address_taken")))
	}
}

// recordFieldMessage explains a refused record field, in either shell. A field
// that is not part of a record has no message here.
func recordFieldMessage(ctx context.Context, field string) string {
	switch field {
	case "name":
		return t(ctx, "settings.name_invalid")
	case "legal_name":
		return t(ctx, "record.legal_name_invalid")
	case "country":
		return t(ctx, "record.country_invalid")
	case "registration_number":
		return t(ctx, "record.registration_number_invalid")
	case "external_reference":
		return t(ctx, "record.external_reference_invalid")
	}
	return ""
}

// platformSetTenantStatus suspends only when the form repeats the tenant's
// slug, the typed confirmation of the suspend dialog. Reactivation needs none.
func (h *handler) platformSetTenantStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform tenant status", err)
		return
	}
	actor, tenantID := h.platformActor(r), r.PathValue("tenantID")
	status := platformdomain.Status(r.PostFormValue("status"))
	if status == platformdomain.StatusSuspended {
		tenant, err := h.platform.Tenant(r.Context(), actor, tenantID)
		if err != nil {
			h.platformFailure(w, r, "read platform tenant", err)
			return
		}
		if strings.TrimSpace(r.PostFormValue("confirm")) != tenant.Slug {
			http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?notice=confirm", http.StatusSeeOther)
			return
		}
	}
	if err := h.platform.SetTenantStatus(r.Context(), actor, tenantID, status); err != nil {
		h.platformFailure(w, r, "set platform tenant status", err)
		return
	}
	http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?notice="+url.QueryEscape(string(status)), http.StatusSeeOther)
}

// platformScheduleTenantDeletion needs the tenant's slug repeated, as suspending does.
func (h *handler) platformScheduleTenantDeletion(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse tenant deletion", err)
		return
	}
	actor, tenantID := h.platformActor(r), r.PathValue("tenantID")
	tenant, err := h.platform.Tenant(r.Context(), actor, tenantID)
	if err != nil {
		h.platformFailure(w, r, "read platform tenant", err)
		return
	}
	if strings.TrimSpace(r.PostFormValue("confirm")) != tenant.Slug {
		http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?notice=deletion-confirm", http.StatusSeeOther)
		return
	}
	if err := h.platform.ScheduleTenantDeletion(r.Context(), actor, tenantID, h.deletionRetention); err != nil {
		h.platformFailure(w, r, "schedule tenant deletion", err)
		return
	}
	http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?notice=deletion-scheduled", http.StatusSeeOther)
}

// platformCancelTenantDeletion asks for nothing typed: cancelling destroys nothing, and
// the tenant stays suspended.
func (h *handler) platformCancelTenantDeletion(w http.ResponseWriter, r *http.Request) {
	tenantID := r.PathValue("tenantID")
	if err := h.platform.CancelTenantDeletion(r.Context(), h.platformActor(r), tenantID); err != nil {
		h.platformFailure(w, r, "cancel tenant deletion", err)
		return
	}
	http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?notice=deletion-cancelled", http.StatusSeeOther)
}

func (h *handler) platformSetDomainStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform domain status", err)
		return
	}
	tenantID, hostname := r.PathValue("tenantID"), r.PathValue("hostname")
	status := platformdomain.Status(r.PostFormValue("status"))
	// A suspended hostname stops answering, so suspending asks for it again.
	if status == platformdomain.StatusSuspended && strings.TrimSpace(r.PostFormValue("confirm")) != hostname {
		http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?tab=domains&notice=domain-confirm", http.StatusSeeOther)
		return
	}
	if err := h.platform.SetDomainStatus(r.Context(), h.platformActor(r), tenantID, hostname, status); err != nil {
		h.platformFailure(w, r, "set platform domain status", err)
		return
	}
	http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?tab=domains", http.StatusSeeOther)
}

// tenantEditState is the record form, holding what was typed after a refusal.
type tenantEditState struct {
	Tenant platformdomain.Tenant
	Record platformdomain.Record
	Error  string
	Field  string
}

func (h *handler) tenantEdit(r *http.Request) (tenantEditState, error) {
	actor := h.platformActor(r)
	tenant, err := h.platform.Tenant(r.Context(), actor, r.PathValue("tenantID"))
	if err != nil {
		return tenantEditState{}, err
	}
	if tenant.Status == platformdomain.StatusDeleted {
		return tenantEditState{}, platformdomain.ErrRefused
	}
	record, err := h.platform.TenantRecord(r.Context(), actor, tenant.ID)
	if err != nil {
		return tenantEditState{}, err
	}
	return tenantEditState{Tenant: tenant, Record: record}, nil
}

func (h *handler) renderTenantEdit(w http.ResponseWriter, r *http.Request, status int, state tenantEditState) {
	ctx := r.Context()
	shell := h.platformShell(r, "tenants", t(ctx, "platform.tenant.edit.action"), ui.Crumb{Label: t(ctx, "nav.tenants"), Href: "/platform/tenants"}, ui.Crumb{Label: state.Tenant.Name, Href: "/platform/tenants/" + state.Tenant.ID}, ui.Crumb{Label: t(ctx, "platform.tenant.edit.action")})
	h.renderPlatform(w, r, status, shell, tenantEditMain(state))
}

func (h *handler) platformEditTenant(w http.ResponseWriter, r *http.Request) {
	state, err := h.tenantEdit(r)
	if err != nil {
		h.platformFailure(w, r, "read platform tenant", err)
		return
	}
	if !h.localResource("tenant") {
		http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(state.Tenant.ID), http.StatusSeeOther)
		return
	}
	h.renderTenantEdit(w, r, http.StatusOK, state)
}

func (h *handler) platformUpdateRecord(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform tenant record", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	tenantID := r.PathValue("tenantID")
	typed := platformdomain.Record{Name: r.PostFormValue("name"), LegalName: r.PostFormValue("legal_name"), Country: r.PostFormValue("country"), RegistrationNumber: r.PostFormValue("registration_number"), ExternalReference: r.PostFormValue("external_reference")}
	err := h.platform.UpdateRecord(r.Context(), h.platformActor(r), tenantID, typed)
	var validation *platformdomain.ValidationError
	switch {
	case err == nil:
		http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?notice=record-updated", http.StatusSeeOther)
	case errors.As(err, &validation) && recordFieldMessage(r.Context(), validation.Field) != "":
		state, readErr := h.tenantEdit(r)
		if readErr != nil {
			h.platformFailure(w, r, "read platform tenant", readErr)
			return
		}
		typed.Reference = state.Record.Reference
		state.Record, state.Error, state.Field = typed, recordFieldMessage(r.Context(), validation.Field), validation.Field
		h.renderTenantEdit(w, r, http.StatusBadRequest, state)
	default:
		h.platformFailure(w, r, "update platform tenant record", err)
	}
}

// platformSearch returns the tenants whose name, slug, domain, or reference
// contains the query, as items for the search dialog.
func (h *handler) platformSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	var commands []ui.Command
	if len(query) >= 2 {
		tenants, err := h.platform.ListTenants(r.Context(), h.platformActor(r))
		if err != nil {
			h.logger.ErrorContext(r.Context(), "search tenants", "error", err)
		}
		for _, tenant := range tenants {
			if len(commands) < searchResultLimit && tenantMatches(tenant, query) {
				commands = append(commands, ui.Command{Group: t(r.Context(), "nav.tenants"), Label: t(r.Context(), "platform.search.tenant", tenant.Name, tenant.Slug), Href: "/platform/tenants/" + tenant.ID})
			}
		}
	}
	h.render(w, r, http.StatusOK, searchGroup(t(r.Context(), "nav.tenants"), commands))
}

func (h *handler) platformFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	var validation *platformdomain.ValidationError
	switch {
	case errors.Is(err, platformdomain.ErrForbidden):
		h.renderPageOrFragment(w, r, http.StatusForbidden, platformForbiddenPage(""), platformForbiddenMain(""))
	case errors.Is(err, platformdomain.ErrNotFound):
		h.notFound(w, r)
	case errors.Is(err, platformdomain.ErrConflict):
		h.renderPageOrFragment(w, r, http.StatusConflict, conflictPage(), conflictMain())
	case errors.Is(err, platformdomain.ErrMemberLimit):
		h.renderPageOrFragment(w, r, http.StatusConflict, memberLimitPage(), memberLimitMain())
	case errors.Is(err, platformdomain.ErrRefused):
		h.renderPageOrFragment(w, r, http.StatusConflict, refusedPage(), refusedMain())
	case errors.As(err, &validation):
		h.renderPageOrFragment(w, r, http.StatusBadRequest, invalidRequestPage(), invalidRequestMain())
	default:
		h.logger.ErrorContext(r.Context(), operation, "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
}

// lifecycleStep is one stage of a tenant's life as the console records it.
type lifecycleStep struct {
	Label, Detail string
	Done          bool
}

// lifecycle derives the stages from records the console holds: creation, the
// first sync into every application, their observation, and the owners'
// access email.
func lifecycle(ctx context.Context, row tenantRow) []lifecycleStep {
	synced, ready := len(row.Apps) > 0, len(row.Apps) > 0
	for _, status := range row.Apps {
		synced = synced && !status.SyncedAt.IsZero()
		ready = ready && status.Ready
	}
	created := t(ctx, "platform.tenant.lifecycle.recorded")
	if !row.Tenant.CreatedAt.IsZero() {
		created = fullDate(ctx, row.Tenant.CreatedAt)
	}
	invited := lifecycleStep{Label: t(ctx, "platform.tenant.lifecycle.invited"), Detail: t(ctx, "platform.tenant.lifecycle.invited_detail", stateWord(ctx, row.Tenant.OwnerEmailStatus)), Done: row.Tenant.OwnerEmailStatus == "sent"}
	if row.Tenant.OwnerState == platformdomain.OwnerActive {
		invited.Detail, invited.Done = t(ctx, "platform.tenant.lifecycle.owner_signed_in"), true
	}
	return []lifecycleStep{
		{Label: t(ctx, "platform.tenant.lifecycle.created"), Detail: created, Done: true},
		{Label: t(ctx, "platform.tenant.lifecycle.provisioned"), Detail: t(ctx, "platform.tenant.lifecycle.provisioned_detail"), Done: synced},
		{Label: t(ctx, "platform.tenant.lifecycle.observed"), Detail: t(ctx, "platform.tenant.lifecycle.observed_detail"), Done: ready},
		invited,
	}
}

// stateWord is a state's label in lower case, for use inside a sentence.
func stateWord(ctx context.Context, state string) string {
	if state == "" {
		state = "unknown"
	}
	return strings.ToLower(t(ctx, "status."+state))
}

func monthName(ctx context.Context, month time.Month) string {
	return t(ctx, "date.month."+strconv.Itoa(int(month)))
}

// provisioningSettled reports whether the provisioning section can stop
// polling: every application has observed the tenant or failed.
func provisioningSettled(apps []appsyncdomain.TenantAppStatus) bool {
	for _, status := range apps {
		if !status.Ready && status.State != appsyncdomain.SyncError {
			return false
		}
	}
	return true
}

func platformEventSentence(ctx context.Context, event platformdomain.Event) string {
	_, hostname, _ := strings.Cut(event.SubjectID, ":")
	switch event.Action {
	case "tenant.created":
		return t(ctx, "platform.event.tenant_created")
	case "tenant.status_changed":
		return t(ctx, "platform.event.tenant_status_changed")
	case "tenant.deletion_scheduled":
		return t(ctx, "platform.event.tenant_deletion_scheduled")
	case "tenant.deletion_cancelled":
		return t(ctx, "platform.event.tenant_deletion_cancelled")
	case "tenant.limits_changed":
		return t(ctx, "platform.event.tenant_limits_changed")
	case "tenant.updated":
		return t(ctx, "platform.event.tenant_updated")
	case "tenant.record_updated":
		return t(ctx, "platform.event.record_updated")
	case "tenant.contacts_read":
		return t(ctx, "platform.event.contacts_read")
	case "tenant.contact_added":
		return t(ctx, "platform.event.contact_added")
	case "tenant.owner_added":
		return t(ctx, "platform.event.owner_added")
	case "tenant.contact_updated":
		return t(ctx, "platform.event.contact_updated")
	case "tenant.contact_corrected":
		return t(ctx, "platform.event.contact_corrected")
	case "tenant.contact_status_changed":
		return t(ctx, "platform.event.contact_status_changed")
	case "tenant.contact_email_resent":
		return t(ctx, "platform.event.contact_email_resent")
	case "tenant.owner_corrected":
		return t(ctx, "platform.event.owner_corrected")
	case "tenant_domain.created":
		return t(ctx, "platform.event.domain_created", hostname)
	case "tenant_domain.status_changed":
		return t(ctx, "platform.event.domain_status_changed", hostname)
	}
	return event.Action
}

// fullDate names the year, unlike ago: a grace period can outlast the current one.
func fullDate(ctx context.Context, at time.Time) string {
	at = at.UTC()
	return t(ctx, "platform.tenant.lifecycle.created_at", at.Day(), monthName(ctx, at.Month()), strconv.Itoa(at.Year()), at.Format("15:04"))
}

// tenantExportCommand and tenantConfirmCommand are the two steps of an offboarding that
// no administrator can run from the browser.
func tenantExportCommand(tenantID string) string {
	return "console provision export --tenant " + tenantID + " --output tenant-export.ndjson"
}

func tenantConfirmCommand(tenantID string) string {
	return "console provision confirm-export --tenant " + tenantID + " --export tenant-export.ndjson"
}

func ago(ctx context.Context, at time.Time) string {
	if at.IsZero() {
		return t(ctx, "platform.time.never")
	}
	at = at.UTC()
	return t(ctx, "platform.time.at", at.Day(), monthName(ctx, at.Month()), at.Format("15:04"))
}

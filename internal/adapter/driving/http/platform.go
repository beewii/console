package httpadapter

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// The administrator shell answers three questions: what needs action
// (Operations), where a customer stands (Tenants), and whether an application
// answers (Applications). Every read is the console's own record of a tenant
// or the application's own state; no page reads a tenant's contents, members,
// or declared support reads.

type platformManager interface {
	ListTenants(context.Context, platformdomain.Actor) ([]platformdomain.Tenant, error)
	Tenant(context.Context, platformdomain.Actor, string) (platformdomain.Tenant, error)
	CreateTenant(context.Context, platformdomain.Actor, platformdomain.CreateTenant) (platformdomain.Tenant, error)
	SetTenantStatus(context.Context, platformdomain.Actor, string, platformdomain.Status) error
	SetDomainStatus(context.Context, platformdomain.Actor, string, string, platformdomain.Status) error
	TenantDomains(context.Context, platformdomain.Actor, string) ([]platformdomain.Domain, error)
	TenantEvents(context.Context, platformdomain.Actor, string) ([]platformdomain.Event, error)
	AddressAvailable(context.Context, platformdomain.Actor, string) (bool, error)
	InitialEmail(context.Context, platformdomain.Actor, string) (platformdomain.InitialEmail, error)
	RequeueInitialEmail(context.Context, platformdomain.Actor, string) error
}

func platformActor(r *http.Request) platformdomain.Actor {
	identity := identityFromRequest(r)
	requestID, _ := r.Context().Value(requestIDKey).(string)
	return platformdomain.Actor{RequestID: requestID, PrincipalID: identity.PrincipalID, PlatformRole: identity.PlatformRole}
}

func (h *handler) requirePlatform(next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !h.standalone || identityFromRequest(r).PlatformRole != platformAdminRole {
			h.renderPageOrFragment(w, r, http.StatusForbidden, platformForbiddenPage(), platformForbiddenMain())
			return
		}
		next(w, r)
	})
}

// tenantRow is one tenant with the console's record of it in every
// application.
type tenantRow struct {
	Tenant platformdomain.Tenant
	Apps   []appsyncdomain.TenantAppStatus
}

// Readiness classifies a tenant for the views and counts: deleted and
// suspended first, then attention when an application failed, drifted, or the
// first owner's email bounced, then provisioning until every application has
// observed it, else ready.
func (row tenantRow) Readiness() string {
	switch row.Tenant.Status {
	case platformdomain.StatusDeleted:
		return "deleted"
	case platformdomain.StatusSuspended:
		return "suspended"
	}
	if row.Tenant.InitialEmailStatus == "failed" {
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
	tenants, err := h.platform.ListTenants(r.Context(), platformActor(r))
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
	state := operationsState{Create: h.localBootstrap(), Apps: h.applicationOverview(r.Context()), Counts: map[string]int{}, Unavailable: unavailable}
	for _, app := range state.Apps {
		if app.Status != appsyncdomain.StatusReachable {
			state.Signals = append(state.Signals, ui.Signal{Tone: "danger", Title: app.App.Name + " is " + string(app.Status), Detail: "Code " + app.Code + ". Provisioning to it pauses and retries.", Next: "check the application, then reload.", Href: "/platform/applications/" + url.PathEscape(app.App.ID), Action: "Open"})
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
		state.Signals = append(state.Signals, tenantSignals(row)...)
	}
	state.Recent = slices.Clone(rows)
	slices.SortFunc(state.Recent, func(a, b tenantRow) int { return b.Tenant.CreatedAt.Compare(a.Tenant.CreatedAt) })
	state.Recent = state.Recent[:min(5, len(state.Recent))]
	shell := h.platformShell(r, "operations", "Operations", ui.Crumb{Label: "Operations"})
	shell.Attention = len(state.Signals)
	h.renderPlatform(w, r, http.StatusOK, shell, operationsMain(state))
}

// tenantSignals explains why a tenant needs attention, one signal per cause.
func tenantSignals(row tenantRow) []ui.Signal {
	href := "/platform/tenants/" + row.Tenant.ID
	var signals []ui.Signal
	if row.Tenant.InitialEmailStatus == "failed" {
		signals = append(signals, ui.Signal{Tone: "danger", Title: row.Tenant.Name + ": the first owner's access email failed", Detail: "The owner cannot find their way in.", Next: "resend it from the tenant page.", Href: href, Action: "Open"})
	}
	for _, status := range row.Apps {
		switch {
		case status.State == appsyncdomain.SyncError:
			signals = append(signals, ui.Signal{Tone: "danger", Title: row.Tenant.Name + ": " + status.AppName + " refused the tenant", Detail: "Code " + status.ErrorCode + ".", Next: "retried on the next full pass.", Href: href + "?tab=provisioning", Action: "Provisioning"})
		case status.Drift:
			signals = append(signals, ui.Signal{Tone: "info", Title: row.Tenant.Name + ": " + status.AppName + " changed outside the console", Detail: "Since " + utcTime(status.LastEventAt) + ".", Next: "the console writes its state back.", Href: href + "?tab=provisioning", Action: "Provisioning"})
		}
	}
	return signals
}

// tenantViews are the saved views of the tenant list.
var tenantViews = []struct{ Key, Label string }{
	{"", "All"},
	{"attention", "Needs attention"},
	{"provisioning", "Provisioning"},
	{"suspended", "Suspended"},
	{"deleted", "Deleted"},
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
	state := tenantsPageState{View: query.Get("view"), Query: strings.TrimSpace(query.Get("q")), Counts: map[string]int{}, Create: h.localBootstrap(), Unavailable: unavailable, Total: len(rows)}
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
		if needle != "" && !strings.Contains(strings.ToLower(row.Tenant.Name), needle) && !strings.Contains(row.Tenant.Slug, needle) && !strings.Contains(row.Tenant.Domain, needle) {
			continue
		}
		matched = append(matched, row)
	}
	state.Pages = max(1, (len(matched)+tenantPageSize-1)/tenantPageSize)
	state.Page = min(max(1, atoiOr(query.Get("page"), 1)), state.Pages)
	start := (state.Page - 1) * tenantPageSize
	state.Rows = matched[start:min(start+tenantPageSize, len(matched))]
	h.renderPlatform(w, r, http.StatusOK, h.platformShell(r, "tenants", "Tenants", ui.Crumb{Label: "Tenants"}), platformTenantsMain(state))
}

type tenantPageState struct {
	Row             tenantRow
	Tab             string
	Domains         []platformdomain.Domain
	Events          []platformdomain.Event
	Apps            map[string]appsyncdomain.App
	Created         bool
	Notice          string
	TenantsWritable bool
	DomainsWritable bool
	CanResend       bool
}

// tenantTabs are the tabs of a tenant page.
var tenantTabs = []struct{ Key, Label string }{
	{"", "Overview"},
	{"provisioning", "Provisioning"},
	{"domains", "Domains"},
	{"activity", "Activity"},
}

func (h *handler) platformTenant(w http.ResponseWriter, r *http.Request) {
	state, err := h.tenantPage(r)
	if err != nil {
		h.platformFailure(w, r, "read platform tenant", err)
		return
	}
	shell := h.platformShell(r, "tenants", state.Row.Tenant.Name, ui.Crumb{Label: "Tenants", Href: "/platform/tenants"}, ui.Crumb{Label: state.Row.Tenant.Name})
	h.renderPlatform(w, r, http.StatusOK, shell, tenantMain(state))
}

// platformTenantProvisioning renders only the provisioning section, for the
// page's polling while a new tenant is being set up.
func (h *handler) platformTenantProvisioning(w http.ResponseWriter, r *http.Request) {
	state, err := h.tenantPage(r)
	if err != nil {
		h.platformFailure(w, r, "read platform tenant", err)
		return
	}
	h.render(w, r, http.StatusOK, tenantProvisioning(state))
}

func (h *handler) tenantPage(r *http.Request) (tenantPageState, error) {
	actor := platformActor(r)
	tenant, err := h.platform.Tenant(r.Context(), actor, r.PathValue("tenantID"))
	if err != nil {
		return tenantPageState{}, err
	}
	query := r.URL.Query()
	state := tenantPageState{
		Row:             tenantRow{Tenant: tenant},
		Tab:             query.Get("tab"),
		Created:         query.Get("created") == "1",
		Notice:          query.Get("notice"),
		TenantsWritable: h.localResource("tenant"),
		DomainsWritable: h.localResource("tenant_domain"),
		Apps:            map[string]appsyncdomain.App{},
	}
	if h.localBootstrap() && tenant.Status == platformdomain.StatusActive {
		email, err := h.platform.InitialEmail(r.Context(), actor, tenant.ID)
		switch {
		case err == nil:
			state.CanResend = email.CanRequeue()
		case !errors.Is(err, platformdomain.ErrNotFound):
			return tenantPageState{}, err
		}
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

type createTenantState struct {
	Input          platformdomain.CreateTenant
	SharedHostname string
	Error          string
	Field          string
}

func (h *handler) platformNewTenant(w http.ResponseWriter, r *http.Request) {
	state := createTenantState{SharedHostname: h.baseHostname}
	h.renderPlatform(w, r, http.StatusOK, h.platformShell(r, "tenants", "Create tenant", ui.Crumb{Label: "Tenants", Href: "/platform/tenants"}, ui.Crumb{Label: "Create tenant"}), createTenantMain(state))
}

// platformAddress answers the slug field while the administrator types.
func (h *handler) platformAddress(w http.ResponseWriter, r *http.Request) {
	slug := r.URL.Query().Get("slug")
	if strings.TrimSpace(slug) == "" {
		h.render(w, r, http.StatusOK, addressStatus("", ""))
		return
	}
	available, err := h.platform.AddressAvailable(r.Context(), platformActor(r), slug)
	var validation *platformdomain.ValidationError
	switch {
	case errors.As(err, &validation):
		h.render(w, r, http.StatusOK, addressStatus("invalid", "Use lowercase letters, digits, and inner hyphens."))
	case err != nil:
		h.logger.ErrorContext(r.Context(), "check tenant address", "error", err)
		h.render(w, r, http.StatusOK, addressStatus("", ""))
	case available:
		h.render(w, r, http.StatusOK, addressStatus("available", "This address is available."))
	default:
		h.render(w, r, http.StatusOK, addressStatus("taken", "This address is already used by another tenant."))
	}
}

func (h *handler) platformCreateTenant(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform tenant form", &platformdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	input := platformdomain.CreateTenant{Slug: r.PostFormValue("slug"), Name: r.PostFormValue("name"), Domain: r.PostFormValue("domain"), OwnerEmail: r.PostFormValue("owner_email")}
	tenant, err := h.platform.CreateTenant(r.Context(), platformActor(r), input)
	var validation *platformdomain.ValidationError
	switch {
	case err == nil:
		http.Redirect(w, r, "/platform/tenants/"+tenant.ID+"?created=1&tab=provisioning", http.StatusSeeOther)
	case errors.Is(err, platformdomain.ErrConflict), errors.As(err, &validation):
		state := createTenantState{Input: input, SharedHostname: h.baseHostname, Error: "This address is already used by another tenant.", Field: "slug"}
		status := http.StatusConflict
		if validation != nil {
			state.Error, state.Field, status = createFieldMessage(validation), validation.Field, http.StatusBadRequest
		}
		h.renderPlatform(w, r, status, h.platformShell(r, "tenants", "Create tenant", ui.Crumb{Label: "Tenants", Href: "/platform/tenants"}, ui.Crumb{Label: "Create tenant"}), createTenantMain(state))
	default:
		h.platformFailure(w, r, "create platform tenant", err)
	}
}

func createFieldMessage(err *platformdomain.ValidationError) string {
	switch err.Field {
	case "slug":
		return "Use lowercase letters, digits, and inner hyphens."
	case "name":
		return "Enter a name of 1 to 200 characters."
	case "owner_email":
		return "Enter the first owner's complete email address."
	case "domain":
		return "Enter a valid hostname, or leave it empty."
	}
	return "Check the values and try again."
}

// platformSetTenantStatus suspends only when the form repeats the tenant's
// slug, the typed confirmation of the suspend dialog. Reactivation needs none.
func (h *handler) platformSetTenantStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform tenant status", err)
		return
	}
	actor, tenantID := platformActor(r), r.PathValue("tenantID")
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

func (h *handler) platformSetDomainStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.platformFailure(w, r, "parse platform domain status", err)
		return
	}
	tenantID := r.PathValue("tenantID")
	if err := h.platform.SetDomainStatus(r.Context(), platformActor(r), tenantID, r.PathValue("hostname"), platformdomain.Status(r.PostFormValue("status"))); err != nil {
		h.platformFailure(w, r, "set platform domain status", err)
		return
	}
	http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?tab=domains", http.StatusSeeOther)
}

func (h *handler) platformRequeueInitialEmail(w http.ResponseWriter, r *http.Request) {
	tenantID := r.PathValue("tenantID")
	if err := h.platform.RequeueInitialEmail(r.Context(), platformActor(r), tenantID); err != nil {
		h.platformFailure(w, r, "requeue initial access email", err)
		return
	}
	http.Redirect(w, r, "/platform/tenants/"+url.PathEscape(tenantID)+"?notice=email-requeued", http.StatusSeeOther)
}

// platformSearch returns the tenants whose name, slug, or domain contains the
// query, as items for the search dialog.
func (h *handler) platformSearch(w http.ResponseWriter, r *http.Request) {
	query := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	var commands []ui.Command
	if len(query) >= 2 {
		tenants, err := h.platform.ListTenants(r.Context(), platformActor(r))
		if err != nil {
			h.logger.ErrorContext(r.Context(), "search tenants", "error", err)
		}
		for _, tenant := range tenants {
			if len(commands) < searchResultLimit && (strings.Contains(strings.ToLower(tenant.Name), query) || strings.Contains(tenant.Slug, query) || strings.Contains(tenant.Domain, query)) {
				commands = append(commands, ui.Command{Group: "Tenants", Label: tenant.Name + " (" + tenant.Slug + ")", Href: "/platform/tenants/" + tenant.ID})
			}
		}
	}
	h.render(w, r, http.StatusOK, searchGroup("Tenants", commands))
}

func (h *handler) platformFailure(w http.ResponseWriter, r *http.Request, operation string, err error) {
	var validation *platformdomain.ValidationError
	switch {
	case errors.Is(err, platformdomain.ErrForbidden):
		h.renderPageOrFragment(w, r, http.StatusForbidden, platformForbiddenPage(), platformForbiddenMain())
	case errors.Is(err, platformdomain.ErrNotFound):
		h.notFound(w, r)
	case errors.Is(err, platformdomain.ErrConflict):
		h.renderPageOrFragment(w, r, http.StatusConflict, conflictPage(), conflictMain())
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
// first sync into every application, their observation, and the first
// owner's access email.
func lifecycle(row tenantRow) []lifecycleStep {
	synced, ready := len(row.Apps) > 0, len(row.Apps) > 0
	for _, status := range row.Apps {
		synced = synced && !status.SyncedAt.IsZero()
		ready = ready && status.Ready
	}
	created := "Recorded"
	if !row.Tenant.CreatedAt.IsZero() {
		created = row.Tenant.CreatedAt.UTC().Format("2 Jan 2006, 15:04") + " UTC"
	}
	return []lifecycleStep{
		{Label: "Created", Detail: created, Done: true},
		{Label: "Provisioned", Detail: "Written into every application", Done: synced},
		{Label: "Observed", Detail: "Read back from every application", Done: ready},
		{Label: "Invited", Detail: "First owner's access email " + statusLabelText(row.Tenant.InitialEmailStatus), Done: row.Tenant.InitialEmailStatus == "sent"},
	}
}

func statusLabelText(state string) string { return strings.ReplaceAll(state, "_", " ") }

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

func platformEventSentence(event platformdomain.Event) string {
	_, hostname, _ := strings.Cut(event.SubjectID, ":")
	switch event.Action {
	case "tenant.created":
		return "Tenant created"
	case "tenant.status_changed":
		return "Tenant status changed"
	case "tenant_domain.created":
		return "Domain " + hostname + " added"
	case "tenant_domain.status_changed":
		return "Domain " + hostname + " status changed"
	}
	return event.Action
}

func ago(at time.Time) string {
	if at.IsZero() {
		return "never"
	}
	return at.UTC().Format("2 Jan 15:04") + " UTC"
}

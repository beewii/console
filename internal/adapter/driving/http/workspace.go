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
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

// auditPageSize is one screen of activity. The service clamps anything larger.
const auditPageSize = 100

// The Workspace group of the user shell is the tenant console: the tenant
// owner's pages over people, organizations, access, activity, and
// applications. Reads stay available in every console mode; writes follow
// the ownership of each resource family.

type overviewState struct {
	People, Organizations int
	AppsReady, AppsTotal  int
	Signals               []ui.Signal
	Activity              []activityDay
	Owners                []tenantdomain.Account
	ShowPeople            bool
	ShowActivity          bool
	// Slots are the blocks plugins render into the overview.
	Slots []pluginBlock
}

func (h *handler) adminOverview(w http.ResponseWriter, r *http.Request) {
	actor := actorFromRequest(r)
	organizations, err := h.tenancy.ListTenantOrganizations(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organizations", err)
		return
	}
	shell := h.userShell(r, "overview", t(r.Context(), "nav.overview"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.overview")})
	launches := h.launches(r, "")
	state := overviewState{Organizations: activeCount(organizations), ShowPeople: shell.Can.ManageAccounts, ShowActivity: shell.Can.ViewAuditLog && shell.Can.ManageAccounts}
	for _, launch := range launches {
		state.AppsTotal++
		if launch.Status.Ready {
			state.AppsReady++
		}
	}
	var accounts []tenantdomain.Account
	if state.ShowPeople {
		if accounts, err = h.tenancy.ListTenantAccounts(r.Context(), actor); err != nil {
			h.tenancyFailure(w, r, "list tenant accounts", err)
			return
		}
		for _, account := range accounts {
			if account.Status == tenantdomain.StatusActive {
				state.People++
				if account.TenantRole == tenantdomain.TenantRoleOwner {
					state.Owners = append(state.Owners, account)
				}
			}
		}
	}
	if state.ShowActivity {
		events, err := h.tenancy.ListAuditEvents(r.Context(), actor, 8)
		if err != nil {
			h.tenancyFailure(w, r, "list audit events", err)
			return
		}
		state.Activity = groupByDay(r.Context(), events, newEventNames(accounts, organizations), time.Now())
	}
	state.Signals = h.workspaceSignals(r, launches)
	state.Slots = h.pluginSlots(r, pluginsdk.SlotTenantConsoleOverview, tenantRoles(r), "")
	shell.Attention = len(state.Signals)
	h.renderUser(w, r, http.StatusOK, shell, overviewMain(state))
}

// settingsState is the tenant owner's view of the tenant's record, holding what
// was typed after a refusal. The reference, address and domains are read-only:
// they are generated, or the platform's, since they reach every application host.
type settingsState struct {
	Settings tenantdomain.Settings
	Record   tenantdomain.Record
	Error    string
	Field    string
	Notice   string
	Writable bool
	// ContactsWritable follows the member resource.
	ContactsWritable bool
	ContactError     string
	ContactForm      contactForm
}

func (h *handler) renderSettings(w http.ResponseWriter, r *http.Request, status int, state settingsState) {
	ctx := r.Context()
	shell := h.userShell(r, "settings", t(ctx, "nav.settings"), ui.Crumb{Label: t(ctx, "nav.group.workspace")}, ui.Crumb{Label: t(ctx, "nav.settings")})
	h.renderUser(w, r, status, shell, settingsMain(state))
}

func (h *handler) adminSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := h.tenancy.TenantSettings(r.Context(), actorFromRequest(r))
	if err != nil {
		h.tenancyFailure(w, r, "read tenant settings", err)
		return
	}
	h.renderSettings(w, r, http.StatusOK, settingsState{Settings: settings, Record: settings.Record, Notice: r.URL.Query().Get("notice"), Writable: h.localResource("tenant"), ContactsWritable: h.localResource("member")})
}

func (h *handler) adminUpdateRecord(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse tenant settings", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	actor := actorFromRequest(r)
	typed := tenantdomain.Record{Name: r.PostFormValue("name"), LegalName: r.PostFormValue("legal_name"), Country: r.PostFormValue("country"), RegistrationNumber: r.PostFormValue("registration_number")}
	err := h.tenancy.UpdateTenantRecord(r.Context(), actor, typed)
	var validation *tenantdomain.ValidationError
	switch {
	case err == nil:
		http.Redirect(w, r, "/admin/settings?notice=saved", http.StatusSeeOther)
	case errors.As(err, &validation) && recordFieldMessage(r.Context(), validation.Field) != "":
		settings, readErr := h.tenancy.TenantSettings(r.Context(), actor)
		if readErr != nil {
			h.tenancyFailure(w, r, "read tenant settings", readErr)
			return
		}
		typed.Reference = settings.Record.Reference
		h.renderSettings(w, r, http.StatusBadRequest, settingsState{Settings: settings, Record: typed, Error: recordFieldMessage(r.Context(), validation.Field), Field: validation.Field, Writable: true, ContactsWritable: h.localResource("member")})
	default:
		h.tenancyFailure(w, r, "update tenant record", err)
	}
}

// finishContactChange answers one change to the tenant's contacts: back to the page
// with a notice, or the page again with the refusal and what was typed.
func (h *handler) finishContactChange(w http.ResponseWriter, r *http.Request, err error, form contactForm) {
	if err == nil {
		http.Redirect(w, r, "/admin/settings?notice=contact-saved", http.StatusSeeOther)
		return
	}
	ctx := r.Context()
	var validation *tenantdomain.ValidationError
	status, message := 0, ""
	switch {
	case errors.As(err, &validation):
		status, message = http.StatusBadRequest, contactFieldMessage(ctx, validation.Field)
	case errors.Is(err, tenantdomain.ErrConflict):
		status, message = http.StatusConflict, t(ctx, "contact.address_taken")
	case errors.Is(err, tenantdomain.ErrMemberLimit):
		status, message = http.StatusConflict, t(ctx, "notice.member_limit.message")
	}
	if message == "" {
		h.tenancyFailure(w, r, "change tenant contact", err)
		return
	}
	settings, readErr := h.tenancy.TenantSettings(ctx, actorFromRequest(r))
	if readErr != nil {
		h.tenancyFailure(w, r, "read tenant settings", readErr)
		return
	}
	h.renderSettings(w, r, status, settingsState{Settings: settings, Record: settings.Record, Writable: h.localResource("tenant"), ContactsWritable: true, ContactError: message, ContactForm: form})
}

func (h *handler) adminAddContact(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse tenant contact", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	form := contactForm{Kind: "contact", Email: r.PostFormValue("email"), DisplayName: r.PostFormValue("display_name"), Functions: r.PostForm["function"]}
	err := h.tenancy.DesignateContact(r.Context(), actorFromRequest(r), tenantdomain.NewContact{Email: form.Email, DisplayName: form.DisplayName, Functions: form.Functions})
	h.finishContactChange(w, r, err, form)
}

func (h *handler) adminSetContactFunctions(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse tenant contact", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	err := h.tenancy.SetContactFunctions(r.Context(), actorFromRequest(r), r.PathValue("userID"), r.PostForm["function"])
	h.finishContactChange(w, r, err, contactForm{})
}

type peopleRow struct {
	Account tenantdomain.Account
	Orgs    []ui.Org
}

type peopleState struct {
	Rows     []peopleRow
	Total    int
	Query    string
	Status   string
	Writable bool
	Notice   string
}

// peopleFilters are the views of the People page; each matches a sign-in or
// lifecycle state. Labels are message keys.
var peopleFilters = []struct{ Key, Label string }{
	{"", "people.filter.all"},
	{"active", "status.active"},
	{"invited", "people.filter.invited"},
	{"email-failed", "people.filter.email_failed"},
	{"suspended", "status.suspended"},
}

func peopleMatches(account tenantdomain.Account, status, query string) bool {
	if account.Status == tenantdomain.StatusDeleted {
		return false
	}
	switch status {
	case "active":
		if account.Status != tenantdomain.StatusActive {
			return false
		}
	case "invited":
		if account.Status != tenantdomain.StatusActive || account.FirstLoginCompleted {
			return false
		}
	case "email-failed":
		if account.Status != tenantdomain.StatusActive || account.FirstLoginCompleted || account.AccessEmail != tenantdomain.AccessEmailFailed {
			return false
		}
	case "suspended":
		if account.Status != tenantdomain.StatusSuspended {
			return false
		}
	}
	query = strings.ToLower(strings.TrimSpace(query))
	return query == "" || strings.Contains(strings.ToLower(account.Email), query) || strings.Contains(strings.ToLower(account.DisplayName), query)
}

func (h *handler) adminAccounts(w http.ResponseWriter, r *http.Request) {
	actor := actorFromRequest(r)
	accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant accounts", err)
		return
	}
	orgsByUser := map[string][]ui.Org{}
	if actor.TenantRole.Permits(tenantdomain.PermissionManageOrganizations) {
		orgsByUser, err = h.membershipsByUser(r)
		if err != nil {
			h.tenancyFailure(w, r, "list tenant memberships", err)
			return
		}
	}
	query := r.URL.Query()
	state := peopleState{Query: query.Get("q"), Status: query.Get("status"), Writable: h.localResource("member"), Notice: query.Get("notice")}
	for _, account := range accounts {
		if account.Status != tenantdomain.StatusDeleted {
			state.Total++
		}
		if peopleMatches(account, state.Status, state.Query) {
			state.Rows = append(state.Rows, peopleRow{Account: account, Orgs: orgsByUser[account.UserID]})
		}
	}
	shell := h.userShell(r, "people", t(r.Context(), "nav.people"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.people")})
	h.renderUser(w, r, http.StatusOK, shell, peopleMain(state))
}

// membershipsByUser lists each person's organizations with the role held.
func (h *handler) membershipsByUser(r *http.Request) (map[string][]ui.Org, error) {
	actor := actorFromRequest(r)
	organizations, err := h.tenancy.ListTenantOrganizations(r.Context(), actor)
	if err != nil {
		return nil, err
	}
	memberships, err := h.tenancy.ListTenantMemberships(r.Context(), actor)
	if err != nil {
		return nil, err
	}
	byID := map[string]tenantdomain.Organization{}
	for _, organization := range organizations {
		byID[organization.ID] = organization
	}
	result := map[string][]ui.Org{}
	for _, membership := range memberships {
		organization, ok := byID[membership.OrganizationID]
		if !ok || membership.Status != tenantdomain.StatusActive || organization.Status == tenantdomain.StatusDeleted {
			continue
		}
		result[membership.UserID] = append(result[membership.UserID], ui.Org{Slug: organization.Slug, Name: organization.Name, Role: string(membership.Role)})
	}
	return result, nil
}

type personState struct {
	Account       tenantdomain.Account
	Orgs          []ui.Org
	Teams         []tenantdomain.AccountTeam
	Activity      []activityDay
	Writable      bool
	CanResend     bool
	Self          bool
	Notice        string
	ShowActivity  bool
	ShowOrgAccess bool
	// The identity form holds what was typed after a refusal.
	IdentityName, IdentityEmail, IdentityError string
	// Viewer is the person reading, whom a notice can send to their own page.
	Viewer string
	// AnotherActiveOwner anticipates the last-owner guard on one's own page. The
	// store still decides, under the owner lock.
	AnotherActiveOwner bool
}

func (h *handler) adminAccount(w http.ResponseWriter, r *http.Request) {
	h.renderPerson(w, r, http.StatusOK, nil)
}

// adminUpdateIdentity changes another person's name and address. A refusal shows
// the page again with what was typed.
func (h *handler) adminUpdateIdentity(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse account identity", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	ctx := r.Context()
	userID, displayName, email := r.PathValue("userID"), r.PostFormValue("display_name"), r.PostFormValue("email")
	err := h.tenancy.UpdateAccountIdentity(ctx, actorFromRequest(r), userID, tenantdomain.AccountIdentity{DisplayName: displayName, Email: email})
	var validation *tenantdomain.ValidationError
	status, message := 0, ""
	switch {
	case err == nil:
		http.Redirect(w, r, "/admin/accounts/"+url.PathEscape(userID)+"?notice=identity-saved", http.StatusSeeOther)
		return
	case errors.As(err, &validation):
		status, message = http.StatusBadRequest, contactFieldMessage(ctx, validation.Field)
	case errors.Is(err, tenantdomain.ErrConflict):
		status, message = http.StatusConflict, t(ctx, "contact.address_taken")
	}
	if message == "" {
		h.tenancyFailure(w, r, "update account identity", err)
		return
	}
	h.renderPerson(w, r, status, func(state *personState) {
		state.IdentityName, state.IdentityEmail, state.IdentityError = displayName, email, message
	})
}

// renderPerson reads a person's page. adjust, when set, changes the state just
// before rendering.
func (h *handler) renderPerson(w http.ResponseWriter, r *http.Request, status int, adjust func(*personState)) {
	actor := actorFromRequest(r)
	account, err := h.tenancy.Account(r.Context(), actor, r.PathValue("userID"))
	if err != nil {
		h.tenancyFailure(w, r, "read account", err)
		return
	}
	state := personState{Account: account, Writable: h.localResource("member"), Self: account.UserID == actor.UserID, Notice: r.URL.Query().Get("notice"), IdentityName: account.DisplayName, IdentityEmail: account.Email, Viewer: actor.UserID}
	if state.Writable && state.Self && account.TenantRole == tenantdomain.TenantRoleOwner {
		accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
		if err != nil {
			h.tenancyFailure(w, r, "list tenant accounts", err)
			return
		}
		for _, other := range accounts {
			if other.UserID != actor.UserID && other.TenantRole == tenantdomain.TenantRoleOwner && other.Status == tenantdomain.StatusActive {
				state.AnotherActiveOwner = true
			}
		}
	}
	state.CanResend = state.Writable && tenantdomain.CanRequeueAccessEmail(account)
	if state.Teams, err = h.tenancy.ListAccountTeams(r.Context(), actor, account.UserID); err != nil {
		h.tenancyFailure(w, r, "list account teams", err)
		return
	}
	var organizations []tenantdomain.Organization
	if actor.TenantRole.Permits(tenantdomain.PermissionManageOrganizations) {
		state.ShowOrgAccess = true
		orgsByUser, err := h.membershipsByUser(r)
		if err != nil {
			h.tenancyFailure(w, r, "list tenant memberships", err)
			return
		}
		state.Orgs = orgsByUser[account.UserID]
		if organizations, err = h.tenancy.ListTenantOrganizations(r.Context(), actor); err != nil {
			h.tenancyFailure(w, r, "list tenant organizations", err)
			return
		}
	}
	if actor.TenantRole.Permits(tenantdomain.PermissionViewAuditLog) {
		state.ShowActivity = true
		events, err := h.tenancy.ListAuditEvents(r.Context(), actor, auditPageSize)
		if err != nil {
			h.tenancyFailure(w, r, "list audit events", err)
			return
		}
		accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
		if err != nil {
			h.tenancyFailure(w, r, "list tenant accounts", err)
			return
		}
		var mine []tenantdomain.Event
		for _, event := range events {
			if eventConcerns(event, account.UserID) {
				mine = append(mine, event)
			}
		}
		state.Activity = groupByDay(r.Context(), mine, newEventNames(accounts, organizations), time.Now())
	}
	name := accountName(account)
	shell := h.userShell(r, "people", name, ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.people"), Href: "/admin/accounts"}, ui.Crumb{Label: name})
	if adjust != nil {
		adjust(&state)
	}
	h.renderUser(w, r, status, shell, personMain(state))
}

func (h *handler) adminRequeueAccessEmail(w http.ResponseWriter, r *http.Request) {
	userID := r.PathValue("userID")
	if err := h.tenancy.RequeueAccessEmail(r.Context(), actorFromRequest(r), userID); err != nil {
		h.tenancyFailure(w, r, "requeue access email", err)
		return
	}
	http.Redirect(w, r, "/admin/accounts/"+url.PathEscape(userID)+"?notice=email-requeued", http.StatusSeeOther)
}

func (h *handler) adminCreateAccount(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse account form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	creator, ok := h.tenancy.(tenantAccountCreator)
	if !ok {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if _, err := creator.CreateAccount(r.Context(), actorFromRequest(r), r.PostFormValue("email"), tenantdomain.TenantRole(r.PostFormValue("tenant_role"))); err != nil {
		h.tenancyFailure(w, r, "create account", err)
		return
	}
	http.Redirect(w, r, "/admin/accounts?notice=created", http.StatusSeeOther)
}

func (h *handler) adminSetAccountStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse account status form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	status := tenantdomain.Status(r.PostFormValue("status"))
	if _, err := h.tenancy.SetAccountStatus(r.Context(), actorFromRequest(r), r.PathValue("userID"), status); err != nil {
		h.tenancyFailure(w, r, "set account status", err)
		return
	}
	http.Redirect(w, r, returnPath(r, "/admin/accounts"), http.StatusSeeOther)
}

func (h *handler) adminSetAccountRole(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse account role form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	role, actor, userID := tenantdomain.TenantRole(r.PostFormValue("tenant_role")), actorFromRequest(r), r.PathValue("userID")
	if _, err := h.tenancy.SetAccountTenantRole(r.Context(), actor, userID, role); err != nil {
		h.tenancyFailure(w, r, "set account tenant role", err)
		return
	}
	// Someone who removed their own owner role no longer reaches these pages.
	if userID == actor.UserID && role != tenantdomain.TenantRoleOwner {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, returnPath(r, "/admin/accounts"), http.StatusSeeOther)
}

// returnPath honors a form's "return" value only when it is a path on the
// same host, so a form cannot redirect elsewhere.
func returnPath(r *http.Request, fallback string) string {
	value := r.PostFormValue("return")
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") || strings.ContainsAny(value, "\\\r\n") {
		return fallback
	}
	return value
}

type bulkResult struct {
	Name, Outcome string
	OK            bool
}

// bulkActions are the actions the People selection bar offers; each maps to
// one existing write per selected person. Labels are message keys.
var bulkActions = map[string]string{
	"suspend":     "bulk.suspend",
	"reactivate":  "bulk.reactivate",
	"make-owner":  "bulk.make_owner",
	"make-member": "bulk.make_member",
}

// adminBulkAccounts applies one action to every selected person through the
// same service calls as the single-person forms. It is not atomic: each
// person reports its own outcome, and a refusal such as the last owner stops
// only that person's change.
func (h *handler) adminBulkAccounts(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse bulk form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	action := r.PostFormValue("action")
	labelKey, ok := bulkActions[action]
	userIDs := r.PostForm["user_id"]
	if !ok || len(userIDs) == 0 || len(userIDs) > 200 {
		h.tenancyFailure(w, r, "validate bulk form", &tenantdomain.ValidationError{Field: "action", Message: "must name an action and at least one person"})
		return
	}
	actor := actorFromRequest(r)
	accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant accounts", err)
		return
	}
	names := newEventNames(accounts, nil)
	label := t(r.Context(), labelKey)
	var results []bulkResult
	for _, userID := range userIDs {
		result := bulkResult{Name: names.person(r.Context(), userID)}
		switch action {
		case "suspend":
			_, err = h.tenancy.SetAccountStatus(r.Context(), actor, userID, tenantdomain.StatusSuspended)
		case "reactivate":
			_, err = h.tenancy.SetAccountStatus(r.Context(), actor, userID, tenantdomain.StatusActive)
		case "make-owner":
			_, err = h.tenancy.SetAccountTenantRole(r.Context(), actor, userID, tenantdomain.TenantRoleOwner)
		case "make-member":
			_, err = h.tenancy.SetAccountTenantRole(r.Context(), actor, userID, tenantdomain.TenantRoleMember)
		}
		result.OK, result.Outcome = err == nil, writeOutcome(r.Context(), err)
		if err != nil && result.Outcome == "" {
			h.logger.ErrorContext(r.Context(), "bulk account change", "error", err)
			result.Outcome = t(r.Context(), "bulk.outcome.unexpected")
		}
		results = append(results, result)
	}
	shell := h.userShell(r, "people", t(r.Context(), "nav.people"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.people"), Href: "/admin/accounts"}, ui.Crumb{Label: label})
	h.renderUser(w, r, http.StatusOK, shell, bulkResultMain(label, results))
}

// writeOutcome explains a refused write per person; empty means an error the
// caller must log.
func writeOutcome(ctx context.Context, err error) string {
	var validation *tenantdomain.ValidationError
	switch {
	case err == nil:
		return t(ctx, "bulk.done")
	case errors.Is(err, tenantdomain.ErrLastOwner):
		return t(ctx, "bulk.outcome.last_owner")
	case errors.Is(err, tenantdomain.ErrMemberLimit):
		return t(ctx, "notice.member_limit.message")
	case errors.Is(err, tenantdomain.ErrNotFound):
		return t(ctx, "bulk.outcome.not_found")
	case errors.Is(err, tenantdomain.ErrForbidden):
		return t(ctx, "bulk.outcome.forbidden")
	case errors.Is(err, tenantdomain.ErrConflict), errors.Is(err, tenantdomain.ErrDeleted):
		return t(ctx, "bulk.outcome.conflict")
	case errors.As(err, &validation):
		return t(ctx, "bulk.outcome.invalid")
	}
	return ""
}

type addPeopleState struct {
	Organizations []tenantdomain.Organization
	// MembershipsWritable shows the organization step; memberships can be
	// owned elsewhere than accounts.
	MembershipsWritable bool
	Emails              string
	Role                string
	Selected            map[string]string
	Review              *addPeopleReview
	Results             []bulkResult
}

type addPeopleReview struct {
	New, Existing []string
	Invalid       []string
}

// addPeopleOrganizations reads the organizations a new person may join.
func (h *handler) addPeopleState(r *http.Request) (addPeopleState, error) {
	organizations, err := h.tenancy.ListTenantOrganizations(r.Context(), actorFromRequest(r))
	if err != nil {
		return addPeopleState{}, err
	}
	state := addPeopleState{Role: string(tenantdomain.TenantRoleMember), Selected: map[string]string{}, MembershipsWritable: h.localResource("organization_membership")}
	for _, organization := range organizations {
		if organization.Status == tenantdomain.StatusActive {
			state.Organizations = append(state.Organizations, organization)
		}
	}
	return state, nil
}

func (h *handler) adminAddPeopleForm(w http.ResponseWriter, r *http.Request) {
	state, err := h.addPeopleState(r)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organizations", err)
		return
	}
	shell := h.userShell(r, "people", t(r.Context(), "search.action.add_people"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.people"), Href: "/admin/accounts"}, ui.Crumb{Label: t(r.Context(), "search.action.add_people")})
	h.renderUser(w, r, http.StatusOK, shell, addPeopleMain(state))
}

// adminAddPeople runs the three steps of Add people over one form: the
// review step computes the impact without writing, the apply step creates
// the accounts and memberships through the existing services, one person at
// a time, and reports each outcome.
func (h *handler) adminAddPeople(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse add people form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	state, err := h.addPeopleState(r)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organizations", err)
		return
	}
	actor := actorFromRequest(r)
	state.Emails = r.PostFormValue("emails")
	if role, err := tenantdomain.ParseTenantRole(r.PostFormValue("tenant_role")); err == nil {
		state.Role = string(role)
	}
	if state.MembershipsWritable {
		for _, organization := range state.Organizations {
			if !slices.Contains(r.PostForm["organization"], organization.Slug) {
				continue
			}
			if role, err := tenantdomain.ParseOrganizationRole(r.PostFormValue("role_" + organization.Slug)); err == nil {
				state.Selected[organization.Slug] = string(role)
			}
		}
	}
	accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant accounts", err)
		return
	}
	byEmail := map[string]tenantdomain.Account{}
	for _, account := range accounts {
		byEmail[account.Email] = account
	}
	review := &addPeopleReview{}
	seen := map[string]bool{}
	for _, raw := range strings.FieldsFunc(state.Emails, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\r' || r == '\t' }) {
		email, err := tenantdomain.NormalizeEmail(raw)
		switch {
		case err != nil:
			review.Invalid = append(review.Invalid, raw)
		case seen[email]:
		case byEmail[email].UserID != "":
			review.Existing = append(review.Existing, email)
		default:
			review.New = append(review.New, email)
		}
		seen[email] = true
	}
	shell := h.userShell(r, "people", t(r.Context(), "search.action.add_people"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.people"), Href: "/admin/accounts"}, ui.Crumb{Label: t(r.Context(), "search.action.add_people")})
	if r.PostFormValue("step") != "apply" || len(review.Invalid) > 0 || len(review.New)+len(review.Existing) == 0 || len(review.New)+len(review.Existing) > 100 {
		state.Review = review
		status := http.StatusOK
		if r.PostFormValue("step") == "apply" {
			status = http.StatusBadRequest
		}
		h.renderUser(w, r, status, shell, addPeopleMain(state))
		return
	}
	memberships, err := h.tenancy.ListTenantMemberships(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant memberships", err)
		return
	}
	creator, _ := h.tenancy.(tenantAccountCreator)
	for _, email := range append(review.New, review.Existing...) {
		result := bulkResult{Name: email, OK: true}
		account, existing := byEmail[email]
		if !existing {
			if creator == nil {
				result.OK, result.Outcome = false, t(r.Context(), "add_people.outcome.unavailable")
				state.Results = append(state.Results, result)
				continue
			}
			if account, err = creator.CreateAccount(r.Context(), actor, email, tenantdomain.TenantRole(state.Role)); err != nil {
				result.OK, result.Outcome = false, writeOutcome(r.Context(), err)
				if result.Outcome == "" {
					h.logger.ErrorContext(r.Context(), "add people create account", "error", err)
					result.Outcome = t(r.Context(), "add_people.outcome.unexpected")
				}
				state.Results = append(state.Results, result)
				continue
			}
		}
		var added []string
		for _, organization := range state.Organizations {
			role, ok := state.Selected[organization.Slug]
			// An active membership keeps its role: Add people never demotes.
			// A suspended one is reactivated with the role chosen here.
			if !ok || hasActiveMembership(memberships, organization.ID, account.UserID) {
				continue
			}
			if _, err := h.tenancy.SetTenantOrganizationMembership(r.Context(), actor, organization.Slug, account.UserID, tenantdomain.OrganizationRole(role), tenantdomain.StatusActive); err != nil {
				result.OK = false
				h.logger.ErrorContext(r.Context(), "add people membership", "error", err)
				continue
			}
			added = append(added, organization.Name)
		}
		result.Outcome = addPeopleOutcome(r.Context(), existing, added, result.OK)
		state.Results = append(state.Results, result)
	}
	h.renderUser(w, r, http.StatusOK, shell, addPeopleMain(state))
}

func hasActiveMembership(memberships []tenantdomain.OrganizationMembership, organizationID, userID string) bool {
	for _, membership := range memberships {
		if membership.OrganizationID == organizationID && membership.UserID == userID && membership.Status == tenantdomain.StatusActive {
			return true
		}
	}
	return false
}

func addPeopleOutcome(ctx context.Context, existing bool, organizations []string, ok bool) string {
	var outcome string
	if existing {
		outcome = t(ctx, "add_people.outcome.existing")
	} else {
		outcome = t(ctx, "add_people.outcome.created")
	}
	if len(organizations) > 0 {
		outcome += t(ctx, "add_people.outcome.added", strings.Join(organizations, ", "))
	}
	if !ok {
		outcome += t(ctx, "add_people.outcome.partial")
	}
	return outcome
}

type orgCard struct {
	Organization tenantdomain.Organization
	Members      int
	Owners       []string
	Admins       int
}

type organizationsPageState struct {
	Cards    []orgCard
	Writable bool
	Notice   string
}

func (h *handler) adminOrganizations(w http.ResponseWriter, r *http.Request) {
	actor := actorFromRequest(r)
	organizations, err := h.tenancy.ListTenantOrganizations(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organizations", err)
		return
	}
	memberships, err := h.tenancy.ListTenantMemberships(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant memberships", err)
		return
	}
	var names eventNames
	if actor.TenantRole.Permits(tenantdomain.PermissionManageAccounts) {
		accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
		if err != nil {
			h.tenancyFailure(w, r, "list tenant accounts", err)
			return
		}
		names = newEventNames(accounts, nil)
	} else {
		names = newEventNames(nil, nil)
	}
	state := organizationsPageState{Writable: h.localResource("organization"), Notice: r.URL.Query().Get("notice")}
	for _, organization := range organizations {
		card := orgCard{Organization: organization}
		for _, membership := range memberships {
			if membership.OrganizationID != organization.ID || membership.Status != tenantdomain.StatusActive {
				continue
			}
			card.Members++
			switch membership.Role {
			case tenantdomain.OrganizationRoleOwner:
				card.Owners = append(card.Owners, names.person(r.Context(), membership.UserID))
			case tenantdomain.OrganizationRoleAdmin:
				card.Admins++
			}
		}
		state.Cards = append(state.Cards, card)
	}
	shell := h.userShell(r, "organizations", t(r.Context(), "nav.organizations"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.organizations")})
	h.renderUser(w, r, http.StatusOK, shell, organizationsMain(state))
}

func (h *handler) adminCreateOrganization(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse organization form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	if _, err := h.tenancy.CreateOrganization(r.Context(), actorFromRequest(r), r.PostFormValue("slug"), r.PostFormValue("name")); err != nil {
		h.tenancyFailure(w, r, "create organization", err)
		return
	}
	http.Redirect(w, r, "/admin/organizations?notice=created", http.StatusSeeOther)
}

func (h *handler) adminSetOrganizationStatus(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse organization status form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	status := tenantdomain.Status(r.PostFormValue("status"))
	if _, err := h.tenancy.SetOrganizationStatus(r.Context(), actorFromRequest(r), r.PathValue("organizationSlug"), status); err != nil {
		h.tenancyFailure(w, r, "set organization status", err)
		return
	}
	http.Redirect(w, r, returnPath(r, "/admin/organizations"), http.StatusSeeOther)
}

type tenantOrganizationState struct {
	Organization tenantdomain.Organization
	Members      []tenantdomain.OrganizationMember
	Writable     bool
	// Joined reports that the viewer already holds a membership, so the
	// organization's own pages are open to them.
	Joined bool
	// Candidates can be appointed owner of this organization: active accounts that
	// are not active owners of it yet, members or not.
	Candidates []tenantdomain.Account
	// CanAppoint reports that the viewer may use the form, candidates or not.
	CanAppoint bool
}

// adminOrganizationMembers is a tenant owner's view of one organization. It
// lists the members without opening the organization's contents; joining is
// the escalation path and is recorded like any membership change.
// ownerCandidates lists the active accounts that are not active owners of an
// organization yet. Someone who is not a member joins it by being appointed.
func ownerCandidates(accounts []tenantdomain.Account, members []tenantdomain.OrganizationMember) []tenantdomain.Account {
	var candidates []tenantdomain.Account
	for _, account := range accounts {
		owner := slices.ContainsFunc(members, func(member tenantdomain.OrganizationMember) bool {
			return member.UserID == account.UserID && member.Role == tenantdomain.OrganizationRoleOwner && member.Status == tenantdomain.StatusActive
		})
		if account.Status == tenantdomain.StatusActive && !owner {
			candidates = append(candidates, account)
		}
	}
	return candidates
}

func (h *handler) adminOrganizationMembers(w http.ResponseWriter, r *http.Request) {
	actor := actorFromRequest(r)
	organization, members, err := h.tenancy.ListTenantOrganizationMembers(r.Context(), actor, r.PathValue("organizationSlug"))
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organization members", err)
		return
	}
	state := tenantOrganizationState{Organization: organization, Members: members, Writable: h.localResource("organization_membership")}
	for _, member := range members {
		if member.UserID == actor.UserID && member.Status == tenantdomain.StatusActive {
			state.Joined = true
		}
	}
	if state.Writable && organization.Status == tenantdomain.StatusActive && actor.TenantRole.Permits(tenantdomain.PermissionManageAccounts) {
		accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
		if err != nil {
			h.tenancyFailure(w, r, "list tenant accounts", err)
			return
		}
		state.CanAppoint = true
		state.Candidates = ownerCandidates(accounts, members)
	}
	shell := h.userShell(r, "organizations", organization.Name, ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.organizations"), Href: "/admin/organizations"}, ui.Crumb{Label: organization.Name})
	h.renderUser(w, r, http.StatusOK, shell, tenantOrganizationMain(state))
}

// adminSetOrganizationMembership is the escalation path a tenant owner uses to
// reach an organization's contents. It is deliberately not a special case: it
// writes the same membership row and the same audit record as any other
// membership change.
func (h *handler) adminSetOrganizationMembership(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.tenancyFailure(w, r, "parse membership form", &tenantdomain.ValidationError{Field: "form", Message: "must be a valid form submission"})
		return
	}
	slug := r.PathValue("organizationSlug")
	role := tenantdomain.OrganizationRole(r.PostFormValue("role"))
	status := tenantdomain.Status(r.PostFormValue("status"))
	if _, err := h.tenancy.SetTenantOrganizationMembership(r.Context(), actorFromRequest(r), slug, r.PostFormValue("user_id"), role, status); err != nil {
		h.tenancyFailure(w, r, "set tenant organization membership", err)
		return
	}
	http.Redirect(w, r, returnPath(r, "/admin/organizations/"+slug+"/members"), http.StatusSeeOther)
}

type accessReviewState struct {
	Organizations []tenantdomain.Organization
	Rows          []accessRow
	Filter        string
}

type accessRow struct {
	Account tenantdomain.Account
	Roles   []string
}

// adminAccess is the people by organizations matrix. It reads only what the
// People and Organizations pages already read.
func (h *handler) adminAccess(w http.ResponseWriter, r *http.Request) {
	actor := actorFromRequest(r)
	accounts, err := h.tenancy.ListTenantAccounts(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant accounts", err)
		return
	}
	organizations, err := h.tenancy.ListTenantOrganizations(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organizations", err)
		return
	}
	memberships, err := h.tenancy.ListTenantMemberships(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant memberships", err)
		return
	}
	state := accessReviewState{Filter: r.URL.Query().Get("role")}
	for _, organization := range organizations {
		if organization.Status != tenantdomain.StatusDeleted {
			state.Organizations = append(state.Organizations, organization)
		}
	}
	for _, account := range accounts {
		if account.Status == tenantdomain.StatusDeleted {
			continue
		}
		row := accessRow{Account: account, Roles: make([]string, len(state.Organizations))}
		var match bool
		for i, organization := range state.Organizations {
			for _, membership := range memberships {
				if membership.OrganizationID == organization.ID && membership.UserID == account.UserID && membership.Status == tenantdomain.StatusActive {
					row.Roles[i] = string(membership.Role)
					match = match || string(membership.Role) == state.Filter
				}
			}
		}
		if state.Filter == "" || match {
			state.Rows = append(state.Rows, row)
		}
	}
	shell := h.userShell(r, "access", t(r.Context(), "nav.access_review"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.access_review")})
	h.renderUser(w, r, http.StatusOK, shell, accessReviewMain(state))
}

type activityState struct {
	Days   []activityDay
	Kind   string
	Actor  string
	People []tenantdomain.Account
	// Base is the page the filters link to.
	Base string
}

func (h *handler) adminAudit(w http.ResponseWriter, r *http.Request) {
	actor := actorFromRequest(r)
	events, err := h.tenancy.ListAuditEvents(r.Context(), actor, auditPageSize)
	if err != nil {
		h.tenancyFailure(w, r, "list audit events", err)
		return
	}
	var accounts []tenantdomain.Account
	if actor.TenantRole.Permits(tenantdomain.PermissionManageAccounts) {
		if accounts, err = h.tenancy.ListTenantAccounts(r.Context(), actor); err != nil {
			h.tenancyFailure(w, r, "list tenant accounts", err)
			return
		}
	}
	var organizations []tenantdomain.Organization
	if actor.TenantRole.Permits(tenantdomain.PermissionManageOrganizations) {
		if organizations, err = h.tenancy.ListTenantOrganizations(r.Context(), actor); err != nil {
			h.tenancyFailure(w, r, "list tenant organizations", err)
			return
		}
	}
	state := h.activityState(r, events, accounts, organizations, "/admin/audit")
	shell := h.userShell(r, "activity", t(r.Context(), "nav.activity"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.activity")})
	h.renderUser(w, r, http.StatusOK, shell, activityMain(state, t(r.Context(), "activity_page.lead")))
}

// activityState filters events by kind and actor from the query string.
func (h *handler) activityState(r *http.Request, events []tenantdomain.Event, accounts []tenantdomain.Account, organizations []tenantdomain.Organization, base string) activityState {
	query := r.URL.Query()
	state := activityState{Kind: query.Get("type"), Actor: query.Get("actor"), Base: base}
	var filtered []tenantdomain.Event
	actors := map[string]bool{}
	for _, event := range events {
		if event.ActorUserID != "" {
			actors[event.ActorUserID] = true
		}
		if eventMatchesKind(event, state.Kind) && (state.Actor == "" || event.ActorUserID == state.Actor) {
			filtered = append(filtered, event)
		}
	}
	for _, account := range accounts {
		if actors[account.UserID] {
			state.People = append(state.People, account)
		}
	}
	state.Days = groupByDay(r.Context(), filtered, newEventNames(accounts, organizations), time.Now())
	return state
}

func activityHref(base, kind, actor string) string {
	query := url.Values{}
	if kind != "" {
		query.Set("type", kind)
	}
	if actor != "" {
		query.Set("actor", actor)
	}
	if len(query) == 0 {
		return base
	}
	return base + "?" + query.Encode()
}

type workspaceApp struct {
	Launch   appsyncdomain.Launch
	Settings []orgSettings
}

type orgSettings struct {
	Organization string
	Links        []appsyncdomain.Link
}

// adminApplications lists the workspace's applications with their settings
// links for each organization. Settings stay in each application.
func (h *handler) adminApplications(w http.ResponseWriter, r *http.Request) {
	actor := actorFromRequest(r)
	organizations, err := h.tenancy.ListTenantOrganizations(r.Context(), actor)
	if err != nil {
		h.tenancyFailure(w, r, "list tenant organizations", err)
		return
	}
	var apps []workspaceApp
	for _, launch := range h.launches(r, "") {
		apps = append(apps, workspaceApp{Launch: launch})
	}
	for _, organization := range organizations {
		if organization.Status != tenantdomain.StatusActive {
			continue
		}
		for _, launch := range h.launches(r, organization.Slug) {
			for i := range apps {
				if apps[i].Launch.AppID == launch.AppID && len(launch.Settings) > 0 {
					apps[i].Settings = append(apps[i].Settings, orgSettings{Organization: organization.Name, Links: launch.Settings})
				}
			}
		}
	}
	shell := h.userShell(r, "applications", t(r.Context(), "nav.applications"), ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.applications")})
	h.renderUser(w, r, http.StatusOK, shell, workspaceAppsMain(apps, h.applications != nil))
}

func activeCount(organizations []tenantdomain.Organization) int {
	var count int
	for _, organization := range organizations {
		if organization.Status == tenantdomain.StatusActive {
			count++
		}
	}
	return count
}

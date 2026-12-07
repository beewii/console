package httpadapter

import (
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// auditAction is an action code the journal filter offers, the message key
// of its label, and the resource it is grouped under.
type auditAction struct{ Code, Label, Group string }

// auditActions are the actions of the platform journal, in the order the
// filter lists them: those written today, and tenant.owner_corrected, which
// older releases wrote. An action missing here still shows, by its code.
var auditActions = []auditAction{
	{"tenant.created", "platform.event.tenant_created", "tenants"},
	{"tenant.updated", "platform.event.tenant_updated", "tenants"},
	{"tenant.record_updated", "platform.event.record_updated", "tenants"},
	{"tenant.status_changed", "platform.event.tenant_status_changed", "tenants"},
	{"tenant.deletion_scheduled", "platform.event.tenant_deletion_scheduled", "tenants"},
	{"tenant.deletion_cancelled", "platform.event.tenant_deletion_cancelled", "tenants"},
	{"tenant.limits_changed", "platform.event.tenant_limits_changed", "tenants"},
	{"tenant.contacts_read", "platform.event.contacts_read", "contacts"},
	{"tenant.contact_added", "platform.event.contact_added", "contacts"},
	{"tenant.owner_added", "platform.event.owner_added", "contacts"},
	{"tenant.contact_updated", "platform.event.contact_updated", "contacts"},
	{"tenant.contact_corrected", "platform.event.contact_corrected", "contacts"},
	{"tenant.contact_status_changed", "platform.event.contact_status_changed", "contacts"},
	{"tenant.contact_email_resent", "platform.event.contact_email_resent", "contacts"},
	{"tenant.owner_corrected", "platform.event.owner_corrected", "contacts"},
	{"tenant_domain.created", "platform.audit.action.domain_created", "domains"},
	{"tenant_domain.status_changed", "platform.audit.action.domain_status_changed", "domains"},
	{platformdomain.ActionMemberGranted, "platform.audit.action.member_granted", "team"},
	{platformdomain.ActionMemberRoleChanged, "platform.audit.action.member_role_changed", "team"},
	{platformdomain.ActionMemberRevoked, "platform.audit.action.member_revoked", "team"},
	{"platform_member.configured", "platform.audit.action.member_configured", "team"},
	{"platform_member.unconfigured", "platform.audit.action.member_unconfigured", "team"},
	{"platform_member.idp_granted", "platform.audit.action.member_idp_granted", "team"},
	{"platform_member.idp_revoked", "platform.audit.action.member_idp_revoked", "team"},
	{"platform_member.folded", "platform.audit.action.member_folded", "team"},
	{platformdomain.ActionRoleCreated, "platform.audit.action.role_created", "roles"},
	{platformdomain.ActionRoleUpdated, "platform.audit.action.role_updated", "roles"},
	{platformdomain.ActionRoleDeleted, "platform.audit.action.role_deleted", "roles"},
	{platformdomain.ActionRolePermissionGranted, "platform.audit.action.role_permission_granted", "roles"},
	{platformdomain.ActionRolePermissionRevoked, "platform.audit.action.role_permission_revoked", "roles"},
}

// auditGroups are the groups of auditActions, in their order.
func auditGroups() []string {
	var groups []string
	for _, action := range auditActions {
		if !slices.Contains(groups, action.Group) {
			groups = append(groups, action.Group)
		}
	}
	return groups
}

// auditQuery is the journal filter as the URL carries it.
type auditQuery struct{ Actor, Action, From, To string }

// Filtered reports whether any filter is set.
func (q auditQuery) Filtered() bool { return q != auditQuery{} }

func (q auditQuery) values() url.Values {
	values := url.Values{}
	for key, value := range map[string]string{"actor": q.Actor, "action": q.Action, "from": q.From, "to": q.To} {
		if value != "" {
			values.Set(key, value)
		}
	}
	return values
}

// auditHref links path with the filters of query and, past the first, page.
func auditHref(path string, query auditQuery, page int) string {
	values := query.values()
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	if len(values) == 0 {
		return path
	}
	return path + "?" + values.Encode()
}

// auditDate is the format of the period's days, as a date input sends them.
const auditDate = "2006-01-02"

// parseAuditQuery reads the filters of the URL. The period is made of whole
// UTC days, the last one included. It reports false for a query it cannot
// decode, an action the filter does not offer or a day it cannot read, so a
// filter is never dropped; the service checks the actor and the order of the
// days. A zero time means no bound to the filter, so a day that would parse
// to it or before it is one it cannot read.
func parseAuditQuery(r *http.Request) (query auditQuery, filter platformdomain.AuditFilter, ok bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return auditQuery{}, platformdomain.AuditFilter{}, false
	}
	query = auditQuery{
		Actor:  strings.TrimSpace(values.Get("actor")),
		Action: strings.TrimSpace(values.Get("action")),
		From:   strings.TrimSpace(values.Get("from")),
		To:     strings.TrimSpace(values.Get("to")),
	}
	filter = platformdomain.AuditFilter{ActorPrincipalID: query.Actor, Action: query.Action}
	if query.Action != "" && !slices.ContainsFunc(auditActions, func(action auditAction) bool { return action.Code == query.Action }) {
		return query, filter, false
	}
	if query.From != "" {
		if filter.From, ok = auditDay(query.From); !ok {
			return query, filter, false
		}
	}
	if query.To != "" {
		if filter.To, ok = auditDay(query.To); !ok {
			return query, filter, false
		}
		filter.To = filter.To.AddDate(0, 0, 1)
	}
	return query, filter, true
}

// auditDay reads one day of the period, after the zero time.
func auditDay(value string) (time.Time, bool) {
	day, err := time.Parse(auditDate, value)
	return day, err == nil && day.After(time.Time{})
}

// auditRow is one record as the page and the export show it.
type auditRow struct {
	OccurredAt                time.Time
	At, Actor, Event, Subject string
	// Href opens the subject: a tenant still recorded, to a viewer who may
	// read tenants.
	Href string
}

type auditPageState struct {
	Query  auditQuery
	Actors []platformdomain.AuditActor
	Rows   []auditRow
	Page   int
	More   bool
	Notice string
	Error  string
}

// platformAudit reads the platform journal, filtered and paged by its URL.
// Reading it writes nothing.
func (h *handler) platformAudit(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), h.platformActor(r)
	actors, err := h.platform.AuditActors(ctx, actor)
	if err != nil {
		h.platformFailure(w, r, "list platform audit actors", err)
		return
	}
	query, filter, ok := parseAuditQuery(r)
	ok = ok && auditActorOffered(actors, query.Actor)
	state := auditPageState{Query: query, Actors: actors, Page: 1, Notice: r.URL.Query().Get("notice")}
	var page platformdomain.AuditPage
	if ok {
		page, err = h.platform.AuditEvents(ctx, actor, filter, atoiOr(r.URL.Query().Get("page"), 1))
	}
	var validation *platformdomain.ValidationError
	if !ok || errors.As(err, &validation) {
		state.Error = t(ctx, "platform.audit.invalid_filter")
		h.renderAudit(w, r, http.StatusBadRequest, state)
		return
	}
	if err != nil {
		h.platformFailure(w, r, "list platform audit", err)
		return
	}
	state.Rows, state.Page, state.More = h.auditRows(r, page.Events), page.Page, page.More
	h.renderAudit(w, r, http.StatusOK, state)
}

// auditActorOffered reports whether the actor select can show the actor
// filter: one it cannot show would read as anyone, and the next filtering
// would drop it. The page and the export refuse the same filters.
func auditActorOffered(actors []platformdomain.AuditActor, id string) bool {
	return id == "" || slices.ContainsFunc(actors, func(a platformdomain.AuditActor) bool { return a.PrincipalID == id })
}

func (h *handler) renderAudit(w http.ResponseWriter, r *http.Request, status int, state auditPageState) {
	ctx := r.Context()
	h.renderPlatform(w, r, status, h.platformShell(r, "audit", t(ctx, "nav.audit"), ui.Crumb{Label: t(ctx, "nav.audit")}), platformAuditMain(state))
}

// platformAuditExport answers the records the page would show for the same
// filters, every page of them, with the page's columns and nothing more. An
// export past the limit is refused, never cut short.
func (h *handler) platformAuditExport(w http.ResponseWriter, r *http.Request) {
	ctx, actor := r.Context(), h.platformActor(r)
	query, filter, ok := parseAuditQuery(r)
	if ok && query.Actor != "" {
		actors, err := h.platform.AuditActors(ctx, actor)
		if err != nil {
			h.platformFailure(w, r, "list platform audit actors", err)
			return
		}
		ok = auditActorOffered(actors, query.Actor)
	}
	if !ok {
		h.platformFailure(w, r, "export platform audit", &platformdomain.ValidationError{Field: "filter", Message: "must be one the page offers"})
		return
	}
	events, err := h.platform.AuditExport(ctx, actor, filter)
	if errors.Is(err, platformdomain.ErrExportTooLarge) {
		values := query.values()
		values.Set("notice", "export-too-large")
		http.Redirect(w, r, "/platform/audit?"+values.Encode(), http.StatusSeeOther)
		return
	}
	if err != nil {
		h.platformFailure(w, r, "export platform audit", err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="platform-audit.csv"`)
	w.Header().Set("Cache-Control", "no-store")
	writer := csv.NewWriter(w)
	records := [][]string{{t(ctx, "platform.audit.col.time"), t(ctx, "platform.audit.col.actor"), t(ctx, "platform.audit.col.event"), t(ctx, "platform.audit.col.subject")}}
	for _, row := range h.auditRows(r, events) {
		records = append(records, []string{row.OccurredAt.UTC().Format(time.RFC3339), row.Actor, row.Event, row.Subject})
	}
	for _, record := range records {
		for i := range record {
			record[i] = csvCell(record[i])
		}
	}
	if err := writer.WriteAll(records); err != nil {
		h.logger.ErrorContext(ctx, "write platform audit export", "error", err)
	}
}

// csvCell keeps a spreadsheet from reading a cell as a formula: names and
// addresses are typed by people.
func csvCell(value string) string {
	if value != "" && strings.ContainsRune("=+-@\t\r", rune(value[0])) {
		return "'" + value
	}
	return value
}

// auditRows writes each record as the viewer may read it.
func (h *handler) auditRows(r *http.Request, events []platformdomain.AuditEvent) []auditRow {
	ctx := r.Context()
	tenants, team := h.platformCan(r, platformdomain.PermissionTenantsRead), h.platformCan(r, platformdomain.PermissionTeamRead)
	rows := make([]auditRow, 0, len(events))
	for _, event := range events {
		row := auditRow{OccurredAt: event.OccurredAt, At: fullDate(ctx, event.OccurredAt), Actor: auditActor(ctx, event), Event: auditSentence(ctx, event, team)}
		switch event.SubjectType {
		case platformdomain.SubjectTenant, platformdomain.SubjectTenantDomain:
			row.Subject = displayOr(event.SubjectName, event.TenantID())
			if tenants && !event.SubjectGone {
				row.Href = "/platform/tenants/" + event.TenantID()
			}
		case platformdomain.SubjectPlatformRole:
			row.Subject = displayOr(event.SubjectName, t(ctx, "platform.audit.deleted_role"))
		case platformdomain.SubjectPlatformMember:
			// The sentence names the member.
		default:
			row.Subject = event.SubjectID
		}
		rows = append(rows, row)
	}
	return rows
}

// auditActor names who acted. Only the configuration acts without an actor;
// any other record without one lost it with the actor's principal.
func auditActor(ctx context.Context, event platformdomain.AuditEvent) string {
	switch {
	case event.Unattributed && (event.Action == "platform_member.configured" || event.Action == "platform_member.unconfigured"):
		return t(ctx, "platform.audit.actor_console")
	case event.Unattributed:
		return t(ctx, "platform.audit.actor_former")
	}
	return displayOr(event.Actor, t(ctx, "platform.audit.actor_no_address"))
}

// auditSentence says what a record did. A member's address shows only to a
// viewer who may read the team; the service withholds it from anyone else.
func auditSentence(ctx context.Context, event platformdomain.AuditEvent, team bool) string {
	switch event.SubjectType {
	case platformdomain.SubjectTenant, platformdomain.SubjectTenantDomain:
		return platformEventSentence(ctx, platformdomain.Event{Action: event.Action, SubjectID: event.SubjectID, OccurredAt: event.OccurredAt})
	case platformdomain.SubjectPlatformMember:
		subject := event.SubjectName
		if !team {
			subject = t(ctx, "platform.audit.team_member")
		}
		return teamEventSentence(ctx, platformdomain.TeamEvent{Action: event.Action, Actor: event.Actor, Subject: subject, Unattributed: event.Unattributed, SubjectGone: event.SubjectGone && team, OccurredAt: event.OccurredAt})
	case platformdomain.SubjectPlatformRole:
		switch event.Action {
		case platformdomain.ActionRoleCreated:
			return t(ctx, "platform.audit.event.role_created")
		case platformdomain.ActionRoleUpdated:
			return t(ctx, "platform.audit.event.role_updated")
		case platformdomain.ActionRoleDeleted:
			return t(ctx, "platform.audit.event.role_deleted")
		case platformdomain.ActionRolePermissionGranted:
			return t(ctx, "platform.audit.event.role_permission_granted", recordedPermission(ctx, event.Detail()))
		case platformdomain.ActionRolePermissionRevoked:
			return t(ctx, "platform.audit.event.role_permission_revoked", recordedPermission(ctx, event.Detail()))
		}
	}
	return event.Action
}

// recordedPermission names a permission of the catalog, and any other key as
// it is: a role may have held one the catalog no longer declares.
func recordedPermission(ctx context.Context, key string) string {
	if permission := platformdomain.Permission(key); slices.Contains(platformdomain.Permissions(), permission) {
		return permissionLabel(ctx, permission)
	}
	return key
}

// auditActorLabel names an actor in the filter.
func auditActorLabel(ctx context.Context, actor platformdomain.AuditActor) string {
	return displayOr(actor.Email, t(ctx, "platform.audit.actor_no_address"))
}

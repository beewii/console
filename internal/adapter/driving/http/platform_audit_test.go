package httpadapter

import (
	"context"
	"encoding/csv"
	"html"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

func (fakePlatform) AuditEvents(_ context.Context, _ platformdomain.Actor, _ platformdomain.AuditFilter, page int) (platformdomain.AuditPage, error) {
	return platformdomain.AuditPage{Page: platformdomain.ClampAuditPage(page)}, nil
}
func (fakePlatform) AuditExport(context.Context, platformdomain.Actor, platformdomain.AuditFilter) ([]platformdomain.AuditEvent, error) {
	return nil, nil
}
func (fakePlatform) AuditActors(context.Context, platformdomain.Actor) ([]platformdomain.AuditActor, error) {
	return nil, nil
}

const auditActorID = "00000000-0000-0000-0000-000000000777"

// auditPlatform holds a journal and records the filter and page each read
// received, answering every read with err.
type auditPlatform struct {
	fakePlatform
	events  []platformdomain.AuditEvent
	more    bool
	reads   int
	filter  platformdomain.AuditFilter
	page    int
	err     error
	exports int
}

func (p *auditPlatform) AuditEvents(_ context.Context, _ platformdomain.Actor, filter platformdomain.AuditFilter, page int) (platformdomain.AuditPage, error) {
	p.reads, p.filter, p.page = p.reads+1, filter, page
	if p.err != nil {
		return platformdomain.AuditPage{}, p.err
	}
	return platformdomain.AuditPage{Events: p.events, Page: platformdomain.ClampAuditPage(page), More: p.more}, nil
}

func (p *auditPlatform) AuditExport(_ context.Context, _ platformdomain.Actor, filter platformdomain.AuditFilter) ([]platformdomain.AuditEvent, error) {
	p.exports, p.filter = p.exports+1, filter
	return p.events, p.err
}

func (p *auditPlatform) AuditActors(context.Context, platformdomain.Actor) ([]platformdomain.AuditActor, error) {
	return []platformdomain.AuditActor{{PrincipalID: auditActorID, Email: "ops@example.com"}}, nil
}

var auditAt = time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC)

// auditJournal holds one record of each subject, and one whose names could
// be read as spreadsheet formulas.
func auditJournal() []platformdomain.AuditEvent {
	return []platformdomain.AuditEvent{
		{Action: "tenant.contacts_read", SubjectType: platformdomain.SubjectTenant, SubjectID: httpTenantID, Actor: "ops@example.com", SubjectName: "Acme", OccurredAt: auditAt},
		{Action: "tenant_domain.created", SubjectType: platformdomain.SubjectTenantDomain, SubjectID: httpTenantID + ":acme.example.test", Actor: "ops@example.com", SubjectName: "Acme", OccurredAt: auditAt},
		{Action: platformdomain.ActionRolePermissionGranted, SubjectType: platformdomain.SubjectPlatformRole, SubjectID: httpCustomRole + ":audit.read", Actor: "ops@example.com", SubjectName: "Support", OccurredAt: auditAt},
		{Action: platformdomain.ActionRoleDeleted, SubjectType: platformdomain.SubjectPlatformRole, SubjectID: httpCustomRole, Actor: "ops@example.com", SubjectGone: true, OccurredAt: auditAt},
		{Action: platformdomain.ActionMemberGranted, SubjectType: platformdomain.SubjectPlatformMember, SubjectID: httpMemberID, Actor: "ops@example.com", SubjectName: "new@example.com", OccurredAt: auditAt},
		{Action: "platform_member.configured", SubjectType: platformdomain.SubjectPlatformMember, SubjectID: httpMemberID, Unattributed: true, SubjectName: "new@example.com", OccurredAt: auditAt},
		{Action: "tenant.updated", SubjectType: platformdomain.SubjectTenant, SubjectID: httpTenantID, Unattributed: true, SubjectName: "=HYPERLINK(\"http://evil.example\")", OccurredAt: auditAt},
	}
}

func auditHandler(platform platformManager, permissions ...platformdomain.Permission) http.Handler {
	auth, tenancy := staffFakes("auditor")
	return NewHandler(Options{PlatformAccess: roleAccess{"auditor": permissions}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: platform, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, Standalone: true, Development: true})
}

func TestPlatformAuditPageWritesTheJournalInSentences(t *testing.T) {
	platform := &auditPlatform{events: auditJournal()}
	handler := auditHandler(platform, platformdomain.PermissionAuditRead, platformdomain.PermissionTenantsRead, platformdomain.PermissionTeamRead)
	expectPage(t, handler, "http://app.localhost:8080/platform/audit", http.StatusOK,
		`href="/platform/audit"`, `aria-current="page"`,
		"2 Dec 2026, 09:30 UTC", "ops@example.com",
		"Contacts opened", `href="/platform/tenants/`+httpTenantID+`"`, ">Acme</a>",
		"Domain acme.example.test added",
		"Permission granted to the role: Read the platform audit", "Support",
		"Role deleted", "A deleted role",
		"new@example.com was granted a role in the console",
		"new@example.com was declared in configuration", "Console configuration",
		"A former member",
		`value="`+auditActorID+`"`, `<optgroup label="Roles">`, `value="tenant.contacts_read"`,
		`href="/platform/audit.csv"`, `hx-boost="false"`, `hx-history="false"`)
	// The export is a plain navigation: a refusal lands on the page, not in a file.
	if body := get(t, handler, "http://app.localhost:8080/platform/audit", true).Body.String(); regexp.MustCompile(`<a[^>]*\sdownload[\s=>]`).MatchString(body) {
		t.Fatal("the export link asks the browser to save whatever answers")
	}
	ctx := englishContext(t)
	if got := auditSentence(ctx, platformdomain.AuditEvent{Action: "tenant.owner_corrected", SubjectType: platformdomain.SubjectTenant, SubjectID: httpTenantID}, false); got != "Owner address corrected" {
		t.Fatalf("an older action reads %q", got)
	}
}

func TestPlatformAuditWithholdsWhatTheViewerMayNotOpen(t *testing.T) {
	platform := &auditPlatform{events: auditJournal()}
	body := get(t, auditHandler(platform, platformdomain.PermissionAuditRead), "http://app.localhost:8080/platform/audit", false).Body.String()
	if strings.Contains(body, `href="/platform/tenants/`+httpTenantID+`"`) || !strings.Contains(body, "Acme") {
		t.Fatal("a viewer without tenants.read is offered the tenant page")
	}
	if strings.Contains(body, "new@example.com") || !strings.Contains(body, "a team member was granted a role in the console") {
		t.Fatal("a viewer without team.read reads a member's address")
	}
	if strings.Contains(body, `href="/platform/team"`) || strings.Contains(body, `href="/platform/tenants"`) {
		t.Fatal("the chrome offers a page the viewer may not open")
	}
}

func TestPlatformAuditFiltersAndPagesFromTheURL(t *testing.T) {
	platform := &auditPlatform{events: auditJournal()[:1], more: true}
	handler := auditHandler(platform, platformdomain.PermissionAuditRead)
	query := "actor=" + auditActorID + "&action=tenant.contacts_read&from=2026-12-01&to=2026-12-03"
	for _, fragment := range []bool{false, true} {
		response := get(t, handler, "http://app.localhost:8080/platform/audit?"+query+"&page=2", fragment)
		if response.Code != http.StatusOK {
			t.Fatalf("fragment=%v: status %d", fragment, response.Code)
		}
		assertDocumentShape(t, response, fragment)
		want := platformdomain.AuditFilter{ActorPrincipalID: auditActorID, Action: "tenant.contacts_read", From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)}
		if platform.filter != want || platform.page != 2 {
			t.Fatalf("read %+v page %d, want %+v page 2", platform.filter, platform.page, want)
		}
		body := html.UnescapeString(response.Body.String())
		filters := "action=tenant.contacts_read&actor=" + auditActorID + "&from=2026-12-01"
		for _, link := range []string{
			`href="/platform/audit?` + filters + `&to=2026-12-03"`,
			`href="/platform/audit?` + filters + `&page=3&to=2026-12-03"`,
			`href="/platform/audit.csv?` + filters + `&to=2026-12-03"`,
			`value="` + auditActorID + `" selected`,
			`value="tenant.contacts_read" selected`,
			`value="2026-12-01"`, `value="2026-12-03"`, "Page 2", `href="/platform/audit"`,
		} {
			if !strings.Contains(body, link) {
				t.Errorf("fragment=%v: no %s", fragment, link)
			}
		}
	}
	// The first page links no previous page, the last no next one.
	platform.more = false
	body := get(t, handler, "http://app.localhost:8080/platform/audit", false).Body.String()
	if strings.Contains(body, "Previous") || strings.Contains(body, "Next") || strings.Contains(body, "Clear filters") {
		t.Fatal("a single unfiltered page offers paging or clearing")
	}
}

func TestPlatformAuditRefusesFiltersItCannotRead(t *testing.T) {
	for name, query := range map[string]string{
		"unknown action": "action=tenant.dropped",
		"malformed day":  "from=2026-13-01",
		"time of day":    "to=2026-12-01T10:00",
		"bad encoding":   "actor=%ZZ&action=tenant.created",
		"year zero":      "to=0000-12-31",
		"zero time":      "from=0001-01-01",
	} {
		t.Run(name, func(t *testing.T) {
			platform := &auditPlatform{}
			handler := auditHandler(platform, platformdomain.PermissionAuditRead)
			for _, fragment := range []bool{false, true} {
				response := get(t, handler, "http://app.localhost:8080/platform/audit?"+query, fragment)
				if response.Code != http.StatusBadRequest || !strings.Contains(html.UnescapeString(response.Body.String()), "These filters cannot be read.") {
					t.Fatalf("fragment=%v: status %d", fragment, response.Code)
				}
				if strings.Contains(response.Body.String(), "/platform/audit.csv") {
					t.Fatalf("fragment=%v: the refusal offers an export without the filters", fragment)
				}
				if body := response.Body.String(); strings.Contains(body, "Nothing recorded yet") || strings.Contains(body, "No record matches") {
					t.Fatalf("fragment=%v: the refusal shows the result of a query that never ran", fragment)
				}
				assertDocumentShape(t, response, fragment)
			}
			if response := get(t, handler, "http://app.localhost:8080/platform/audit.csv?"+query, false); response.Code != http.StatusBadRequest {
				t.Fatalf("export: status %d", response.Code)
			}
			if platform.reads != 0 || platform.exports != 0 {
				t.Fatal("an unreadable filter reached the journal")
			}
		})
	}
	// An actor the select cannot show is refused rather than read as anyone,
	// by the page and the export alike.
	platform := &auditPlatform{}
	handler := auditHandler(platform, platformdomain.PermissionAuditRead)
	for _, path := range []string{"/platform/audit", "/platform/audit.csv"} {
		if response := get(t, handler, "http://app.localhost:8080"+path+"?actor="+httpMemberID, false); response.Code != http.StatusBadRequest {
			t.Fatalf("%s with an actor who never acted: status %d", path, response.Code)
		}
	}
	if platform.reads != 0 || platform.exports != 0 {
		t.Fatalf("an actor who never acted reached the journal: %d reads, %d exports", platform.reads, platform.exports)
	}
	if response := get(t, handler, "http://app.localhost:8080/platform/audit.csv?actor="+auditActorID, false); response.Code != http.StatusOK || platform.filter.ActorPrincipalID != auditActorID {
		t.Fatalf("export for an offered actor: status %d, filter %+v", response.Code, platform.filter)
	}
	// The service decides the actor and the order of the days.
	platform = &auditPlatform{err: &platformdomain.ValidationError{Field: "period", Message: "must end after it starts"}}
	response := get(t, auditHandler(platform, platformdomain.PermissionAuditRead), "http://app.localhost:8080/platform/audit?from=2026-12-03&to=2026-12-01", false)
	if response.Code != http.StatusBadRequest || !strings.Contains(html.UnescapeString(response.Body.String()), "These filters cannot be read.") {
		t.Fatalf("inverted period: status %d", response.Code)
	}
}

func TestPlatformAuditEmptyStates(t *testing.T) {
	handler := auditHandler(&auditPlatform{}, platformdomain.PermissionAuditRead)
	expectPage(t, handler, "http://app.localhost:8080/platform/audit", http.StatusOK, "Nothing recorded yet")
	expectPage(t, handler, "http://app.localhost:8080/platform/audit?action=tenant.created", http.StatusOK, "No record matches", "Clear filters")
}

func TestPlatformAuditExportCarriesWhatThePageShows(t *testing.T) {
	platform := &auditPlatform{events: auditJournal()}
	handler := auditHandler(platform, platformdomain.PermissionAuditRead, platformdomain.PermissionTenantsRead)
	query := "?action=tenant.contacts_read&from=2026-12-01"
	response := get(t, handler, "http://app.localhost:8080/platform/audit.csv"+query, false)
	if response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	if got := response.Header().Get("Content-Type"); got != "text/csv; charset=utf-8" {
		t.Fatalf("content type %q", got)
	}
	if got := response.Header().Get("Content-Disposition"); got != `attachment; filename="platform-audit.csv"` {
		t.Fatalf("content disposition %q", got)
	}
	if want := (platformdomain.AuditFilter{Action: "tenant.contacts_read", From: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}); platform.filter != want {
		t.Fatalf("exported %+v, want %+v", platform.filter, want)
	}
	raw := response.Body.String()
	records, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(records[0], []string{"Date", "Actor", "Event", "Subject"}) || len(records) != len(auditJournal())+1 {
		t.Fatalf("header %v, %d records", records[0], len(records))
	}
	// Each row has the page's cells for the same record, the time in RFC 3339.
	at := "2026-12-02T09:30:00Z"
	want := [][]string{
		{at, "ops@example.com", "Contacts opened", "Acme"},
		{at, "ops@example.com", "Domain acme.example.test added", "Acme"},
		{at, "ops@example.com", "Permission granted to the role: Read the platform audit", "Support"},
		{at, "ops@example.com", "Role deleted", "A deleted role"},
		{at, "ops@example.com", "a team member was granted a role in the console", ""},
		{at, "Console configuration", "a team member was declared in configuration", ""},
		{at, "A former member", "Tenant name changed", `'=HYPERLINK("http://evil.example")`},
	}
	for i, row := range want {
		if !slices.Equal(records[i+1], row) {
			t.Errorf("row %d = %q, want %q", i, records[i+1], row)
		}
	}
	page := html.UnescapeString(get(t, handler, "http://app.localhost:8080/platform/audit"+query, false).Body.String())
	for _, row := range want {
		for _, cell := range row[1:] {
			if cell = strings.TrimPrefix(cell, "'"); !strings.Contains(page, cell) {
				t.Errorf("the page does not show %q", cell)
			}
		}
	}
	for _, internal := range []string{httpTenantID, httpMemberID, httpCustomRole, auditActorID, "tenant.contacts_read"} {
		if strings.Contains(raw, internal) {
			t.Fatalf("the export carries %s", internal)
		}
	}
}

func TestPlatformAuditExportIsRefusedPastTheLimit(t *testing.T) {
	platform := &auditPlatform{err: platformdomain.ErrExportTooLarge}
	handler := auditHandler(platform, platformdomain.PermissionAuditRead)
	response := get(t, handler, "http://app.localhost:8080/platform/audit.csv?action=tenant.created", false)
	location := response.Header().Get("Location")
	if response.Code != http.StatusSeeOther || location != "/platform/audit?action=tenant.created&notice=export-too-large" {
		t.Fatalf("status %d location %q", response.Code, location)
	}
	platform.err = nil
	expectPage(t, handler, "http://app.localhost:8080"+location, http.StatusOK, "An export holds at most 10,000 records.")
}

func TestCSVCellDefusesFormulas(t *testing.T) {
	for value, want := range map[string]string{
		"=1+1": "'=1+1", "+1": "'+1", "-1": "'-1", "@SUM(A1)": "'@SUM(A1)", "\tx": "'\tx", "\rx": "'\rx",
		"ops@example.com": "ops@example.com", "": "", "Acme": "Acme",
	} {
		if got := csvCell(value); got != want {
			t.Errorf("csvCell(%q) = %q, want %q", value, got, want)
		}
	}
}

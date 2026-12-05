package httpadapter

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/internal/i18n"
)

// recordPlatform records the submitted record and answers with the set error.
type recordPlatform struct {
	fakePlatform
	status    platformdomain.Status
	record    platformdomain.Record
	updateErr error
}

func (p *recordPlatform) Tenant(ctx context.Context, actor platformdomain.Actor, tenantID string) (platformdomain.Tenant, error) {
	tenant, err := p.fakePlatform.Tenant(ctx, actor, tenantID)
	if p.status != "" {
		tenant.Status = p.status
	}
	return tenant, err
}

func (p *recordPlatform) UpdateRecord(_ context.Context, _ platformdomain.Actor, _ string, record platformdomain.Record) error {
	p.record = record
	return p.updateErr
}

func platformFakes() (*fakeAuth, *fakeTenancy) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRoles: []string{"admin:platform"}}
	return auth, tenancy
}

func TestPlatformTenantPagesShowTheRecord(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &recordPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	expectPage(t, handler, base, http.StatusOK, "BW-2026-00001", "Demo SAS", "CRM-42", ">FR<", `href="/platform/tenants/`+httpTenantID+`/edit"`)
	expectPage(t, handler, "http://app.localhost:8080/platform/tenants", http.StatusOK, "BW-2026-00001")
	expectPage(t, handler, base+"/edit", http.StatusOK, `action="/platform/tenants/`+httpTenantID+`/record"`, `value="Demo"`, `value="Demo SAS"`, `value="FR"`, `value="CRM-42"`, "BW-2026-00001")
	if body := get(t, handler, base+"/edit", false).Body.String(); strings.Contains(body, `name="reference"`) || strings.Contains(body, "@") {
		t.Fatal("the form submits the reference or shows an address")
	}
	// A suspended tenant keeps an editable record, a deleted one does not.
	platform.status = platformdomain.StatusSuspended
	if rec := get(t, handler, base+"/edit", false); rec.Code != http.StatusOK {
		t.Fatalf("suspended tenant edit status=%d", rec.Code)
	}
	platform.status = platformdomain.StatusDeleted
	rec := get(t, handler, base+"/edit", false)
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "already taken") {
		t.Fatalf("deleted tenant edit status=%d", rec.Code)
	}
	if body := get(t, handler, base, false).Body.String(); strings.Contains(body, "/edit") {
		t.Fatal("edit offered on a deleted tenant")
	}
}

func TestPlatformSearchFindsATenantByReference(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &recordPlatform{})
	if body := get(t, handler, "http://app.localhost:8080/platform/search?q=bw-2026", true).Body.String(); !strings.Contains(body, `data-href="/platform/tenants/`+httpTenantID+`"`) {
		t.Fatalf("search=%s", body)
	}
	expectPage(t, handler, "http://app.localhost:8080/platform/tenants?q=bw-2026", http.StatusOK, `href="/platform/tenants/`+httpTenantID+`"`)
	if body := get(t, handler, "http://app.localhost:8080/platform/tenants?q=bw-1999", false).Body.String(); strings.Contains(body, `href="/platform/tenants/`+httpTenantID+`"`) {
		t.Fatal("an unrelated reference matched")
	}
}

func TestPlatformUpdateRecord(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &recordPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	url := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/record"
	form := "name=Renamed&legal_name=Acme+SAS&country=fr&registration_number=123&external_reference=CRM-1"
	rec := request(t, handler, http.MethodPost, url, strings.NewReader(form), session())
	if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "?notice=record-updated") {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if want := (platformdomain.Record{Name: "Renamed", LegalName: "Acme SAS", Country: "fr", RegistrationNumber: "123", ExternalReference: "CRM-1"}); platform.record != want {
		t.Fatalf("record=%+v", platform.record)
	}
	expectPage(t, handler, "http://app.localhost:8080"+rec.Header().Get("Location"), http.StatusOK, "The record is saved.")

	// A refused field says why, and keeps everything that was typed.
	for field, message := range map[string]string{
		"name":                "Enter a name of 1 to 200 characters.",
		"legal_name":          "Enter a legal name of at most 200 characters.",
		"country":             "Enter a two-letter country code",
		"registration_number": "Enter a registration number of at most 64 characters.",
		"external_reference":  "Enter an external reference of at most 64 characters.",
	} {
		platform.updateErr = &platformdomain.ValidationError{Field: field, Message: "invalid"}
		rec = request(t, handler, http.MethodPost, url, strings.NewReader(form), session())
		body := rec.Body.String()
		if rec.Code != http.StatusBadRequest || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, message) {
			t.Fatalf("field=%s status=%d", field, rec.Code)
		}
		if !strings.Contains(body, `value="Renamed"`) || !strings.Contains(body, `value="CRM-1"`) || !strings.Contains(body, "BW-2026-00001") {
			t.Fatalf("field=%s lost what was typed", field)
		}
	}
	// A deleted tenant is refused, and the page does not pretend a value is taken.
	platform.updateErr = platformdomain.ErrRefused
	rec = request(t, handler, http.MethodPost, url, strings.NewReader(form), session())
	if body := rec.Body.String(); rec.Code != http.StatusConflict || !strings.Contains(body, "does not allow that") || strings.Contains(body, "already taken") {
		t.Fatalf("refused status=%d", rec.Code)
	}
	platform.updateErr = platformdomain.ErrNotFound
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader(form), session()); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tenant status=%d", rec.Code)
	}
}

func TestThePreviousCorrectionRoutesAreGone(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &recordPlatform{})
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	for _, path := range []string{"/name", "/owner"} {
		if rec := request(t, handler, http.MethodPost, base+path, strings.NewReader("name=x&owner_email=o%40example.com"), session()); rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status=%d", path, rec.Code)
		}
	}
}

func TestRecordRefusesWithoutThePlatformRole(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301"}
	platform := &recordPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	if rec := get(t, handler, base+"/edit", false); rec.Code != http.StatusForbidden {
		t.Fatalf("edit status=%d", rec.Code)
	}
	if rec := request(t, handler, http.MethodPost, base+"/record", strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusForbidden {
		t.Fatalf("update status=%d", rec.Code)
	}
	if platform.record.Name != "" {
		t.Fatal("a refused update reached the platform")
	}
}

func TestRecordFollowsTenantOwnership(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &recordPlatform{}
	handler := NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: auth, Tenancy: tenancy, Platform: platform, Standalone: true, BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour,
		Ownership: map[string]string{"tenant": "control_plane", "tenant_domain": "local", "organization": "local", "member": "control_plane", "organization_membership": "local"}})
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	if rec := request(t, handler, http.MethodPost, base+"/record", strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusForbidden || platform.record.Name != "" {
		t.Fatalf("update status=%d record=%+v", rec.Code, platform.record)
	}
	// With nothing to change, the edit page sends the administrator back.
	if rec := get(t, handler, base+"/edit", false); rec.Code != http.StatusSeeOther {
		t.Fatalf("edit status=%d", rec.Code)
	}
	body := get(t, handler, base, false).Body.String()
	if strings.Contains(body, "/edit") {
		t.Fatal("edit offered on a control-plane tenant")
	}
	if !strings.Contains(body, "BW-2026-00001") {
		t.Fatal("the record is not readable on a control-plane tenant")
	}
}

func englishContext(t *testing.T) context.Context {
	t.Helper()
	bundle, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	return bundle.WithLanguage(context.Background(), i18n.Source)
}

func TestReadinessAndSignalsFollowTheOwnerState(t *testing.T) {
	ctx := englishContext(t)
	ready := []appsyncdomain.TenantAppStatus{{Ready: true}}
	for _, test := range []struct {
		name   string
		tenant platformdomain.Tenant
		want   string
		signal string
	}{
		{"owner signed in, email row retired", platformdomain.Tenant{OwnerState: platformdomain.OwnerActive, OwnerEmailStatus: "not_queued"}, "ready", ""},
		{"owner signed in, email failed", platformdomain.Tenant{OwnerState: platformdomain.OwnerActive, OwnerEmailStatus: "failed"}, "ready", ""},
		{"email on its way", platformdomain.Tenant{OwnerState: platformdomain.OwnerNeverSignedIn, OwnerEmailStatus: "pending"}, "ready", ""},
		{"email failed", platformdomain.Tenant{Name: "Demo", OwnerState: platformdomain.OwnerNeverSignedIn, OwnerEmailStatus: "failed"}, "attention", "access email failed"},
		{"email row retired, owner never came", platformdomain.Tenant{Name: "Demo", OwnerState: platformdomain.OwnerNeverSignedIn, OwnerEmailStatus: "not_queued"}, "attention", "no owner has signed in"},
		{"no owner left", platformdomain.Tenant{Name: "Demo", OwnerState: platformdomain.OwnerMissing, OwnerEmailStatus: "sent"}, "attention", "no active owner"},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := tenantRow{Tenant: test.tenant, Apps: ready}
			if got := row.Readiness(); got != test.want {
				t.Fatalf("readiness=%s want=%s", got, test.want)
			}
			signals := tenantSignals(ctx, row, true, adminCan)
			if test.signal == "" {
				if len(signals) != 0 {
					t.Fatalf("signals=%+v", signals)
				}
				return
			}
			if len(signals) != 1 || !strings.Contains(signals[0].Title, test.signal) {
				t.Fatalf("signals=%+v want %q", signals, test.signal)
			}
		})
	}
}

func TestLifecycleInvitedStepSurvivesTheEmailRetention(t *testing.T) {
	ctx := englishContext(t)
	step := lifecycle(ctx, tenantRow{Tenant: platformdomain.Tenant{OwnerState: platformdomain.OwnerActive, OwnerEmailStatus: "not_queued"}})[3]
	if !step.Done || !strings.Contains(step.Detail, "signed in") {
		t.Fatalf("step=%+v", step)
	}
	step = lifecycle(ctx, tenantRow{Tenant: platformdomain.Tenant{OwnerState: platformdomain.OwnerNeverSignedIn, OwnerEmailStatus: "not_queued"}})[3]
	if step.Done {
		t.Fatalf("step=%+v", step)
	}
}

func TestTenantSettingsForAnOwner(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "owner"
	handler := newTestHandler(auth, tenancy, true)
	url := "http://demo.localhost/admin/settings"
	expectPage(t, handler, url, http.StatusOK, `action="/admin/settings"`, `value="Demo"`, `value="Demo SAS"`, `value="FR"`, ">demo<", "BW-2026-00001", "demo.localhost")
	body := get(t, handler, url, false).Body.String()
	if !strings.Contains(body, `href="/admin/settings"`) {
		t.Fatal("settings missing from the navigation")
	}
	if strings.Contains(body, "external_reference") || strings.Contains(body, `name="reference"`) || strings.Contains(body, `name="slug"`) {
		t.Fatal("the owner's form offers a field it must not change")
	}
	rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed&legal_name=Acme+SAS&country=fr&registration_number=123&external_reference=forged"), session())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/settings?notice=saved" || tenancy.gotActor.TenantID != httpTenantID || tenancy.gotActor.UserID != httpUserID {
		t.Fatalf("status=%d location=%q actor=%+v", rec.Code, rec.Header().Get("Location"), tenancy.gotActor)
	}
	if want := (tenantdomain.Record{Name: "Renamed", LegalName: "Acme SAS", Country: "fr", RegistrationNumber: "123"}); tenancy.record != want {
		t.Fatalf("record=%+v", tenancy.record)
	}
	expectPage(t, handler, url+"?notice=saved", http.StatusOK, "The details are saved.")

	tenancy.recordErr = &tenantdomain.ValidationError{Field: "country", Message: "invalid"}
	rec = request(t, handler, http.MethodPost, url, strings.NewReader("name=bad&country=FRA"), session())
	if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `value="bad"`) || !strings.Contains(body, "Enter a two-letter country code") {
		t.Fatalf("invalid country status=%d", rec.Code)
	}
	tenancy.recordErr = tenantdomain.ErrDeleted
	rec = request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session())
	if body := rec.Body.String(); rec.Code != http.StatusConflict || !strings.Contains(body, "does not allow that") || strings.Contains(body, "already taken") {
		t.Fatalf("deleted tenant status=%d", rec.Code)
	}
}

func TestTenantSettingsRefuseAMember(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	url := "http://demo.localhost/admin/settings"
	if rec := get(t, handler, url, false); rec.Code != http.StatusForbidden {
		t.Fatalf("GET status=%d", rec.Code)
	}
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusForbidden || tenancy.record.Name != "" {
		t.Fatalf("POST status=%d record=%+v", rec.Code, tenancy.record)
	}
	if body := get(t, handler, "http://demo.localhost/account", false).Body.String(); strings.Contains(body, `href="/admin/settings"`) {
		t.Fatal("settings linked for a member")
	}
}

func TestTenantSettingsAreReadOnlyWhenTheControlPlaneOwnsTheTenant(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "owner"
	handler := newTestHandlerWithConsole(auth, tenancy, true, false)
	url := "http://demo.localhost/admin/settings"
	expectPage(t, handler, url, http.StatusOK, "read-only", ">Demo<", ">Demo SAS<", ">FR<", ">demo<", "BW-2026-00001")
	if body := get(t, handler, url, false).Body.String(); strings.Contains(body, `action="/admin/settings"`) {
		t.Fatal("the form is offered while the control plane owns the tenant")
	}
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusForbidden || tenancy.record.Name != "" {
		t.Fatalf("POST status=%d record=%+v", rec.Code, tenancy.record)
	}
}

func TestActivityNamesThePlatformWithoutTheAdministrator(t *testing.T) {
	names := eventNames{people: map[string]string{httpUserID: "new@example.com"}}
	ctx := englishContext(t)
	sentence := names.sentence(ctx, tenantdomain.Event{ActorURI: platformActorURI, Action: tenantdomain.EventAccountCreated, SubjectType: tenantdomain.SubjectAccount, SubjectID: httpUserID})
	if !strings.HasPrefix(sentence, "The platform operator") || !strings.Contains(sentence, "new@example.com") {
		t.Fatalf("sentence=%q", sentence)
	}
	for _, action := range []tenantdomain.EventAction{tenantdomain.EventTenantUpdated, tenantdomain.EventTenantRecordUpdated} {
		sentence = names.sentence(ctx, tenantdomain.Event{ActorUserID: httpUserID, Action: action, SubjectType: tenantdomain.SubjectTenant, SubjectID: httpTenantID})
		if sentence != "new@example.com updated the workspace details" {
			t.Fatalf("action=%s sentence=%q", action, sentence)
		}
	}
}

func TestPlatformEventSentenceNamesARecordChange(t *testing.T) {
	if got := platformEventSentence(englishContext(t), platformdomain.Event{Action: "tenant.record_updated", SubjectID: httpTenantID}); got != "Tenant record changed" {
		t.Fatalf("sentence=%q", got)
	}
}

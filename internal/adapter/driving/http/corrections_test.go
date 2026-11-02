package httpadapter

import (
	"bytes"
	"context"
	"errors"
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

// correctingPlatform records the corrections and answers with the set errors.
type correctingPlatform struct {
	fakePlatform
	status            platformdomain.Status
	signedIn          bool
	name, email       string
	renameErr, ownErr error
}

func (p *correctingPlatform) Tenant(ctx context.Context, actor platformdomain.Actor, tenantID string) (platformdomain.Tenant, error) {
	tenant, err := p.fakePlatform.Tenant(ctx, actor, tenantID)
	if p.status != "" {
		tenant.Status = p.status
	}
	return tenant, err
}

func (p *correctingPlatform) InitialEmail(context.Context, platformdomain.Actor, string) (platformdomain.InitialEmail, error) {
	return platformdomain.InitialEmail{UserID: httpUserID, Status: "sent", AccountActive: true, SignedIn: p.signedIn, Owner: true}, nil
}

func (p *correctingPlatform) RenameTenant(_ context.Context, _ platformdomain.Actor, _, name string) error {
	p.name = name
	return p.renameErr
}

func (p *correctingPlatform) CorrectInitialOwner(_ context.Context, _ platformdomain.Actor, _, email string) error {
	p.email = email
	return p.ownErr
}

func platformFakes() (*fakeAuth, *fakeTenancy) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRole: "admin:platform"}
	return auth, tenancy
}

func TestPlatformEditPageNeverShowsTheCurrentAddress(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &correctingPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	expectPage(t, handler, base+"/edit", http.StatusOK, `action="/platform/tenants/`+httpTenantID+`/name"`, `value="Demo"`, `action="/platform/tenants/`+httpTenantID+`/owner"`, `name="owner_email"`)
	expectPage(t, handler, base, http.StatusOK, `href="/platform/tenants/`+httpTenantID+`/edit"`, `/edit#owner`, "Never signed in")
	if body := get(t, handler, base+"/edit", false).Body.String(); strings.Contains(body, "@") {
		t.Fatal("the edit page shows an address")
	}
	// Once an owner signed in, only the name stays correctable.
	platform.signedIn = true
	body := get(t, handler, base+"/edit", false).Body.String()
	if strings.Contains(body, `/owner"`) || !strings.Contains(body, `/name"`) {
		t.Fatal("owner correction offered after sign-in")
	}
	if body := get(t, handler, base, false).Body.String(); strings.Contains(body, "/edit#owner") {
		t.Fatal("owner correction linked after sign-in")
	}
	// A suspended tenant can be renamed, not given a new owner.
	platform.signedIn, platform.status = false, platformdomain.StatusSuspended
	if body := get(t, handler, base+"/edit", false).Body.String(); strings.Contains(body, `/owner"`) {
		t.Fatal("owner correction offered on a suspended tenant")
	}
	platform.status = platformdomain.StatusDeleted
	if rec := get(t, handler, base+"/edit", false); rec.Code != http.StatusConflict {
		t.Fatalf("deleted tenant edit status=%d", rec.Code)
	}
	if body := get(t, handler, base, false).Body.String(); strings.Contains(body, "/edit") {
		t.Fatal("edit offered on a deleted tenant")
	}
}

func TestPlatformRenameTenant(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &correctingPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	url := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/name"
	rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session())
	if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "?notice=renamed") || platform.name != "Renamed" {
		t.Fatalf("status=%d location=%q name=%q", rec.Code, rec.Header().Get("Location"), platform.name)
	}
	expectPage(t, handler, "http://app.localhost:8080"+rec.Header().Get("Location"), http.StatusOK, "The name is saved.")

	platform.renameErr = &platformdomain.ValidationError{Field: "name", Message: "invalid"}
	rec = request(t, handler, http.MethodPost, url, strings.NewReader("name=too+long"), session())
	if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, "Enter a name of 1 to 200 characters.") || !strings.Contains(body, `value="too long"`) {
		t.Fatalf("invalid name status=%d", rec.Code)
	}
	platform.renameErr = platformdomain.ErrConflict
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusConflict {
		t.Fatalf("deleted tenant rename status=%d", rec.Code)
	}
}

func TestPlatformCorrectOwner(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &correctingPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	url := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/owner"
	rec := request(t, handler, http.MethodPost, url, strings.NewReader("owner_email=right%40example.com"), session())
	if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "?notice=owner-corrected") || platform.email != "right@example.com" {
		t.Fatalf("status=%d location=%q email=%q", rec.Code, rec.Header().Get("Location"), platform.email)
	}
	expectPage(t, handler, "http://app.localhost:8080"+rec.Header().Get("Location"), http.StatusOK, "The address is saved")

	platform.ownErr = &platformdomain.ValidationError{Field: "owner_email", Message: "invalid"}
	rec = request(t, handler, http.MethodPost, url, strings.NewReader("owner_email=nope"), session())
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "complete email address") {
		t.Fatalf("invalid address status=%d", rec.Code)
	}
	// The refusal says one thing whatever the cause, and keeps what was typed.
	platform.ownErr = platformdomain.ErrConflict
	rec = request(t, handler, http.MethodPost, url, strings.NewReader("owner_email=taken%40example.com"), session())
	if body := rec.Body.String(); rec.Code != http.StatusConflict || !strings.Contains(body, "The address was not changed.") || !strings.Contains(body, `value="taken@example.com"`) {
		t.Fatalf("refused address status=%d", rec.Code)
	}
	// Refused because the owner just signed in: the form is gone, the refusal is
	// still said.
	platform.signedIn = true
	rec = request(t, handler, http.MethodPost, url, strings.NewReader("owner_email=taken%40example.com"), session())
	if body := rec.Body.String(); rec.Code != http.StatusConflict || !strings.Contains(body, "The address was not changed.") || strings.Contains(body, `name="owner_email"`) {
		t.Fatalf("after sign-in status=%d", rec.Code)
	}
}

func TestCorrectOwnerLogsNoAddress(t *testing.T) {
	var logs bytes.Buffer
	auth, tenancy := platformFakes()
	platform := &correctingPlatform{}
	handler := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(&logs, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: platform, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, Development: true})
	url := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/owner"
	for _, test := range []struct {
		err  error
		code int
	}{{nil, http.StatusSeeOther}, {platformdomain.ErrConflict, http.StatusConflict}, {errors.New("store failed"), http.StatusInternalServerError}} {
		platform.ownErr = test.err
		if rec := request(t, handler, http.MethodPost, url, strings.NewReader("owner_email=private%40example.com"), session()); rec.Code != test.code {
			t.Fatalf("err=%v status=%d", test.err, rec.Code)
		}
	}
	if !strings.Contains(logs.String(), "correct first owner") {
		t.Fatal("the failure was not logged")
	}
	if strings.Contains(logs.String(), "private") {
		t.Fatalf("an address reached the logs: %s", logs.String())
	}
}

func TestCorrectionsRefuseWithoutThePlatformRole(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301"}
	platform := &correctingPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	if rec := get(t, handler, base+"/edit", false); rec.Code != http.StatusForbidden {
		t.Fatalf("edit status=%d", rec.Code)
	}
	if rec := request(t, handler, http.MethodPost, base+"/name", strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusForbidden {
		t.Fatalf("rename status=%d", rec.Code)
	}
	if rec := request(t, handler, http.MethodPost, base+"/owner", strings.NewReader("owner_email=o%40example.com"), session()); rec.Code != http.StatusForbidden {
		t.Fatalf("correct status=%d", rec.Code)
	}
	if platform.name != "" || platform.email != "" {
		t.Fatal("a refused correction reached the platform")
	}
}

// Each correction follows the owner of what it changes.
func TestCorrectionsFollowResourceOwnership(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &correctingPlatform{}
	handler := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: auth, Tenancy: tenancy, Platform: platform, Standalone: true, BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour,
		Ownership: map[string]string{"tenant": "control_plane", "tenant_domain": "local", "organization": "local", "member": "control_plane", "organization_membership": "local"}})
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	if rec := request(t, handler, http.MethodPost, base+"/name", strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusForbidden {
		t.Fatalf("rename status=%d", rec.Code)
	}
	if rec := request(t, handler, http.MethodPost, base+"/owner", strings.NewReader("owner_email=o%40example.com"), session()); rec.Code != http.StatusForbidden {
		t.Fatalf("correct status=%d", rec.Code)
	}
	if platform.name != "" || platform.email != "" {
		t.Fatal("a control-plane resource was corrected locally")
	}
	// With nothing to correct, the edit page sends the administrator back.
	if rec := get(t, handler, base+"/edit", false); rec.Code != http.StatusSeeOther {
		t.Fatalf("edit status=%d", rec.Code)
	}
	if body := get(t, handler, base, false).Body.String(); strings.Contains(body, "/edit") {
		t.Fatal("edit offered on a control-plane tenant")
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
		{"owner signed in, email row retired", platformdomain.Tenant{OwnerState: platformdomain.OwnerActive, InitialEmailStatus: "not_queued"}, "ready", ""},
		{"owner signed in, email failed", platformdomain.Tenant{OwnerState: platformdomain.OwnerActive, InitialEmailStatus: "failed"}, "ready", ""},
		{"email on its way", platformdomain.Tenant{OwnerState: platformdomain.OwnerNeverSignedIn, InitialEmailStatus: "pending"}, "ready", ""},
		{"email failed", platformdomain.Tenant{Name: "Demo", OwnerState: platformdomain.OwnerNeverSignedIn, InitialEmailStatus: "failed"}, "attention", "access email failed"},
		{"email row retired, owner never came", platformdomain.Tenant{Name: "Demo", OwnerState: platformdomain.OwnerNeverSignedIn, InitialEmailStatus: "not_queued"}, "attention", "never signed in"},
		{"no owner left", platformdomain.Tenant{Name: "Demo", OwnerState: platformdomain.OwnerMissing, InitialEmailStatus: "sent"}, "attention", "no active owner"},
	} {
		t.Run(test.name, func(t *testing.T) {
			row := tenantRow{Tenant: test.tenant, Apps: ready}
			if got := row.Readiness(); got != test.want {
				t.Fatalf("readiness=%s want=%s", got, test.want)
			}
			signals := tenantSignals(ctx, row)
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
	step := lifecycle(ctx, tenantRow{Tenant: platformdomain.Tenant{OwnerState: platformdomain.OwnerActive, InitialEmailStatus: "not_queued"}})[3]
	if !step.Done || !strings.Contains(step.Detail, "signed in") {
		t.Fatalf("step=%+v", step)
	}
	step = lifecycle(ctx, tenantRow{Tenant: platformdomain.Tenant{OwnerState: platformdomain.OwnerNeverSignedIn, InitialEmailStatus: "not_queued"}})[3]
	if step.Done {
		t.Fatalf("step=%+v", step)
	}
}

func TestTenantSettingsForAnOwner(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "owner"
	handler := newTestHandler(auth, tenancy, true)
	url := "http://demo.localhost/admin/settings"
	expectPage(t, handler, url, http.StatusOK, `action="/admin/settings"`, `value="Demo"`, ">demo<")
	if body := get(t, handler, url, false).Body.String(); !strings.Contains(body, `href="/admin/settings"`) {
		t.Fatal("settings missing from the navigation")
	}
	rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session())
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/settings?notice=renamed" || tenancy.renamed != "Renamed" || tenancy.gotActor.TenantID != httpTenantID || tenancy.gotActor.UserID != httpUserID {
		t.Fatalf("status=%d location=%q renamed=%q actor=%+v", rec.Code, rec.Header().Get("Location"), tenancy.renamed, tenancy.gotActor)
	}
	expectPage(t, handler, url+"?notice=renamed", http.StatusOK, "The name is saved.")

	tenancy.renameErr = &tenantdomain.ValidationError{Field: "name", Message: "invalid"}
	rec = request(t, handler, http.MethodPost, url, strings.NewReader("name=bad"), session())
	if body := rec.Body.String(); rec.Code != http.StatusBadRequest || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, `value="bad"`) {
		t.Fatalf("invalid name status=%d", rec.Code)
	}
	tenancy.renameErr = tenantdomain.ErrDeleted
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusConflict {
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
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusForbidden || tenancy.renamed != "" {
		t.Fatalf("POST status=%d renamed=%q", rec.Code, tenancy.renamed)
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
	expectPage(t, handler, url, http.StatusOK, "read-only", ">Demo<", ">demo<")
	if body := get(t, handler, url, false).Body.String(); strings.Contains(body, `action="/admin/settings"`) {
		t.Fatal("rename offered while the control plane owns the tenant")
	}
	if rec := request(t, handler, http.MethodPost, url, strings.NewReader("name=Renamed"), session()); rec.Code != http.StatusForbidden || tenancy.renamed != "" {
		t.Fatalf("POST status=%d renamed=%q", rec.Code, tenancy.renamed)
	}
}

func TestActivityNamesThePlatformWithoutTheAdministrator(t *testing.T) {
	names := eventNames{people: map[string]string{httpUserID: "new@example.com"}}
	ctx := englishContext(t)
	sentence := names.sentence(ctx, tenantdomain.Event{ActorURI: platformActorURI, Action: tenantdomain.EventAccountUpdated, SubjectType: tenantdomain.SubjectAccount, SubjectID: httpUserID})
	if sentence != "The platform operator updated the account of new@example.com" {
		t.Fatalf("sentence=%q", sentence)
	}
	sentence = names.sentence(ctx, tenantdomain.Event{ActorUserID: httpUserID, Action: tenantdomain.EventTenantUpdated, SubjectType: tenantdomain.SubjectTenant, SubjectID: httpTenantID})
	if sentence != "new@example.com updated the workspace details" {
		t.Fatalf("sentence=%q", sentence)
	}
}

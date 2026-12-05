package httpadapter

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

func launcherHandler(t *testing.T, tenantRole string, directory applicationDirectory) http.Handler {
	t.Helper()
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = tenantRole
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	options := Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true}
	if directory != nil {
		options.Applications = directory
	}
	return NewHandler(options)
}

var sampleLaunches = []appsyncdomain.Launch{
	{AppID: "chat", Name: "Chat", URL: "https://demo.chat.example.com/", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncSynced, Ready: true}},
	{AppID: "xolo", Name: "Xolo <gateway>", URL: "https://demo.xolo.example.com/", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncError, ErrorCode: "conflict"},
		Settings: []appsyncdomain.Link{{Label: "Providers", URL: "https://demo.xolo.example.com/orgs/main/admin/providers"}}},
	{AppID: "new", Name: "New", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncPending}},
}

// The home page of a tenant host is the launcher: each application opens in a
// new tab, and a state other than ready is spelled out.
func TestHomeIsTheLauncherOnATenantHost(t *testing.T) {
	var args []any
	handler := launcherHandler(t, "member", fakeDirectory{launches: sampleLaunches, launchArgs: &args})
	for _, mode := range []string{"document", "fragment"} {
		req := httptest.NewRequest(http.MethodGet, "http://demo.localhost/", nil)
		req.AddCookie(session())
		if mode == "fragment" {
			req.Header.Set("HX-Request", "true")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, "<!doctype html>") != (mode == "document") {
			t.Fatalf("%s status=%d", mode, rec.Code)
		}
		for _, content := range []string{
			`aria-labelledby="apps-title"`,
			`href="https://demo.chat.example.com/" target="_blank" rel="noopener noreferrer"`, `(opens in a new tab)</span>`,
			`Xolo &lt;gateway&gt;`, `Error conflict`, `Pending`, `New is being prepared for this workspace.`,
		} {
			if !strings.Contains(body, content) {
				t.Errorf("%s missing %q", mode, content)
			}
		}
		// Settings links belong to the tenant owner's Applications page.
		if strings.Contains(body, "admin/providers") {
			t.Errorf("%s shows settings links on the home page", mode)
		}
	}
	if fmt.Sprint(args) != fmt.Sprint([]any{httpTenantID, "demo", "", false}) {
		t.Errorf("launcher asked with %v", args)
	}
}

// The base host resolves no tenant from its hostname: the session names the
// one the person selected, and the launcher and the workspace name follow it.
func TestHomeIsTheLauncherOnTheBaseHost(t *testing.T) {
	var args []any
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "member"
	auth.tenants = []authdomain.TenantAccess{
		{TenantID: "00000000-0000-0000-0000-000000000999", TenantSlug: "other", TenantName: "Other"},
		{TenantID: httpTenantID, TenantSlug: "demo", TenantName: "Demo"},
	}
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	options := Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true, Applications: fakeDirectory{launches: sampleLaunches, launchArgs: &args}}
	handler := NewHandler(options)

	rec := request(t, handler, http.MethodGet, "http://app.localhost:8080/", nil, session())
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `href="https://demo.chat.example.com/"`) || strings.Contains(body, "This deployment has no application to open.") || !strings.Contains(body, "Demo") {
		t.Fatalf("status=%d body=%s", rec.Code, body)
	}
	if len(args) < 2 || args[0] != httpTenantID || args[1] != "demo" {
		t.Errorf("launcher asked with %v", args)
	}

	// The tenant cannot be named, because the read failed or the list no
	// longer holds it: the page renders without launcher and says the
	// applications are unavailable, not that none is declared.
	unnamed := func(name string) {
		t.Helper()
		rec := request(t, handler, http.MethodGet, "http://app.localhost:8080/", nil, session())
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, "database down") || strings.Contains(body, "demo.chat.example.com") || strings.Contains(body, "This deployment has no application to open.") || !strings.Contains(body, "Applications are unavailable right now.") {
			t.Fatalf("%s: status=%d body=%s", name, rec.Code, body)
		}
	}
	auth.tenants = auth.tenants[:1]
	unnamed("tenant missing from the list")
	auth.tenantsErr = errors.New("database down")
	unnamed("failed read")
}

func TestLauncherSettingsOnlyForTenantOwners(t *testing.T) {
	owner := launcherHandler(t, "owner", fakeDirectory{launches: sampleLaunches})
	rec := request(t, owner, http.MethodGet, "http://demo.localhost/admin/applications", nil, session())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="https://demo.xolo.example.com/orgs/main/admin/providers"`) || !strings.Contains(rec.Body.String(), "Settings for Main") {
		t.Fatalf("owner status=%d", rec.Code)
	}
	member := launcherHandler(t, "member", fakeDirectory{launches: sampleLaunches})
	if rec := request(t, member, http.MethodGet, "http://demo.localhost/admin/applications", nil, session()); rec.Code != http.StatusForbidden {
		t.Fatalf("member status=%d", rec.Code)
	}
}

func TestHomeWithoutDeclaredApplications(t *testing.T) {
	rec := request(t, launcherHandler(t, "member", nil), http.MethodGet, "http://demo.localhost/", nil, session())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No applications yet") {
		t.Fatalf("status=%d", rec.Code)
	}
}

// Every declared application is headless: the launcher has no card, and the
// home says so instead of rendering an empty list.
func TestHomeWithOnlyHeadlessApplications(t *testing.T) {
	rec := request(t, launcherHandler(t, "member", fakeDirectory{launches: []appsyncdomain.Launch{}}), http.MethodGet, "http://demo.localhost/", nil, session())
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "This deployment has no application to open.") || strings.Contains(body, "Applications are unavailable right now.") || strings.Contains(body, `<ul class="grid`) {
		t.Fatalf("status=%d body=%s", rec.Code, body)
	}
}

func TestLauncherReadFailureKeepsTheHomePage(t *testing.T) {
	rec := request(t, launcherHandler(t, "member", fakeDirectory{launchError: errors.New("database down")}), http.MethodGet, "http://demo.localhost/", nil, session())
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "database down") || !strings.Contains(body, "Applications are unavailable right now.") {
		t.Fatalf("status=%d body=%s", rec.Code, body)
	}
}

func TestFailedFirstSyncDoesNotAskToWait(t *testing.T) {
	failed := []appsyncdomain.Launch{{AppID: "xolo", Name: "Xolo", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncError, ErrorCode: "conflict"}}}
	rec := request(t, launcherHandler(t, "member", fakeDirectory{launches: failed}), http.MethodGet, "http://demo.localhost/", nil, session())
	body := rec.Body.String()
	if !strings.Contains(body, "Error conflict") || !strings.Contains(body, "Xolo could not be set up for this workspace.") || strings.Contains(body, "Reload in a few seconds") {
		t.Fatalf("body = %s", body)
	}
}

func TestSyncedButUnobservedApplicationOpensAsPending(t *testing.T) {
	launches := []appsyncdomain.Launch{{AppID: "chat", Name: "Chat", URL: "https://demo.chat.example.com/", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncSynced}}}
	body := request(t, launcherHandler(t, "member", fakeDirectory{launches: launches}), http.MethodGet, "http://demo.localhost/", nil, session()).Body.String()
	if !strings.Contains(body, "Pending") || !strings.Contains(body, `href="https://demo.chat.example.com/"`) || strings.Contains(body, "> Ready") {
		t.Fatalf("body = %s", body)
	}
}

func TestDriftingApplicationShowsUpdating(t *testing.T) {
	launches := []appsyncdomain.Launch{{AppID: "chat", Name: "Chat", URL: "https://demo.chat.example.com/", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncSynced, Ready: true, Drift: true}}}
	body := request(t, launcherHandler(t, "member", fakeDirectory{launches: launches}), http.MethodGet, "http://demo.localhost/", nil, session()).Body.String()
	if !strings.Contains(body, "Updating") {
		t.Fatalf("body = %s", body)
	}
}

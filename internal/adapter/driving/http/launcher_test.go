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
)

func launcherHandler(t *testing.T, tenantRole string, directory applicationDirectory) http.Handler {
	t.Helper()
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = tenantRole
	options := Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true}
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

func TestOrganizationPageIsTheLauncherOnATenantHost(t *testing.T) {
	var args []any
	handler := launcherHandler(t, "owner", fakeDirectory{launches: sampleLaunches, launchArgs: &args})
	for _, mode := range []string{"document", "fragment"} {
		req := httptest.NewRequest(http.MethodGet, "http://demo.localhost/o/main/", nil)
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
			`aria-labelledby="launcher-title"`,
			`href="https://demo.chat.example.com/" target="_blank" rel="noopener noreferrer"`, `(opens in a new tab)</span>`, `>ready<`,
			`Xolo &lt;gateway&gt;`, `>error conflict<`, `href="https://demo.xolo.example.com/orgs/main/admin/providers"`,
			`>pending<`, `Being prepared for this tenant.`,
		} {
			if !strings.Contains(body, content) {
				t.Errorf("%s missing %q", mode, content)
			}
		}
		if strings.Contains(body, "make setup") {
			t.Errorf("%s still shows the setup steps", mode)
		}
	}
	if fmt.Sprint(args) != fmt.Sprint([]any{httpTenantID, "demo", "main", true}) {
		t.Errorf("launcher asked with %v", args)
	}
}

func TestLauncherSettingsOnlyForTenantOwners(t *testing.T) {
	var args []any
	handler := launcherHandler(t, "member", fakeDirectory{launches: sampleLaunches[:1], launchArgs: &args})
	rec := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/", nil, session())
	if rec.Code != http.StatusOK || len(args) != 4 || args[3] != false {
		t.Fatalf("status=%d args=%v", rec.Code, args)
	}
	if !strings.Contains(rec.Body.String(), `aria-labelledby="launcher-title"`) || strings.Contains(rec.Body.String(), "Settings:") {
		t.Fatalf("member view = %s", rec.Body)
	}
}

func TestOrganizationPageKeepsSetupStepsWithoutApplications(t *testing.T) {
	rec := request(t, launcherHandler(t, "owner", nil), http.MethodGet, "http://demo.localhost/o/main/", nil, session())
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "launcher-title") || !strings.Contains(rec.Body.String(), "make setup") {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestLauncherReadFailureKeepsTheOrganizationPage(t *testing.T) {
	rec := request(t, launcherHandler(t, "owner", fakeDirectory{launchError: errors.New("database down")}), http.MethodGet, "http://demo.localhost/o/main/", nil, session())
	body := rec.Body.String()
	if rec.Code != http.StatusOK || strings.Contains(body, "database down") || !strings.Contains(body, "Applications are unavailable right now.") ||
		strings.Contains(body, "make setup") || strings.Contains(body, "Set up your application") || strings.Contains(body, "Install the pinned tools") {
		t.Fatalf("status=%d body=%s", rec.Code, body)
	}
}

func TestFailedFirstSyncDoesNotAskToWait(t *testing.T) {
	failed := []appsyncdomain.Launch{{AppID: "xolo", Name: "Xolo", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncError, ErrorCode: "conflict"}}}
	rec := request(t, launcherHandler(t, "owner", fakeDirectory{launches: failed}), http.MethodGet, "http://demo.localhost/o/main/", nil, session())
	body := rec.Body.String()
	if !strings.Contains(body, ">error conflict<") || !strings.Contains(body, "Setup failed in this application.") || strings.Contains(body, "Reload in a few seconds") {
		t.Fatalf("body = %s", body)
	}
}

func TestSyncedButUnobservedApplicationOpensAsPending(t *testing.T) {
	launches := []appsyncdomain.Launch{{AppID: "chat", Name: "Chat", URL: "https://demo.chat.example.com/", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncSynced}}}
	body := request(t, launcherHandler(t, "member", fakeDirectory{launches: launches}), http.MethodGet, "http://demo.localhost/o/main/", nil, session()).Body.String()
	if !strings.Contains(body, ">pending<") || !strings.Contains(body, `href="https://demo.chat.example.com/"`) || strings.Contains(body, ">ready<") {
		t.Fatalf("body = %s", body)
	}
}

func TestDriftingApplicationShowsUpdating(t *testing.T) {
	launches := []appsyncdomain.Launch{{AppID: "chat", Name: "Chat", URL: "https://demo.chat.example.com/", Status: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncSynced, Ready: true, Drift: true}}}
	body := request(t, launcherHandler(t, "member", fakeDirectory{launches: launches}), http.MethodGet, "http://demo.localhost/o/main/", nil, session()).Body.String()
	if !strings.Contains(body, ">updating<") || strings.Contains(body, ">ready<") {
		t.Fatalf("body = %s", body)
	}
}

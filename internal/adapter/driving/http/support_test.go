package httpadapter

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
)

var sampleSupports = []appsyncdomain.TenantSupport{
	{
		App:    appsyncdomain.App{ID: "xolo", Name: "Xolo"},
		State:  appsyncdomain.AppState{Status: appsyncdomain.StatusReachable},
		Sync:   appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncError, ErrorCode: "conflict"},
		Tenant: appsyncdomain.RemoteTenant{Slug: "demo", Name: "Demo <corp>", Status: "active"}, TenantFound: true,
		ActiveMembers: 4, SuspendedMembers: 1,
		Settings: []appsyncdomain.SettingsView{
			{Label: "Quotas", SettingRows: appsyncdomain.SettingRows{Rows: [][]appsyncdomain.Field{{{Name: "scope", Value: "tenant"}, {Name: "monthly_budget", Value: "<b>120</b>"}}}, Truncated: true}},
			{Label: "Alerts", Organization: "lab", Code: "http_503"},
			{Label: "Alerts", Organization: "home"},
		},
	},
	{App: appsyncdomain.App{ID: "chat", Name: "Chat"}, State: appsyncdomain.AppState{Status: appsyncdomain.StatusReachable}, Sync: appsyncdomain.TenantAppStatus{State: appsyncdomain.SyncPending}},
	{App: appsyncdomain.App{ID: "down", Name: "Down"}, State: appsyncdomain.AppState{Status: appsyncdomain.StatusUnreachable, Code: "connection_failed"}},
	{App: appsyncdomain.App{ID: "odd", Name: "Odd"}, State: appsyncdomain.AppState{Status: appsyncdomain.StatusReachable}, TenantCode: "invalid_response"},
}

func TestSupportViewShowsEachApplicationsStateOfTheTenant(t *testing.T) {
	var asked string
	handler := newApplicationsTestHandler(fakeDirectory{supports: sampleSupports, supportAsked: &asked}, "admin:platform")
	contents := []string{
		`<h1 id="support-title" class="text-2xl font-semibold">Demo</h1>`, `demo.localhost`,
		`>Xolo</h2>`, `Error conflict`, `demo &middot; Demo &lt;corp&gt; &middot; active`, `4 active, 1 suspended`,
		`>Quotas</h3>`, `>monthly_budget</th>`, `&lt;b&gt;120&lt;/b&gt;`, `Showing the first 1 entries.`,
		`>Alerts (lab)</h3>`, `Unavailable: http_503`, `>Alerts (home)</h3>`, `No entries.`,
		`>Chat</h2>`, `Not provisioned`,
		`>Down</h2>`, `connection_failed`, `Not read`,
		`Unavailable: invalid_response`,
	}
	full := request(t, handler, http.MethodGet, "http://app.localhost:8080/platform/tenants/"+httpTenantID, nil, session())
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), "<!doctype html>") || asked != httpTenantID {
		t.Fatalf("full document status=%d asked=%q", full.Code, asked)
	}
	req := httptest.NewRequest(http.MethodGet, "http://app.localhost:8080/platform/tenants/"+httpTenantID, nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(session())
	fragment := httptest.NewRecorder()
	handler.ServeHTTP(fragment, req)
	if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") {
		t.Fatalf("fragment status=%d", fragment.Code)
	}
	for _, content := range contents {
		if !strings.Contains(full.Body.String(), content) {
			t.Errorf("full document missing %q", content)
		}
		if !strings.Contains(fragment.Body.String(), content) {
			t.Errorf("fragment missing %q", content)
		}
	}
	// The view has no form: it never writes to an application.
	if strings.Contains(fragment.Body.String(), "<form") {
		t.Error("the support view renders a form")
	}
}

func TestSupportViewDegradesAndGuardsAccess(t *testing.T) {
	path := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	if rec := request(t, newApplicationsTestHandler(nil, "admin:platform"), http.MethodGet, path, nil, session()); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No application is declared.") {
		t.Fatalf("without applications: status=%d", rec.Code)
	}
	failing := fakeDirectory{supportError: errors.New("database down")}
	if rec := request(t, newApplicationsTestHandler(failing, "admin:platform"), http.MethodGet, path, nil, session()); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "sync records are unavailable") || strings.Contains(rec.Body.String(), "database down") {
		t.Fatalf("failed read: status=%d", rec.Code)
	}
	if rec := request(t, newApplicationsTestHandler(fakeDirectory{}, "admin:platform"), http.MethodGet, "http://app.localhost:8080/platform/tenants/00000000-0000-0000-0000-000000000999", nil, session()); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tenant: status=%d", rec.Code)
	}
	secret := fakeDirectory{supports: []appsyncdomain.TenantSupport{{App: appsyncdomain.App{Name: "Secret app"}}}}
	if rec := request(t, newApplicationsTestHandler(secret, ""), http.MethodGet, path, nil, session()); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "Secret app") {
		t.Fatalf("without the platform role: status=%d", rec.Code)
	}
	if rec := request(t, newApplicationsTestHandler(secret, "admin:platform"), http.MethodGet, "http://demo.localhost:8080/platform/tenants/"+httpTenantID, nil, session()); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Secret app") {
		t.Fatalf("on a tenant host: status=%d", rec.Code)
	}
}

func TestPlatformPageLinksEachTenantToItsSupportView(t *testing.T) {
	rec := request(t, newApplicationsTestHandler(nil, "admin:platform"), http.MethodGet, "http://app.localhost:8080/platform", nil, session())
	if !strings.Contains(rec.Body.String(), `href="/platform/tenants/`+httpTenantID+`"`) {
		t.Fatal("tenant link missing")
	}
}

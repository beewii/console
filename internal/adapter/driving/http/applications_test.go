package httpadapter

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
)

type fakeDirectory struct {
	supports     []appsyncdomain.TenantSupport
	supportError error
	supportAsked *string
	launches     []appsyncdomain.Launch
	launchArgs   *[]any
	launchError  error
	states       []appsyncdomain.AppState
	deadline     *time.Time
	tenantApps   map[string][]appsyncdomain.TenantAppStatus
	statusError  error
	asked        *[]string
}

func (f fakeDirectory) Support(_ context.Context, tenantID string) ([]appsyncdomain.TenantSupport, error) {
	if f.supportAsked != nil {
		*f.supportAsked = tenantID
	}
	return f.supports, f.supportError
}

func (f fakeDirectory) Launches(_ context.Context, tenantID, tenantSlug, organizationSlug string, withSettings bool) ([]appsyncdomain.Launch, error) {
	if f.launchArgs != nil {
		*f.launchArgs = []any{tenantID, tenantSlug, organizationSlug, withSettings}
	}
	return f.launches, f.launchError
}

func (f fakeDirectory) TenantStatuses(_ context.Context, tenantIDs []string) (map[string][]appsyncdomain.TenantAppStatus, error) {
	if f.asked != nil {
		*f.asked = tenantIDs
	}
	return f.tenantApps, f.statusError
}

func (f fakeDirectory) Overview(ctx context.Context) []appsyncdomain.AppState {
	if f.deadline != nil {
		*f.deadline, _ = ctx.Deadline()
	}
	return f.states
}

func newApplicationsTestHandler(directory applicationDirectory, platformRole string) http.Handler {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRole: platformRole}
	options := Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: &recordingPlatform{},
		BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute,
		AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, Development: true,
	}
	if directory != nil {
		options.Applications = directory
	}
	return NewHandler(options)
}

func TestApplicationsPageListsEachApplication(t *testing.T) {
	directory := fakeDirectory{states: []appsyncdomain.AppState{
		{
			App:       appsyncdomain.App{ID: "xolo", Name: "Xolo", PublicURL: "https://xolo.example.com"},
			Status:    appsyncdomain.StatusReachable,
			Manifest:  appsyncdomain.Manifest{Name: "Xolo", Version: "0.75.1", ContractVersion: "0.1.0-draft.2", Capabilities: []string{"events", "ownership"}},
			Ownership: []appsyncdomain.Authority{{Family: "quota", Owner: "shared"}, {Family: "tenant", Owner: "control_plane"}},
		},
		{
			App:           appsyncdomain.App{ID: "chat", Name: "Chat", PublicURL: "https://chat.example.com"},
			Status:        appsyncdomain.StatusUnhealthy,
			Code:          "http_503",
			Manifest:      appsyncdomain.Manifest{Name: "chat", Version: "dev", ContractVersion: "0.1.0-draft.2"},
			OwnershipCode: "http_404",
		},
		{
			App:    appsyncdomain.App{ID: "down", Name: "Down <app>", PublicURL: "https://down.example.com", OwnershipPath: "/ownership"},
			Status: appsyncdomain.StatusUnreachable,
			Code:   "connection_failed",
		},
		{
			App:    appsyncdomain.App{ID: "old", Name: "Old", PublicURL: "https://old.example.com"},
			Status: appsyncdomain.StatusIncompatible, Code: "unsupported_contract",
			Manifest: appsyncdomain.Manifest{Name: "old", Version: "1", ContractVersion: "0.0.9"},
		},
	}}
	handler := newApplicationsTestHandler(directory, "admin:platform")
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}

	full := request(t, handler, http.MethodGet, "http://app.localhost:8080/platform/applications", nil, session)
	body := full.Body.String()
	if full.Code != http.StatusOK || !strings.Contains(body, "<!doctype html>") {
		t.Fatalf("full document status=%d", full.Code)
	}
	contents := []string{
		`<title>Applications</title>`, `aria-labelledby="applications-title"`,
		`href="https://xolo.example.com"`,
		`>reachable<`, `0.1.0-draft.2`, `<li>events</li>`, `<dt>tenant</dt><dd class="text-zinc-600">control_plane</dd>`,
		`>unhealthy<`, `http_503`, `None declared`, `Unavailable: http_404`,
		`>unreachable<`, `connection_failed`, `Down &lt;app&gt;`, `Unknown`, `Not read`,
		`>incompatible<`, `unsupported_contract`, `0.0.9`, `Not declared`,
	}
	for _, content := range contents {
		if !strings.Contains(body, content) {
			t.Errorf("full document missing %q", content)
		}
	}

	fragmentRequest := httptest.NewRequest(http.MethodGet, "http://app.localhost:8080/platform/applications", nil)
	fragmentRequest.Header.Set("HX-Request", "true")
	fragmentRequest.AddCookie(session)
	fragment := httptest.NewRecorder()
	handler.ServeHTTP(fragment, fragmentRequest)
	fragmentBody := fragment.Body.String()
	if fragment.Code != http.StatusOK || strings.Contains(fragmentBody, "<!doctype html>") {
		t.Fatalf("fragment status=%d body=%s", fragment.Code, fragmentBody)
	}
	for _, content := range contents {
		if !strings.Contains(fragmentBody, content) {
			t.Errorf("fragment missing %q", content)
		}
	}
}

func TestApplicationsPageWithoutDeclaredApplications(t *testing.T) {
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
	for name, directory := range map[string]applicationDirectory{"nil directory": nil, "empty directory": fakeDirectory{states: []appsyncdomain.AppState{}}} {
		t.Run(name, func(t *testing.T) {
			rec := request(t, newApplicationsTestHandler(directory, "admin:platform"), http.MethodGet, "http://app.localhost:8080/platform/applications", nil, session)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "No application is declared.") {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
			}
		})
	}
}

func TestPlatformPageLinksToApplications(t *testing.T) {
	rec := request(t, newApplicationsTestHandler(nil, "admin:platform"), http.MethodGet, "http://app.localhost:8080/platform", nil, &http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/platform/applications"`) {
		t.Fatalf("status=%d, applications link missing", rec.Code)
	}
}

func TestApplicationsPageRequiresPlatformRole(t *testing.T) {
	directory := fakeDirectory{states: []appsyncdomain.AppState{{App: appsyncdomain.App{Name: "Secret app"}}}}
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
	rec := request(t, newApplicationsTestHandler(directory, ""), http.MethodGet, "http://app.localhost:8080/platform/applications", nil, session)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "Secret app") {
		t.Fatalf("status=%d", rec.Code)
	}
	anonymous := request(t, newApplicationsTestHandler(directory, "admin:platform"), http.MethodGet, "http://app.localhost:8080/platform/applications", nil)
	if anonymous.Code == http.StatusOK || strings.Contains(anonymous.Body.String(), "Secret app") {
		t.Fatalf("anonymous status=%d", anonymous.Code)
	}
}

func TestApplicationsPageIsBaseOriginOnly(t *testing.T) {
	directory := fakeDirectory{states: []appsyncdomain.AppState{{App: appsyncdomain.App{Name: "Secret app"}}}}
	rec := request(t, newApplicationsTestHandler(directory, "admin:platform"), http.MethodGet, "http://demo.localhost:8080/platform/applications", nil, &http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "Secret app") {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestApplicationsPageBoundsReadsBelowWriteTimeout(t *testing.T) {
	var deadline time.Time
	start := time.Now()
	rec := request(t, newApplicationsTestHandler(fakeDirectory{deadline: &deadline}, "admin:platform"), http.MethodGet, "http://app.localhost:8080/platform/applications", nil, &http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	if rec.Code != http.StatusOK || deadline.Before(start.Add(applicationsReadBudget)) || deadline.After(time.Now().Add(applicationsReadBudget)) || applicationsReadBudget >= 30*time.Second {
		t.Fatalf("status=%d deadline in %s", rec.Code, deadline.Sub(start))
	}
}

func TestPlatformPageShowsTenantSyncPerApplication(t *testing.T) {
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
	var asked []string
	cest := time.FixedZone("CEST", 7200)
	directory := fakeDirectory{asked: &asked, tenantApps: map[string][]appsyncdomain.TenantAppStatus{
		httpTenantID: {
			{AppID: "chat", AppName: "Chat", State: appsyncdomain.SyncSynced, SyncedAt: time.Date(2026, 10, 19, 22, 15, 0, 0, cest)},
			{AppID: "xolo", AppName: "Xolo", State: appsyncdomain.SyncError, ErrorCode: "last_owner"},
			{AppID: "other", AppName: "Other <app>", State: appsyncdomain.SyncPending},
			{AppID: "ready", AppName: "Ready", State: appsyncdomain.SyncSynced, Ready: true, SyncedAt: time.Date(2026, 10, 19, 22, 15, 0, 0, cest),
				LastEventType: "tenant.created.v1", LastEventAt: time.Date(2026, 10, 19, 22, 16, 0, 0, cest)},
			{AppID: "drift", AppName: "Drift", State: appsyncdomain.SyncSynced, Ready: true, Drift: true, SyncedAt: time.Date(2026, 10, 19, 22, 15, 0, 0, cest),
				LastEventType: "member.updated.v1", LastEventAt: time.Date(2026, 10, 19, 22, 30, 0, 0, cest)},
		},
	}}
	handler := newApplicationsTestHandler(directory, "admin:platform")
	contents := []string{`>Applications</th>`, `<li>Chat: Synced 20:15 UTC, not observed yet</li>`, `<li>Xolo: Error last_owner</li>`, `<li>Other &lt;app&gt;: Pending</li>`,
		`<li>Ready: Ready, synced 20:15 UTC; last event tenant.created.v1 at 20:16 UTC</li>`,
		`<li>Drift: Drift since the sync of 20:15 UTC; last event member.updated.v1 at 20:30 UTC</li>`}
	full := request(t, handler, http.MethodGet, "http://app.localhost:8080/platform", nil, session)
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), "<!doctype html>") {
		t.Fatalf("full document status=%d", full.Code)
	}
	if len(asked) != 1 || asked[0] != httpTenantID {
		t.Fatalf("asked statuses for %v", asked)
	}
	fragmentRequest := httptest.NewRequest(http.MethodGet, "http://app.localhost:8080/platform", nil)
	fragmentRequest.Header.Set("HX-Request", "true")
	fragmentRequest.AddCookie(session)
	fragment := httptest.NewRecorder()
	handler.ServeHTTP(fragment, fragmentRequest)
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

	failing := fakeDirectory{statusError: errors.New("database down")}
	rec := request(t, newApplicationsTestHandler(failing, "admin:platform"), http.MethodGet, "http://app.localhost:8080/platform", nil, session)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `>Applications</th>`) || !strings.Contains(rec.Body.String(), "Application sync status is unavailable right now.") {
		t.Fatalf("status read failure: code=%d", rec.Code)
	}
	if strings.Contains(full.Body.String(), "Application sync status is unavailable") {
		t.Fatal("unavailable notice shown although statuses were read")
	}

	none := request(t, newApplicationsTestHandler(nil, "admin:platform"), http.MethodGet, "http://app.localhost:8080/platform", nil, session)
	if none.Code != http.StatusOK || strings.Contains(none.Body.String(), `>Applications</th>`) {
		t.Fatal("applications column rendered without declared applications")
	}
}

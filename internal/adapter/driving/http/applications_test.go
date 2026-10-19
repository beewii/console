package httpadapter

import (
	"context"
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
	states   []appsyncdomain.AppState
	deadline *time.Time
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

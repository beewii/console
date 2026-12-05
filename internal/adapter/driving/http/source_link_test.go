package httpadapter

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a-h/templ"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

const testSourceURL = "https://git.example.com/console?ref=v1&x=2"

// testSourceHref is testSourceURL as an attribute renders it.
const testSourceHref = `href="https://git.example.com/console?ref=v1&amp;x=2"`

func newSourceTestHandler(auth *fakeAuth, tenancy *fakeTenancy, sourceURL string) http.Handler {
	return NewHandler(Options{
		PlatformAccess:         builtinPlatformAccess{},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		Readiness:              fakeReadiness{},
		Auth:                   auth,
		Tenancy:                tenancy,
		Platform:               fakePlatform{},
		BaseURL:                "http://app.localhost:8080",
		SourceURL:              sourceURL,
		SessionTTL:             time.Hour,
		AuthRequestTTL:         10 * time.Minute,
		AuthHandoffTTL:         time.Minute,
		AuthRateLimitPerClient: 30,
		AuthRateLimitGlobal:    100,
		TenantConsoleWrites:    true,
		Standalone:             true,
		Development:            true,
	})
}

// expectOneSourceLink checks the link and its label; label is the catalog
// key when the template renders outside the localize middleware.
func expectOneSourceLink(t *testing.T, body, label string) {
	t.Helper()
	if got := strings.Count(body, testSourceHref); got != 1 {
		t.Fatalf("source links=%d, want 1:\n%s", got, body)
	}
	if !strings.Contains(body, `rel="noopener" hx-boost="false"`) || !strings.Contains(body, ">"+label+"</a>") {
		t.Fatalf("source link attributes or label missing:\n%s", body)
	}
}

// Every shell and entry page carries the link in its document and in the
// fragment a boosted navigation swaps in, since the fragment has no layout.
func TestSourceLinkInEveryShellAndEntryPage(t *testing.T) {
	platformAdmin := authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRoles: []string{"admin:platform"}}
	for _, tt := range []struct {
		name     string
		url      string
		status   int
		identity *authdomain.Identity
		session  bool
		owner    bool
	}{
		{name: "sign-in", url: "http://demo.localhost/sign-in", status: http.StatusOK},
		{name: "tenant choice", url: "http://app.localhost:8080/tenants", status: http.StatusOK, identity: &platformAdmin, session: true},
		{name: "platform shell", url: "http://app.localhost:8080/platform", status: http.StatusOK, identity: &platformAdmin, session: true},
		{name: "home", url: "http://demo.localhost/", status: http.StatusOK, session: true},
		{name: "user shell", url: "http://demo.localhost/admin", status: http.StatusOK, session: true, owner: true},
		{name: "not found", url: "http://demo.localhost/missing", status: http.StatusNotFound, session: true},
	} {
		for _, fragment := range []bool{false, true} {
			name := tt.name + " document"
			if fragment {
				name = tt.name + " fragment"
			}
			t.Run(name, func(t *testing.T) {
				auth, tenancy := defaultFakes()
				if tt.owner {
					auth, tenancy = ownerFakes()
				}
				tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
				if tt.identity != nil {
					auth.identity = *tt.identity
				}
				req := httptest.NewRequest(http.MethodGet, tt.url, nil)
				if tt.session {
					req.AddCookie(session())
				}
				if fragment {
					req.Header.Set("HX-Request", "true")
				}
				rec := httptest.NewRecorder()
				newSourceTestHandler(auth, tenancy, testSourceURL).ServeHTTP(rec, req)
				body := rec.Body.String()
				if rec.Code != tt.status {
					t.Fatalf("status=%d, want %d:\n%s", rec.Code, tt.status, body)
				}
				if isDocument := strings.Contains(body, "<!doctype html>"); isDocument == fragment {
					t.Fatalf("document=%v, want %v", isDocument, !fragment)
				}
				expectOneSourceLink(t, body, "Source code")
			})
		}
	}
}

// The notice and failure pages are reached from many routes; their templates
// are rendered with the context render gives them.
func TestSourceLinkOnNoticePages(t *testing.T) {
	ctx := ui.WithSourceURL(t.Context(), testSourceURL)
	for _, tt := range []struct {
		name           string
		page, fragment templ.Component
	}{
		{name: "notice", page: conflictPage(), fragment: conflictMain()},
		{name: "last owner", page: lastOwnerPage(true), fragment: lastOwnerMain(true)},
		{name: "no organization", page: forbiddenPage(), fragment: forbiddenMain()},
		{name: "platform forbidden", page: platformForbiddenPage(platformdomain.PermissionTenantsRead), fragment: platformForbiddenMain(platformdomain.PermissionTenantsRead)},
		{name: "authentication failure", page: authFailurePage("auth_failure.title", "/sign-in"), fragment: authFailureMain("auth_failure.title", "/sign-in")},
	} {
		for kind, component := range map[string]templ.Component{"document": tt.page, "fragment": tt.fragment} {
			t.Run(tt.name+" "+kind, func(t *testing.T) {
				var body bytes.Buffer
				if err := component.Render(ctx, &body); err != nil {
					t.Fatal(err)
				}
				expectOneSourceLink(t, body.String(), "layout.source_code")
			})
		}
	}
}

func TestSourceLinkAbsentWithoutURLAndTranslated(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	empty := request(t, newSourceTestHandler(auth, tenancy, ""), http.MethodGet, "http://demo.localhost/sign-in", nil)
	if empty.Code != http.StatusOK || strings.Contains(empty.Body.String(), "Source code") {
		t.Fatalf("status=%d, source link rendered without a URL", empty.Code)
	}
	home := request(t, newSourceTestHandler(auth, tenancy, ""), http.MethodGet, "http://demo.localhost/", nil, session())
	if home.Code != http.StatusOK || strings.Contains(home.Body.String(), "Source code") {
		t.Fatalf("status=%d, source link rendered in a shell without a URL", home.Code)
	}

	rec := localizedRequest(t, newSourceTestHandler(auth, tenancy, testSourceURL), "http://demo.localhost/sign-in", "fr", false)
	if !strings.Contains(rec.Body.String(), ">Code source</a>") {
		t.Fatalf("French source link label missing:\n%s", rec.Body)
	}
}

package httpadapter

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

func themeRequest(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/theme", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestThemeChoiceIsStoredAndReturnsToTheLocalPage(t *testing.T) {
	auth, tenancy := defaultFakes()
	for _, development := range []bool{true, false} {
		handler := newTestHandler(auth, tenancy, development)
		rec := themeRequest(t, handler, "theme=light&return=%2Fadmin%2Faccounts%3Fstatus%3Dinvited")
		cookies := rec.Result().Cookies()
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/accounts?status=invited" || len(cookies) != 1 {
			t.Fatalf("light status=%d location=%q", rec.Code, rec.Header().Get("Location"))
		}
		cookie := cookies[0]
		if cookie.Name != themeCookieName || cookie.Value != "light" || !cookie.HttpOnly || cookie.Secure == development || cookie.MaxAge <= 0 || cookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("cookie=%+v development=%t", cookie, development)
		}
	}
	handler := newTestHandler(auth, tenancy, true)
	// System removes the choice; an external return falls back to home.
	rec := themeRequest(t, handler, "theme=system&return=%2F%2Fevil.example")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" || rec.Result().Cookies()[0].MaxAge >= 0 {
		t.Fatalf("system status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := themeRequest(t, handler, "theme=sepia"); rec.Code != http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("unknown theme status=%d", rec.Code)
	}
	cross := httptest.NewRequest(http.MethodPost, "http://demo.localhost/theme", strings.NewReader("theme=dark"))
	cross.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cross.Header.Set("Origin", "https://evil.example")
	crossRec := httptest.NewRecorder()
	handler.ServeHTTP(crossRec, cross)
	if crossRec.Code != http.StatusForbidden || len(crossRec.Result().Cookies()) != 0 {
		t.Fatalf("cross-origin status=%d", crossRec.Code)
	}
}

// The chosen theme is on the html element from the first paint, and every
// entry point offers the switch with the current option pressed.
func TestThemeIsRenderedAndOfferedEverywhere(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	handler := newTestHandler(auth, tenancy, true)
	platformAuth, platformTenancy := defaultFakes()
	platformAuth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRoles: []string{"admin:platform"}}
	platform := newStandaloneTestHandler(platformAuth, platformTenancy, fakePlatform{})
	for _, tc := range []struct {
		handler http.Handler
		url     string
	}{
		{handler, "http://demo.localhost/sign-in"},
		{handler, "http://demo.localhost/"},
		{handler, "http://demo.localhost/admin"},
		{platform, "http://app.localhost:8080/platform"},
	} {
		for theme, attribute := range map[string]string{"": "", "light": ` data-theme="light"`, "dark": ` data-theme="dark"`, "sepia": ""} {
			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			if !strings.HasSuffix(tc.url, "/sign-in") {
				req.AddCookie(session())
			}
			pressed := "system"
			if theme != "" {
				req.AddCookie(&http.Cookie{Name: themeCookieName, Value: theme})
				if theme != "sepia" {
					pressed = theme
				}
			}
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, req)
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.HasPrefix(body, `<!doctype html><html lang="en"`+attribute+`>`) {
				t.Fatalf("GET %s theme=%q status=%d head=%.80s", tc.url, theme, rec.Code, body)
			}
			if !strings.Contains(body, `action="/theme"`) || !strings.Contains(body, `value="`+pressed+`" aria-pressed="true"`) {
				t.Errorf("GET %s theme=%q lacks the switch with %s pressed", tc.url, theme, pressed)
			}
		}
	}
}

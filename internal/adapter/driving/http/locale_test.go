package httpadapter

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/text/language"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/internal/i18n"
)

func localizedRequest(t *testing.T, handler http.Handler, rawURL, acceptLanguage string, htmx bool, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, rawURL, nil)
	if acceptLanguage != "" {
		req.Header.Set("Accept-Language", acceptLanguage)
	}
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestPagesRenderInTheNegotiatedLanguage(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	handler := newTestHandler(auth, tenancy, true)
	for _, test := range []struct {
		name, acceptLanguage string
		cookie               *http.Cookie
		lang, signIn, admin  string
	}{
		{name: "default", lang: "en", signIn: "Choose an identity provider to continue.", admin: "What needs you in this workspace"},
		{name: "french header", acceptLanguage: "fr-CA,fr;q=0.9", lang: "fr", signIn: "Choisissez un fournisseur d'identité pour continuer.", admin: "Vue d'ensemble"},
		{name: "spanish header", acceptLanguage: "es-419", lang: "es", signIn: "Elija un proveedor de identidad para continuar.", admin: "Resumen"},
		{name: "unsupported header", acceptLanguage: "de", lang: "en", signIn: "Choose an identity provider to continue.", admin: "What needs you in this workspace"},
		{name: "cookie wins", acceptLanguage: "fr", cookie: &http.Cookie{Name: localeCookieName, Value: "es"}, lang: "es", signIn: "Elija un proveedor de identidad para continuar.", admin: "Resumen"},
		{name: "invalid cookie ignored", acceptLanguage: "fr", cookie: &http.Cookie{Name: localeCookieName, Value: "de"}, lang: "fr", signIn: "Choisissez un fournisseur d'identité pour continuer.", admin: "Vue d'ensemble"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var cookies []*http.Cookie
			if test.cookie != nil {
				cookies = append(cookies, test.cookie)
			}
			signIn := localizedRequest(t, handler, "http://demo.localhost/sign-in", test.acceptLanguage, false, cookies...)
			body := signIn.Body.String()
			escaped := strings.ReplaceAll(test.signIn, "'", "&#39;")
			if signIn.Code != http.StatusOK || !strings.HasPrefix(body, `<!doctype html><html lang="`+test.lang+`">`) || !strings.Contains(body, escaped) {
				t.Fatalf("sign-in status=%d body=%s", signIn.Code, body)
			}
			if got := signIn.Header().Get("Content-Language"); got != test.lang {
				t.Fatalf("Content-Language=%q", got)
			}
			if vary := signIn.Header().Values("Vary"); !slices.Contains(vary, "Accept-Language, Cookie") {
				t.Fatalf("Vary=%v", vary)
			}
			withSession := append([]*http.Cookie{session()}, cookies...)
			admin := strings.ReplaceAll(test.admin, "'", "&#39;")
			full := localizedRequest(t, handler, "http://demo.localhost/admin", test.acceptLanguage, false, withSession...)
			if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), admin) {
				t.Fatalf("admin status=%d body=%s", full.Code, full.Body.String())
			}
			fragment := localizedRequest(t, handler, "http://demo.localhost/admin", test.acceptLanguage, true, withSession...)
			if strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), admin) {
				t.Fatalf("fragment=%s", fragment.Body.String())
			}
		})
	}
}

func TestTranslatedValuesAreEscaped(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	auth.providers = []authdomain.Provider{{ID: "oidc", Name: "<b>SSO</b>"}}
	rec := localizedRequest(t, handler, "http://demo.localhost/sign-in", "fr", false)
	if body := rec.Body.String(); strings.Contains(body, "<b>SSO</b>") || !strings.Contains(body, "Continuer avec &lt;b&gt;SSO&lt;/b&gt;") {
		t.Fatalf("body=%s", body)
	}
}

func TestNoticeAndErrorPagesAreLocalized(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	notFound := localizedRequest(t, handler, "http://demo.localhost/missing", "fr", true)
	if notFound.Code != http.StatusNotFound || !strings.Contains(notFound.Body.String(), "Page introuvable") {
		t.Fatalf("not found=%d %s", notFound.Code, notFound.Body.String())
	}
	continuation := localizedRequest(t, handler, "http://app.localhost:8080/oidc/continue", "es", false)
	if continuation.Code != http.StatusBadRequest || !strings.Contains(continuation.Body.String(), "Este intento de inicio de sesión no es válido.") {
		t.Fatalf("continuation=%d %s", continuation.Code, continuation.Body.String())
	}
}

func TestAssetsAndHealthAreNotVariedByLanguage(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	rec := localizedRequest(t, handler, "http://demo.localhost/health/live", "fr", false)
	if rec.Header().Get("Content-Language") != "" || len(rec.Header().Values("Vary")) != 0 {
		t.Fatalf("headers=%v", rec.Header())
	}
}

func localeRequest(t *testing.T, handler http.Handler, body, origin string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/locale", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestLocaleChoiceIsStoredAndReturnsToTheLocalPage(t *testing.T) {
	auth, tenancy := defaultFakes()
	for _, development := range []bool{true, false} {
		rec := localeRequest(t, newTestHandler(auth, tenancy, development), "locale=fr&return=%2Fadmin%2Faccounts%3Fstatus%3Dinvited", "")
		cookies := rec.Result().Cookies()
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin/accounts?status=invited" || len(cookies) != 1 {
			t.Fatalf("status=%d location=%q cookies=%v", rec.Code, rec.Header().Get("Location"), cookies)
		}
		cookie := cookies[0]
		if cookie.Name != localeCookieName || cookie.Value != "fr" || !cookie.HttpOnly || cookie.Secure == development || cookie.MaxAge <= 0 || cookie.SameSite != http.SameSiteLaxMode || cookie.Path != "/" {
			t.Fatalf("cookie=%+v development=%t", cookie, development)
		}
	}
	handler := newTestHandler(auth, tenancy, true)
	for _, target := range []string{"%2F%2Fevil.example", "https%3A%2F%2Fevil.example%2F", "%2F%5Cevil.example", "%2Fok%0D%0ASet-Cookie%3A+x%3Dy", ""} {
		if rec := localeRequest(t, handler, "locale=es&return="+target, ""); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
			t.Fatalf("return %q: status=%d location=%q", target, rec.Code, rec.Header().Get("Location"))
		}
	}
	for _, locale := range []string{"", "de", "FR", "fr-CA"} {
		if rec := localeRequest(t, handler, "locale="+locale, ""); rec.Code != http.StatusBadRequest || len(rec.Result().Cookies()) != 0 {
			t.Fatalf("locale %q: status=%d", locale, rec.Code)
		}
	}
	if rec := localeRequest(t, handler, "locale=fr", "https://evil.example"); rec.Code != http.StatusForbidden || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("cross-origin status=%d", rec.Code)
	}
}

// Every entry point offers the language switch, the current language pressed,
// returning to the page it is on.
func TestLocaleSwitchIsOfferedEverywhere(t *testing.T) {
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
		{handler, "http://demo.localhost/admin?x=1"},
		{platform, "http://app.localhost:8080/platform"},
	} {
		var cookies []*http.Cookie
		if !strings.HasSuffix(tc.url, "/sign-in") {
			cookies = append(cookies, session())
		}
		rec := localizedRequest(t, tc.handler, tc.url, "es", false, cookies...)
		body := rec.Body.String()
		path := strings.TrimPrefix(strings.TrimPrefix(tc.url, "http://demo.localhost"), "http://app.localhost:8080")
		for _, want := range []string{`action="/locale"`, `name="return" value="` + strings.ReplaceAll(path, "&", "&amp;") + `"`, `value="es" lang="es" aria-pressed="true"`, `value="fr" lang="fr" aria-pressed="false"`, `title="Français"`} {
			if rec.Code != http.StatusOK || !strings.Contains(body, want) {
				t.Fatalf("GET %s status=%d lacks %q", tc.url, rec.Code, want)
			}
		}
	}
}

// dynamicPrefixes are the key groups completed at runtime, from a state word,
// a role or a date part; the other keys must appear literally in the code.
var dynamicPrefixes = []string{"contact.function.", "status.", "role.", "role_label.", "role_help.", "date.weekday.", "date.month.", "locale.", "email.", "platform.permission.", "platform.resource."}

var (
	translateCall  = regexp.MustCompile(`\bt\((?:ctx|r\.Context\(\)), "([^"]*)"`)
	keyLiteral     = regexp.MustCompile(`"([a-z][a-z0-9_]*(?:\.[a-z0-9_]+)+)"`)
	sourceCatalogs = filepath.Join("..", "..", "..", "i18n", "locales", "en.json")
)

// TestEveryPlatformPermissionHasALabel covers the labels the platform pages
// build from a permission key and its resource, which the unused-key check
// cannot see, in every catalog.
func TestEveryPlatformPermissionHasALabel(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(sourceCatalogs), "*.json"))
	if err != nil || len(paths) < 2 {
		t.Fatalf("catalogs %v: %v", paths, err)
	}
	known := map[string]bool{}
	for _, permission := range platformdomain.Permissions() {
		known["platform.permission."+string(permission)] = true
		known["platform.resource."+platformdomain.PermissionResource(permission)] = true
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var catalog map[string]any
		if err := json.Unmarshal(data, &catalog); err != nil {
			t.Fatal(err)
		}
		for key := range known {
			if _, ok := catalog[key]; !ok {
				t.Errorf("%s: no label %q", filepath.Base(path), key)
			}
		}
		for key := range catalog {
			if (strings.HasPrefix(key, "platform.permission.") || strings.HasPrefix(key, "platform.resource.")) && !known[key] {
				t.Errorf("%s: label %q names no platform permission or resource", filepath.Base(path), key)
			}
		}
	}
}

// TestMessageKeysMatchTheSourceCatalog keeps the code and locales/en.json in
// step: every key the code translates exists, and every catalog key is used.
func TestMessageKeysMatchTheSourceCatalog(t *testing.T) {
	data, err := os.ReadFile(sourceCatalogs)
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]any
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, pattern := range []string{"*.templ", "*.go", "ui/*.templ", "ui/*.go"} {
		paths, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if !strings.HasSuffix(path, "_test.go") && !strings.HasSuffix(path, "_templ.go") {
				sources = append(sources, path)
			}
		}
	}
	used := map[string]bool{}
	for _, source := range sources {
		content, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range translateCall.FindAllStringSubmatch(string(content), -1) {
			if key := match[1]; !strings.HasSuffix(key, ".") {
				if _, ok := catalog[key]; !ok {
					t.Errorf("%s: key %q is not in en.json", source, key)
				}
			}
		}
		for _, match := range keyLiteral.FindAllStringSubmatch(string(content), -1) {
			used[match[1]] = true
		}
	}
	// A plugin ships its own catalogs: the host keeps none of its copy.
	for key := range catalog {
		if strings.HasPrefix(key, "plugin.") {
			t.Errorf("key %q belongs to a plugin catalog", key)
		}
	}
	for key := range catalog {
		dynamic := slices.ContainsFunc(dynamicPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) })
		if !dynamic && !used[key] {
			t.Errorf("key %q in en.json is unused", key)
		}
	}
	states := []string{"unknown", "accepted", "invited", "updating", "provisioning", "attention", "drift", "synced", "not_queued", "processing", "sent", "never_signed_in", "no_active_owner"}
	for _, status := range []tenantdomain.Status{tenantdomain.StatusActive, tenantdomain.StatusSuspended, tenantdomain.StatusDeleted} {
		states = append(states, string(status))
	}
	for _, status := range []appsyncdomain.Status{appsyncdomain.StatusReachable, appsyncdomain.StatusUnhealthy, appsyncdomain.StatusIncompatible, appsyncdomain.StatusUnreachable} {
		states = append(states, string(status))
	}
	for _, state := range []appsyncdomain.SyncState{appsyncdomain.SyncPending, appsyncdomain.SyncError} {
		states = append(states, string(state))
	}
	states = append(states, string(tenantdomain.AccessEmailFailed), "ready")
	for _, state := range states {
		if _, ok := catalog["status."+state]; !ok {
			t.Errorf("missing status %q", state)
		}
	}
	for _, role := range []string{string(tenantdomain.OrganizationRoleOwner), string(tenantdomain.OrganizationRoleAdmin), string(tenantdomain.OrganizationRoleMember)} {
		for _, prefix := range []string{"role.", "role_label.", "role_help."} {
			if _, ok := catalog[prefix+role]; !ok {
				t.Errorf("missing %s%s", prefix, role)
			}
		}
	}
}

// The printer groups the digits of a %d argument by language, so a year
// rendered through one would read 2,026; years are passed as text.
func TestDatesKeepTheYearWhole(t *testing.T) {
	bundle, err := i18n.Load()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, time.March, 2, 9, 30, 0, 0, time.UTC)
	for tag, want := range map[language.Tag][2]string{
		language.English: {"Mon 2 Mar 2026", "2 Mar 2026, 09:30 UTC"},
		language.French:  {"lun. 2 mars 2026", "2 mars 2026, 09:30 UTC"},
		language.Spanish: {"lun. 2 mar. 2026", "2 mar. 2026, 09:30 UTC"},
	} {
		ctx := bundle.WithLanguage(context.Background(), tag)
		if got := dayLabel(ctx, at, at.AddDate(0, 0, 7)); got != want[0] {
			t.Errorf("%s day=%q, want %q", tag, got, want[0])
		}
		if got := lifecycle(ctx, tenantRow{Tenant: platformdomain.Tenant{CreatedAt: at}})[0].Detail; got != want[1] {
			t.Errorf("%s created=%q, want %q", tag, got, want[1])
		}
	}
}

// The signed-in account's locale wins over the cookie and the header, on the
// full document and the HTMX fragment; a tag the console does not offer is
// served in the closest supported language, or falls back to the cookie.
func TestAccountLocaleWinsOverCookieAndHeader(t *testing.T) {
	for _, test := range []struct {
		name, account, lang, admin string
	}{
		{name: "account", account: "es", lang: "es", admin: "Resumen"},
		{name: "regional account tag", account: "es-MX", lang: "es", admin: "Resumen"},
		{name: "british account tag", account: "en-GB", lang: "en", admin: "What needs you in this workspace"},
		{name: "latin american account tag", account: "es-419", lang: "es", admin: "Resumen"},
		{name: "unsupported account tag serves the default", account: "pt-BR", lang: "en", admin: "What needs you in this workspace"},
		{name: "no account choice", lang: "fr", admin: "Vue d'ensemble"},
	} {
		t.Run(test.name, func(t *testing.T) {
			auth, tenancy := ownerFakes()
			tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
			auth.identity.Locale = test.account
			handler := newTestHandler(auth, tenancy, true)
			cookies := []*http.Cookie{session(), {Name: localeCookieName, Value: "fr"}}
			admin := strings.ReplaceAll(test.admin, "'", "&#39;")
			full := localizedRequest(t, handler, "http://demo.localhost/admin", "en", false, cookies...)
			if body := full.Body.String(); full.Code != http.StatusOK || !strings.HasPrefix(body, `<!doctype html><html lang="`+test.lang+`">`) || !strings.Contains(body, admin) {
				t.Fatalf("admin status=%d body=%s", full.Code, body)
			}
			if got := full.Header().Get("Content-Language"); got != test.lang {
				t.Fatalf("Content-Language=%q", got)
			}
			fragment := localizedRequest(t, handler, "http://demo.localhost/admin", "en", true, cookies...)
			if body := fragment.Body.String(); strings.Contains(body, "<!doctype html>") || !strings.Contains(body, admin) || fragment.Header().Get("Content-Language") != test.lang {
				t.Fatalf("fragment=%s", body)
			}
		})
	}
}

func TestSignedInLocaleChoiceIsStoredOnTheAccount(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/locale", strings.NewReader("locale=es&return=%2Fadmin"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(session())
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	cookies := rec.Result().Cookies()
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/admin" || len(cookies) != 1 || cookies[0].Value != "es" {
		t.Fatalf("status=%d location=%q cookies=%v", rec.Code, rec.Header().Get("Location"), cookies)
	}
	if !slices.Equal(tenancy.locales, []string{"es"}) || tenancy.gotActor.TenantID != httpTenantID || tenancy.gotActor.UserID != httpUserID || tenancy.gotActor.RequestID == "" {
		t.Fatalf("locales=%v actor=%+v", tenancy.locales, tenancy.gotActor)
	}

	tenancy.localeErr = errors.New("database down")
	req = httptest.NewRequest(http.MethodPost, "http://demo.localhost/locale", strings.NewReader("locale=fr"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(session())
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("failed write: status=%d cookies=%v", rec.Code, rec.Result().Cookies())
	}
}

func TestSignedOutLocaleChoiceStaysInTheCookie(t *testing.T) {
	auth, tenancy := defaultFakes()
	rec := localeRequest(t, newTestHandler(auth, tenancy, true), "locale=fr", "")
	if rec.Code != http.StatusSeeOther || len(rec.Result().Cookies()) != 1 || tenancy.writes != 0 {
		t.Fatalf("status=%d cookies=%v writes=%d", rec.Code, rec.Result().Cookies(), tenancy.writes)
	}
}

// An account tag with no close supported language is served in the
// configured default, never in the cookie's or the header's language.
func TestUnsupportedAccountLocaleServesTheConfiguredDefault(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	auth.identity.Locale = "pt-BR"
	handler := NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Development: true, DefaultLocale: "es"})
	rec := localizedRequest(t, handler, "http://demo.localhost/admin", "fr", false, session(), &http.Cookie{Name: localeCookieName, Value: "fr"})
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Language") != "es" || !strings.Contains(rec.Body.String(), "Resumen") {
		t.Fatalf("status=%d Content-Language=%q", rec.Code, rec.Header().Get("Content-Language"))
	}
}

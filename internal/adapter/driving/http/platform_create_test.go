package httpadapter

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

type refusingPlatform struct {
	recordingPlatform
	err error
}

func (f *refusingPlatform) CreateTenant(context.Context, platformdomain.Actor, platformdomain.CreateTenant) (platformdomain.Tenant, error) {
	return platformdomain.Tenant{}, f.err
}

// createPost sends one step both ways and returns the full document. The fragment must
// hold the same page without the layout.
func createPost(t *testing.T, handler http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	send := func(fragment bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080"+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if fragment {
			req.Header.Set("HX-Request", "true")
		}
		req.AddCookie(&http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	full, fragment := send(false), send(true)
	if full.Code != fragment.Code || strings.Contains(fragment.Body.String(), "<!doctype html>") {
		t.Fatalf("POST %s fragment status=%d, full=%d", path, fragment.Code, full.Code)
	}
	return full
}

func hiddenValues(t *testing.T, body string) url.Values {
	t.Helper()
	values := url.Values{}
	for _, match := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		values.Add(match[1], match[2])
	}
	return values
}

func wantBody(t *testing.T, rec *httptest.ResponseRecorder, status int, wants ...string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status=%d, want %d: %s", rec.Code, status, rec.Body)
	}
	for _, want := range wants {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("body lacks %q", want)
		}
	}
}

func TestCreateTenantJourney(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &recordingPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	const secret = "owner@journey.test"

	step1 := url.Values{
		"step": {"1"}, "action": {"next"}, "name": {"Société Générale"}, "slug": {""},
		"legal_name": {"Société Générale SA"}, "country": {"fr"}, "registration_number": {"552120222"}, "external_reference": {"CRM-1"},
	}
	first := createPost(t, handler, "/platform/tenants/new", step1)
	wantBody(t, first, http.StatusOK, `name="owner_email"`, `name="contact_0_email"`, `name="contact_2_function"`, `action="/platform/tenants/new"`, `aria-current="step"`)
	carried := hiddenValues(t, first.Body.String())
	if carried.Get("slug") != "societe-generale" || carried.Get("legal_name") != "Société Générale SA" || carried.Get("step") != "2" {
		t.Fatalf("step 1 carried %v", carried)
	}

	step2 := carried
	step2.Set("action", "next")
	step2.Set("owner_email", secret)
	step2.Set("owner_name", "Ada")
	step2.Set("contact_0_email", "tech@journey.test")
	step2.Set("contact_0_name", "Tech")
	step2["contact_0_function"] = []string{"technical", "security"}
	second := createPost(t, handler, "/platform/tenants/new", step2)
	wantBody(t, second, http.StatusOK, `name="domain"`, `aria-describedby="domain-help"`)
	carried = hiddenValues(t, second.Body.String())
	if carried.Get("owner_email") != secret || !reflect.DeepEqual(carried["contact_0_function"], []string{"technical", "security"}) || carried.Get("name") != "Société Générale" {
		t.Fatalf("step 2 carried %v", carried)
	}

	step3 := carried
	step3.Set("action", "next")
	step3.Set("domain", "sg.example.test")
	third := createPost(t, handler, "/platform/tenants/new", step3)
	wantBody(t, third, http.StatusOK, `action="/platform/tenants"`, `formaction="/platform/tenants/new"`, "sg.example.test", "tech@journey.test", "CRM-1", secret)
	if platform.creates != 0 {
		t.Fatalf("created %d tenants before the last step", platform.creates)
	}
	// Typed values stay out of every URL the pages hold.
	for _, rec := range []*httptest.ResponseRecorder{first, second, third} {
		if regexp.MustCompile(`(href|action|formaction|hx-get)="[^"]*(journey\.test|Soci)`).MatchString(rec.Body.String()) {
			t.Fatal("a page puts typed data in a URL")
		}
	}

	final := hiddenValues(t, third.Body.String())
	req := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080/platform/tenants", strings.NewReader(final.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	created := httptest.NewRecorder()
	handler.ServeHTTP(created, req)
	if created.Code != http.StatusSeeOther || created.Header().Get("Location") != "/platform/tenants/"+httpTenantID+"?created=1&tab=provisioning" {
		t.Fatalf("status=%d location=%q", created.Code, created.Header().Get("Location"))
	}
	want := platformdomain.CreateTenant{
		Name: "Société Générale", Slug: "societe-generale", Domain: "sg.example.test", OwnerEmail: secret, OwnerName: "Ada",
		Record:   platformdomain.Record{LegalName: "Société Générale SA", Country: "fr", RegistrationNumber: "552120222", ExternalReference: "CRM-1"},
		Contacts: []platformdomain.NewContact{{Email: "tech@journey.test", DisplayName: "Tech", Functions: []string{"technical", "security"}}},
	}
	if platform.creates != 1 || !reflect.DeepEqual(platform.input, want) {
		t.Fatalf("creates=%d input=%+v", platform.creates, platform.input)
	}
}

// Back validates nothing and loses nothing, even what Next would refuse.
func TestCreateTenantBackKeepsWhatWasTyped(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &recordingPlatform{})
	form := url.Values{
		"step": {"2"}, "action": {"back"}, "name": {"Kept"}, "slug": {"kept"}, "owner_email": {"not-an-address"},
		"contact_1_email": {"half@typed.test"}, "contact_1_function": {"privacy"},
	}
	back := createPost(t, handler, "/platform/tenants/new", form)
	wantBody(t, back, http.StatusOK, `name="name"`, `value="Kept"`, `value="kept"`)
	carried := hiddenValues(t, back.Body.String())
	if carried.Get("owner_email") != "not-an-address" || carried.Get("contact_1_email") != "half@typed.test" || carried.Get("contact_1_function") != "privacy" || carried.Get("step") != "1" {
		t.Fatalf("back carried %v", carried)
	}
	// Back from the review shows the address step again, without creating anything.
	review := createPost(t, handler, "/platform/tenants/new", url.Values{"step": {"4"}, "action": {"back"}, "name": {"Kept"}, "domain": {"kept.example.test"}})
	wantBody(t, review, http.StatusOK, `name="domain"`, `value="kept.example.test"`)
	// A forged step stays inside the journey.
	wantBody(t, createPost(t, handler, "/platform/tenants/new", url.Values{"step": {"99"}, "action": {"back"}}), http.StatusOK, `name="domain"`)
	wantBody(t, createPost(t, handler, "/platform/tenants/new", url.Values{"step": {"-3"}, "action": {"back"}}), http.StatusOK, `name="name"`)
}

func TestCreateTenantStepRefusals(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &recordingPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	tests := []struct {
		name    string
		form    url.Values
		status  int
		message string
		stays   string
	}{
		{"no name", url.Values{"step": {"1"}, "slug": {"fine"}}, 400, "Enter a name", `name="name"`},
		{"name without a usable letter", url.Values{"step": {"1"}, "name": {"!!!"}}, 400, "Use lowercase letters", `name="name"`},
		{"bad address", url.Values{"step": {"1"}, "name": {"Fine"}, "slug": {"-"}}, 400, "Use lowercase letters", `name="name"`},
		{"address taken", url.Values{"step": {"1"}, "name": {"Demo"}}, 409, "already used", `value="demo"`},
		{"bad country", url.Values{"step": {"1"}, "name": {"Fine"}, "slug": {"fine"}, "country": {"france"}}, 400, "country", `name="name"`},
		{"bad owner address", url.Values{"step": {"2"}, "owner_email": {"nope"}}, 400, "address", `name="owner_email"`},
		{"contact without function", url.Values{"step": {"2"}, "owner_email": {"o@example.test"}, "contact_0_email": {"a@example.test"}}, 400, "function", `value="a@example.test"`},
		{"contact without address", url.Values{"step": {"2"}, "owner_email": {"o@example.test"}, "contact_0_function": {"privacy"}}, 400, "address", `name="contact_0_email"`},
		{"repeated contact", url.Values{"step": {"2"}, "owner_email": {"o@example.test"}, "contact_0_email": {"a@example.test"}, "contact_0_function": {"privacy"}, "contact_1_email": {"a@example.test"}, "contact_1_function": {"privacy"}}, 400, "different address", `name="contact_1_email"`},
		{"bad domain", url.Values{"step": {"3"}, "domain": {"not a host"}}, 400, "hostname", `value="not a host"`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.form.Set("action", "next")
			wantBody(t, createPost(t, handler, "/platform/tenants/new", test.form), test.status, test.message, test.stays, `role="alert"`)
		})
	}
	if platform.creates != 0 {
		t.Fatalf("a refused step created %d tenants", platform.creates)
	}
	// A suggestion that is taken is shown with the refusal, ready to change.
	if body := createPost(t, handler, "/platform/tenants/new", url.Values{"step": {"1"}, "action": {"next"}, "name": {"Demo"}}).Body.String(); !strings.Contains(body, `name="slug"`) {
		t.Fatal("the slug is not offered again")
	}
}

// A refusal at the very end returns to the step holding the refused field.
func TestCreateTenantFinalRefusalReturnsToTheStep(t *testing.T) {
	auth, tenancy := platformFakes()
	form := url.Values{"name": {"Kept"}, "slug": {"kept"}, "owner_email": {"owner@kept.test"}, "domain": {"kept.example.test"}, "contact_0_email": {"tech@kept.test"}, "contact_0_function": {"technical"}}
	tests := []struct {
		name    string
		err     error
		status  int
		message string
		stays   string
		carried string
	}{
		{"taken meanwhile", platformdomain.ErrConflict, http.StatusConflict, "already used", `name="name"`, "owner_email"},
		{"own address", platformdomain.ErrOwnAddress, http.StatusConflict, "your own address", `name="owner_email"`, "domain"},
		{"domain refused", &platformdomain.ValidationError{Field: "domain", Message: "x"}, http.StatusBadRequest, "hostname", `name="domain"`, "owner_email"},
		{"owner refused", &platformdomain.ValidationError{Field: "owner_email", Message: "x"}, http.StatusBadRequest, "address", `name="owner_email"`, "slug"},
		{"record refused", &platformdomain.ValidationError{Field: "country", Message: "x"}, http.StatusBadRequest, "country", `name="country"`, "domain"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := newStandaloneTestHandler(auth, tenancy, &refusingPlatform{err: test.err})
			rec := createPost(t, handler, "/platform/tenants", form)
			wantBody(t, rec, test.status, test.message, test.stays, `role="alert"`)
			if hiddenValues(t, rec.Body.String()).Get(test.carried) != form.Get(test.carried) {
				t.Fatalf("%s was lost", test.carried)
			}
		})
	}
	handler := newStandaloneTestHandler(auth, tenancy, &refusingPlatform{err: errors.New("database gone")})
	if rec := createPost(t, handler, "/platform/tenants", form); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "database gone") {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestSuggestSlug(t *testing.T) {
	for name, want := range map[string]string{
		"Société Générale":        "societe-generale",
		"  Acme & Co.  ":          "acme-co",
		"L'Oréal 2":               "l-oreal-2",
		"!!!":                     "",
		"":                        "",
		"日本":                      "",
		strings.Repeat("ab ", 40): strings.Repeat("ab-", 20) + "ab",
	} {
		got := suggestSlug(name)
		if got != want {
			t.Errorf("suggestSlug(%q)=%q, want %q", name, got, want)
		}
		if len(got) > 63 || strings.HasSuffix(got, "-") {
			t.Errorf("suggestSlug(%q)=%q is not an address", name, got)
		}
	}
}

// Creation stays closed when another system owns part of it, at each step as at the last.
func TestCreateTenantStepsFollowLocalBootstrap(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &recordingPlatform{}
	ownership := map[string]string{"tenant": "local", "tenant_domain": "local", "organization": "local", "member": "control_plane", "organization_membership": "local"}
	managed := NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: auth, Tenancy: tenancy, Platform: platform, Standalone: true, BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour, Ownership: ownership})
	form := url.Values{"step": {"1"}, "action": {"next"}, "name": {"Blocked"}, "slug": {"blocked"}}
	if rec := createPost(t, managed, "/platform/tenants/new", form); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), `name="owner_email"`) {
		t.Fatalf("managed step status=%d", rec.Code)
	}
	// Without the platform role, no step opens either.
	auth, tenancy = defaultFakes()
	if rec := createPost(t, newStandaloneTestHandler(auth, tenancy, platform), "/platform/tenants/new", form); rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), `name="owner_email"`) {
		t.Fatalf("step without the role status=%d", rec.Code)
	}
	if platform.creates != 0 {
		t.Fatalf("creates=%d", platform.creates)
	}
}

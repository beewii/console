package httpadapter

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

const otherOwnerID = "00000000-0000-0000-0000-000000000199"

func anotherOwner(status tenantdomain.Status) tenantdomain.Account {
	return tenantdomain.Account{TenantID: httpTenantID, UserID: otherOwnerID, Email: "other@example.test", DisplayName: "Other Owner", TenantRole: tenantdomain.TenantRoleOwner, Status: status}
}

func TestOwnPageOffersRemovalOnlyWithAnotherActiveOwner(t *testing.T) {
	const removal, note = `id="remove-own-owner"`, "You are the only active owner."
	own := "http://demo.localhost/admin/accounts/" + httpUserID
	tests := []struct {
		name  string
		other []tenantdomain.Account
		wants string
		lacks string
	}{
		{"alone", nil, note, removal},
		{"another owner is suspended", []tenantdomain.Account{anotherOwner(tenantdomain.StatusSuspended)}, note, removal},
		{"another active owner", []tenantdomain.Account{anotherOwner(tenantdomain.StatusActive)}, removal, note},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			auth, tenancy := ownerFakes()
			tenancy.accounts = append(tenancy.accounts, test.other...)
			handler := newTestHandler(auth, tenancy, true)
			expectPage(t, handler, own, http.StatusOK, test.wants)
			if strings.Contains(get(t, handler, own, false).Body.String(), test.lacks) {
				t.Fatalf("page holds %q", test.lacks)
			}
		})
	}
	// Someone else's page offers neither, and in managed mode nothing is offered at all.
	auth, tenancy := ownerFakes()
	tenancy.accounts = append(tenancy.accounts, anotherOwner(tenantdomain.StatusActive))
	body := get(t, newTestHandler(auth, tenancy, true), "http://demo.localhost/admin/accounts/"+otherOwnerID, false).Body.String()
	if strings.Contains(body, removal) || strings.Contains(body, note) {
		t.Fatal("another person's page offers the removal")
	}
	body = get(t, newTestHandlerWithConsole(auth, tenancy, true, false), own, false).Body.String()
	if strings.Contains(body, removal) || strings.Contains(body, note) {
		t.Fatal("a read-only page offers the removal")
	}
}

func TestOwnerRoleRedirects(t *testing.T) {
	tests := []struct {
		name, userID, body, location string
	}{
		{"removing one's own role leaves the admin pages", httpUserID, "tenant_role=member&return=/admin/accounts/" + httpUserID, "/"},
		{"keeping one's own role stays", httpUserID, "tenant_role=owner&return=/admin/accounts/" + httpUserID, "/admin/accounts/" + httpUserID},
		{"removing another's role stays", otherOwnerID, "tenant_role=member&return=/admin/accounts/" + otherOwnerID, "/admin/accounts/" + otherOwnerID},
		{"naming an owner announces the next step", otherOwnerID, "tenant_role=owner&return=" + url.QueryEscape("/admin/accounts/"+otherOwnerID+"?notice=owner-added"), "/admin/accounts/" + otherOwnerID + "?notice=owner-added"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			auth, tenancy := ownerFakes()
			rec := formRequest(t, newTestHandler(auth, tenancy, true), "/admin/accounts/"+test.userID+"/role", test.body)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != test.location {
				t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
			}
		})
	}
}

func TestOwnerRoleFormAndNotice(t *testing.T) {
	auth, tenancy := ownerFakes()
	member := anotherOwner(tenantdomain.StatusActive)
	member.TenantRole = tenantdomain.TenantRoleMember
	tenancy.accounts = append(tenancy.accounts, member)
	handler := newTestHandler(auth, tenancy, true)
	page := "http://demo.localhost/admin/accounts/" + otherOwnerID
	expectPage(t, handler, page, http.StatusOK, `name="return" value="/admin/accounts/`+otherOwnerID+`?notice=owner-added"`)
	expectPage(t, handler, page+"?notice=owner-added", http.StatusOK, "remove your own owner role", `href="/admin/accounts/`+httpUserID+`"`)
}

// The guard stays in the store: the page leads somewhere only for who can go there.
func TestLastOwnerPageLeadsToPeople(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.lastOwner = httpUserID
	handler := newTestHandler(auth, tenancy, true)
	rec := formRequest(t, handler, "/admin/accounts/"+httpUserID+"/status", "status=suspended")
	wantBody(t, rec, http.StatusConflict, `href="/admin/accounts"`, `href="/"`)
	for people, want := range map[bool]bool{true: true, false: false} {
		var page bytes.Buffer
		if err := lastOwnerMain(people).Render(context.Background(), &page); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(page.String(), `href="/admin/accounts"`); got != want {
			t.Errorf("people=%t link=%t", people, got)
		}
		if !strings.Contains(page.String(), `href="/"`) {
			t.Errorf("people=%t lacks the way home", people)
		}
	}
}

func TestAppointOwnerForm(t *testing.T) {
	const form = `action="/admin/organizations/main/members"`
	page := "http://demo.localhost/admin/organizations/main/members"
	account := func(id, name string, status tenantdomain.Status) tenantdomain.Account {
		return tenantdomain.Account{TenantID: httpTenantID, UserID: id, Email: id + "@example.test", DisplayName: name, TenantRole: tenantdomain.TenantRoleMember, Status: status}
	}
	const owner, member, outsider, suspended, lapsed = "owner-id", "member-id", "outsider-id", "suspended-id", "lapsed-id"
	fixtures := func() (*fakeAuth, *fakeTenancy) {
		auth, tenancy := ownerFakes()
		tenancy.accounts = []tenantdomain.Account{account(owner, "The Owner", tenantdomain.StatusActive), account(member, "The Member", tenantdomain.StatusActive), account(outsider, "The Outsider", tenantdomain.StatusActive), account(suspended, "The Suspended", tenantdomain.StatusSuspended), account(lapsed, "The Lapsed", tenantdomain.StatusActive)}
		tenancy.members = []tenantdomain.OrganizationMember{
			{UserID: owner, DisplayName: "The Owner", Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusActive},
			{UserID: member, DisplayName: "The Member", Role: tenantdomain.OrganizationRoleMember, Status: tenantdomain.StatusActive},
			{UserID: lapsed, DisplayName: "The Lapsed", Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusSuspended},
		}
		return auth, tenancy
	}
	auth, tenancy := fixtures()
	handler := newTestHandler(auth, tenancy, true)
	expectPage(t, handler, page, http.StatusOK, form, `<option value="member-id">`, `<option value="outsider-id">`, `<option value="lapsed-id">`, `name="role" value="owner"`)
	body := get(t, handler, page, false).Body.String()
	for _, excluded := range []string{`<option value="owner-id">`, `<option value="suspended-id">`} {
		if strings.Contains(body, excluded) {
			t.Errorf("offered %s", excluded)
		}
	}
	// Nobody to appoint: the page leads to where people are added.
	tenancy.accounts = tenancy.accounts[:1]
	expectPage(t, handler, page, http.StatusOK, "Nobody else can be appointed", `href="/admin/accounts"`)
	if strings.Contains(get(t, handler, page, false).Body.String(), `<select name="user_id"`) {
		t.Fatal("empty list offered")
	}
	// The form disappears when its route would refuse.
	auth, tenancy = fixtures()
	if strings.Contains(get(t, newTestHandlerWithConsole(auth, tenancy, true, false), page, false).Body.String(), `<select name="user_id"`) {
		t.Fatal("a read-only page offers the form")
	}
	tenancy.resolveOrganization.Status = tenantdomain.StatusSuspended
	if strings.Contains(get(t, newTestHandler(auth, tenancy, true), page, false).Body.String(), `<select name="user_id"`) {
		t.Fatal("a suspended organization offers the form")
	}
}

// The single-owner signal leads to the whole list, where a second owner can be chosen.
func TestSingleOwnerSignalLeadsToTheWholeList(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.membershipRole = tenantdomain.OrganizationRoleOwner
	tenancy.members = []tenantdomain.OrganizationMember{{UserID: httpUserID, DisplayName: "Ada Owner", Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusActive}}
	handler := newTestHandler(auth, tenancy, true)
	body := get(t, handler, "http://demo.localhost/o/main/overview", false).Body.String()
	link := regexp.MustCompile(`appoint a second owner\.[\s\S]*?href="([^"]*)"`).FindStringSubmatch(body)
	if link == nil || link[1] != "/o/main/members" {
		t.Fatalf("signal link=%v", link)
	}
}

type domainRecordingPlatform struct {
	fakePlatform
	domains []platformdomain.Domain
	writes  []platformdomain.Status
}

func (f *domainRecordingPlatform) TenantDomains(context.Context, platformdomain.Actor, string) ([]platformdomain.Domain, error) {
	return f.domains, nil
}

func (f *domainRecordingPlatform) SetDomainStatus(_ context.Context, _ platformdomain.Actor, _, _ string, status platformdomain.Status) error {
	f.writes = append(f.writes, status)
	return nil
}

func TestDomainSuspensionAsksForTheHostname(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &domainRecordingPlatform{domains: []platformdomain.Domain{
		{Hostname: "one.example.test", Status: platformdomain.StatusActive},
		{Hostname: "two.example.test", Status: platformdomain.StatusActive},
		{Hostname: "off.example.test", Status: platformdomain.StatusSuspended},
	}}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	tab := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "?tab=domains"
	cookie := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
	body := request(t, handler, http.MethodGet, tab, nil, cookie).Body.String()
	for _, want := range []string{`suspend-domain-0`, `suspend-domain-1`, `pattern="one\.example\.test"`, `name="confirm"`, `value="active"`, "Reactivate domain"} {
		if !strings.Contains(body, want) {
			t.Errorf("tab lacks %q", want)
		}
	}
	if strings.Contains(body, `suspend-domain-2`) {
		t.Error("a suspended domain offers the suspension")
	}
	post := func(hostname, form string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, "http://app.localhost:8080/platform/tenants/"+httpTenantID+"/domains/"+hostname+"/status", strings.NewReader(form))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Result()
	}
	refused := "/platform/tenants/" + httpTenantID + "?tab=domains&notice=domain-confirm"
	for _, form := range []string{"status=suspended", "status=suspended&confirm=two.example.test", "status=suspended&confirm=ONE.example.test"} {
		if res := post("one.example.test", form); res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != refused {
			t.Errorf("%s status=%d location=%q", form, res.StatusCode, res.Header.Get("Location"))
		}
	}
	if len(platform.writes) != 0 {
		t.Fatalf("writes=%v without a confirmation", platform.writes)
	}
	expectPlatformNotice := request(t, handler, http.MethodGet, "http://app.localhost:8080"+refused, nil, cookie)
	wantBody(t, expectPlatformNotice, http.StatusOK, "the confirmation did not match the hostname")
	done := "/platform/tenants/" + httpTenantID + "?tab=domains"
	if res := post("one.example.test", "status=suspended&confirm=one.example.test"); res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != done {
		t.Fatalf("status=%d location=%q", res.StatusCode, res.Header.Get("Location"))
	}
	// Reactivating restores service, so it asks for nothing.
	if res := post("off.example.test", "status=active"); res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != done {
		t.Fatalf("status=%d location=%q", res.StatusCode, res.Header.Get("Location"))
	}
	if len(platform.writes) != 2 || platform.writes[0] != platformdomain.StatusSuspended || platform.writes[1] != platformdomain.StatusActive {
		t.Fatalf("writes=%v", platform.writes)
	}
}

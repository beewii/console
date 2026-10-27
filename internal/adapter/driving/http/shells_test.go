package httpadapter

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

const otherUserID = "00000000-0000-0000-0000-000000000105"

func get(t *testing.T, handler http.Handler, rawURL string, fragment bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, rawURL, nil)
	req.AddCookie(session())
	if fragment {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// expectPage checks one shell page as a full document and as an HTMX fragment.
func expectPage(t *testing.T, handler http.Handler, rawURL string, status int, wants ...string) {
	t.Helper()
	for _, fragment := range []bool{false, true} {
		rec := get(t, handler, rawURL, fragment)
		body := rec.Body.String()
		if rec.Code != status || strings.Contains(body, "<!doctype html>") == fragment || !strings.Contains(body, `id="main-content"`) {
			t.Fatalf("GET %s fragment=%t status=%d", rawURL, fragment, rec.Code)
		}
		for _, want := range wants {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s fragment=%t lacks %q", rawURL, fragment, want)
			}
		}
	}
}

func organizationManagerFakes(role tenantdomain.OrganizationRole) (*fakeAuth, *fakeTenancy) {
	auth, tenancy := defaultFakes()
	tenancy.membershipRole = role
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	tenancy.members = []tenantdomain.OrganizationMember{
		{UserID: httpUserID, Email: "ada@example.com", DisplayName: "Ada", Role: role, Status: tenantdomain.StatusActive},
		{UserID: otherUserID, Email: "grace@example.com", DisplayName: "Grace", Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusActive},
		{UserID: "00000000-0000-0000-0000-000000000106", Email: "linus@example.com", Role: tenantdomain.OrganizationRoleMember, Status: tenantdomain.StatusActive},
	}
	return auth, tenancy
}

func TestOrganizationPagesForAnAdmin(t *testing.T) {
	auth, tenancy := organizationManagerFakes(tenantdomain.OrganizationRoleAdmin)
	handler := newTestHandler(auth, tenancy, true)
	expectPage(t, handler, "http://demo.localhost/o/main/overview", http.StatusOK, "This organization has a single owner", `href="/o/main/members"`)
	expectPage(t, handler, "http://demo.localhost/o/main/members", http.StatusOK, `action="/o/main/members"`, `href="/o/main/members/new"`, "(you)")
	body := get(t, handler, "http://demo.localhost/o/main/members", false).Body.String()
	// An admin edits members inline, never an owner, never itself, and never
	// offers the owner role.
	if strings.Contains(body, `id="role-`+otherUserID+`"`) || strings.Contains(body, `id="role-`+httpUserID+`"`) || !strings.Contains(body, `id="role-00000000-0000-0000-0000-000000000106"`) || strings.Contains(body, `<option value="owner"`) {
		t.Fatal("inline role controls ignore the admin's limits")
	}
	expectPage(t, handler, "http://demo.localhost/o/main/members/"+otherUserID, http.StatusOK, "Only an owner can change another owner.")
	if rec := get(t, handler, "http://demo.localhost/o/main/members/00000000-0000-0000-0000-000000000199", false); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown member status=%d", rec.Code)
	}
	tenancy.events = []tenantdomain.Event{{ActorUserID: httpUserID, Action: tenantdomain.EventMembershipRoleChanged, SubjectType: tenantdomain.SubjectOrganizationMembership, SubjectID: tenancy.resolveOrganization.ID + ":" + otherUserID}}
	expectPage(t, handler, "http://demo.localhost/o/main/activity", http.StatusOK, "Ada changed the role of Grace in Main")
}

func TestOrganizationPagesRefuseAPlainMember(t *testing.T) {
	auth, tenancy := organizationManagerFakes(tenantdomain.OrganizationRoleMember)
	handler := newTestHandler(auth, tenancy, true)
	for _, path := range []string{"/o/main/overview", "/o/main/members", "/o/main/members/new", "/o/main/members/" + otherUserID, "/o/main/activity"} {
		if rec := get(t, handler, "http://demo.localhost"+path, false); rec.Code != http.StatusForbidden {
			t.Errorf("GET %s status=%d", path, rec.Code)
		}
	}
}

// A role change returns with the previous role so it can be undone through the
// same route.
func TestRoleChangeOffersUndo(t *testing.T) {
	auth, tenancy := organizationManagerFakes(tenantdomain.OrganizationRoleOwner)
	handler := newTestHandler(auth, tenancy, true)
	rec := formRequest(t, handler, "/o/main/members", "user_id=00000000-0000-0000-0000-000000000106&role=admin&status=active&previous_role=member")
	location := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || location != "/o/main/members?changed=00000000-0000-0000-0000-000000000106&previous=member" {
		t.Fatalf("status=%d location=%q", rec.Code, location)
	}
	body := get(t, handler, "http://demo.localhost"+location, false).Body.String()
	if !strings.Contains(body, "Undo") || !strings.Contains(body, `<input type="hidden" name="role" value="member">`) {
		t.Fatal("no undo offered")
	}
	// A forged previous role is not echoed back.
	if body := get(t, handler, "http://demo.localhost/o/main/members?changed=00000000-0000-0000-0000-000000000106&previous=root", false).Body.String(); strings.Contains(body, "Undo") {
		t.Fatal("undo offered for an unknown role")
	}
}

// Adding a member looks up one exact address; a miss names the owners to ask
// and never lists accounts.
func TestAddMemberLooksUpOneExactAddress(t *testing.T) {
	auth, tenancy := organizationManagerFakes(tenantdomain.OrganizationRoleAdmin)
	handler := newTestHandler(auth, tenancy, true)
	tenancy.candidate = tenantdomain.Account{UserID: "00000000-0000-0000-0000-000000000107", Email: "new@example.com", DisplayName: "New Person", Status: tenantdomain.StatusActive}
	expectPage(t, handler, "http://demo.localhost/o/main/members/new?email=new%40example.com", http.StatusOK, "New Person", `value="00000000-0000-0000-0000-000000000107"`, "Add to Main")
	tenancy.candidate = tenantdomain.Account{UserID: otherUserID, Email: "grace@example.com", Status: tenantdomain.StatusActive}
	expectPage(t, handler, "http://demo.localhost/o/main/members/new?email=grace%40example.com", http.StatusOK, "Already a member of Main")
	tenancy.candidateErr, tenancy.owners = tenantdomain.ErrNotFound, []tenantdomain.Person{{UserID: otherUserID, DisplayName: "Grace"}}
	expectPage(t, handler, "http://demo.localhost/o/main/members/new?email=nobody%40example.com", http.StatusOK, "No account uses nobody@example.com", "Owners of Main: Grace")
	tenancy.candidateErr = &tenantdomain.ValidationError{Field: "email", Message: "bad"}
	expectPage(t, handler, "http://demo.localhost/o/main/members/new?email=nope", http.StatusBadRequest, "Enter a complete email address.")
}

func TestYourAccessExplainsEachOrganization(t *testing.T) {
	auth, tenancy := organizationManagerFakes(tenantdomain.OrganizationRoleMember)
	tenancy.accountTeams = []tenantdomain.AccountTeam{{OrganizationSlug: "main", TeamName: "Platform"}}
	tenancy.owners = []tenantdomain.Person{{DisplayName: "Grace"}, {}}
	handler := newTestHandler(auth, tenancy, true)
	expectPage(t, handler, "http://demo.localhost/account/access", http.StatusOK, "Main", "Teams: ", "Platform", "Managed by: ", "Grace, 1 unnamed owner", "Workspace member")
	expectPage(t, handler, "http://demo.localhost/account", http.StatusOK, "ada@example.com", "identity provider")
}

func TestSearchReturnsOnlyManagedPeople(t *testing.T) {
	auth, tenancy := organizationManagerFakes(tenantdomain.OrganizationRoleAdmin)
	handler := newTestHandler(auth, tenancy, true)
	body := get(t, handler, "http://demo.localhost/search?q=grac", true).Body.String()
	if !strings.Contains(body, `data-href="/o/main/members/`+otherUserID+`"`) || strings.Contains(body, "linus") || strings.Contains(body, "<!doctype html>") {
		t.Fatalf("admin search=%s", body)
	}
	if body := get(t, handler, "http://demo.localhost/search?q=g", true).Body.String(); strings.Contains(body, "cmdk-item") {
		t.Fatal("one character searched")
	}
	member, memberTenancy := organizationManagerFakes(tenantdomain.OrganizationRoleMember)
	if body := get(t, newTestHandler(member, memberTenancy, true), "http://demo.localhost/search?q=grac", true).Body.String(); strings.Contains(body, "grace") {
		t.Fatal("a member searched people")
	}
}

func TestPersonPageAndAccessEmailResend(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.accounts = append(tenancy.accounts, tenantdomain.Account{UserID: otherUserID, Email: "grace@example.com", DisplayName: "Grace", Status: tenantdomain.StatusActive, AccessEmail: tenantdomain.AccessEmailFailed})
	tenancy.memberships = []tenantdomain.OrganizationMembership{{OrganizationID: tenancy.resolveOrganization.ID, UserID: otherUserID, Role: tenantdomain.OrganizationRoleAdmin, Status: tenantdomain.StatusActive}}
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	tenancy.accountTeams = []tenantdomain.AccountTeam{{OrganizationSlug: "main", OrganizationName: "Main", TeamName: "Platform"}}
	handler := newTestHandler(auth, tenancy, true)
	expectPage(t, handler, "http://demo.localhost/admin/accounts/"+otherUserID, http.StatusOK,
		"Grace", "Main", "Teams: Platform", "Resend access email", "Suspend Grace?", "Loses access to Main (admin)", "Leaves the team Platform in Main")
	// The viewer's own page offers no change to itself.
	if body := get(t, handler, "http://demo.localhost/admin/accounts/"+httpUserID, false).Body.String(); strings.Contains(body, `/admin/accounts/`+httpUserID+`/status"`) {
		t.Fatal("own account offered a status change")
	}
	rec := formRequest(t, handler, "/admin/accounts/"+otherUserID+"/access-email", "")
	if rec.Code != http.StatusSeeOther || len(tenancy.requeued) != 1 || tenancy.requeued[0] != otherUserID {
		t.Fatalf("requeue status=%d requeued=%v", rec.Code, tenancy.requeued)
	}
	expectPage(t, handler, "http://demo.localhost/admin/accounts?status=email-failed", http.StatusOK, "Grace", "Failed")
}

func TestBulkActionReportsEachPerson(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.accounts = append(tenancy.accounts, tenantdomain.Account{UserID: otherUserID, Email: "grace@example.com", DisplayName: "Grace", Status: tenantdomain.StatusActive})
	tenancy.lastOwner = httpUserID
	handler := newTestHandler(auth, tenancy, true)
	rec := formRequest(t, handler, "/admin/accounts/bulk", "action=suspend&user_id="+httpUserID+"&user_id="+otherUserID)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "Not changed: this is the last owner.") || !strings.Contains(body, "Grace") || tenancy.writes != 1 {
		t.Fatalf("status=%d writes=%d", rec.Code, tenancy.writes)
	}
	if rec := formRequest(t, handler, "/admin/accounts/bulk", "action=delete&user_id="+otherUserID); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown action status=%d", rec.Code)
	}
}

func TestAddPeopleReviewsThenApplies(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	// The existing owner's membership in Main is suspended: Add people
	// reactivates it rather than skipping it.
	tenancy.memberships = []tenantdomain.OrganizationMembership{{OrganizationID: tenancy.resolveOrganization.ID, UserID: httpUserID, Role: tenantdomain.OrganizationRoleMember, Status: tenantdomain.StatusSuspended}}
	var created []string
	creator := &accountCreatingResolver{tenancyResolver: tenancy, createAccount: func(_ context.Context, _ tenantdomain.Actor, email string, role tenantdomain.TenantRole) (tenantdomain.Account, error) {
		created = append(created, email)
		return tenantdomain.Account{UserID: "00000000-0000-0000-0000-000000000108", Email: email, TenantRole: role}, nil
	}}
	handler := NewHandler(Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: auth, Tenancy: creator, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, TenantConsoleWrites: true, Development: true})
	expectPage(t, handler, "http://demo.localhost/admin/accounts/new", http.StatusOK, `name="emails"`, `name="organization" value="main"`)
	form := url.Values{"emails": {"New@Example.com, owner@example.test\nbad"}, "tenant_role": {"member"}, "organization": {"main"}, "role_main": {"admin"}, "step": {"review"}}
	review := formRequest(t, handler, "/admin/accounts/new", form.Encode())
	if review.Code != http.StatusOK || !strings.Contains(review.Body.String(), "Not valid addresses: bad") || len(created) != 0 {
		t.Fatalf("invalid review status=%d", review.Code)
	}
	form.Set("emails", "New@Example.com, owner@example.test")
	review = formRequest(t, handler, "/admin/accounts/new", form.Encode())
	if !strings.Contains(review.Body.String(), "1 new account will be created") || !strings.Contains(review.Body.String(), "owner@example.test") || len(created) != 0 {
		t.Fatalf("review=%s", review.Body)
	}
	form.Set("step", "apply")
	apply := formRequest(t, handler, "/admin/accounts/new", form.Encode())
	if apply.Code != http.StatusOK || len(created) != 1 || created[0] != "new@example.com" || !strings.Contains(apply.Body.String(), "Account created, access email queued; added to Main") || !strings.Contains(apply.Body.String(), "Already had an account; added to Main") || tenancy.writes != 2 {
		t.Fatalf("apply status=%d created=%v writes=%d", apply.Code, created, tenancy.writes)
	}
	// An active membership keeps its role and is not written again.
	tenancy.writes = 0
	tenancy.memberships[0].Status = tenantdomain.StatusActive
	form.Set("emails", "owner@example.test")
	if again := formRequest(t, handler, "/admin/accounts/new", form.Encode()); !strings.Contains(again.Body.String(), "Already had an account") || strings.Contains(again.Body.String(), "added to Main") || tenancy.writes != 0 {
		t.Fatalf("active membership rewritten: writes=%d", tenancy.writes)
	}
}

func TestAccessReviewAndActivity(t *testing.T) {
	auth, tenancy := ownerFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	tenancy.memberships = []tenantdomain.OrganizationMembership{{OrganizationID: tenancy.resolveOrganization.ID, UserID: httpUserID, Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusActive}}
	tenancy.events = []tenantdomain.Event{{ActorUserID: httpUserID, Action: tenantdomain.EventAccountCreated, SubjectType: tenantdomain.SubjectAccount, SubjectID: httpUserID}}
	handler := newTestHandler(auth, tenancy, true)
	expectPage(t, handler, "http://demo.localhost/admin/access?role=owner", http.StatusOK, `<th scope="row"`, "Ada Owner", "owner")
	expectPage(t, handler, "http://demo.localhost/admin/audit?type=account", http.StatusOK, "Ada Owner created an account for Ada Owner")
	if body := get(t, handler, "http://demo.localhost/admin/audit?type=team", false).Body.String(); strings.Contains(body, "created an account") {
		t.Fatal("kind filter ignored")
	}
}

func TestPlatformTenantPagesAndTypedConfirmation(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRole: "admin:platform"}
	platform := &statusPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	expectPage(t, handler, base, http.StatusOK, "Lifecycle", "Created", "Suspend Demo?", `name="confirm"`, "Members, organizations, quotas, and application content are not shown here.", `action="/platform/tenants/`+httpTenantID+`/access-email"`)
	// The resend follows the first owner's account, not the tenant: once they
	// have signed in it is not offered.
	platform.signedIn = true
	if body := get(t, handler, base, false).Body.String(); strings.Contains(body, "/access-email") {
		t.Fatal("resend offered after the first owner signed in")
	}
	expectPage(t, handler, base+"?tab=domains", http.StatusOK, "demo.localhost", "Suspend domain")
	expectPage(t, handler, base+"?tab=activity", http.StatusOK, "Tenant created")
	// The provisioning section polls itself while it is not settled.
	if body := get(t, handler, base+"/provisioning", true).Body.String(); !strings.HasPrefix(strings.TrimSpace(body), `<section id="tenant-provisioning"`) {
		t.Fatalf("provisioning fragment=%s", body)
	}
	rec := request(t, handler, http.MethodPost, base+"/status", strings.NewReader("status=suspended&confirm=wrong"), session())
	if rec.Code != http.StatusSeeOther || !strings.HasSuffix(rec.Header().Get("Location"), "notice=confirm") || platform.statuses != 0 {
		t.Fatalf("mismatched confirmation status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	rec = request(t, handler, http.MethodPost, base+"/status", strings.NewReader("status=suspended&confirm=demo"), session())
	if rec.Code != http.StatusSeeOther || platform.statuses != 1 {
		t.Fatalf("confirmed status=%d statuses=%d", rec.Code, platform.statuses)
	}
	// Reactivation needs no confirmation.
	if rec := request(t, handler, http.MethodPost, base+"/status", strings.NewReader("status=active"), session()); rec.Code != http.StatusSeeOther || platform.statuses != 2 {
		t.Fatalf("reactivation status=%d", rec.Code)
	}
	if body := get(t, handler, "http://app.localhost:8080/platform/search?q=dem", true).Body.String(); !strings.Contains(body, `data-href="/platform/tenants/`+httpTenantID+`"`) {
		t.Fatalf("platform search=%s", body)
	}
}

func TestPlatformRefusalNamesThePermission(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301"}
	handler := newStandaloneTestHandler(auth, tenancy, fakePlatform{})
	for _, path := range []string{"/platform", "/platform/tenants", "/platform/tenants/" + httpTenantID, "/platform/applications", "/platform/search?q=demo"} {
		rec := get(t, handler, "http://app.localhost:8080"+path, false)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "admin:platform") || !strings.Contains(rec.Body.String(), "Return to my workspace") {
			t.Errorf("GET %s status=%d", path, rec.Code)
		}
	}
}

// statusPlatform counts tenant status writes.
type statusPlatform struct {
	fakePlatform
	statuses int
	signedIn bool
}

func (p *statusPlatform) InitialEmail(context.Context, platformdomain.Actor, string) (platformdomain.InitialEmail, error) {
	return platformdomain.InitialEmail{UserID: httpUserID, Status: "sent", AccountActive: true, SignedIn: p.signedIn}, nil
}

func (p *statusPlatform) SetTenantStatus(context.Context, platformdomain.Actor, string, platformdomain.Status) error {
	p.statuses++
	return nil
}

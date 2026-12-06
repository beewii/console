package httpadapter

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// teamPlatform records the team acts and answers them with actErr.
type teamPlatform struct {
	fakePlatform
	acts                     []string
	email, role, principalID string
	actErr                   error
}

func (p *teamPlatform) AddMember(_ context.Context, _ platformdomain.Actor, email, role string) error {
	p.acts, p.email, p.role = append(p.acts, "add"), email, role
	return p.actErr
}
func (p *teamPlatform) ChangeMemberRole(_ context.Context, _ platformdomain.Actor, principalID, role string) error {
	p.acts, p.principalID, p.role = append(p.acts, "role"), principalID, role
	return p.actErr
}
func (p *teamPlatform) RevokeMember(_ context.Context, _ platformdomain.Actor, principalID, email string) error {
	p.acts, p.principalID, p.email = append(p.acts, "revoke"), principalID, email
	return p.actErr
}

func postTeam(t *testing.T, handler http.Handler, path, form string, fragment bool) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080"+path, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(session())
	if fragment {
		req.Header.Set("HX-Request", "true")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestPlatformTeamPageNamesMembersAndSources(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &teamPlatform{})
	expectPage(t, handler, "http://app.localhost:8080/platform/team", http.StatusOK,
		"root@example.com", "operator@example.com", "Managed by the identity provider", "Granted in the console",
		"Granted by root@example.com", "> Pending</span>", "Last sign-in 1 Dec 09:00 UTC", "Access journal",
		"operator@example.com was granted a role in the console", "by root@example.com",
		`action="/platform/team"`, `action="/platform/team/`+httpMemberID+`/role"`, `action="/platform/team/`+httpMemberID+`/revoke"`,
		`href="/platform/team"`)
	body := get(t, handler, "http://app.localhost:8080/platform/team", false).Body.String()
	// A grant from the identity provider is read-only.
	if strings.Contains(body, "/platform/team/"+httpIdPAdmin) {
		t.Fatal("the page offers to change an identity provider grant")
	}
	if !strings.Contains(body, `value="admin:platform"`) {
		t.Fatal("an administrator is not offered the administrator role")
	}
	// The browser must submit any stored address as typed.
	confirm := regexp.MustCompile(`<input[^>]*name="confirm"[^>]*>`).FindString(body)
	if confirm == "" || !strings.Contains(confirm, `type="text"`) || strings.Contains(confirm, "maxlength") {
		t.Fatalf("confirm input=%q", confirm)
	}
}

func TestGrantorLabelTellsAGoneGrantorFromOneWithoutAddress(t *testing.T) {
	ctx := englishContext(t)
	for _, test := range []struct {
		grant platformdomain.Grant
		want  string
	}{
		{platformdomain.Grant{GrantedBy: "root@example.com"}, "root@example.com"},
		{platformdomain.Grant{}, "a member without an address"},
		{platformdomain.Grant{GrantorGone: true}, "a former member"},
	} {
		if got := grantorLabel(ctx, test.grant); got != test.want {
			t.Fatalf("%+v: got %q", test.grant, got)
		}
	}
}

func TestPlatformTeamFollowsPermissions(t *testing.T) {
	access := roleAccess{
		"reader":   {platformdomain.PermissionTeamRead},
		"manager":  {platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage},
		"operator": {platformdomain.PermissionTenantsRead},
	}
	forms := []string{`action="/platform/team"`, `/role"`, `/revoke"`}
	for _, fragment := range []bool{false, true} {
		// A reader sees the team and no form.
		auth, tenancy := staffFakes("reader")
		handler := newStaffHandler(auth, tenancy, access, &fakePluginHost{})
		response := serve(handler, platformRequest(http.MethodGet, "/platform/team", nil, fragment))
		assertDocumentShape(t, response, fragment)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "operator@example.com") {
			t.Fatalf("reader fragment=%v: status %d", fragment, response.Code)
		}
		for _, form := range forms {
			if strings.Contains(response.Body.String(), form) {
				t.Fatalf("reader fragment=%v is offered %s", fragment, form)
			}
		}
		// A manager below the administrator is offered the operator role only.
		auth.identity.PlatformRoles = []string{"manager"}
		body := serve(handler, platformRequest(http.MethodGet, "/platform/team", nil, fragment)).Body.String()
		if !strings.Contains(body, `value="operator:platform"`) || strings.Contains(body, `value="admin:platform"`) {
			t.Fatalf("manager fragment=%v: roles offered wrongly", fragment)
		}
		// Without team.read, the page is refused and the navigation hides it.
		auth.identity.PlatformRoles = []string{"operator"}
		response = serve(handler, platformRequest(http.MethodGet, "/platform/team", nil, fragment))
		if response.Code != http.StatusForbidden {
			t.Fatalf("operator fragment=%v: status %d", fragment, response.Code)
		}
		if body := serve(handler, platformRequest(http.MethodGet, "/platform/tenants", nil, fragment)).Body.String(); strings.Contains(body, `href="/platform/team"`) {
			t.Fatalf("operator fragment=%v: the navigation links the team", fragment)
		}
	}
	// A viewer who may only read the team lands on it.
	auth, tenancy := staffFakes("reader")
	handler := newStaffHandler(auth, tenancy, access, &fakePluginHost{})
	if response := serve(handler, platformRequest(http.MethodGet, "/platform", nil, false)); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/platform/team" {
		t.Fatalf("landing: status %d location %q", response.Code, response.Header().Get("Location"))
	}
}

func TestPlatformTeamActs(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &teamPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	for _, test := range []struct {
		path, form, act, notice, shown string
	}{
		{"/platform/team", "email=new%40example.com&role=operator%3Aplatform", "add", "member-added", "The member is added."},
		{"/platform/team/" + httpMemberID + "/role", "role=admin%3Aplatform", "role", "role-changed", "The role is changed."},
		{"/platform/team/" + httpMemberID + "/revoke", "confirm=operator%40example.com", "revoke", "member-revoked", "The console access is revoked."},
	} {
		for _, fragment := range []bool{false, true} {
			platform.acts = nil
			rec := postTeam(t, handler, test.path, test.form, fragment)
			if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/platform/team?notice="+test.notice {
				t.Fatalf("%s fragment=%v: status=%d location=%q", test.act, fragment, rec.Code, rec.Header().Get("Location"))
			}
			if len(platform.acts) != 1 || platform.acts[0] != test.act {
				t.Fatalf("%s acts=%v", test.act, platform.acts)
			}
		}
		expectPage(t, handler, "http://app.localhost:8080/platform/team?notice="+test.notice, http.StatusOK, test.shown)
	}
	postTeam(t, handler, "/platform/team", "email=new%40example.com&role=operator%3Aplatform", false)
	if platform.email != "new@example.com" || platform.role != platformdomain.RoleOperator {
		t.Fatalf("add received email=%q role=%q", platform.email, platform.role)
	}
	postTeam(t, handler, "/platform/team/"+httpMemberID+"/revoke", "confirm=operator%40example.com", false)
	if platform.principalID != httpMemberID || platform.email != "operator@example.com" {
		t.Fatalf("revoke received principal=%q email=%q", platform.principalID, platform.email)
	}
}

func TestPlatformTeamRefusalsExplainThemselves(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &teamPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	for _, test := range []struct {
		err     error
		code    int
		message string
	}{
		{&platformdomain.ValidationError{Field: "email"}, http.StatusBadRequest, "Enter a complete email address."},
		{&platformdomain.ValidationError{Field: "role"}, http.StatusBadRequest, "Choose a role."},
		{&platformdomain.ValidationError{Field: "confirm"}, http.StatusBadRequest, "Nothing was revoked."},
		{platformdomain.ErrLastAdmin, http.StatusConflict, "last administrator"},
		{platformdomain.ErrConflict, http.StatusConflict, "already holds a role granted in the console"},
		{platformdomain.ErrRefused, http.StatusConflict, "Change it there."},
	} {
		platform.actErr = test.err
		for _, path := range []string{"/platform/team", "/platform/team/" + httpMemberID + "/role", "/platform/team/" + httpMemberID + "/revoke"} {
			for _, fragment := range []bool{false, true} {
				rec := postTeam(t, handler, path, "email=typed%40example.com&role=operator%3Aplatform&confirm=x%40example.com", fragment)
				body := rec.Body.String()
				assertDocumentShape(t, rec, fragment)
				if rec.Code != test.code || !strings.Contains(body, `role="alert"`) || !strings.Contains(body, test.message) {
					t.Fatalf("%s err=%v fragment=%v: status=%d", path, test.err, fragment, rec.Code)
				}
				if path == "/platform/team" && !strings.Contains(body, `value="typed@example.com"`) {
					t.Fatalf("err=%v lost what was typed", test.err)
				}
			}
		}
	}
	platform.actErr = platformdomain.ErrNotFound
	if rec := postTeam(t, handler, "/platform/team/"+httpMemberID+"/role", "role=operator%3Aplatform", false); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown member status=%d", rec.Code)
	}
	// A refused permission may mean the actor was just demoted: the refusal
	// shows no roster.
	platform.actErr = platformdomain.ErrForbidden
	for _, fragment := range []bool{false, true} {
		rec := postTeam(t, handler, "/platform/team", "email=typed%40example.com&role=admin%3Aplatform", fragment)
		assertDocumentShape(t, rec, fragment)
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "operator@example.com") || strings.Contains(rec.Body.String(), "typed@example.com") {
			t.Fatalf("forbidden fragment=%v: status=%d", fragment, rec.Code)
		}
	}
}

func TestPlatformTeamActsLogNoAddress(t *testing.T) {
	var logs bytes.Buffer
	auth, tenancy := platformFakes()
	platform := &teamPlatform{actErr: errors.New("store failed")}
	handler := NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(&logs, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: platform, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, Standalone: true, Development: true})
	if rec := postTeam(t, handler, "/platform/team", "email=private%40example.com&role=operator%3Aplatform", false); rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d", rec.Code)
	}
	if !strings.Contains(logs.String(), "change platform team") || strings.Contains(logs.String(), "private") {
		t.Fatalf("logs: %s", logs.String())
	}
}

func TestPlatformTeamIsNotServedOnATenantHost(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &teamPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	if rec := request(t, handler, http.MethodGet, "http://demo.localhost/platform/team", nil, session()); rec.Code != http.StatusNotFound {
		t.Fatalf("tenant host status=%d", rec.Code)
	}
	if rec := request(t, handler, http.MethodPost, "http://demo.localhost/platform/team", strings.NewReader("email=new%40example.com&role=operator%3Aplatform"), session()); rec.Code == http.StatusSeeOther || len(platform.acts) != 0 {
		t.Fatalf("tenant host act status=%d acts=%v", rec.Code, platform.acts)
	}
}

// An act on one's own grant may close every platform page: it lands on the
// workspace choice.
func TestPlatformTeamActOnOwnGrantLandsOnThePlatform(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &teamPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	self := auth.identity.PrincipalID
	for _, path := range []string{"/platform/team/" + self + "/role", "/platform/team/" + self + "/revoke"} {
		if rec := postTeam(t, handler, path, "role=operator%3Aplatform&confirm=me%40example.com", false); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/tenants" {
			t.Fatalf("%s: status=%d location=%q", path, rec.Code, rec.Header().Get("Location"))
		}
	}
}

func TestTeamEventActorNamesWhoActed(t *testing.T) {
	ctx := englishContext(t)
	for _, test := range []struct {
		event platformdomain.TeamEvent
		want  string
	}{
		{platformdomain.TeamEvent{Action: "platform_member.configured", Unattributed: true}, "by the console"},
		{platformdomain.TeamEvent{Action: platformdomain.ActionMemberGranted, Unattributed: true}, "by a former member"},
		{platformdomain.TeamEvent{Action: platformdomain.ActionMemberGranted, Actor: "root@example.com"}, "by root@example.com"},
		{platformdomain.TeamEvent{Action: "platform_member.idp_granted"}, "by a member without an address"},
	} {
		if got := teamEventActor(ctx, test.event); got != test.want {
			t.Fatalf("%+v: got %q", test.event, got)
		}
	}
}

func TestTeamEventSentenceNamesTheSubject(t *testing.T) {
	ctx := englishContext(t)
	for _, test := range []struct {
		event platformdomain.TeamEvent
		want  string
	}{
		{platformdomain.TeamEvent{Action: platformdomain.ActionMemberRevoked, Subject: "a@example.com"}, "The console role of a@example.com was revoked"},
		{platformdomain.TeamEvent{Action: platformdomain.ActionMemberRevoked, SubjectGone: true}, "The console role of a former member was revoked"},
		{platformdomain.TeamEvent{Action: "platform_member.idp_granted"}, "The identity provider gave a member without an address a role"},
	} {
		if got := teamEventSentence(ctx, test.event); got != test.want {
			t.Fatalf("%+v: got %q", test.event, got)
		}
	}
}

// addresslessPlatform lists a provisioned member without an address.
type addresslessPlatform struct{ teamPlatform }

func (*addresslessPlatform) Team(context.Context, platformdomain.Actor) ([]platformdomain.Member, error) {
	return []platformdomain.Member{{PrincipalID: httpIdPAdmin, Grants: []platformdomain.Grant{{Source: platformdomain.SourceIdP, Role: platformdomain.RoleOperator}}}}, nil
}

func TestPlatformTeamShowsAMemberWithoutAnAddress(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &addresslessPlatform{})
	expectPage(t, handler, "http://app.localhost:8080/platform/team", http.StatusOK, "a member without an address", "Managed by the identity provider")
}

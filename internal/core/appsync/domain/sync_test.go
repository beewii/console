package domain

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

var testApp = App{ID: "xolo", PublicURL: "https://Xolo.example.com"}

func paths(writes []Write) []string {
	result := make([]string, len(writes))
	for i, write := range writes {
		result[i] = write.Path
	}
	return result
}

func TestPlanOrdersParentsAndActiveOwnersFirst(t *testing.T) {
	snapshot := TenantSnapshot{
		ID: "t1", Slug: "acme", Name: "Acme", Status: "active", DomainStatuses: []string{"active"},
		Organizations: []Organization{{ID: "o1", Slug: "home", Name: "Home", Status: "active"}},
		Members: []Member{
			{ID: "m-old", Email: "old@acme.test", TenantRole: "owner", Status: "suspended"},
			{ID: "m-member", Email: "member@acme.test", TenantRole: "member", Status: "active"},
			{ID: "m-new", Email: "new@acme.test", DisplayName: "New Owner", TenantRole: "owner", Status: "active"},
		},
		Memberships: []Membership{
			{OrganizationID: "o1", MemberID: "m-old", Role: "owner", Status: "deleted"},
			{OrganizationID: "o1", MemberID: "m-new", Role: "owner", Status: "active"},
		},
		Teams:           []Team{{OrganizationID: "o1", ID: "team1", Slug: "platform", Name: "Platform", Status: "suspended"}},
		TeamMemberships: []TeamMembership{{OrganizationID: "o1", TeamID: "team1", MemberID: "m-new", Status: "active"}},
	}
	writes := Plan(snapshot, testApp, Hosts{})
	want := []string{
		"/v1/tenants/t1",
		"/v1/tenants/t1/domains/acme.xolo.example.com",
		"/v1/tenants/t1/organizations/o1",
		"/v1/tenants/t1/members/m-new",
		"/v1/tenants/t1/members/m-old",
		"/v1/tenants/t1/members/m-member",
		"/v1/tenants/t1/organizations/o1/members/m-new",
		"/v1/tenants/t1/organizations/o1/members/m-old",
		"/v1/tenants/t1/organizations/o1/teams/team1",
		"/v1/tenants/t1/organizations/o1/teams/team1/members/m-new",
	}
	if fmt.Sprint(paths(writes)) != fmt.Sprint(want) {
		t.Fatalf("paths = %v\nwant    %v", paths(writes), want)
	}
	if body := writes[3].Body; body["display_name"] != "New Owner" || body["email"] != "new@acme.test" || body["tenant_role"] != "owner" || body["status"] != "active" {
		t.Errorf("owner body = %v", body)
	}
	if _, ok := writes[5].Body["display_name"]; ok {
		t.Error("an empty display name must be omitted")
	}
	if writes[7].Body["status"] != "suspended" {
		t.Error("a deleted membership must be sent as suspended")
	}
	if body := writes[8].Body; body["slug"] != "platform" || body["name"] != "Platform" || body["status"] != "suspended" || len(body) != 3 {
		t.Errorf("team body = %v", body)
	}
	if body := writes[9].Body; body["status"] != "active" || len(body) != 1 {
		t.Errorf("team membership body = %v", body)
	}
	for _, write := range writes {
		if _, ok := write.Body["identity"]; ok {
			t.Fatal("identity must never be sent")
		}
	}
}

func TestPlanDomainStatus(t *testing.T) {
	for name, tt := range map[string]struct {
		tenant  string
		console []string
		want    string
	}{
		"no console domain":               {"active", nil, "active"},
		"one active":                      {"active", []string{"suspended", "active"}, "active"},
		"all suspended":                   {"active", []string{"suspended", "suspended"}, "suspended"},
		"suspended tenant, active domain": {"suspended", []string{"active"}, "active"},
		"deleted tenant, active domain":   {"deleted", []string{"active"}, "suspended"},
		"deleted tenant, no domain":       {"deleted", nil, "suspended"},
	} {
		writes := Plan(TenantSnapshot{ID: "t1", Slug: "acme", Status: tt.tenant, DomainStatuses: tt.console}, testApp, Hosts{})
		if got := writes[1].Body["status"]; got != tt.want {
			t.Errorf("%s: domain status = %q, want %q", name, got, tt.want)
		}
		if tt.tenant != "active" && writes[0].Body["status"] != "suspended" {
			t.Errorf("%s: a tenant that is not active must be sent as suspended", name)
		}
	}
}

func TestDeletedTenantSuspendsEveryHostname(t *testing.T) {
	writes := Plan(TenantSnapshot{ID: "t1", Slug: "acme", Status: "deleted", DomainStatuses: []string{"active"}}, testApp, Hosts{Previous: []string{"old.xolo.example.com"}})
	for _, write := range writes[1:3] {
		if write.Body["status"] != "suspended" {
			t.Errorf("%s = %v, want suspended", write.Path, write.Body)
		}
	}
}

func TestPlanSuspendsAHostWhoseConsoleDomainsWereAllDeleted(t *testing.T) {
	for name, tt := range map[string]struct {
		console []string
		had     bool
		want    string
	}{
		"every console domain deleted": {nil, true, "suspended"},
		"never had a console domain":   {nil, false, "active"},
		"a console domain added again": {[]string{"active"}, true, "active"},
	} {
		writes := Plan(TenantSnapshot{ID: "t1", Slug: "acme", Status: "active", DomainStatuses: tt.console, HadConsoleDomain: tt.had}, testApp, Hosts{})
		if got := writes[1].Body["status"]; got != tt.want {
			t.Errorf("%s: domain status = %q, want %q", name, got, tt.want)
		}
	}
}

func TestPlanSuspendsPreviousHostnames(t *testing.T) {
	writes := Plan(TenantSnapshot{ID: "t1", Slug: "renamed", Status: "active"}, testApp, Hosts{Previous: []string{"acme.xolo.example.com", "renamed.xolo.example.com"}})
	want := []string{"/v1/tenants/t1", "/v1/tenants/t1/domains/renamed.xolo.example.com", "/v1/tenants/t1/domains/acme.xolo.example.com"}
	if fmt.Sprint(paths(writes)) != fmt.Sprint(want) {
		t.Fatalf("paths = %v\nwant    %v", paths(writes), want)
	}
	if writes[1].Body["status"] != "active" || writes[2].Body["status"] != "suspended" {
		t.Fatalf("bodies = %v %v", writes[1].Body, writes[2].Body)
	}
}

// chatApp calls xolo through a service binding.
var chatApp = App{ID: "chat", PublicURL: "https://chat.example.com", Bindings: []Binding{{ServiceID: "xolo", PublicURL: "http://Xolo.localhost:13002", APIPath: "/api/v1", Audience: "xolo"}}}

func TestPlanWritesBindingsAfterTheDomains(t *testing.T) {
	snapshot := TenantSnapshot{ID: "t1", Slug: "acme", Name: "Acme", Status: "active", DomainStatuses: []string{"active"},
		Organizations: []Organization{{ID: "o1", Slug: "home", Name: "Home", Status: "active"}}}
	writes := Plan(snapshot, chatApp, Hosts{Previous: []string{"old.chat.example.com"}})
	want := []string{
		"/v1/tenants/t1",
		"/v1/tenants/t1/domains/acme.chat.example.com",
		"/v1/tenants/t1/domains/old.chat.example.com",
		"/v1/tenants/t1/service-bindings/xolo",
		"/v1/tenants/t1/organizations/o1",
	}
	if fmt.Sprint(paths(writes)) != fmt.Sprint(want) {
		t.Fatalf("paths = %v\nwant    %v", paths(writes), want)
	}
	if body := writes[3].Body; fmt.Sprint(body) != fmt.Sprint(map[string]string{"endpoint": "http://acme.xolo.localhost:13002/api/v1", "audience": "xolo", "status": "active"}) {
		t.Errorf("binding body = %v", body)
	}
	if got := paths(Plan(snapshot, testApp, Hosts{})); slices.ContainsFunc(got, func(path string) bool { return strings.Contains(path, "service-bindings") }) {
		t.Errorf("an application without bindings got %v", got)
	}
}

func TestBindingEndpoint(t *testing.T) {
	for _, tt := range []struct {
		binding Binding
		want    string
	}{
		{Binding{PublicURL: "https://xolo.example.com", APIPath: "/api/v1"}, "https://acme.xolo.example.com/api/v1"},
		{Binding{PublicURL: "http://Xolo.localhost:13002", APIPath: "/api/v1"}, "http://acme.xolo.localhost:13002/api/v1"},
		{Binding{PublicURL: "https://xolo.example.com:8443", APIPath: "/"}, "https://acme.xolo.example.com:8443/"},
		{Binding{PublicURL: "https://xolo.example.com", APIPath: "/api/service%2Bname/v1"}, "https://acme.xolo.example.com/api/service%2Bname/v1"},
	} {
		if got := BindingEndpoint("acme", tt.binding); got != tt.want {
			t.Errorf("BindingEndpoint(%+v) = %q, want %q", tt.binding, got, tt.want)
		}
	}
}

func TestPlanBindingStatus(t *testing.T) {
	for name, tt := range map[string]struct {
		tenant  string
		console []string
		want    string
	}{
		"active tenant and host":   {"active", []string{"active"}, "active"},
		"no console domain":        {"active", nil, "active"},
		"suspended tenant":         {"suspended", []string{"active"}, "suspended"},
		"deleted tenant":           {"deleted", []string{"active"}, "suspended"},
		"suspended console domain": {"active", []string{"suspended"}, "suspended"},
	} {
		writes := Plan(TenantSnapshot{ID: "t1", Slug: "acme", Status: tt.tenant, DomainStatuses: tt.console}, chatApp, Hosts{})
		if got := writes[2].Body["status"]; writes[2].Path != "/v1/tenants/t1/service-bindings/xolo" || got != tt.want {
			t.Errorf("%s: %s status = %q, want %q", name, writes[2].Path, got, tt.want)
		}
	}
}

func TestStaleSuspendsABindingNoLongerDeclared(t *testing.T) {
	snapshot := TenantSnapshot{ID: "t1", Slug: "acme", Status: "active"}
	held := []Resource{
		{Path: "/v1/tenants/t1/service-bindings/xolo", ID: "xolo", Representation: map[string]string{"endpoint": "http://acme.xolo.localhost:13002/api/v1", "audience": "xolo", "status": "active"}},
		{Path: "/v1/tenants/t1/service-bindings/search", ID: "search", Representation: map[string]string{"endpoint": "https://acme.search.example/v1", "audience": "search", "status": "active"}},
	}
	writes := Stale(snapshot, chatApp, held)
	if fmt.Sprint(paths(writes)) != "[/v1/tenants/t1/service-bindings/search]" {
		t.Fatalf("paths = %v", paths(writes))
	}
	if body := writes[0].Body; body["endpoint"] != "https://acme.search.example/v1" || body["audience"] != "search" || body["status"] != "suspended" || len(body) != 3 {
		t.Errorf("binding body = %v", body)
	}
}

func TestAppWide(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{&RequestError{Code: "connection_failed"}, true},
		{&RequestError{Code: "rate_limited", Status: http.StatusTooManyRequests}, true},
		{ErrIncompatible, true},
		{errors.New("read tenant snapshot: scan failed"), false},
		{&RequestError{Code: "http_503", Status: http.StatusServiceUnavailable}, false},
		{&RequestError{Code: "parent_not_found", Status: http.StatusNotFound}, false},
	} {
		if got := AppWide(tt.err); got != tt.want {
			t.Errorf("AppWide(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
}

func TestStaleSuspendsActiveResourcesTheConsoleNoLongerHas(t *testing.T) {
	snapshot := TenantSnapshot{ID: "t1", Slug: "acme", Status: "active",
		Organizations: []Organization{{ID: "o1", Status: "active"}},
		Memberships:   []Membership{{OrganizationID: "o1", MemberID: "kept", Role: "member", Status: "active"}},
	}
	held := []Resource{
		{Path: "/v1/tenants/t1/organizations/o1/members/kept", ID: "kept", Representation: map[string]string{"role": "member", "status": "active"}},
		{Path: "/v1/tenants/t1/organizations/o1/members/removed", ID: "removed", Representation: map[string]string{"role": "owner", "status": "active"}},
		{Path: "/v1/tenants/t1/organizations/o1/members/already", ID: "already", Representation: map[string]string{"role": "member", "status": "suspended"}},
		{Path: "/v1/tenants/t1/organizations/o1/teams/gone", ID: "gone", Representation: map[string]string{"slug": "ops", "name": "Ops", "status": "active"}},
		{Path: "/v1/tenants/t1/organizations/o1/teams/gone/members/m1", ID: "m1", Representation: map[string]string{"status": "active"}},
	}
	writes := Stale(snapshot, testApp, held)
	want := []string{
		"/v1/tenants/t1/organizations/o1/members/removed",
		"/v1/tenants/t1/organizations/o1/teams/gone",
		"/v1/tenants/t1/organizations/o1/teams/gone/members/m1",
	}
	if fmt.Sprint(paths(writes)) != fmt.Sprint(want) {
		t.Fatalf("paths = %v\nwant    %v", paths(writes), want)
	}
	if body := writes[0].Body; body["role"] != "owner" || body["status"] != "suspended" || len(body) != 2 {
		t.Errorf("membership body = %v", body)
	}
	if body := writes[1].Body; body["slug"] != "ops" || body["name"] != "Ops" || body["status"] != "suspended" {
		t.Errorf("team body = %v", body)
	}
	if held[1].Representation["status"] != "active" {
		t.Error("Stale must not modify the held representation")
	}
}

func TestCollections(t *testing.T) {
	for _, tt := range []struct {
		got  Collection
		want Collection
	}{
		{MembershipCollection("t1", "o1"), Collection{Path: "/v1/tenants/t1/organizations/o1/members", KeyField: "member_id", Fields: []string{"role", "status"}}},
		{TeamCollection("t1", "o1"), Collection{Path: "/v1/tenants/t1/organizations/o1/teams", KeyField: "team_id", Fields: []string{"slug", "name", "status"}}},
		{OrganizationCollection("t1"), Collection{Path: "/v1/tenants/t1/organizations", KeyField: "organization_id", Fields: []string{"slug", "name", "status"}}},
		{MemberCollection("t1"), Collection{Path: "/v1/tenants/t1/members", KeyField: "member_id", Fields: []string{"email", "tenant_role", "status"}, Optional: []string{"display_name", "locale"}}},
		{TeamMembershipCollection("t1", "o1", "team1"), Collection{Path: "/v1/tenants/t1/organizations/o1/teams/team1/members", KeyField: "member_id", Fields: []string{"status"}}},
		{BindingCollection("t1"), Collection{Path: "/v1/tenants/t1/service-bindings", KeyField: "service_id", NamedKey: true, Fields: []string{"endpoint", "audience", "status"}}},
	} {
		if fmt.Sprintf("%+v", tt.got) != fmt.Sprintf("%+v", tt.want) {
			t.Errorf("collection = %+v, want %+v", tt.got, tt.want)
		}
	}
}

func TestTransient(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want bool
	}{
		{&RequestError{Code: "connection_failed"}, true},
		{&RequestError{Code: "timeout"}, true},
		{&RequestError{Code: "tls_failed"}, true},
		{&RequestError{Code: "invalid_response"}, false},
		{&RequestError{Code: "response_too_large"}, false},
		{&RequestError{Code: "invalid_destination"}, false},
		{&RequestError{Code: "rate_limited", Status: http.StatusTooManyRequests}, true},
		{&RequestError{Code: "http_503", Status: http.StatusServiceUnavailable}, true},
		{&RequestError{Code: "parent_not_found", Status: http.StatusNotFound}, true},
		{&RequestError{Code: "invalid_representation", Status: http.StatusBadRequest}, false},
		{&RequestError{Code: "client_certificate_rejected", Status: http.StatusForbidden}, false},
		{&RequestError{Code: "last_owner", Status: http.StatusConflict}, false},
		{fmt.Errorf("wrapped: %w", ErrIncompatible), true},
		{errors.New("database down"), true},
	} {
		if got := Transient(tt.err); got != tt.want {
			t.Errorf("Transient(%v) = %v, want %v", tt.err, got, tt.want)
		}
	}
	if RetryAfterOf(&RequestError{RetryAfter: 3 * time.Second}) != 3*time.Second || RetryAfterOf(errors.New("x")) != 0 {
		t.Error("RetryAfterOf")
	}
}

func TestStatusOf(t *testing.T) {
	at := time.Date(2026, 10, 9, 20, 15, 0, 0, time.UTC)
	app := App{ID: "chat", Name: "Chat"}
	if s := StatusOf(app, TenantSync{}, false, TenantObservation{}, ObservationProgress{}); s.State != SyncPending || s.AppName != "Chat" {
		t.Errorf("missing = %+v", s)
	}
	if s := StatusOf(app, TenantSync{SyncedAt: at}, true, TenantObservation{}, ObservationProgress{}); s.State != SyncSynced || !s.SyncedAt.Equal(at) {
		t.Errorf("synced = %+v", s)
	}
	if s := StatusOf(app, TenantSync{SyncedAt: at, ErrorCode: "last_owner"}, true, TenantObservation{}, ObservationProgress{}); s.State != SyncError || s.ErrorCode != "last_owner" {
		t.Errorf("error = %+v", s)
	}
	if s := StatusOf(app, TenantSync{AttemptedAt: at}, true, TenantObservation{}, ObservationProgress{}); s.State != SyncPending {
		t.Errorf("attempted only = %+v", s)
	}
}

func TestStaleLeavesTheChildrenOfAnOrganizationThatIsNotActive(t *testing.T) {
	snapshot := TenantSnapshot{ID: "t1", Slug: "acme", Status: "active", Organizations: []Organization{
		{ID: "live", Status: "active"}, {ID: "paused", Status: "suspended"},
	}}
	base := "/v1/tenants/t1/organizations/"
	active := map[string]string{"role": "owner", "status": "active"}
	held := []Resource{
		{Path: base + "purged", ID: "purged", Representation: map[string]string{"slug": "old", "name": "Old", "status": "active"}},
		{Path: base + "purged/members/last-owner", ID: "last-owner", Representation: active},
		{Path: base + "paused/members/removed", ID: "removed", Representation: active},
		{Path: base + "live/members/removed", ID: "removed", Representation: active},
	}
	want := []string{base + "purged", base + "live/members/removed"}
	if got := paths(Stale(snapshot, testApp, held)); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("paths = %v\nwant    %v", got, want)
	}
}

func TestStatusOfReadinessAndDrift(t *testing.T) {
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	app := App{ID: "chat", Name: "Chat"}
	synced := TenantSync{SyncedAt: at, CompletedAt: at.Add(time.Second)}
	observed := TenantObservation{LastEventType: "tenant.created.v1", LastEventAt: at, ObservedAt: at.Add(2 * time.Second)}
	if s := StatusOf(app, synced, true, observed, ObservationProgress{}); s.Ready || s.LastEventType != "tenant.created.v1" {
		t.Errorf("an event read back without a caught-up horizon = %+v", s)
	}
	drifted := observed
	drifted.ExternalAt = at.Add(time.Minute)
	if s := StatusOf(app, synced, true, drifted, ObservationProgress{}); !s.Drift {
		t.Errorf("external change after the sync = %+v", s)
	}
	if s := StatusOf(app, TenantSync{SyncedAt: at.Add(time.Hour)}, true, drifted, ObservationProgress{}); s.Drift {
		t.Errorf("a later sync clears the drift: %+v", s)
	}
}

func TestReadinessNeedsAHorizonPastTheEndOfTheSync(t *testing.T) {
	readAt := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	completed := readAt.Add(5 * time.Second)
	app := App{ID: "chat", Name: "Chat"}
	synced := TenantSync{SyncedAt: readAt, CompletedAt: completed}
	started := readAt.Add(-time.Hour)
	for name, tt := range map[string]struct {
		record   TenantSync
		progress ObservationProgress
		ready    bool
	}{
		"horizon after the writes":                        {synced, ObservationProgress{Until: completed.Add(time.Second), RestartedAt: started}, true},
		"horizon during the writes":                       {synced, ObservationProgress{Until: readAt.Add(time.Second), RestartedAt: started}, false},
		"horizon before the snapshot":                     {synced, ObservationProgress{Until: readAt.Add(-time.Second), RestartedAt: started}, false},
		"no horizon yet":                                  {synced, ObservationProgress{RestartedAt: started}, false},
		"observation restarted after the sync":            {synced, ObservationProgress{Until: completed.Add(time.Hour), RestartedAt: completed.Add(time.Minute)}, false},
		"sync recorded before completion times were kept": {TenantSync{SyncedAt: readAt}, ObservationProgress{Until: completed.Add(time.Hour), RestartedAt: started}, false},
	} {
		if s := StatusOf(app, tt.record, true, TenantObservation{}, tt.progress); s.Ready != tt.ready {
			t.Errorf("%s: ready = %v, want %v", name, s.Ready, tt.ready)
		}
	}
}

func TestRequestIDs(t *testing.T) {
	id := NewRequestID()
	if !ValidRequestID(id) || id == NewRequestID() {
		t.Fatalf("request ID %q", id)
	}
	for _, invalid := range []string{"", "0123456789ABCDEF0123456789ABCDEF", "0123456789abcdef", "not-hex-not-hex-not-hex-not-hexx"} {
		if ValidRequestID(invalid) {
			t.Errorf("%q accepted", invalid)
		}
	}
}

func TestNoDriftBeforeTheFirstSuccessfulSync(t *testing.T) {
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	observation := TenantObservation{LastEventType: "member.updated.v1", LastEventAt: at, ObservedAt: at, ExternalAt: at}
	if s := StatusOf(App{ID: "chat"}, TenantSync{}, false, observation, ObservationProgress{}); s.Drift {
		t.Fatalf("status = %+v", s)
	}
}

func TestPlanSendsMemberLocaleOnlyToApplicationsThatCarryIt(t *testing.T) {
	snapshot := TenantSnapshot{ID: "t1", Slug: "acme", Name: "Acme", Status: "active",
		Members: []Member{{ID: "m1", Email: "ada@acme.test", Locale: "fr", TenantRole: "owner", Status: "active"}, {ID: "m2", Email: "bob@acme.test", TenantRole: "member", Status: "active"}}}
	draft2 := Plan(snapshot, testApp, Hosts{})
	if _, sent := draft2[2].Body["locale"]; sent || draft2[2].Path != "/v1/tenants/t1/members/m1" {
		t.Fatalf("draft.2 member = %+v", draft2[2])
	}
	app := testApp
	app.MemberLocale = true
	draft3 := Plan(snapshot, app, Hosts{})
	if draft3[2].Body["locale"] != "fr" {
		t.Fatalf("draft.3 member = %+v", draft3[2])
	}
	if _, sent := draft3[3].Body["locale"]; sent {
		t.Fatalf("empty locale sent: %+v", draft3[3])
	}
}

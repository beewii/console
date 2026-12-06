package httpadapter

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

// permissionRoutes are the tenant routes of example: the console, a billing
// part of it under its own permission, member pages and an anonymous page.
var permissionRoutes = []pluginsdk.Route{
	{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.manage"},
	{Prefix: "/billing", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.billing"},
	{Prefix: "/app", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessMember, Permission: "example.use"},
	{Prefix: "/app/reports", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessMember, Permission: "example.reports"},
	{Prefix: "/public", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAnonymous},
}

// permissionDefaults grant every permission to every role, so the fake grants
// alone decide.
var permissionDefaults = []pluginsdk.Permission{
	{Key: "example.manage", DefaultRoles: allRoles},
	{Key: "example.billing", DefaultRoles: allRoles},
	{Key: "example.use", DefaultRoles: allRoles},
	{Key: "example.reports", DefaultRoles: allRoles},
}

var allRoles = []string{"tenant:owner", "tenant:member", "organization:owner", "organization:admin", "organization:member", "admin:platform"}

func permissionHost(port uint32) *fakePluginHost {
	return &fakePluginHost{target: PluginTarget{Port: port, Token: "s3cret", Routes: permissionRoutes, Permissions: permissionDefaults}}
}

func TestPluginConsoleChecksTheRoutePermission(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := ownerFakes()
	grants := &fakePluginGrants{grants: map[string][]string{"tenant:owner": {"example.manage", "example.undeclared", "other.manage"}}}
	handler := newPluginGrantsHandler(auth, tenancy, permissionHost(upstream.port(t)), grants)

	for _, fragment := range []bool{false, true} {
		for path, want := range map[string]int{
			"/plugins/example/":                http.StatusOK,
			"/plugins/example/settings":        http.StatusOK,
			"/plugins/example/billing":         http.StatusForbidden,
			"/plugins/example/billing/invoice": http.StatusForbidden,
			"/plugins/example/billings":        http.StatusOK,
			// Member and anonymous routes are not served in the console.
			"/plugins/example/app":         http.StatusNotFound,
			"/plugins/example/app/reports": http.StatusNotFound,
			"/plugins/example/public":      http.StatusNotFound,
		} {
			before := upstream.count()
			response := serve(handler, pluginRequest(http.MethodGet, path, nil, fragment))
			if response.Code != want {
				t.Fatalf("fragment=%v %s: status %d, want %d", fragment, path, response.Code, want)
			}
			if want != http.StatusOK {
				assertDocumentShape(t, response, fragment)
				if upstream.count() != before {
					t.Fatalf("%s: a refused request reached the plugin", path)
				}
			}
		}
	}
	// The plugin learns the declared keys granted to the owner, never a key
	// of another plugin or one its process does not declare, nor a forged
	// header.
	forged := pluginRequest(http.MethodGet, "/plugins/example/", nil, false)
	forged.Header.Set("X-Plugin-Permissions", "example.billing")
	forged.Header.Set("X-Plugin-Organization-Id", "forged")
	if response := serve(handler, forged); response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	received := upstream.requests[len(upstream.requests)-1]
	if got := received.Header.Get("X-Plugin-Permissions"); got != "example.manage" || received.Header.Get("X-Plugin-Organization-Id") != "" {
		t.Fatalf("permissions=%q organization=%q", got, received.Header.Get("X-Plugin-Organization-Id"))
	}
	if asked := grants.asked[len(grants.asked)-1]; !reflect.DeepEqual(asked, []string{"tenant:owner"}) {
		t.Fatalf("roles asked = %v", asked)
	}

	// Grants are read on every request: a grant given or taken between two
	// requests to the same process decides the next one.
	grants.set("tenant:owner", "example.manage", "example.billing")
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/billing", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("granted billing: status %d", response.Code)
	}
	if got := upstream.requests[len(upstream.requests)-1].Header.Get("X-Plugin-Permissions"); got != "example.billing,example.manage" {
		t.Fatalf("permissions = %q", got)
	}
	grants.set("tenant:owner")
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("revoked console: status %d", response.Code)
	}

	// A failed lookup grants nothing and reaches no plugin.
	grants.err = errors.New("database down")
	before := upstream.count()
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusInternalServerError || upstream.count() != before {
		t.Fatalf("failed lookup: status %d", response.Code)
	}
}

func TestPluginConsoleFollowsTheLiveRoutes(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := ownerFakes()
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}}
	grants := &fakePluginGrants{grants: map[string][]string{"tenant:owner": {"example.manage"}}}
	handler := newPluginGrantsHandler(auth, tenancy, host, grants)
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/settings", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	// A process restarted under a new permission for the same path needs it;
	// one that declares no route serves nothing.
	host.target.Routes = []pluginsdk.Route{{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.admin"}}
	host.target.Permissions = []pluginsdk.Permission{{Key: "example.admin", DefaultRoles: allRoles}, {Key: "example.manage", DefaultRoles: allRoles}}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/settings", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("new permission: status %d", response.Code)
	}
	host.target.Routes, host.target.Permissions = []pluginsdk.Route{}, nil
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/settings", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("no route: status %d", response.Code)
	}
	// A key the live process no longer declares grants nothing, nor one it
	// no longer grants the role by default, whatever another replica stored.
	host.target.Routes, host.target.Permissions = exampleRoutes, []pluginsdk.Permission{}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/settings", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("undeclared key: status %d", response.Code)
	}
	host.target.Permissions = []pluginsdk.Permission{{Key: "example.manage", DefaultRoles: []string{"tenant:member"}}}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/settings", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("role no longer a default: status %d", response.Code)
	}
	host.target.Permissions = []pluginsdk.Permission{{Key: "example.manage", DefaultRoles: []string{"tenant:member", "tenant:owner"}}}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/settings", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("role a default again: status %d", response.Code)
	}
}

// A path a plugin could split otherwise than the host matched it is refused
// on signed-in mounts too. An escaped slash passes while the decoded path and
// the escaped segments a router such as ServeMux splits lead to one route.
func TestPluginConsoleRefusesResplittablePaths(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := ownerFakes()
	// The owner holds billing only: an escaped slash must not let a router
	// dispatch /billing%2Fx to the root, which needs example.manage.
	grants := &fakePluginGrants{grants: map[string][]string{"tenant:owner": {"example.billing"}}}
	handler := newPluginGrantsHandler(auth, tenancy, permissionHost(upstream.port(t)), grants)
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/billing/x", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("billing: status %d", response.Code)
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/billing/a%2Fb", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("escaped slash inside billing: status %d", response.Code)
	}
	grants.set("tenant:owner", "example.manage")
	for _, path := range []string{"/plugins/example/billing%2Fx", "/plugins/example/x%252Fbilling", "/plugins/example/x%5Cbilling", "/plugins/example/%2e%2e%2Fbilling"} {
		if response := serve(handler, pluginRequest(http.MethodGet, path, nil, false)); response.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", path, response.Code)
		}
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/items/a%2Fb", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("escaped slash: status %d", response.Code)
	}
	if upstream.count() != 3 {
		t.Fatalf("upstream requests = %d, want 3", upstream.count())
	}
	grants.set("tenant:owner", "example.billing")
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/billing%2Fx", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("billing%%2Fx with billing only: status %d", response.Code)
	}
}

func TestMemberPluginPages(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = string(tenantdomain.TenantRoleMember)
	grants := &fakePluginGrants{grants: map[string][]string{
		"organization:member": {"example.use"},
		"organization:admin":  {"example.use", "example.reports"},
	}}
	handler := newPluginGrantsHandler(auth, tenancy, permissionHost(upstream.port(t)), grants)

	for _, fragment := range []bool{false, true} {
		for path, want := range map[string]int{
			"/o/main/plugins/example/app":          http.StatusOK,
			"/o/main/plugins/example/app/x":        http.StatusOK,
			"/o/main/plugins/example/app/reports":  http.StatusForbidden,
			"/o/main/plugins/example/":             http.StatusNotFound,
			"/o/main/plugins/example/billing":      http.StatusNotFound,
			"/o/main/plugins/example/public":       http.StatusNotFound,
			"/o/other/plugins/example/app":         http.StatusNotFound,
			"/o/main/plugins/missing/app":          http.StatusNotFound,
			"/o/main/plugins/example/app/%2e%2e/x": http.StatusNotFound,
		} {
			before := upstream.count()
			response := serve(handler, pluginRequest(http.MethodGet, path, nil, fragment))
			if response.Code != want {
				t.Fatalf("fragment=%v %s: status %d, want %d", fragment, path, response.Code, want)
			}
			if want != http.StatusOK {
				assertDocumentShape(t, response, fragment)
				if upstream.count() != before {
					t.Fatalf("%s: a refused request reached the plugin", path)
				}
			}
		}
	}
	if response := serve(handler, pluginRequest(http.MethodPost, "/o/main/plugins/example/app/save", strings.NewReader("a=1"), false)); response.Code != http.StatusOK {
		t.Fatalf("POST: status %d", response.Code)
	}
	received := upstream.requests[len(upstream.requests)-1]
	for header, want := range map[string]string{
		"X-Plugin-Tenant-Id":       httpTenantID,
		"X-Plugin-User-Id":         httpUserID,
		"X-Plugin-Organization-Id": tenancy.resolveOrganization.ID,
		"X-Plugin-Permissions":     "example.use",
		"X-Plugin-Base-Path":       "/o/main/plugins/example/",
		"X-Plugin-Principal-Id":    "",
	} {
		if got := received.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	if received.URL.Path != "/app/save" {
		t.Fatalf("path = %q", received.URL.Path)
	}
	if asked := grants.asked[len(grants.asked)-1]; !reflect.DeepEqual(asked, []string{"tenant:member", "organization:member"}) {
		t.Fatalf("roles asked = %v", asked)
	}

	// The organization role of this membership decides: an admin of the
	// organization opens the reports, and so does an owner granted them.
	tenancy.membershipRole = tenantdomain.OrganizationRoleAdmin
	if response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/example/app/reports", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("organization admin: status %d", response.Code)
	}
	tenancy.membershipRole = tenantdomain.OrganizationRoleOwner
	before := upstream.count()
	if response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/example/app/reports", nil, false)); response.Code != http.StatusForbidden || upstream.count() != before {
		t.Fatalf("organization owner without the grant: status %d", response.Code)
	}
	grants.set("organization:owner", "example.reports", "example.use")
	if response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/example/app/reports", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("organization owner: status %d", response.Code)
	}
	if asked := grants.asked[len(grants.asked)-1]; !reflect.DeepEqual(asked, []string{"tenant:member", "organization:owner"}) {
		t.Fatalf("roles asked = %v", asked)
	}
	// The tenant role counts too, and a stored value that is no role grants
	// nothing.
	tenancy.membershipRole = tenantdomain.OrganizationRole("guest")
	grants.set("tenant:owner", "example.use")
	auth.identity.TenantRole = "owner"
	if response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/example/app", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("tenant owner: status %d", response.Code)
	}
	auth.identity.TenantRole = "superuser"
	if response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/example/app", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("unknown roles: status %d", response.Code)
	}
	// A user without the membership gets the 404 of a plugin page, never
	// cached, a tenant owner included, and a signed-out visitor signs in.
	auth.identity.TenantRole = "owner"
	tenancy.resolveErr = tenantdomain.ErrNotFound
	for _, fragment := range []bool{false, true} {
		response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/example/app", nil, fragment))
		if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(strings.Join(response.Header().Values("Vary"), ","), "HX-Request") || response.Header().Get("HX-Redirect") != "" || strings.Contains(response.Body.String(), "<!doctype html>") == fragment {
			t.Fatalf("fragment=%v no membership: %d %v\n%s", fragment, response.Code, response.Header(), response.Body.String())
		}
	}
	boosted := pluginRequest(http.MethodGet, "/o/main/plugins/example/app", nil, true)
	boosted.Header.Set("HX-Boosted", "true")
	if response := serve(handler, boosted); response.Code != http.StatusNotFound || response.Header().Get("HX-Redirect") != "/o/main/plugins/example/app" {
		t.Fatalf("boosted no membership: %d %v", response.Code, response.Header())
	}
	anonymous := pluginRequest(http.MethodGet, "/o/main/plugins/example/app", nil, false)
	anonymous.Header.Del("Cookie")
	if response := serve(handler, anonymous); response.Code != http.StatusSeeOther || !strings.HasPrefix(response.Header().Get("Location"), "/sign-in") {
		t.Fatalf("signed out: status %d", response.Code)
	}
}

func principalPlugins(port uint32) *fakePluginHost {
	return &fakePluginHost{target: PluginTarget{Port: port, Token: "s3cret"}, plugins: []PluginInfo{{Name: "billing", HasUI: true, Manifest: pluginsdk.Manifest{
		Scope: pluginsdk.ScopePlatform,
		Routes: []pluginsdk.Route{
			{Prefix: "/", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAdmin, Permission: "billing.manage"},
			{Prefix: "/account", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessPrincipal},
			{Prefix: "/account/operators", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessPrincipal, Permission: "billing.operate"},
		},
		Permissions: []pluginsdk.Permission{{Key: "billing.manage", DefaultRoles: []string{"admin:platform"}}, {Key: "billing.operate", DefaultRoles: []string{"admin:platform"}}},
	}}}}
}

func TestPrincipalPluginPages(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := defaultFakes()
	// A principal with no tenant.
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000303"}
	grants := &fakePluginGrants{grants: map[string][]string{"admin:platform": {"billing.operate"}}}
	options := func(standalone bool) http.Handler {
		return NewHandler(pluginHandlerOptions(auth, tenancy, principalPlugins(upstream.port(t)), grants, standalone))
	}
	handler := options(true)
	for _, fragment := range []bool{false, true} {
		for path, want := range map[string]int{
			"/me/plugins/billing/account":           http.StatusOK,
			"/me/plugins/billing/account/invoices":  http.StatusOK,
			"/me/plugins/billing/account/operators": http.StatusForbidden,
			"/me/plugins/billing/":                  http.StatusNotFound,
			"/me/plugins/missing/account":           http.StatusNotFound,
		} {
			before := upstream.count()
			response := serve(handler, platformRequest(http.MethodGet, path, nil, fragment))
			if response.Code != want {
				t.Fatalf("fragment=%v %s: status %d, want %d", fragment, path, response.Code, want)
			}
			if want != http.StatusOK {
				assertDocumentShape(t, response, fragment)
				if upstream.count() != before {
					t.Fatalf("%s: a refused request reached the plugin", path)
				}
			}
		}
	}
	received := upstream.requests[len(upstream.requests)-1]
	for header, want := range map[string]string{
		"X-Plugin-Principal-Id":  auth.identity.PrincipalID,
		"X-Plugin-Base-Path":     "/me/plugins/billing/",
		"X-Plugin-Tenant-Id":     "",
		"X-Plugin-User-Id":       "",
		"X-Plugin-Platform-Role": "",
		"X-Plugin-Permissions":   "",
	} {
		if got := received.Header.Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
	// The platform administrator holds admin:platform there, in standalone
	// mode only.
	auth.identity.PlatformRoles = []string{pluginsdk.RolePlatformAdmin}
	if response := serve(handler, platformRequest(http.MethodGet, "/me/plugins/billing/account/operators", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("platform administrator: status %d", response.Code)
	}
	if got := upstream.requests[len(upstream.requests)-1].Header.Get("X-Plugin-Permissions"); got != "billing.operate" {
		t.Fatalf("permissions = %q", got)
	}
	mixed := pluginHandlerOptions(auth, tenancy, principalPlugins(upstream.port(t)), grants, true)
	mixed.PlatformPlugins = false
	for name, managed := range map[string]http.Handler{"managed": options(false), "managed, local administration": NewHandler(mixed)} {
		if response := serve(managed, platformRequest(http.MethodGet, "/me/plugins/billing/account/operators", nil, false)); response.Code != http.StatusForbidden {
			t.Fatalf("%s: status %d", name, response.Code)
		}
	}
	// Principal pages live on the base host only, and need a session.
	if response := serve(handler, pluginRequest(http.MethodGet, "/me/plugins/billing/account", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("tenant host: status %d", response.Code)
	}
	anonymous := platformRequest(http.MethodGet, "/me/plugins/billing/account", nil, false)
	anonymous.Header.Del("Cookie")
	if response := serve(handler, anonymous); response.Code != http.StatusSeeOther || !strings.HasPrefix(response.Header().Get("Location"), "/sign-in") {
		t.Fatalf("signed out: status %d", response.Code)
	}
}

func TestPlatformPluginConsoleChecksTheRoutePermission(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := defaultFakes()
	auth.identity = platformAdmin
	grants := &fakePluginGrants{grants: map[string][]string{"admin:platform": {"billing.manage"}}}
	handler := NewHandler(pluginHandlerOptions(auth, tenancy, principalPlugins(upstream.port(t)), grants, true))
	if response := serve(handler, platformRequest(http.MethodGet, "/platform/plugins/billing/", nil, false)); response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}
	if got := upstream.requests[0].Header.Get("X-Plugin-Permissions"); got != "billing.manage" {
		t.Fatalf("permissions = %q", got)
	}
	if response := serve(handler, platformRequest(http.MethodGet, "/platform/plugins/billing/account", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("principal route in the console: status %d", response.Code)
	}
	grants.set("admin:platform")
	if response := serve(handler, platformRequest(http.MethodGet, "/platform/plugins/billing/", nil, true)); response.Code != http.StatusForbidden {
		t.Fatalf("revoked: status %d", response.Code)
	}
	// Without a grant store no permission is granted.
	without := NewHandler(pluginHandlerOptions(auth, tenancy, principalPlugins(upstream.port(t)), nil, true))
	if response := serve(without, platformRequest(http.MethodGet, "/platform/plugins/billing/", nil, false)); response.Code != http.StatusForbidden {
		t.Fatalf("no grant store: status %d", response.Code)
	}
	if upstream.count() != 1 {
		t.Fatalf("upstream requests = %d, want 1", upstream.count())
	}
}

func pluginHandlerOptions(auth *fakeAuth, tenancy *fakeTenancy, plugins PluginHost, grants PluginGrants, standalone bool) Options {
	return Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Plugins: plugins, PluginGrants: grants, PluginActivation: enableAll(plugins), BaseURL: "http://app.localhost:8080", SourceURL: "https://git.example.test/app", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: standalone, PlatformPlugins: standalone, Development: true}
}

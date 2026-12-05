package httpadapter

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// staffPrincipal is a platform staff member whose stored role names the
// permissions the test grants it.
const staffPrincipal = "00000000-0000-0000-0000-000000000305"

// roleAccess grants each role exactly the permissions it lists, without the
// catalog's implications, so a test opens one permission at a time.
type roleAccess map[string][]platformdomain.Permission

func (a roleAccess) PlatformPermissions(role string) []platformdomain.Permission { return a[role] }

func newStaffHandler(auth *fakeAuth, tenancy *fakeTenancy, access platformAccess, plugins PluginHost) http.Handler {
	return NewHandler(Options{PlatformAccess: access, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Plugins: plugins, PluginGrants: defaultGrants(), BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, PlatformPlugins: true, Development: true, DeletionRetention: 720 * time.Hour})
}

func staffFakes(role string) (*fakeAuth, *fakeTenancy) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: staffPrincipal, Email: "staff@example.com", PlatformRole: role}
	return auth, tenancy
}

// platformRoutePermissions names the permission of every /platform route.
// GET /platform asks for none: it lands on the first page the viewer may open.
var platformRoutePermissions = map[string]platformdomain.Permission{
	"GET /platform/search":                                             platformdomain.PermissionTenantsRead,
	"GET /platform/applications":                                       platformdomain.PermissionApplicationsRead,
	"GET /platform/applications/{appID}":                               platformdomain.PermissionApplicationsRead,
	"GET /platform/tenants":                                            platformdomain.PermissionTenantsRead,
	"GET /platform/tenants/new":                                        platformdomain.PermissionTenantsCreate,
	"GET /platform/tenants/address":                                    platformdomain.PermissionTenantsCreate,
	"GET /platform/tenants/{tenantID}":                                 platformdomain.PermissionTenantsRead,
	"GET /platform/tenants/{tenantID}/provisioning":                    platformdomain.PermissionTenantsRead,
	"GET /platform/tenants/{tenantID}/edit":                            platformdomain.PermissionTenantsEdit,
	"POST /platform/tenants":                                           platformdomain.PermissionTenantsCreate,
	"POST /platform/tenants/new":                                       platformdomain.PermissionTenantsCreate,
	"POST /platform/tenants/{tenantID}/status":                         platformdomain.PermissionTenantsSuspend,
	"POST /platform/tenants/{tenantID}/deletion":                       platformdomain.PermissionTenantsDelete,
	"POST /platform/tenants/{tenantID}/deletion/cancel":                platformdomain.PermissionTenantsDelete,
	"POST /platform/tenants/{tenantID}/record":                         platformdomain.PermissionTenantsEdit,
	"POST /platform/tenants/{tenantID}/domains/{hostname}/status":      platformdomain.PermissionDomainsManage,
	"GET /platform/tenants/{tenantID}/contacts":                        platformdomain.PermissionContactsRead,
	"POST /platform/tenants/{tenantID}/contacts":                       platformdomain.PermissionContactsManage,
	"POST /platform/tenants/{tenantID}/contacts/owner":                 platformdomain.PermissionOwnersAdd,
	"POST /platform/tenants/{tenantID}/contacts/{userID}/functions":    platformdomain.PermissionContactsManage,
	"POST /platform/tenants/{tenantID}/contacts/{userID}/address":      platformdomain.PermissionContactsManage,
	"POST /platform/tenants/{tenantID}/contacts/{userID}/status":       platformdomain.PermissionContactsManage,
	"POST /platform/tenants/{tenantID}/contacts/{userID}/access-email": platformdomain.PermissionContactsManage,
	"GET /platform/plugins":                                            platformdomain.PermissionPluginsUse,
	"/platform/plugins/{plugin}/{path...}":                             platformdomain.PermissionPluginsUse,
}

var routeRegistration = regexp.MustCompile(`HandleFunc\("((?:GET |POST )?/platform[^"]*)"`)

// TestEveryPlatformRouteIsClassified fails when a /platform route is
// registered without an entry in platformRoutePermissions.
func TestEveryPlatformRouteIsClassified(t *testing.T) {
	source, err := os.ReadFile("handler.go")
	if err != nil {
		t.Fatal(err)
	}
	var registered []string
	for _, match := range routeRegistration.FindAllStringSubmatch(string(source), -1) {
		registered = append(registered, match[1])
	}
	for _, pattern := range registered {
		if _, ok := platformRoutePermissions[pattern]; !ok && pattern != "GET /platform" {
			t.Errorf("route %q names no permission in platformRoutePermissions", pattern)
		}
	}
	for pattern := range platformRoutePermissions {
		if !slices.Contains(registered, pattern) {
			t.Errorf("route %q is not registered", pattern)
		}
	}
}

func TestEveryPlatformRouteAsksForItsPermission(t *testing.T) {
	replacer := strings.NewReplacer("{tenantID}", httpTenantID, "{appID}", "app", "{hostname}", "demo.localhost", "{userID}", httpUserID, "{plugin}", "billing", "{path...}", "")
	for pattern, permission := range platformRoutePermissions {
		method, path, found := strings.Cut(pattern, " ")
		if !found {
			method, path = http.MethodGet, pattern
		}
		path = replacer.Replace(path)
		var others []platformdomain.Permission
		for _, held := range platformdomain.Permissions() {
			if held != permission {
				others = append(others, held)
			}
		}
		access := roleAccess{"without": others, "with": {permission}}
		for _, fragment := range []bool{false, true} {
			auth, tenancy := staffFakes("without")
			handler := newStaffHandler(auth, tenancy, access, &fakePluginHost{})
			var body io.Reader
			if method == http.MethodPost {
				body = strings.NewReader("")
			}
			response := serve(handler, platformRequest(method, path, body, fragment))
			if response.Code != http.StatusForbidden {
				t.Errorf("%s fragment=%v without %s: status %d", pattern, fragment, permission, response.Code)
				continue
			}
			assertDocumentShape(t, response, fragment)
			label := sourceMessage(t, "platform.permission."+string(permission))
			if !strings.Contains(response.Body.String(), label) {
				t.Errorf("%s: the refusal does not name %q", pattern, label)
			}
			auth.identity.PlatformRole = "with"
			if method == http.MethodPost {
				body = strings.NewReader("")
			}
			if response := serve(handler, platformRequest(method, path, body, fragment)); response.Code == http.StatusForbidden {
				t.Errorf("%s fragment=%v with %s: status %d", pattern, fragment, permission, response.Code)
			}
		}
	}
}

// sourceMessage reads a message of the source catalog.
func sourceMessage(tb testing.TB, key string) string {
	tb.Helper()
	data, err := os.ReadFile(sourceCatalogs)
	if err != nil {
		tb.Fatal(err)
	}
	var catalog map[string]any
	if err := json.Unmarshal(data, &catalog); err != nil {
		tb.Fatal(err)
	}
	message, ok := catalog[key].(string)
	if !ok {
		tb.Fatalf("no message for %s", key)
	}
	return message
}

func TestPlatformHomeLandsOnTheFirstOpenPage(t *testing.T) {
	access := roleAccess{
		"tenants":      {platformdomain.PermissionTenantsRead},
		"applications": {platformdomain.PermissionApplicationsRead, platformdomain.PermissionPluginsUse},
		"plugins":      {platformdomain.PermissionPluginsUse},
		"none":         nil,
	}
	for role, want := range map[string]string{"tenants": "", "applications": "/platform/applications", "plugins": "/platform/plugins", "none": "forbidden"} {
		for _, fragment := range []bool{false, true} {
			auth, tenancy := staffFakes(role)
			handler := newStaffHandler(auth, tenancy, access, &fakePluginHost{})
			response := serve(handler, platformRequest(http.MethodGet, "/platform", nil, fragment))
			switch want {
			case "":
				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `href="/platform/tenants"`) {
					t.Fatalf("%s fragment=%v: status %d", role, fragment, response.Code)
				}
				assertDocumentShape(t, response, fragment)
			case "forbidden":
				if response.Code != http.StatusForbidden {
					t.Fatalf("%s fragment=%v: status %d", role, fragment, response.Code)
				}
				assertDocumentShape(t, response, fragment)
			default:
				if response.Code != http.StatusSeeOther || response.Header().Get("Location") != want {
					t.Fatalf("%s fragment=%v: status %d location %q", role, fragment, response.Code, response.Header().Get("Location"))
				}
			}
		}
	}
	// The workspace choice links the same landing page.
	auth, tenancy := staffFakes("applications")
	handler := newStaffHandler(auth, tenancy, access, &fakePluginHost{})
	if body := serve(handler, platformRequest(http.MethodGet, "/tenants", nil, false)).Body.String(); !strings.Contains(body, `href="/platform/applications"`) {
		t.Fatalf("tenant choice does not link the applications page:\n%s", body)
	}
	auth.identity.PlatformRole = "none"
	if body := serve(handler, platformRequest(http.MethodGet, "/tenants", nil, false)).Body.String(); strings.Contains(body, `href="/platform`) {
		t.Fatal("tenant choice links the platform to a principal without a platform page")
	}
}

func TestPlatformChromeFollowsPermissions(t *testing.T) {
	access := roleAccess{"reader": {platformdomain.PermissionTenantsRead}, "admin": platformdomain.Permissions()}
	tenantPage := "/platform/tenants/" + httpTenantID
	acts := []string{
		`href="` + tenantPage + `/edit"`,
		`action="` + tenantPage + `/status"`,
		`action="` + tenantPage + `/deletion"`,
		`href="` + tenantPage + `/contacts"`,
		`href="/platform/applications"`,
		`href="/platform/plugins"`,
		`href="/platform/tenants/new"`,
	}
	for _, fragment := range []bool{false, true} {
		auth, tenancy := staffFakes("admin")
		handler := newStaffHandler(auth, tenancy, access, &fakePluginHost{})
		body := serve(handler, platformRequest(http.MethodGet, tenantPage, nil, fragment)).Body.String()
		for _, act := range acts {
			if !strings.Contains(body, act) {
				t.Errorf("admin fragment=%v: no %s", fragment, act)
			}
		}
		auth.identity.PlatformRole = "reader"
		response := serve(handler, platformRequest(http.MethodGet, tenantPage, nil, fragment))
		if response.Code != http.StatusOK {
			t.Fatalf("reader fragment=%v: status %d", fragment, response.Code)
		}
		for _, act := range acts {
			if strings.Contains(response.Body.String(), act) {
				t.Errorf("reader fragment=%v: offered %s", fragment, act)
			}
		}
		if response := serve(handler, platformRequest(http.MethodGet, tenantPage+"?tab=contacts", nil, fragment)); response.Code != http.StatusForbidden {
			t.Errorf("reader fragment=%v: contacts tab status %d", fragment, response.Code)
		}
	}
}

func TestApplicationPageReadsTenantsOnlyWithThePermission(t *testing.T) {
	directory := fakeDirectory{states: []appsyncdomain.AppState{{App: appsyncdomain.App{ID: "app", Name: "App"}, Status: appsyncdomain.StatusReachable}}}
	access := roleAccess{"applications": {platformdomain.PermissionApplicationsRead}, "both": {platformdomain.PermissionApplicationsRead, platformdomain.PermissionTenantsRead}}
	for role, wantTenants := range map[string]bool{"applications": false, "both": true} {
		auth, tenancy := staffFakes(role)
		handler := NewHandler(Options{PlatformAccess: access, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Applications: directory, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, Standalone: true, Development: true})
		response := serve(handler, platformRequest(http.MethodGet, "/platform/applications/app", nil, false))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d", role, response.Code)
		}
		if got := strings.Contains(response.Body.String(), `id="app-tenants-title"`); got != wantTenants {
			t.Errorf("%s: tenant section %v, want %v", role, got, wantTenants)
		}
		if got := strings.Contains(response.Body.String(), `href="/platform/tenants"`); got != wantTenants {
			t.Errorf("%s: tenants entry %v, want %v", role, got, wantTenants)
		}
	}
}

func TestPlatformPluginsFollowPluginsUse(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := staffFakes(platformdomain.RoleOperator)
	grants := &fakePluginGrants{grants: map[string][]string{"admin:platform": {"billing.manage", "billing.operate"}}}
	options := pluginHandlerOptions(auth, tenancy, principalPlugins(upstream.port(t)), grants, true)
	var withoutPlugins []platformdomain.Permission
	for _, permission := range platformdomain.Permissions() {
		if permission != platformdomain.PermissionPluginsUse {
			withoutPlugins = append(withoutPlugins, permission)
		}
	}
	options.PlatformAccess = roleAccess{platformdomain.RoleOperator: builtinPlatformAccess{}.PlatformPermissions(platformdomain.RoleOperator), "no-plugins": withoutPlugins}
	handler := NewHandler(options)
	// An operator holds plugins.use: plugins see the platform administrator,
	// their only platform role.
	for _, path := range []string{"/platform/plugins/billing/", "/me/plugins/billing/account/operators"} {
		if response := serve(handler, platformRequest(http.MethodGet, path, nil, false)); response.Code != http.StatusOK {
			t.Fatalf("operator %s: status %d", path, response.Code)
		}
		if got := upstream.requests[len(upstream.requests)-1].Header.Get("X-Plugin-Platform-Role"); path == "/platform/plugins/billing/" && got != "admin:platform" {
			t.Fatalf("operator %s: platform role %q", path, got)
		}
	}
	auth.identity.PlatformRole = "no-plugins"
	before := upstream.count()
	for _, fragment := range []bool{false, true} {
		for _, path := range []string{"/platform/plugins", "/platform/plugins/billing/", "/me/plugins/billing/account/operators"} {
			response := serve(handler, platformRequest(http.MethodGet, path, nil, fragment))
			if response.Code != http.StatusForbidden {
				t.Fatalf("without plugins.use %s: status %d", path, response.Code)
			}
			assertDocumentShape(t, response, fragment)
		}
	}
	if upstream.count() != before {
		t.Fatal("a refused request reached the plugin")
	}
}

func TestPlatformPluginNavigationFollowsPluginsUse(t *testing.T) {
	upstream := htmlUpstream(t, nil)
	auth, tenancy := staffFakes(platformdomain.RoleOperator)
	grants := &fakePluginGrants{grants: map[string][]string{"admin:platform": {"site.manage"}}}
	options := pluginHandlerOptions(auth, tenancy, navigationPlugins(upstream.port(t)), grants, true)
	options.PlatformAccess = roleAccess{platformdomain.RoleOperator: builtinPlatformAccess{}.PlatformPermissions(platformdomain.RoleOperator), "no-plugins": {platformdomain.PermissionTenantsRead}}
	handler := NewHandler(options)
	for role, want := range map[string]bool{platformdomain.RoleOperator: true, "no-plugins": false} {
		auth.identity.PlatformRole = role
		body := serve(handler, platformRequest(http.MethodGet, "/platform/tenants", nil, false)).Body.String()
		if got := strings.Contains(body, `href="/platform/plugins/site/"`); got != want {
			t.Errorf("%s: plugin entry %v, want %v", role, got, want)
		}
		if got := strings.Contains(body, `href="/platform/plugins"`); got != want {
			t.Errorf("%s: plugin console %v, want %v", role, got, want)
		}
	}
}

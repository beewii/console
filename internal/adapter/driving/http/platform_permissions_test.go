package httpadapter

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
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

func (a roleAccess) PlatformPermissions(roles []string, _ map[string][]string) []platformdomain.Permission {
	var permissions []platformdomain.Permission
	for _, role := range roles {
		permissions = append(permissions, a[role]...)
	}
	return permissions
}

func newStaffHandler(auth *fakeAuth, tenancy *fakeTenancy, access platformAccess, plugins PluginHost) http.Handler {
	return NewHandler(Options{PlatformAccess: access, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: fakePlatform{}, Plugins: plugins, PluginGrants: defaultGrants(), PluginActivation: enableAll(plugins), BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, PlatformPlugins: true, Development: true, DeletionRetention: 720 * time.Hour})
}

func staffFakes(role string) (*fakeAuth, *fakeTenancy) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{PrincipalID: staffPrincipal, Email: "staff@example.com", PlatformRoles: []string{role}}
	return auth, tenancy
}

// platformRoute is what a /platform route asks for and how it answers a
// viewer who holds it: the status, and the start of the redirect target.
type platformRoute struct {
	permission platformdomain.Permission
	body       string
	status     int
	location   string
}

// platformRoutes names the permission of every /platform route. GET /platform
// asks for none: it lands on the first page the viewer may open.
var platformRoutes = map[string]platformRoute{
	"GET /platform/search":                                             {permission: platformdomain.PermissionTenantsRead, status: http.StatusOK},
	"GET /platform/applications":                                       {permission: platformdomain.PermissionApplicationsRead, status: http.StatusOK},
	"GET /platform/applications/{appID}":                               {permission: platformdomain.PermissionApplicationsRead, status: http.StatusOK},
	"GET /platform/tenants":                                            {permission: platformdomain.PermissionTenantsRead, status: http.StatusOK},
	"GET /platform/tenants/new":                                        {permission: platformdomain.PermissionTenantsCreate, status: http.StatusOK},
	"GET /platform/tenants/address":                                    {permission: platformdomain.PermissionTenantsCreate, status: http.StatusOK},
	"GET /platform/tenants/{tenantID}":                                 {permission: platformdomain.PermissionTenantsRead, status: http.StatusOK},
	"GET /platform/tenants/{tenantID}/provisioning":                    {permission: platformdomain.PermissionTenantsRead, status: http.StatusOK},
	"GET /platform/tenants/{tenantID}/edit":                            {permission: platformdomain.PermissionTenantsEdit, status: http.StatusOK},
	"POST /platform/tenants":                                           {permission: platformdomain.PermissionTenantsCreate, body: "slug=demo&name=Demo&owner_email=owner@example.com", status: http.StatusSeeOther, location: "/platform/tenants/"},
	"POST /platform/tenants/new":                                       {permission: platformdomain.PermissionTenantsCreate, body: "step=2&action=back", status: http.StatusOK},
	"POST /platform/tenants/{tenantID}/status":                         {permission: platformdomain.PermissionTenantsSuspend, body: "status=active", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID},
	"POST /platform/tenants/{tenantID}/deletion":                       {permission: platformdomain.PermissionTenantsDelete, body: "confirm=demo", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "?notice=deletion-scheduled"},
	"POST /platform/tenants/{tenantID}/deletion/cancel":                {permission: platformdomain.PermissionTenantsDelete, status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "?notice=deletion-cancelled"},
	"POST /platform/tenants/{tenantID}/record":                         {permission: platformdomain.PermissionTenantsEdit, body: "name=Demo", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "?notice=record-updated"},
	"POST /platform/tenants/{tenantID}/domains/{hostname}/status":      {permission: platformdomain.PermissionDomainsManage, body: "status=active", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "?tab=domains"},
	"GET /platform/tenants/{tenantID}/contacts":                        {permission: platformdomain.PermissionContactsRead, status: http.StatusOK},
	"POST /platform/tenants/{tenantID}/contacts":                       {permission: platformdomain.PermissionContactsManage, body: "email=dpo@example.com&function=privacy", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "/contacts?notice=contact-added"},
	"POST /platform/tenants/{tenantID}/contacts/owner":                 {permission: platformdomain.PermissionOwnersAdd, body: "email=owner2@example.com", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "/contacts?notice=owner-added"},
	"POST /platform/tenants/{tenantID}/contacts/{userID}/functions":    {permission: platformdomain.PermissionContactsManage, body: "function=privacy", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "/contacts?notice=contact-updated"},
	"POST /platform/tenants/{tenantID}/contacts/{userID}/address":      {permission: platformdomain.PermissionContactsManage, body: "email=right@example.com", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "/contacts?notice=contact-corrected"},
	"POST /platform/tenants/{tenantID}/contacts/{userID}/status":       {permission: platformdomain.PermissionContactsManage, body: "status=active", status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "/contacts?notice=contact-status"},
	"POST /platform/tenants/{tenantID}/contacts/{userID}/access-email": {permission: platformdomain.PermissionContactsManage, status: http.StatusSeeOther, location: "/platform/tenants/" + httpTenantID + "/contacts?notice=contact-email"},
	"GET /platform/team":                                               {permission: platformdomain.PermissionTeamRead, status: http.StatusOK},
	"POST /platform/team":                                              {permission: platformdomain.PermissionTeamManage, body: "email=new@example.com&role=operator:platform", status: http.StatusSeeOther, location: "/platform/team?notice=member-added"},
	"POST /platform/team/{principalID}/role":                           {permission: platformdomain.PermissionTeamManage, body: "role=operator:platform", status: http.StatusSeeOther, location: "/platform/team?notice=role-changed"},
	"POST /platform/team/{principalID}/revoke":                         {permission: platformdomain.PermissionTeamManage, body: "confirm=operator@example.com", status: http.StatusSeeOther, location: "/platform/team?notice=member-revoked"},
	"GET /platform/roles":                                              {permission: platformdomain.PermissionTeamRead, status: http.StatusOK},
	"POST /platform/roles":                                             {permission: platformdomain.PermissionRolesManage, body: "name=Support", status: http.StatusSeeOther, location: "/platform/roles?notice=role-created"},
	"POST /platform/roles/{roleID}/update":                             {permission: platformdomain.PermissionRolesManage, body: "name=Support&version=2", status: http.StatusSeeOther, location: "/platform/roles?notice=role-updated"},
	"POST /platform/roles/{roleID}/delete":                             {permission: platformdomain.PermissionRolesManage, status: http.StatusSeeOther, location: "/platform/roles?notice=role-deleted"},
	"POST /platform/roles/{roleID}/permissions":                        {permission: platformdomain.PermissionRolesManage, body: "permission=tenants.read&granted=true", status: http.StatusSeeOther, location: "/platform/roles?notice=permission-changed"},
	"GET /platform/audit":                                              {permission: platformdomain.PermissionAuditRead, status: http.StatusOK},
	"GET /platform/audit.csv":                                          {permission: platformdomain.PermissionAuditRead, status: http.StatusOK},
	"GET /platform/plugins":                                            {permission: platformdomain.PermissionPluginsUse, status: http.StatusOK},
	"POST /platform/plugins":                                           {permission: platformdomain.PermissionPluginsOffer, body: "plugin=billing&revision=0&audience=all", status: http.StatusNotFound},
	"/platform/plugins/{plugin}/{path...}":                             {permission: platformdomain.PermissionPluginsUse, status: http.StatusOK},
}

var routeRegistration = regexp.MustCompile(`Handle(?:Func)?\("((?:[A-Z]+ )?/platform[^"]*)"`)

// TestEveryPlatformRouteIsClassified fails when a /platform route is
// registered without an entry in platformRoutes.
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
		if _, ok := platformRoutes[pattern]; !ok && pattern != "GET /platform" {
			t.Errorf("route %q names no permission in platformRoutes", pattern)
		}
	}
	for pattern := range platformRoutes {
		if !slices.Contains(registered, pattern) {
			t.Errorf("route %q is not registered", pattern)
		}
	}
}

func TestEveryPlatformRouteAsksForItsPermission(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	grants := &fakePluginGrants{grants: map[string][]string{"admin:platform": {"billing.manage", "billing.operate"}}}
	directory := fakeDirectory{states: []appsyncdomain.AppState{{App: appsyncdomain.App{ID: "app", Name: "App"}, Status: appsyncdomain.StatusReachable}}}
	replacer := strings.NewReplacer("{tenantID}", httpTenantID, "{appID}", "app", "{hostname}", "demo.localhost", "{userID}", httpUserID, "{plugin}", "billing", "{path...}", "", "{principalID}", httpMemberID, "{roleID}", httpCustomRole)
	for pattern, route := range platformRoutes {
		method, path, found := strings.Cut(pattern, " ")
		if !found {
			method, path = http.MethodGet, pattern
		}
		path = replacer.Replace(path)
		var others []platformdomain.Permission
		for _, held := range platformdomain.Permissions() {
			if held != route.permission {
				others = append(others, held)
			}
		}
		for _, fragment := range []bool{false, true} {
			auth, tenancy := staffFakes("without")
			options := pluginHandlerOptions(auth, tenancy, principalPlugins(upstream.port(t)), grants, true)
			options.PlatformAccess, options.Applications, options.DeletionRetention = roleAccess{"without": others, "with": {route.permission}}, directory, 720*time.Hour
			handler := NewHandler(options)
			request := func() *httptest.ResponseRecorder {
				var body io.Reader
				if method == http.MethodPost {
					body = strings.NewReader(route.body)
				}
				request := platformRequest(method, path, body, fragment)
				if method == http.MethodPost {
					request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				}
				return serve(handler, request)
			}
			before := upstream.count()
			response := request()
			if response.Code != http.StatusForbidden {
				t.Errorf("%s fragment=%v without %s: status %d", pattern, fragment, route.permission, response.Code)
				continue
			}
			assertDocumentShape(t, response, fragment)
			label := sourceMessage(t, "platform.permission."+string(route.permission))
			if !strings.Contains(response.Body.String(), label) {
				t.Errorf("%s: the refusal does not name %q", pattern, label)
			}
			if upstream.count() != before {
				t.Errorf("%s: a refused request reached the plugin", pattern)
			}
			auth.identity.PlatformRoles = []string{"with"}
			response = request()
			if response.Code != route.status || !strings.HasPrefix(response.Header().Get("Location"), route.location) {
				t.Errorf("%s fragment=%v with %s: status %d location %q, want %d %q", pattern, fragment, route.permission, response.Code, response.Header().Get("Location"), route.status, route.location)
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
		"team":         {platformdomain.PermissionTeamRead, platformdomain.PermissionAuditRead},
		"audit":        {platformdomain.PermissionAuditRead},
		"none":         nil,
	}
	for role, want := range map[string]string{"tenants": "", "applications": "/platform/applications", "plugins": "/platform/plugins", "team": "/platform/team", "audit": "/platform/audit", "none": "forbidden"} {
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
	auth.identity.PlatformRoles = []string{"none"}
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
		`href="/platform/audit"`,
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
		auth.identity.PlatformRoles = []string{"reader"}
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
	options.PlatformAccess = roleAccess{platformdomain.RoleOperator: builtinPlatformAccess{}.PlatformPermissions([]string{platformdomain.RoleOperator}, nil), "no-plugins": withoutPlugins}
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
	auth.identity.PlatformRoles = []string{"no-plugins"}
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
	options.PlatformAccess = roleAccess{platformdomain.RoleOperator: builtinPlatformAccess{}.PlatformPermissions([]string{platformdomain.RoleOperator}, nil), "no-plugins": {platformdomain.PermissionTenantsRead}}
	handler := NewHandler(options)
	for role, want := range map[string]bool{platformdomain.RoleOperator: true, "no-plugins": false} {
		auth.identity.PlatformRoles = []string{role}
		body := serve(handler, platformRequest(http.MethodGet, "/platform/tenants", nil, false)).Body.String()
		if got := strings.Contains(body, `href="/platform/plugins/site/"`); got != want {
			t.Errorf("%s: plugin entry %v, want %v", role, got, want)
		}
		if got := strings.Contains(body, `href="/platform/plugins"`); got != want {
			t.Errorf("%s: plugin console %v, want %v", role, got, want)
		}
	}
}

func TestOperationsOffersOnlyWhatTheViewerMayOpen(t *testing.T) {
	directory := fakeDirectory{states: []appsyncdomain.AppState{{App: appsyncdomain.App{ID: "app", Name: "App"}, Status: appsyncdomain.StatusUnreachable, Code: "timeout"}}}
	access := roleAccess{"reader": {platformdomain.PermissionTenantsRead}, "admin": platformdomain.Permissions()}
	owner := ownerAttentionPlatform{}
	for role, want := range map[string]bool{"admin": true, "reader": false} {
		for _, fragment := range []bool{false, true} {
			auth, tenancy := staffFakes(role)
			handler := NewHandler(Options{PlatformAccess: access, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: owner, Applications: directory, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, Development: true})
			for _, path := range []string{"/platform", "/platform/tenants"} {
				response := serve(handler, platformRequest(http.MethodGet, path, nil, fragment))
				if response.Code != http.StatusOK {
					t.Fatalf("%s %s fragment=%v: status %d", role, path, fragment, response.Code)
				}
				body := response.Body.String()
				links := []string{`href="/platform/tenants/new"`}
				if path == "/platform" {
					links = append(links, `href="/platform/applications/app"`, `href="/platform/tenants/`+httpTenantID+`/contacts"`)
				}
				for _, link := range links {
					if got := strings.Contains(body, link); got != want {
						t.Errorf("%s %s fragment=%v: %s offered %v, want %v", role, path, fragment, link, got, want)
					}
				}
			}
		}
	}
}

// ownerAttentionPlatform lists one tenant whose owner never signed in.
type ownerAttentionPlatform struct{ fakePlatform }

func (ownerAttentionPlatform) ListTenants(context.Context, platformdomain.Actor) ([]platformdomain.Tenant, error) {
	return []platformdomain.Tenant{{ID: httpTenantID, Name: "Demo", Slug: "demo", Status: platformdomain.StatusActive, OwnerState: platformdomain.OwnerMissing}}, nil
}

// adminCan holds every platform permission, as admin:platform does.
var adminCan = ui.PlatformCan{Tenants: true, CreateTenant: true, EditTenant: true, SuspendTenant: true, DeleteTenant: true, Domains: true, Contacts: true, ManageContacts: true, AddOwner: true, Applications: true, Plugins: true}

func TestOwnerAddressStaysWithOwnersAdd(t *testing.T) {
	owner := platformdomain.Contact{UserID: httpUserID, Email: "owner@example.com", Owner: true, Status: platformdomain.StatusActive}
	access := roleAccess{"contacts": {platformdomain.PermissionTenantsRead, platformdomain.PermissionContactsRead, platformdomain.PermissionContactsManage}, "admin": platformdomain.Permissions()}
	editable := regexp.MustCompile(`<input[^>]*name="email"[^>]*value="owner@example.com"[^>]*>`)
	for role, readOnly := range map[string]bool{"contacts": true, "admin": false} {
		for _, fragment := range []bool{false, true} {
			auth, tenancy := staffFakes(role)
			handler := NewHandler(Options{PlatformAccess: access, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, Platform: &contactPlatform{contacts: []platformdomain.Contact{owner}}, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: true, Standalone: true, Development: true})
			response := serve(handler, platformRequest(http.MethodGet, "/platform/tenants/"+httpTenantID+"/contacts", nil, fragment))
			if response.Code != http.StatusOK {
				t.Fatalf("%s fragment=%v: status %d", role, fragment, response.Code)
			}
			body := response.Body.String()
			if !strings.Contains(body, `/contacts/`+httpUserID+`/address"`) {
				t.Fatalf("%s fragment=%v: no correction form", role, fragment)
			}
			field := editable.FindString(body)
			if field == "" {
				t.Fatalf("%s fragment=%v: no address field", role, fragment)
			}
			if got := strings.Contains(field, "readonly"); got != readOnly {
				t.Errorf("%s fragment=%v: address read-only %v, want %v", role, fragment, got, readOnly)
			}
		}
	}
}

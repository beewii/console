package httpadapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

// fakePluginActivation keeps offers and activations by tenant. With all set,
// every plugin of that host, and example, which the fake host always serves,
// is offered to and enabled for every tenant, so the tests of other behavior
// reach their plugin.
type fakePluginActivation struct {
	mu        sync.Mutex
	all       PluginHost
	enabled   map[string][]string
	offers    map[string]pluginsdomain.Offer
	enableErr error
	readErr   error
	acts      []string
}

func enableAll(plugins PluginHost) *fakePluginActivation {
	return &fakePluginActivation{all: plugins, enabled: map[string][]string{}}
}

func (f *fakePluginActivation) everyPlugin() []string {
	if f.all == nil {
		return nil
	}
	names := []string{"example"}
	for _, plugin := range f.all.List() {
		names = append(names, plugin.Name)
	}
	return names
}

func newFakeActivation() *fakePluginActivation {
	return &fakePluginActivation{enabled: map[string][]string{}, offers: map[string]pluginsdomain.Offer{}}
}

func (f *fakePluginActivation) Enabled(_ context.Context, tenantID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return nil, f.readErr
	}
	if f.all != nil {
		return f.everyPlugin(), nil
	}
	return slices.Clone(f.enabled[tenantID]), nil
}

func (f *fakePluginActivation) OfferedTo(ctx context.Context, tenantID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.all != nil {
		return f.everyPlugin(), nil
	}
	var offered []string
	for name, offer := range f.offers {
		if offer.Covers(tenantID) {
			offered = append(offered, name)
		}
	}
	slices.Sort(offered)
	return offered, nil
}

func (f *fakePluginActivation) Enable(_ context.Context, tenantID, plugin, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acts = append(f.acts, "enable "+plugin+" "+tenantID+" "+userID)
	if f.enableErr != nil {
		return f.enableErr
	}
	if f.all == nil && !f.offers[plugin].Covers(tenantID) {
		return pluginsdomain.ErrNotOffered
	}
	if !slices.Contains(f.enabled[tenantID], plugin) {
		f.enabled[tenantID] = append(f.enabled[tenantID], plugin)
	}
	return nil
}

func (f *fakePluginActivation) Disable(_ context.Context, tenantID, plugin, userID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.acts = append(f.acts, "disable "+plugin+" "+tenantID+" "+userID)
	f.enabled[tenantID] = slices.DeleteFunc(f.enabled[tenantID], func(name string) bool { return name == plugin })
	return nil
}

func (f *fakePluginActivation) Offers(context.Context) ([]pluginsdomain.Offer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var offers []pluginsdomain.Offer
	for _, offer := range f.offers {
		offers = append(offers, offer)
	}
	return offers, nil
}

func (f *fakePluginActivation) Offer(_ context.Context, offer pluginsdomain.Offer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	offer, err := pluginsdomain.NormalizeOffer(offer)
	if err != nil {
		return err
	}
	if f.offers == nil {
		f.offers = map[string]pluginsdomain.Offer{}
	}
	if f.offers[offer.Plugin].Revision != offer.Revision {
		return pluginsdomain.ErrStale
	}
	offer.Revision++
	f.offers[offer.Plugin] = offer
	f.acts = append(f.acts, fmt.Sprintf("offer %s %s %v", offer.Plugin, offer.Audience, offer.Tenants))
	for tenant, plugins := range f.enabled {
		if !offer.Covers(tenant) {
			f.enabled[tenant] = slices.DeleteFunc(plugins, func(name string) bool { return name == offer.Plugin })
		}
	}
	return nil
}

func (f *fakePluginActivation) set(tenantID string, plugins ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enabled[tenantID] = plugins
}

func (f *fakePluginActivation) offer(plugin string, audience pluginsdomain.Audience, tenants ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offers[plugin] = pluginsdomain.Offer{Plugin: plugin, Audience: audience, Tenants: tenants, Revision: f.offers[plugin].Revision + 1}
}

// activationPlugins serve one tenant plugin with console, member and public
// pages and navigation, and a headless one.
func activationPlugins(port uint32) *fakePluginHost {
	routes := []pluginsdk.Route{
		{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.manage"},
		{Prefix: "/app", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessMember, Permission: "example.use"},
		{Prefix: "/public", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAnonymous},
	}
	permissions := []pluginsdk.Permission{{Key: "example.manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}}, {Key: "example.use", DefaultRoles: []string{pluginsdk.RoleOrganizationMember}}}
	return &fakePluginHost{target: PluginTarget{Port: port, Token: "s3cret", Routes: routes, Permissions: permissions}, plugins: []PluginInfo{
		{Name: "example", DisplayName: "Example", HasUI: true, Manifest: pluginsdk.Manifest{
			Scope:       pluginsdk.ScopeTenant,
			Routes:      routes,
			Permissions: permissions,
			Navigation:  []pluginsdk.NavigationEntry{{Label: map[string]string{"en": "Example settings"}, Path: "/"}, {Label: map[string]string{"en": "Example app"}, Path: "/app"}},
		}},
		{Name: "notes", DisplayName: "Notes", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopeTenant}},
		{Name: "billing", DisplayName: "Billing", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform}},
	}}
}

func activationHandler(t *testing.T, activation *fakePluginActivation) (http.Handler, *pluginUpstream, *fakeAuth) {
	t.Helper()
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plugin page") })
	auth, tenancy := ownerFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	grants := &fakePluginGrants{grants: map[string][]string{"tenant:owner": {"example.manage"}, "organization:member": {"example.use"}}}
	options := pluginHandlerOptions(auth, tenancy, activationPlugins(upstream.port(t)), grants, true)
	options.PluginActivation = activation
	return NewHandler(options), upstream, auth
}

// TestDisabledTenantPluginIsAbsentFromEveryTenantSurface opens the console,
// member and public pages of a plugin the tenant has not enabled, on its
// host and on the base host once the tenant is selected: each is the 404 of
// an unknown plugin and never reaches the plugin, and neither the shells nor
// /admin/plugins link it. Enabling it opens them all.
func TestDisabledTenantPluginIsAbsentFromEveryTenantSurface(t *testing.T) {
	activation := newFakeActivation()
	activation.offer("example", pluginsdomain.AudienceAll)
	handler, upstream, _ := activationHandler(t, activation)
	pages := []string{"/plugins/example/", "/o/main/plugins/example/app"}
	for _, fragment := range []bool{false, true} {
		for _, path := range pages {
			for _, base := range []bool{false, true} {
				request := pluginRequest(http.MethodGet, path, nil, fragment)
				if base {
					request = platformRequest(http.MethodGet, path, nil, fragment)
				}
				response := serve(handler, request)
				if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("%s fragment=%v base=%v while off: status %d cache %q", path, fragment, base, response.Code, response.Header().Get("Cache-Control"))
				}
				assertDocumentShape(t, response, fragment)
			}
		}
		if response := serve(handler, publicRequest(http.MethodGet, "http://demo.localhost/p/example/public", nil, fragment)); response.Code != http.StatusNotFound {
			t.Errorf("public page fragment=%v while off: status %d", fragment, response.Code)
		}
		response := serve(handler, pluginRequest(http.MethodGet, "/admin/plugins", nil, fragment))
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `href="/plugins/example/"`) {
			t.Fatalf("/admin/plugins fragment=%v while off: status %d\n%s", fragment, response.Code, response.Body)
		}
		if !strings.Contains(response.Body.String(), `value="enable"`) {
			t.Fatalf("/admin/plugins offers no enable control:\n%s", response.Body)
		}
	}
	for _, path := range []string{"/account", "/admin"} {
		if body := serve(handler, pluginRequest(http.MethodGet, path, nil, false)).Body.String(); strings.Contains(body, "plugins/example/") {
			t.Fatalf("%s links a disabled plugin:\n%s", path, body)
		}
	}
	if upstream.count() != 0 {
		t.Fatalf("a disabled plugin received %d requests", upstream.count())
	}

	activation.set(httpTenantID, "example")
	for _, path := range pages {
		if response := serve(handler, pluginRequest(http.MethodGet, path, nil, false)); response.Code != http.StatusOK {
			t.Errorf("%s once enabled: status %d", path, response.Code)
		}
	}
	if response := serve(handler, publicRequest(http.MethodGet, "http://demo.localhost/p/example/public", nil, false)); response.Code != http.StatusOK {
		t.Errorf("public page once enabled: status %d", response.Code)
	}
	if response := serve(handler, platformRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusOK {
		t.Errorf("base host once enabled: status %d", response.Code)
	}
	body := serve(handler, pluginRequest(http.MethodGet, "/admin/plugins", nil, false)).Body.String()
	for _, want := range []string{`href="/plugins/example/"`, `value="disable"`} {
		if !strings.Contains(body, want) {
			t.Errorf("/admin/plugins once enabled lacks %q", want)
		}
	}
	if body := serve(handler, pluginRequest(http.MethodGet, "/account", nil, false)).Body.String(); !strings.Contains(body, `href="/o/main/plugins/example/app"`) {
		t.Errorf("the member navigation lacks the enabled plugin:\n%s", body)
	}

	// A withdrawal takes effect on the next request.
	activation.set(httpTenantID)
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("after a withdrawal: status %d", response.Code)
	}
}

func TestDisabledTenantPluginFailsClosed(t *testing.T) {
	activation := newFakeActivation()
	activation.set(httpTenantID, "example")
	activation.readErr = errors.New("database down")
	handler, upstream, _ := activationHandler(t, activation)
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusInternalServerError || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("activation read failure: status %d", response.Code)
	}
	if upstream.count() != 0 {
		t.Fatal("a failed activation read reached the plugin")
	}
	// Without an activation store every tenant plugin is off.
	auth, tenancy := ownerFakes()
	options := pluginHandlerOptions(auth, tenancy, activationPlugins(upstream.port(t)), defaultGrants(), true)
	options.PluginActivation = nil
	without := NewHandler(options)
	if response := serve(without, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusNotFound {
		t.Fatalf("without activations: status %d", response.Code)
	}
	if response := serve(without, pluginForm("/admin/plugins", url.Values{"plugin": {"example"}, "action": {"enable"}})); response.Code != http.StatusMethodNotAllowed && response.Code != http.StatusNotFound {
		t.Fatalf("POST /admin/plugins without activations: status %d", response.Code)
	}
}

func pluginForm(path string, form url.Values) *http.Request {
	request := pluginRequest(http.MethodPost, path, strings.NewReader(form.Encode()), false)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func TestTenantOwnerEnablesAndDisablesAnOfferedPlugin(t *testing.T) {
	activation := newFakeActivation()
	handler, _, _ := activationHandler(t, activation)
	// A plugin the platform does not offer is not listed and cannot be
	// enabled.
	if body := serve(handler, pluginRequest(http.MethodGet, "/admin/plugins", nil, false)).Body.String(); strings.Contains(body, `value="example"`) {
		t.Fatalf("a plugin not offered is listed:\n%s", body)
	}
	for _, action := range []string{"enable", "disable"} {
		if response := serve(handler, pluginForm("/admin/plugins", url.Values{"plugin": {"example"}, "action": {action}})); response.Code != http.StatusNotFound {
			t.Fatalf("%s a plugin not offered: status %d", action, response.Code)
		}
	}
	if len(activation.acts) != 0 {
		t.Fatalf("a plugin not offered was acted on: %v", activation.acts)
	}
	activation.offer("example", pluginsdomain.AudienceListed, httpTenantID)
	activation.offer("notes", pluginsdomain.AudienceAll)
	for _, plugin := range []string{"example", "notes"} {
		response := serve(handler, pluginForm("/admin/plugins", url.Values{"plugin": {plugin}, "action": {"enable"}}))
		if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/admin/plugins?notice=enabled&plugin="+plugin {
			t.Fatalf("enable %s: status %d location %q", plugin, response.Code, response.Header().Get("Location"))
		}
	}
	if enabled, _ := activation.Enabled(t.Context(), httpTenantID); !slices.Equal(enabled, []string{"example", "notes"}) {
		t.Fatalf("enabled = %v", enabled)
	}
	if want := "enable example " + httpTenantID + " " + httpUserID; activation.acts[len(activation.acts)-2] != want {
		t.Fatalf("acts = %v, want the owner as actor", activation.acts)
	}
	notice := serve(handler, pluginRequest(http.MethodGet, "/admin/plugins?notice=enabled&plugin=notes", nil, false)).Body.String()
	if !strings.Contains(notice, "Notes is enabled.") {
		t.Fatalf("no notice for the enabled plugin:\n%s", notice)
	}
	for _, query := range []string{"plugin=notes", "notice=bogus&plugin=notes", "notice=disabled&plugin=missing"} {
		if body := serve(handler, pluginRequest(http.MethodGet, "/admin/plugins?"+query, nil, false)).Body.String(); strings.Contains(body, "is disabled.") || strings.Contains(body, "is enabled.") {
			t.Fatalf("%s shows a notice:\n%s", query, body)
		}
	}
	if response := serve(handler, pluginForm("/admin/plugins", url.Values{"plugin": {"notes"}, "action": {"disable"}})); response.Code != http.StatusSeeOther {
		t.Fatalf("disable: status %d", response.Code)
	}
	for name, form := range map[string]url.Values{
		"unknown plugin":  {"plugin": {"missing"}, "action": {"enable"}},
		"platform plugin": {"plugin": {"billing"}, "action": {"enable"}},
	} {
		if response := serve(handler, pluginForm("/admin/plugins", form)); response.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", name, response.Code)
		}
	}
	if response := serve(handler, pluginForm("/admin/plugins", url.Values{"plugin": {"notes"}, "action": {"toggle"}})); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown action: status %d", response.Code)
	}
}

func TestTenantPluginEnableRefusals(t *testing.T) {
	for _, tt := range []struct {
		err    error
		status int
		text   string
	}{
		{err: fmt.Errorf("enable plugin: %w: %w", pluginsdomain.ErrHookFailed, errors.New("provider down")), status: http.StatusBadGateway, text: "could not be enabled"},
		{err: pluginsdomain.ErrDeleted, status: http.StatusConflict},
	} {
		for _, fragment := range []bool{false, true} {
			activation := newFakeActivation()
			activation.offer("example", pluginsdomain.AudienceAll)
			activation.enableErr = tt.err
			handler, _, _ := activationHandler(t, activation)
			request := pluginForm("/admin/plugins", url.Values{"plugin": {"example"}, "action": {"enable"}})
			if fragment {
				request.Header.Set("HX-Request", "true")
			}
			response := serve(handler, request)
			if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.text) {
				t.Fatalf("%v fragment=%v: status %d\n%s", tt.err, fragment, response.Code, response.Body)
			}
			assertDocumentShape(t, response, fragment)
			if strings.Contains(response.Body.String(), "provider down") {
				t.Fatal("the hook error reached the page")
			}
		}
	}
}

func TestTenantPluginActivationNeedsManagePlugins(t *testing.T) {
	activation := newFakeActivation()
	activation.offer("example", pluginsdomain.AudienceAll)
	handler, _, auth := activationHandler(t, activation)
	auth.identity.TenantRole = string(tenantdomain.TenantRoleMember)
	if response := serve(handler, pluginForm("/admin/plugins", url.Values{"plugin": {"example"}, "action": {"enable"}})); response.Code != http.StatusForbidden {
		t.Fatalf("a member enabling: status %d", response.Code)
	}
	if len(activation.acts) != 0 {
		t.Fatalf("a refused request acted: %v", activation.acts)
	}
}

func TestPlatformOffersATenantPlugin(t *testing.T) {
	activation := newFakeActivation()
	activation.set(httpTenantID, "example")
	handler, _, auth := activationHandler(t, activation)
	auth.identity = authdomain.Identity{PrincipalID: staffPrincipal, Email: "staff@example.com", PlatformRoles: []string{"admin:platform"}}
	offer := func(form url.Values, fragment bool) *http.Request {
		request := platformRequest(http.MethodPost, "/platform/plugins", strings.NewReader(form.Encode()), fragment)
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return request
	}
	page := serve(handler, platformRequest(http.MethodGet, "/platform/plugins", nil, false)).Body.String()
	if !strings.Contains(page, `name="revision" value="0"`) || !strings.Contains(page, `value="`+httpTenantID+`"`) {
		t.Fatalf("no offer form for the tenant plugin:\n%s", page)
	}
	response := serve(handler, offer(url.Values{"plugin": {"example"}, "revision": {"0"}, "audience": {"all"}}, false))
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/platform/plugins?notice=offer-saved" {
		t.Fatalf("offer: status %d location %q", response.Code, response.Header().Get("Location"))
	}
	// A second form based on the same revision is refused with the current
	// offer, and changes nothing.
	for _, fragment := range []bool{false, true} {
		response = serve(handler, offer(url.Values{"plugin": {"example"}, "revision": {"0"}, "audience": {"none"}}, fragment))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), sourceMessage(t, "platform.plugins.offer.stale")) || !strings.Contains(response.Body.String(), `name="revision" value="1"`) {
			t.Fatalf("stale offer fragment=%v: status %d\n%s", fragment, response.Code, response.Body)
		}
		assertDocumentShape(t, response, fragment)
	}
	if enabled, _ := activation.Enabled(t.Context(), httpTenantID); !slices.Equal(enabled, []string{"example"}) {
		t.Fatalf("a stale offer withdrew the plugin: %v", enabled)
	}
	if response = serve(handler, offer(url.Values{"plugin": {"example"}, "revision": {"1"}, "audience": {"listed"}}, false)); response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), sourceMessage(t, "platform.plugins.offer.choose_tenants")) {
		t.Fatalf("a listed offer without tenants: status %d", response.Code)
	}
	// Narrowing the offer to another tenant withdraws the plugin.
	if response = serve(handler, offer(url.Values{"plugin": {"example"}, "revision": {"1"}, "audience": {"listed"}, "tenant": {"00000000-0000-4000-8000-0000000000aa"}}, false)); response.Code != http.StatusSeeOther {
		t.Fatalf("narrow the offer: status %d", response.Code)
	}
	if enabled, _ := activation.Enabled(t.Context(), httpTenantID); len(enabled) != 0 {
		t.Fatalf("the narrowed offer kept %v", enabled)
	}
	for name, form := range map[string]url.Values{
		"platform plugin": {"plugin": {"billing"}, "revision": {"0"}, "audience": {"all"}},
		"unknown plugin":  {"plugin": {"missing"}, "revision": {"0"}, "audience": {"all"}},
	} {
		if response := serve(handler, offer(form, false)); response.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", name, response.Code)
		}
	}
	if response := serve(handler, offer(url.Values{"plugin": {"example"}, "revision": {"x"}, "audience": {"all"}}, false)); response.Code != http.StatusBadRequest {
		t.Fatalf("a bad revision: status %d", response.Code)
	}
}

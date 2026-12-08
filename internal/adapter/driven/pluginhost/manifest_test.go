package pluginhost

import (
	"slices"
	"strings"
	"testing"

	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

const (
	tenantScope   = pluginv1.Scope_SCOPE_TENANT
	platformScope = pluginv1.Scope_SCOPE_PLATFORM
	baseHost      = pluginv1.RouteHost_ROUTE_HOST_BASE
	tenantHost    = pluginv1.RouteHost_ROUTE_HOST_TENANT
	adminAccess   = pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN
)

// route gives a member or admin route the permission p.use, which named
// declares.
func route(prefix string, host pluginv1.RouteHost, access pluginv1.RouteAccess) *pluginv1.Route {
	declared := &pluginv1.Route{Prefix: prefix, Host: host, Access: access}
	if access == pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER || access == adminAccess {
		declared.Permission = "p.use"
	}
	return declared
}

// named describes descriptor as plugin p, declaring p.use when a route
// needs it.
func named(descriptor *pluginv1.Descriptor) *pluginv1.Descriptor {
	descriptor.Name = "p"
	for _, declared := range descriptor.GetRoutes() {
		if declared.GetPermission() == "p.use" && !slices.ContainsFunc(descriptor.GetPermissions(), func(permission *pluginv1.Permission) bool { return permission.GetKey() == "p.use" }) {
			descriptor.Permissions = append(descriptor.Permissions, &pluginv1.Permission{Key: "p.use"})
		}
	}
	return descriptor
}

func TestValidateManifest(t *testing.T) {
	for name, test := range map[string]struct {
		descriptor *pluginv1.Descriptor
		// want is empty for an accepted manifest, else part of the error.
		want string
	}{
		"identity only":         {&pluginv1.Descriptor{}, ""},
		"tenant scope":          {&pluginv1.Descriptor{Scope: tenantScope}, ""},
		"platform scope":        {&pluginv1.Descriptor{Scope: platformScope}, ""},
		"undefined scope":       {&pluginv1.Descriptor{Scope: 3}, "scope: undefined value 3"},
		"every base access":     {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{route("/", baseHost, 1), route("/a", baseHost, 2), route("/b", baseHost, 4)}}, ""},
		"every tenant access":   {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/", tenantHost, 1), route("/b", tenantHost, 3), route("/c", tenantHost, 4)}}, ""},
		"platform tenant route": {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{route("/a", tenantHost, 1)}}, "a platform plugin serves no route on a tenant host"},
		"unspecified host":      {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", 0, adminAccess)}}, "routes[0].host: undefined value 0"},
		"undefined host":        {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", 3, adminAccess)}}, "routes[0].host: undefined value 3"},
		"unspecified access":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, 0)}}, "routes[0].access: undefined value 0"},
		"undefined access":      {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, 5)}}, "routes[0].access: undefined value 5"},
		"tenant base route":     {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", baseHost, adminAccess)}}, "a tenant plugin serves no route on the base host"},
		"tenant command":        {&pluginv1.Descriptor{Commands: []string{"CreateTenant"}}, "a tenant plugin calls no Host command"},
		"platform command":      {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"CreateTenant", "SetTenantStatus"}}, ""},
		"malformed command":     {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"create_tenant"}}, "commands[0]"},
		"unknown command":       {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"DeleteTenant"}}, "commands[0]: \"DeleteTenant\" is not a Host command"},
		"settings call":         {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"SaveConfig"}}, "is not a Host command"},
		"duplicate command":     {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"SetTenantLimits", "SetTenantLimits"}}, "commands[1]: \"SetTenantLimits\" is declared twice"},
		"every command":         {&pluginv1.Descriptor{Scope: platformScope, Commands: []string{"CreateTenant", "SetTenantStatus", "ScheduleTenantDeletion", "CancelTenantDeletion", "SetTenantLimits"}}, ""},
		"duplicate route":       {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, adminAccess), route("/a", tenantHost, 3)}}, "declared twice"},
		"permissions":           {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "p.invoices.read", DefaultRoles: []string{"tenant:owner", "tenant:member", "organization:owner", "organization:admin", "organization:member", "admin:platform"}}, {Key: "p.export"}}}, ""},
		"malformed permission":  {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "p.Invoices.Read"}}}, "permissions[0].key"},
		"foreign permission":    {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "other.export"}}}, "permissions[0].key"},
		"unprefixed permission": {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "export"}}}, "permissions[0].key"},
		"bare plugin name":      {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "p."}}}, "permissions[0].key"},
		"duplicate permission":  {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "p.export"}, {Key: "p.export"}}}, "permissions[1].key"},
		"malformed role":        {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "p.export", DefaultRoles: []string{"Owner"}}}}, "permissions[0].default_roles[0]"},
		"unqualified role":      {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "p.export", DefaultRoles: []string{"owner"}}}}, "permissions[0].default_roles[0]"},
		"unknown role":          {&pluginv1.Descriptor{Permissions: []*pluginv1.Permission{{Key: "p.export", DefaultRoles: []string{"organization:guest"}}}}, "permissions[0].default_roles[0]"},
		"route permissions":     {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{{Prefix: "/a", Host: baseHost, Access: pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL}, {Prefix: "/b", Host: baseHost, Access: pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL, Permission: "p.read"}}, Permissions: []*pluginv1.Permission{{Key: "p.read"}}}, ""},
		"undeclared route key":  {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/a", Host: tenantHost, Access: adminAccess, Permission: "p.missing"}}}, "routes[0].permission"},
		"admin without key":     {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/a", Host: tenantHost, Access: adminAccess}}}, "a member or admin route needs a permission"},
		"member without key":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/a", Host: tenantHost, Access: pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER}}}, "a member or admin route needs a permission"},
		"anonymous with key":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{{Prefix: "/a", Host: tenantHost, Access: pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS, Permission: "p.read"}}, Permissions: []*pluginv1.Permission{{Key: "p.read"}}}, "an anonymous route needs no permission"},
		"member on base host":   {&pluginv1.Descriptor{Scope: platformScope, Routes: []*pluginv1.Route{route("/a", baseHost, 3)}}, "routes[0].access"},
		"principal on tenant":   {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, 2)}}, "routes[0].access"},
		"navigation":            {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/billing", tenantHost, adminAccess)}, Permissions: []*pluginv1.Permission{{Key: "p.read"}}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing", "pt-BR": "Cobrança"}, Path: "/billing/invoices", Permission: "p.read"}}}, ""},
		"navigation at route":   {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/billing", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing"}, Path: "/billing"}}}, ""},
		"navigation sibling":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/billing", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing"}, Path: "/billings"}}}, "navigation[0].path"},
		"navigation no route":   {&pluginv1.Descriptor{Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "Billing"}, Path: "/billing"}}}, "navigation[0].path"},
		"navigation no en":      {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/b", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"fr": "Facturation"}, Path: "/b"}}}, "an en label is required"},
		"navigation bad tag":    {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/b", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "B", "fr_FR": "B"}, Path: "/b"}}}, "navigation[0].label"},
		"navigation empty text": {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/b", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "B", "fr": ""}, Path: "/b"}}}, "navigation[0].label"},
		"navigation permission": {&pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/b", tenantHost, adminAccess)}, Navigation: []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "B"}, Path: "/b", Permission: "missing"}}}, "navigation[0].permission"},
		"slots":                 {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home"}, {Name: "tenant.console.overview"}}}, ""},
		"unknown slot":          {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "admin.overview"}}}, "slots[0].name"},
		"malformed slot":        {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "Tenant Home"}}}, "slots[0].name"},
		"duplicate slot":        {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home"}, {Name: "tenant.home"}}}, "slots[1].name"},
		"platform slot":         {&pluginv1.Descriptor{Scope: platformScope, Slots: []*pluginv1.Slot{{Name: "tenant.home"}}}, "a platform plugin renders no slot"},
		"event types":           {&pluginv1.Descriptor{EventTypes: []string{"member.updated.v1", "tenant.created.v1"}}, ""},
		"duplicate event type":  {&pluginv1.Descriptor{EventTypes: []string{"member.updated.v1", "member.updated.v1"}}, "event_types[1]"},
		"extension services":    {&pluginv1.Descriptor{ExtensionServices: []string{"acme.billing.v1.Invoices", "acme.v1.Echo"}}, ""},
		"bare service name":     {&pluginv1.Descriptor{ExtensionServices: []string{"Invoices"}}, "extension_services[0]"},
		"malformed service":     {&pluginv1.Descriptor{ExtensionServices: []string{"acme/v1.Echo"}}, "extension_services[0]"},
		"reserved service":      {&pluginv1.Descriptor{ExtensionServices: []string{"pluginsdk.v1.Plugin"}}, "extension_services[0]"},
		"grpc service":          {&pluginv1.Descriptor{ExtensionServices: []string{"grpc.health.v1.Health"}}, "extension_services[0]"},
		"duplicate service":     {&pluginv1.Descriptor{ExtensionServices: []string{"acme.v1.Echo", "acme.v1.Echo"}}, "extension_services[1]"},
	} {
		t.Run(name, func(t *testing.T) {
			assertValidation(t, validateManifest(named(test.descriptor)), test.want)
		})
	}
}

func TestValidateManifestRoutePrefixes(t *testing.T) {
	for _, prefix := range []string{"/", "/settings", "/a-1/b2", "/privacy-policy"} {
		assertValidation(t, validateManifest(named(&pluginv1.Descriptor{Routes: []*pluginv1.Route{route(prefix, tenantHost, adminAccess)}})), "")
	}
	for _, prefix := range []string{"", "relative", "/a/./b", "/a/../b", "/..", "/.", "/a.b", "/%2e", "/A", "/a_b", "/a?x", "/a#x", "/a//b", "/a/", "//", "/a b", "/é"} {
		assertValidation(t, validateManifest(named(&pluginv1.Descriptor{Routes: []*pluginv1.Route{route(prefix, tenantHost, adminAccess)}})), "routes[0].prefix")
	}
}

func TestValidateManifestRedirectOrigins(t *testing.T) {
	for _, origin := range []string{"https://example.com", "https://pay.example.com:8443", "https://x-1.example.com", "https://1password.example.com", "https://pay.example.co0", "https://0xpay.example.com"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{RedirectOrigins: []string{origin}}), "")
	}
	for _, origin := range []string{"", "http://example.com", "example.com", "https://", "https://u:p@example.com", "https://example.com:99999", "https://example.com:0", "https://example.com:", "https://example.com/", "https://example.com/path", "https://example.com?", "https://example.com?a=b", "https://example.com#", "HTTPS://example.com", "https://exa mple.com", "https://*.example.com", "https://a;b.example.com", "https://PAY.example.com", "https://'self'", "https://a,b.example.com", "https://-a.example.com", "https://a..example.com", "https://example.com.", "https://[::1]:8443", "https://192.0.2.1", "https://[2001:db8::1]", "https://127.1", "https://2130706433", "https://0x7f.1", "https://pay.123", "https://pay.0x", "https://pay.0x1f", "https://[2001:DB8::1]", "https://[2001:db8:0:0:0:0:0:1]", "https://example.com:0443", "https://example.com:+443"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{RedirectOrigins: []string{origin}}), "redirect_origins[0]")
	}
}

func TestValidateManifestEventTypes(t *testing.T) {
	for _, value := range []string{"member.updated.v1", "tenant_domain.status_changed.v1", "member.updated.v12"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{EventTypes: []string{value}}), "")
	}
	for _, value := range []string{"", "member", "member.updated", ".updated.v1", "member..v1", "a.b.c.v1", "member.updated.v0", "member.updated.V1", "Member.updated.v1", "member.updated.v01"} {
		assertValidation(t, validateManifest(&pluginv1.Descriptor{EventTypes: []string{value}}), "event_types[0]")
	}
}

func TestValidateRoutesPort(t *testing.T) {
	routes := &pluginv1.Descriptor{Routes: []*pluginv1.Route{route("/a", tenantHost, adminAccess)}}
	assertValidation(t, validateRoutesPort(&pluginv1.Descriptor{}, 0), "")
	assertValidation(t, validateRoutesPort(routes, 1), "")
	assertValidation(t, validateRoutesPort(routes, 65535), "")
	assertValidation(t, validateRoutesPort(routes, 0), "declares routes but serves no UI")
}

func TestValidateManifestSlotPermissions(t *testing.T) {
	declared := []*pluginv1.Permission{{Key: "p.read"}}
	assertValidation(t, validateManifest(&pluginv1.Descriptor{Name: "p", Permissions: declared, Slots: []*pluginv1.Slot{{Name: "tenant.home", Permission: "p.read"}}}), "")
	assertValidation(t, validateManifest(&pluginv1.Descriptor{Name: "p", Slots: []*pluginv1.Slot{{Name: "tenant.home", Permission: "p.missing"}}}), "slots[0].permission")
}

func TestRefuseUnserved(t *testing.T) {
	for name, test := range map[string]struct {
		descriptor *pluginv1.Descriptor
		want       string
	}{
		"nothing declared": {&pluginv1.Descriptor{}, ""},
		"served sections": {&pluginv1.Descriptor{
			Scope:             platformScope,
			Routes:            []*pluginv1.Route{{Prefix: "/", Host: baseHost, Access: adminAccess, Permission: "p.manage"}, route("/me", baseHost, pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL)},
			Permissions:       []*pluginv1.Permission{{Key: "p.manage"}},
			Navigation:        []*pluginv1.NavigationEntry{{Label: map[string]string{"en": "P"}, Path: "/"}},
			RedirectOrigins:   []string{"https://pay.example.com"},
			Commands:          []string{"CreateTenant"},
			EventTypes:        []string{"member.updated.v1"},
			ExtensionServices: []string{"acme.v1.Billing"},
		}, ""},
		"slots":       {&pluginv1.Descriptor{Slots: []*pluginv1.Slot{{Name: "tenant.home"}}}, ""},
		"data schema": {&pluginv1.Descriptor{DataSchemaVersion: 1}, "data_schema_version:"},
	} {
		t.Run(name, func(t *testing.T) {
			assertValidation(t, refuseUnserved(test.descriptor), test.want)
		})
	}
}

func assertValidation(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("refused: %v", err)
	case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
		t.Errorf("error = %v, want it to contain %q", err, want)
	}
}

func TestPluginsReturnsACopyOfTheManifest(t *testing.T) {
	manager := New(Options{})
	manager.entries["billing"] = &entry{plugin: Plugin{Name: "billing", Manifest: pluginsdk.ManifestFromProto(&pluginv1.Descriptor{
		Routes:      []*pluginv1.Route{route("/billing", tenantHost, adminAccess)},
		Permissions: []*pluginv1.Permission{{Key: "billing.read", DefaultRoles: []string{"tenant:owner"}}},
	})}}
	first := manager.Plugins()[0].Manifest
	first.Routes[0].Prefix = "/changed"
	first.Permissions[0].DefaultRoles[0] = "changed"
	second := manager.Plugins()[0].Manifest
	if second.Routes[0].Prefix != "/billing" || second.Permissions[0].DefaultRoles[0] != "tenant:owner" {
		t.Fatalf("Plugins shares the stored manifest: %+v", second)
	}
}

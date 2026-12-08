package pluginhost

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

var (
	// A route prefix is an absolute path of lower-case letters, digits and
	// hyphens: no dot segment, escape, query or empty segment can appear.
	routePrefix = regexp.MustCompile(`^/(?:[a-z0-9-]+(?:/[a-z0-9-]+)*)?$`)
	// A dotted lower-case name, such as invoices.read or tenant.home.
	dottedName = regexp.MustCompile(`^[a-z][a-z0-9_]*(?:\.[a-z][a-z0-9_]*)*$`)
	// An event type follows the application facts: <resource>.<action>.v<n>.
	eventType = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*\.v[1-9][0-9]*$`)
	// The full name of a gRPC service: a package and a service name, such as
	// acme.billing.v1.Invoices.
	serviceName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+$`)
	// A language tag, such as en, pt-BR or x-demo.
	languageTag = regexp.MustCompile(`^(?:[A-Za-z]{2,8}(?:-[A-Za-z0-9]{1,8})*|[Xx](?:-[A-Za-z0-9]{1,8})+)$`)
	// A lower-case DNS host name, such as pay.example.com.
	hostName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*$`)
	// A last label a browser reads as a number, which makes the whole host
	// an IPv4 address, such as 127.1 or 0x7f.1.
	numericLabel = regexp.MustCompile(`(?:^|\.)(?:[0-9]+|0x[0-9a-f]*)$`)
)

// hostCommands are the Host commands a platform plugin may declare: the
// tenancy commands.
var hostCommands = map[string]bool{
	pluginsdk.CommandCreateTenant: true, pluginsdk.CommandSetTenantStatus: true,
	pluginsdk.CommandScheduleTenantDeletion: true, pluginsdk.CommandCancelTenantDeletion: true,
	pluginsdk.CommandSetTenantLimits: true,
}

// hostSlots are the slots the host renders: both on tenant pages.
var hostSlots = map[string]bool{pluginsdk.SlotTenantHome: true, pluginsdk.SlotTenantConsoleOverview: true}

// grantableRoles are the roles a permission can be granted to by default.
var grantableRoles = map[string]bool{
	pluginsdk.RoleTenantOwner: true, pluginsdk.RoleTenantMember: true,
	pluginsdk.RoleOrganizationOwner: true, pluginsdk.RoleOrganizationAdmin: true, pluginsdk.RoleOrganizationMember: true,
	pluginsdk.RolePlatformAdmin: true,
}

// surfaces are the access levels each host serves: principal pages live on
// the base host, member pages on tenant hosts, and the admin space on both,
// as the tenant console or the platform console.
var surfaces = map[pluginv1.RouteHost]map[pluginv1.RouteAccess]bool{
	pluginv1.RouteHost_ROUTE_HOST_BASE:   {pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS: true, pluginv1.RouteAccess_ROUTE_ACCESS_PRINCIPAL: true, pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN: true},
	pluginv1.RouteHost_ROUTE_HOST_TENANT: {pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS: true, pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER: true, pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN: true},
}

// validateManifest checks what a descriptor declares before the host starts
// its Host service. An unspecified scope is TENANT; every other enum must
// hold a value the host defines, so a newer plugin is refused rather than
// partly understood. Permission keys start with the plugin name.
func validateManifest(descriptor *pluginv1.Descriptor) error {
	scope := descriptor.GetScope()
	if scope == pluginv1.Scope_SCOPE_UNSPECIFIED {
		scope = pluginv1.Scope_SCOPE_TENANT
	}
	if _, ok := pluginv1.Scope_name[int32(scope)]; !ok {
		return fmt.Errorf("scope: undefined value %d", scope)
	}
	tenant := scope == pluginv1.Scope_SCOPE_TENANT

	permissions := map[string]bool{}
	for i, permission := range descriptor.GetPermissions() {
		field := fmt.Sprintf("permissions[%d]", i)
		action, ok := strings.CutPrefix(permission.GetKey(), descriptor.GetName()+".")
		if !ok || !dottedName.MatchString(action) {
			return fmt.Errorf("%s.key: %q is not the plugin name, a dot and a dotted lower-case action", field, permission.GetKey())
		}
		if permissions[permission.GetKey()] {
			return fmt.Errorf("%s.key: %q is declared twice", field, permission.GetKey())
		}
		permissions[permission.GetKey()] = true
		for j, role := range permission.GetDefaultRoles() {
			if !grantableRoles[role] {
				return fmt.Errorf("%s.default_roles[%d]: %q is not a role a permission is granted to", field, j, role)
			}
		}
	}

	routes := map[string]bool{}
	for i, route := range descriptor.GetRoutes() {
		field := fmt.Sprintf("routes[%d]", i)
		if !definedNonZero(pluginv1.RouteHost_name, int32(route.GetHost())) {
			return fmt.Errorf("%s.host: undefined value %d", field, route.GetHost())
		}
		if !definedNonZero(pluginv1.RouteAccess_name, int32(route.GetAccess())) {
			return fmt.Errorf("%s.access: undefined value %d", field, route.GetAccess())
		}
		if tenant && route.GetHost() == pluginv1.RouteHost_ROUTE_HOST_BASE {
			return fmt.Errorf("%s.host: a tenant plugin serves no route on the base host", field)
		}
		if !tenant && route.GetHost() == pluginv1.RouteHost_ROUTE_HOST_TENANT {
			return fmt.Errorf("%s.host: a platform plugin serves no route on a tenant host", field)
		}
		if !surfaces[route.GetHost()][route.GetAccess()] {
			return fmt.Errorf("%s.access: %s is not served on %s", field, route.GetAccess(), route.GetHost())
		}
		if !routePrefix.MatchString(route.GetPrefix()) {
			return fmt.Errorf("%s.prefix: %q is not an absolute path of lower-case letters, digits and hyphens", field, route.GetPrefix())
		}
		switch access, permission := route.GetAccess(), route.GetPermission(); {
		case access == pluginv1.RouteAccess_ROUTE_ACCESS_ANONYMOUS && permission != "":
			return fmt.Errorf("%s.permission: an anonymous route needs no permission", field)
		case (access == pluginv1.RouteAccess_ROUTE_ACCESS_MEMBER || access == pluginv1.RouteAccess_ROUTE_ACCESS_ADMIN) && permission == "":
			return fmt.Errorf("%s.permission: a member or admin route needs a permission", field)
		case permission != "" && !permissions[permission]:
			return fmt.Errorf("%s.permission: %q is not declared", field, permission)
		}
		key := route.GetHost().String() + route.GetPrefix()
		if routes[key] {
			return fmt.Errorf("%s.prefix: %q is declared twice on that host", field, route.GetPrefix())
		}
		routes[key] = true
	}

	for i, entry := range descriptor.GetNavigation() {
		field := fmt.Sprintf("navigation[%d]", i)
		if entry.GetLabel()["en"] == "" {
			return fmt.Errorf("%s.label: an en label is required", field)
		}
		for tag, text := range entry.GetLabel() {
			if !languageTag.MatchString(tag) || text == "" {
				return fmt.Errorf("%s.label: %q needs a language tag and a text", field, tag)
			}
		}
		if !routePrefix.MatchString(entry.GetPath()) || !underRoute(entry.GetPath(), descriptor.GetRoutes()) {
			return fmt.Errorf("%s.path: %q is not under a route of the plugin", field, entry.GetPath())
		}
		if entry.GetPermission() != "" && !permissions[entry.GetPermission()] {
			return fmt.Errorf("%s.permission: %q is not declared", field, entry.GetPermission())
		}
	}

	slots := map[string]bool{}
	for i, slot := range descriptor.GetSlots() {
		if slot.GetPermission() != "" && !permissions[slot.GetPermission()] {
			return fmt.Errorf("slots[%d].permission: %q is not declared", i, slot.GetPermission())
		}
		field := fmt.Sprintf("slots[%d].name", i)
		if !hostSlots[slot.GetName()] {
			return fmt.Errorf("%s: %q is not a host slot", field, slot.GetName())
		}
		if !tenant {
			return fmt.Errorf("%s: a platform plugin renders no slot", field)
		}
		if slots[slot.GetName()] {
			return fmt.Errorf("%s: %q is declared twice", field, slot.GetName())
		}
		slots[slot.GetName()] = true
	}

	eventTypes := map[string]bool{}
	for i, value := range descriptor.GetEventTypes() {
		if !eventType.MatchString(value) {
			return fmt.Errorf("event_types[%d]: %q is not <resource>.<action>.v<n>", i, value)
		}
		if eventTypes[value] {
			return fmt.Errorf("event_types[%d]: %q is declared twice", i, value)
		}
		eventTypes[value] = true
	}
	services := map[string]bool{}
	for i, name := range descriptor.GetExtensionServices() {
		if !serviceName.MatchString(name) || pluginsdk.ReservedServiceName(name) {
			return fmt.Errorf("extension_services[%d]: %q is not the full name of a service of the plugin's own package", i, name)
		}
		if services[name] {
			return fmt.Errorf("extension_services[%d]: %q is declared twice", i, name)
		}
		services[name] = true
	}
	for i, origin := range descriptor.GetRedirectOrigins() {
		if err := validateOrigin(origin); err != nil {
			return fmt.Errorf("redirect_origins[%d]: %w", i, err)
		}
	}
	if tenant && len(descriptor.GetCommands()) > 0 {
		return errors.New("commands: a tenant plugin calls no Host command")
	}
	commands := map[string]bool{}
	for i, command := range descriptor.GetCommands() {
		if !hostCommands[command] {
			return fmt.Errorf("commands[%d]: %q is not a Host command", i, command)
		}
		if commands[command] {
			return fmt.Errorf("commands[%d]: %q is declared twice", i, command)
		}
		commands[command] = true
	}
	return nil
}

// refuseUnserved refuses a declaration this host does not serve yet, so no
// plugin runs with part of its manifest silently ignored: a data schema
// version.
func refuseUnserved(descriptor *pluginv1.Descriptor) error {
	if descriptor.GetDataSchemaVersion() != 0 {
		return errors.New("data_schema_version: this host does not serve this declaration yet")
	}
	return nil
}

// validateRoutesPort refuses routes from a plugin that serves no UI.
func validateRoutesPort(descriptor *pluginv1.Descriptor, uiPort uint32) error {
	if uiPort == 0 && len(descriptor.GetRoutes()) > 0 {
		return errors.New("routes: the plugin declares routes but serves no UI")
	}
	return nil
}

func definedNonZero(names map[int32]string, value int32) bool {
	_, ok := names[value]
	return ok && value != 0
}

// underRoute reports whether path is a route prefix or lies below one, by
// segment.
func underRoute(path string, routes []*pluginv1.Route) bool {
	for _, route := range routes {
		prefix := route.GetPrefix()
		if path == prefix || prefix == "/" || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// validateOrigin accepts a bare https origin: a scheme, a host and an
// optional port, written exactly as its parts, with nothing after it.
func validateOrigin(origin string) error {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Scheme+"://"+parsed.Host != origin {
		return fmt.Errorf("%q is not an https origin", origin)
	}
	// The origin is a source of the Content Security Policy too: a wildcard,
	// a delimiter or a quote in it would widen or split the policy, and an IP
	// address, in any spelling, matches no CSP host source.
	if host := parsed.Hostname(); !hostName.MatchString(host) || numericLabel.MatchString(host) {
		return fmt.Errorf("%q is not a lower-case host name", origin)
	}
	if port := parsed.Port(); port != "" || strings.HasSuffix(parsed.Host, ":") {
		if number, err := strconv.Atoi(port); err != nil || number < 1 || number > 65535 || strconv.Itoa(number) != port {
			return fmt.Errorf("%q has an invalid port", origin)
		}
	}
	return nil
}

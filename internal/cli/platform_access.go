package cli

import (
	"github.com/beewii/console/internal/core/access"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// platformAccess resolves stored platform roles through the access engine.
// The platform context keeps its own vocabulary and never imports access:
// this adapter converts one into the other.
type platformAccess struct{ catalog access.Catalog }

func newPlatformAccess() platformAccess {
	catalog := access.Catalog{Scope: "platform", Implications: map[string][]string{}}
	for _, permission := range platformdomain.Permissions() {
		catalog.Permissions = append(catalog.Permissions, string(permission))
	}
	for permission, implied := range platformdomain.Implications() {
		catalog.Implications[string(permission)] = permissionKeys(implied)
	}
	for _, role := range platformdomain.BuiltinRoles() {
		catalog.Roles = append(catalog.Roles, access.Role{Name: role.Name, Permissions: permissionKeys(role.Permissions)})
	}
	return platformAccess{catalog: catalog}
}

// PlatformPermissions returns the union of the permissions roles grant;
// an unknown role grants none.
func (a platformAccess) PlatformPermissions(roles []string) []platformdomain.Permission {
	keys := access.Resolve(a.catalog, roles).Keys()
	permissions := make([]platformdomain.Permission, 0, len(keys))
	for _, key := range keys {
		permissions = append(permissions, platformdomain.Permission(key))
	}
	return permissions
}

// AssignableRoles returns the platform roles an actor holding held may
// assign, change or revoke: those whose every permission held contains.
func (a platformAccess) AssignableRoles(held []platformdomain.Permission) []string {
	return access.Assignable(a.catalog, permissionKeys(held))
}

func permissionKeys(permissions []platformdomain.Permission) []string {
	keys := make([]string, 0, len(permissions))
	for _, permission := range permissions {
		keys = append(keys, string(permission))
	}
	return keys
}

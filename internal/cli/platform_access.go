package cli

import (
	"slices"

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

// PlatformPermissions returns the union of the permissions roles grant. A
// custom role grants the explicit permissions grants holds for its
// reference, closed like a built-in role's; an unknown role grants none.
func (a platformAccess) PlatformPermissions(roles []string, grants map[string][]string) []platformdomain.Permission {
	return permissions(access.Resolve(a.withCustom(grants), roles).Keys())
}

// AssignableRoles returns the references of the platform roles an actor
// holding held may assign, change or revoke: the built-in roles, then the
// custom ones, whose every permission held contains.
func (a platformAccess) AssignableRoles(held []platformdomain.Permission, custom []platformdomain.CustomRole) []string {
	grants := make(map[string][]string, len(custom))
	for _, role := range custom {
		grants[role.Ref()] = permissionKeys(role.Permissions)
	}
	catalog := a.catalog
	catalog.Roles = slices.Clone(a.catalog.Roles)
	for _, role := range custom {
		catalog.Roles = append(catalog.Roles, access.Role{Name: role.Ref(), Permissions: grants[role.Ref()]})
	}
	return access.Assignable(catalog, permissionKeys(held))
}

// Closure returns explicit closed over the catalog's implications.
func (a platformAccess) Closure(explicit []platformdomain.Permission) []platformdomain.Permission {
	return permissions(access.Close(a.catalog, permissionKeys(explicit)).Keys())
}

// ImpliedBy returns the permissions of explicit through which permission is
// implied.
func (a platformAccess) ImpliedBy(explicit []platformdomain.Permission, permission platformdomain.Permission) []platformdomain.Permission {
	return permissions(access.ImpliedBy(a.catalog, permissionKeys(explicit), string(permission)))
}

// withCustom returns the catalog with the custom roles of grants appended
// under their references. A key that does not name a custom role is
// ignored, so grants cannot redefine a built-in role.
func (a platformAccess) withCustom(grants map[string][]string) access.Catalog {
	catalog := a.catalog
	catalog.Roles = slices.Clone(a.catalog.Roles)
	for ref, keys := range grants {
		if _, ok := platformdomain.CustomRoleID(ref); ok {
			catalog.Roles = append(catalog.Roles, access.Role{Name: ref, Permissions: keys})
		}
	}
	return catalog
}

// permissions returns keys in catalog order. The engine drops every key the
// catalog does not declare, so none is lost here.
func permissions(keys []string) []platformdomain.Permission {
	var out []platformdomain.Permission
	for _, permission := range platformdomain.Permissions() {
		if slices.Contains(keys, string(permission)) {
			out = append(out, permission)
		}
	}
	return out
}

func permissionKeys(permissions []platformdomain.Permission) []string {
	keys := make([]string, 0, len(permissions))
	for _, permission := range permissions {
		keys = append(keys, string(permission))
	}
	return keys
}

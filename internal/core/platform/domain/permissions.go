package domain

// Permission names one platform act. Every platform route and service method
// asks for one, never for a role name.
type Permission string

const (
	PermissionTenantsRead      Permission = "tenants.read"
	PermissionTenantsCreate    Permission = "tenants.create"
	PermissionTenantsEdit      Permission = "tenants.edit"
	PermissionTenantsSuspend   Permission = "tenants.suspend"
	PermissionTenantsDelete    Permission = "tenants.delete"
	PermissionDomainsManage    Permission = "domains.manage"
	PermissionContactsRead     Permission = "contacts.read"
	PermissionContactsManage   Permission = "contacts.manage"
	PermissionOwnersAdd        Permission = "owners.add"
	PermissionApplicationsRead Permission = "applications.read"
	PermissionPluginsUse       Permission = "plugins.use"
	// PermissionPluginsOffer offers tenant plugins to tenants and withdraws
	// them.
	PermissionPluginsOffer Permission = "plugins.offer"
	PermissionTeamRead     Permission = "team.read"
	PermissionTeamManage   Permission = "team.manage"
	PermissionRolesManage  Permission = "roles.manage"
	PermissionAuditRead    Permission = "audit.read"
)

// Built-in platform roles. They are defined here, never stored as rows, so a
// new permission reaches them with the code that declares it.
const (
	RoleAdmin    = "admin:platform"
	RoleOperator = "operator:platform"
)

// Permissions is the platform catalog, in a fixed order.
func Permissions() []Permission {
	return []Permission{
		PermissionTenantsRead, PermissionTenantsCreate, PermissionTenantsEdit, PermissionTenantsSuspend, PermissionTenantsDelete,
		PermissionDomainsManage,
		PermissionContactsRead, PermissionContactsManage, PermissionOwnersAdd,
		PermissionApplicationsRead, PermissionPluginsUse, PermissionPluginsOffer,
		PermissionTeamRead, PermissionTeamManage, PermissionRolesManage,
		PermissionAuditRead,
	}
}

// Implications maps each permission to the permissions it needs to be of any
// use: an act on a tenant needs to read the tenant first.
func Implications() map[Permission][]Permission {
	return map[Permission][]Permission{
		PermissionTenantsCreate:  {PermissionTenantsRead},
		PermissionTenantsEdit:    {PermissionTenantsRead},
		PermissionTenantsSuspend: {PermissionTenantsRead},
		PermissionTenantsDelete:  {PermissionTenantsRead},
		PermissionDomainsManage:  {PermissionTenantsRead},
		PermissionContactsRead:   {PermissionTenantsRead},
		PermissionContactsManage: {PermissionContactsRead},
		PermissionOwnersAdd:      {PermissionContactsRead},
		PermissionTeamManage:     {PermissionTeamRead},
		PermissionRolesManage:    {PermissionTeamRead},
		// The offer lives on the plugins page and names tenants.
		PermissionPluginsOffer: {PermissionPluginsUse, PermissionTenantsRead},
	}
}

// Role is a built-in platform role and the permissions it grants directly.
type Role struct {
	Name        string
	Permissions []Permission
}

// BuiltinRoles returns admin:platform, which holds the whole catalog, and
// operator:platform, which holds an explicit list: every act and the platform
// journal, but not the team and its roles. The list is explicit so that a new
// permission reaches operators only once someone decides it should.
func BuiltinRoles() []Role {
	return []Role{
		{Name: RoleAdmin, Permissions: Permissions()},
		{Name: RoleOperator, Permissions: []Permission{
			PermissionTenantsRead, PermissionTenantsCreate, PermissionTenantsEdit, PermissionTenantsSuspend, PermissionTenantsDelete,
			PermissionDomainsManage,
			PermissionContactsRead, PermissionContactsManage, PermissionOwnersAdd,
			PermissionApplicationsRead, PermissionPluginsUse, PermissionPluginsOffer,
			PermissionAuditRead,
		}},
	}
}

package cli

import (
	"slices"
	"testing"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

func TestPlatformAccessResolvesBuiltinRoles(t *testing.T) {
	resolver := newPlatformAccess()
	admin := resolver.PlatformPermissions([]string{platformdomain.RoleAdmin}, nil)
	if len(admin) != len(platformdomain.Permissions()) {
		t.Fatalf("admin holds %v", admin)
	}
	operator := resolver.PlatformPermissions([]string{platformdomain.RoleOperator}, nil)
	for _, withheld := range []platformdomain.Permission{platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage, platformdomain.PermissionRolesManage} {
		if slices.Contains(operator, withheld) {
			t.Fatalf("operator holds %s", withheld)
		}
	}
	if len(operator) != len(platformdomain.Permissions())-3 {
		t.Fatalf("operator holds %v", operator)
	}
	for _, role := range []string{"", "owner", "ADMIN:PLATFORM"} {
		if got := resolver.PlatformPermissions([]string{role}, nil); len(got) != 0 {
			t.Fatalf("%q holds %v", role, got)
		}
	}
}

func TestPlatformAccessUnitesRoles(t *testing.T) {
	resolver := newPlatformAccess()
	both := resolver.PlatformPermissions([]string{"owner", platformdomain.RoleOperator, platformdomain.RoleAdmin}, nil)
	if len(both) != len(platformdomain.Permissions()) {
		t.Fatalf("operator and admin hold %v", both)
	}
	if got := resolver.PlatformPermissions(nil, nil); len(got) != 0 {
		t.Fatalf("no role holds %v", got)
	}
}

func TestPlatformAccessAssignableRoles(t *testing.T) {
	resolver := newPlatformAccess()
	admin := resolver.PlatformPermissions([]string{platformdomain.RoleAdmin}, nil)
	if got := resolver.AssignableRoles(admin, nil); !slices.Equal(got, []string{platformdomain.RoleAdmin, platformdomain.RoleOperator}) {
		t.Fatalf("admin assigns %v", got)
	}
	operator := resolver.PlatformPermissions([]string{platformdomain.RoleOperator}, nil)
	if got := resolver.AssignableRoles(append(operator, platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage), nil); !slices.Equal(got, []string{platformdomain.RoleOperator}) {
		t.Fatalf("an operator managing the team assigns %v", got)
	}
	if got := resolver.AssignableRoles([]platformdomain.Permission{platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage}, nil); len(got) != 0 {
		t.Fatalf("a team manager alone assigns %v", got)
	}
}

func TestPlatformAccessResolvesCustomRoles(t *testing.T) {
	resolver := newPlatformAccess()
	editor := platformdomain.CustomRole{ID: "00000000-0000-0000-0000-000000000701", Permissions: []platformdomain.Permission{platformdomain.PermissionTenantsEdit, "tenants.purge"}}
	empty := platformdomain.CustomRole{ID: "00000000-0000-0000-0000-000000000702"}
	grants := map[string][]string{editor.Ref(): {"tenants.edit", "tenants.purge"}, empty.Ref(): {}, platformdomain.RoleOperator: {"roles.manage"}}
	got := resolver.PlatformPermissions([]string{editor.Ref(), empty.Ref()}, grants)
	if !slices.Equal(got, []platformdomain.Permission{platformdomain.PermissionTenantsRead, platformdomain.PermissionTenantsEdit}) {
		t.Fatalf("editor holds %v", got)
	}
	// grants cannot redefine a built-in role, and a role it does not define
	// grants nothing.
	operator := resolver.PlatformPermissions([]string{platformdomain.RoleOperator}, grants)
	if slices.Contains(operator, platformdomain.PermissionRolesManage) {
		t.Fatalf("operator holds %v", operator)
	}
	if got := resolver.PlatformPermissions([]string{"custom:00000000-0000-0000-0000-000000000703"}, grants); len(got) != 0 {
		t.Fatalf("a missing role holds %v", got)
	}
	held := []platformdomain.Permission{platformdomain.PermissionTenantsRead, platformdomain.PermissionTenantsEdit}
	if got := resolver.AssignableRoles(held, []platformdomain.CustomRole{editor, empty}); !slices.Equal(got, []string{editor.Ref(), empty.Ref()}) {
		t.Fatalf("assignable %v", got)
	}
	if got := resolver.AssignableRoles(held[:1], []platformdomain.CustomRole{editor, empty}); !slices.Equal(got, []string{empty.Ref()}) {
		t.Fatalf("a reader assigns %v", got)
	}
	if got := resolver.Closure([]platformdomain.Permission{platformdomain.PermissionRolesManage}); !slices.Equal(got, []platformdomain.Permission{platformdomain.PermissionTeamRead, platformdomain.PermissionRolesManage}) {
		t.Fatalf("closure %v", got)
	}
	if got := resolver.ImpliedBy([]platformdomain.Permission{platformdomain.PermissionTeamManage, platformdomain.PermissionRolesManage}, platformdomain.PermissionTeamRead); len(got) != 2 {
		t.Fatalf("implied by %v", got)
	}
}

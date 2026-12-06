package cli

import (
	"slices"
	"testing"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

func TestPlatformAccessResolvesBuiltinRoles(t *testing.T) {
	resolver := newPlatformAccess()
	admin := resolver.PlatformPermissions([]string{platformdomain.RoleAdmin})
	if len(admin) != len(platformdomain.Permissions()) {
		t.Fatalf("admin holds %v", admin)
	}
	operator := resolver.PlatformPermissions([]string{platformdomain.RoleOperator})
	for _, withheld := range []platformdomain.Permission{platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage, platformdomain.PermissionRolesManage} {
		if slices.Contains(operator, withheld) {
			t.Fatalf("operator holds %s", withheld)
		}
	}
	if len(operator) != len(platformdomain.Permissions())-3 {
		t.Fatalf("operator holds %v", operator)
	}
	for _, role := range []string{"", "owner", "ADMIN:PLATFORM"} {
		if got := resolver.PlatformPermissions([]string{role}); len(got) != 0 {
			t.Fatalf("%q holds %v", role, got)
		}
	}
}

func TestPlatformAccessUnitesRoles(t *testing.T) {
	resolver := newPlatformAccess()
	both := resolver.PlatformPermissions([]string{"owner", platformdomain.RoleOperator, platformdomain.RoleAdmin})
	if len(both) != len(platformdomain.Permissions()) {
		t.Fatalf("operator and admin hold %v", both)
	}
	if got := resolver.PlatformPermissions(nil); len(got) != 0 {
		t.Fatalf("no role holds %v", got)
	}
}

func TestPlatformAccessAssignableRoles(t *testing.T) {
	resolver := newPlatformAccess()
	admin := resolver.PlatformPermissions([]string{platformdomain.RoleAdmin})
	if got := resolver.AssignableRoles(admin); !slices.Equal(got, []string{platformdomain.RoleAdmin, platformdomain.RoleOperator}) {
		t.Fatalf("admin assigns %v", got)
	}
	operator := resolver.PlatformPermissions([]string{platformdomain.RoleOperator})
	if got := resolver.AssignableRoles(append(operator, platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage)); !slices.Equal(got, []string{platformdomain.RoleOperator}) {
		t.Fatalf("an operator managing the team assigns %v", got)
	}
	if got := resolver.AssignableRoles([]platformdomain.Permission{platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage}); len(got) != 0 {
		t.Fatalf("a team manager alone assigns %v", got)
	}
}

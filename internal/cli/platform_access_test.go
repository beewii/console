package cli

import (
	"slices"
	"testing"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

func TestPlatformAccessResolvesBuiltinRoles(t *testing.T) {
	resolver := newPlatformAccess()
	admin := resolver.PlatformPermissions(platformdomain.RoleAdmin)
	if len(admin) != len(platformdomain.Permissions()) {
		t.Fatalf("admin holds %v", admin)
	}
	operator := resolver.PlatformPermissions(platformdomain.RoleOperator)
	for _, withheld := range []platformdomain.Permission{platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage, platformdomain.PermissionRolesManage} {
		if slices.Contains(operator, withheld) {
			t.Fatalf("operator holds %s", withheld)
		}
	}
	if len(operator) != len(platformdomain.Permissions())-3 {
		t.Fatalf("operator holds %v", operator)
	}
	for _, role := range []string{"", "owner", "ADMIN:PLATFORM"} {
		if got := resolver.PlatformPermissions(role); len(got) != 0 {
			t.Fatalf("%q holds %v", role, got)
		}
	}
}

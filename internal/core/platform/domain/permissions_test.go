package domain

import (
	"reflect"
	"testing"
)

func TestAdminHoldsTheWholeCatalog(t *testing.T) {
	roles := BuiltinRoles()
	if roles[0].Name != RoleAdmin || !reflect.DeepEqual(roles[0].Permissions, Permissions()) {
		t.Fatalf("admin role = %+v", roles[0])
	}
}

// TestOperatorHoldsEverythingButTeamAndRoles fails until every new permission
// is classified for operator:platform.
func TestOperatorHoldsEverythingButTeamAndRoles(t *testing.T) {
	withheld := map[Permission]bool{PermissionTeamRead: true, PermissionTeamManage: true, PermissionRolesManage: true}
	var operator Role
	for _, role := range BuiltinRoles() {
		if role.Name == RoleOperator {
			operator = role
		}
	}
	granted := map[Permission]bool{}
	for _, permission := range operator.Permissions {
		if withheld[permission] {
			t.Fatalf("operator holds %s", permission)
		}
		granted[permission] = true
	}
	for _, permission := range Permissions() {
		if !granted[permission] && !withheld[permission] {
			t.Fatalf("%s is not classified for %s: grant it or withhold it", permission, RoleOperator)
		}
	}
	if len(granted)+len(withheld) != len(Permissions()) {
		t.Fatalf("operator classification covers %d of %d permissions", len(granted)+len(withheld), len(Permissions()))
	}
}

func TestRolesAndImplicationsNameCatalogPermissions(t *testing.T) {
	known := map[Permission]bool{}
	for _, permission := range Permissions() {
		if known[permission] {
			t.Fatalf("%s is declared twice", permission)
		}
		known[permission] = true
	}
	for _, role := range BuiltinRoles() {
		for _, permission := range role.Permissions {
			if !known[permission] {
				t.Fatalf("%s grants unknown %s", role.Name, permission)
			}
		}
	}
	for permission, implied := range Implications() {
		if !known[permission] {
			t.Fatalf("implication from unknown %s", permission)
		}
		for _, target := range implied {
			if !known[target] {
				t.Fatalf("%s implies unknown %s", permission, target)
			}
		}
	}
}

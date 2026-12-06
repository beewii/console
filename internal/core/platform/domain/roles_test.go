package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestCustomRoleReferences(t *testing.T) {
	role := CustomRole{ID: "0193c0de-0000-7000-8000-000000000001"}
	if id, ok := CustomRoleID(role.Ref()); !ok || id != role.ID {
		t.Fatalf("round trip: %q %v", id, ok)
	}
	for _, ref := range []string{RoleAdmin, "custom:", "custom:not-a-uuid", "custom:0193C0DE-0000-7000-8000-000000000001", role.ID} {
		if _, ok := CustomRoleID(ref); ok {
			t.Fatalf("%q read as a custom role", ref)
		}
	}
	if !IsBuiltinRole(RoleOperator) || IsBuiltinRole(role.Ref()) {
		t.Fatal("built-in roles are misread")
	}
}

func TestPermissionResourcesGroupTheCatalog(t *testing.T) {
	for permission, resource := range map[Permission]string{PermissionTenantsDelete: "tenants", PermissionTeamManage: "team", PermissionRolesManage: "roles"} {
		if got := PermissionResource(permission); got != resource {
			t.Fatalf("%s: %q", permission, got)
		}
	}
	if !KnownPermission(PermissionRolesManage) || KnownPermission("tenants.purge") {
		t.Fatal("KnownPermission misreads the catalog")
	}
}

func TestNormalizeRoleName(t *testing.T) {
	if got, err := NormalizeRoleName("  Support desk "); err != nil || got != "Support desk" {
		t.Fatalf("got %q err=%v", got, err)
	}
	for _, name := range []string{"", "   ", strings.Repeat("é", MaxRoleNameLength+1), "a\tb", "Admin:Platform", RoleOperator, "bad\xff"} {
		var validation *ValidationError
		if _, err := NormalizeRoleName(name); !errors.As(err, &validation) || validation.Field != "name" {
			t.Fatalf("%q: %v", name, err)
		}
	}
	if _, err := NormalizeRoleName(strings.Repeat("é", MaxRoleNameLength)); err != nil {
		t.Fatalf("a name at the bound: %v", err)
	}
}

func TestNormalizeRoleDescription(t *testing.T) {
	if got, err := NormalizeRoleDescription(" Reads tenants.\nNothing else. "); err != nil || got != "Reads tenants.\nNothing else." {
		t.Fatalf("got %q err=%v", got, err)
	}
	for _, description := range []string{strings.Repeat("x", MaxRoleDescriptionLength+1), "a\x00b", "bad\xff"} {
		var validation *ValidationError
		if _, err := NormalizeRoleDescription(description); !errors.As(err, &validation) || validation.Field != "description" {
			t.Fatalf("%q: %v", description, err)
		}
	}
}

func TestRoleActionsAreDistinct(t *testing.T) {
	seen := map[string]bool{}
	for _, action := range []string{ActionRoleCreated, ActionRoleUpdated, ActionRoleDeleted, ActionRolePermissionGranted, ActionRolePermissionRevoked} {
		if seen[action] || !strings.HasPrefix(action, "platform_role.") {
			t.Fatalf("action %q", action)
		}
		seen[action] = true
	}
}

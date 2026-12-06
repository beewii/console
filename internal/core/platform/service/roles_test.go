package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/beewii/console/internal/core/platform/domain"
)

const (
	customRoleID = "00000000-0000-0000-0000-000000000701"
	otherRoleID  = "00000000-0000-0000-0000-000000000702"
)

// roleCall is what the store received from the last role act.
type roleCall struct {
	act, roleID, name, description string
	version                        int64
	permission                     domain.Permission
	granted                        bool
}

func (s *platformStore) CustomRoles(context.Context) ([]domain.CustomRole, error) {
	return s.customRoles, s.err
}
func (s *platformStore) CustomRole(_ context.Context, roleID string) (domain.CustomRole, error) {
	for _, role := range s.customRoles {
		if role.ID == roleID {
			return role, nil
		}
	}
	return domain.CustomRole{}, domain.ErrNotFound
}
func (s *platformStore) CreateRole(_ context.Context, _ domain.Actor, name, description string) (domain.CustomRole, error) {
	s.role = roleCall{act: "create", name: name, description: description}
	return domain.CustomRole{ID: customRoleID, Name: name, Description: description, Version: 1}, s.err
}
func (s *platformStore) UpdateRole(_ context.Context, _ domain.Actor, roleID string, version int64, name, description string) error {
	s.role = roleCall{act: "update", roleID: roleID, version: version, name: name, description: description}
	return s.err
}
func (s *platformStore) DeleteRole(_ context.Context, _ domain.Actor, roleID string, version int64) error {
	s.role = roleCall{act: "delete", roleID: roleID, version: version}
	return s.err
}
func (s *platformStore) SetRolePermission(_ context.Context, _ domain.Actor, roleID string, version int64, permission domain.Permission, granted bool) error {
	s.permissionActs++
	if s.stale > 0 {
		s.stale--
		return domain.ErrStale
	}
	s.role = roleCall{act: "permission", roleID: roleID, version: version, permission: permission, granted: granted}
	return s.err
}

func rolesActor(permissions ...domain.Permission) domain.Actor {
	return domain.Actor{PrincipalID: platformPrincipal, Permissions: builtinHeldRoles.Closure(append(permissions, domain.PermissionRolesManage))}
}

func TestRoleActsPassTheCheckedVersion(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{customRoles: []domain.CustomRole{{ID: customRoleID, Name: "Reader", Version: 4, Permissions: []domain.Permission{domain.PermissionTenantsRead}}}}
	service := New(store, builtinHeldRoles)
	actor := rolesActor(domain.PermissionTenantsRead)
	ref := "custom:" + customRoleID
	if _, err := service.CreateRole(ctx, actor, "  Support ", " Reads. "); err != nil || store.role != (roleCall{act: "create", name: "Support", description: "Reads."}) {
		t.Fatalf("create: %+v err=%v", store.role, err)
	}
	if err := service.UpdateRole(ctx, actor, ref, 4, "Readers", ""); err != nil || store.role != (roleCall{act: "update", roleID: customRoleID, version: 4, name: "Readers"}) {
		t.Fatalf("update: %+v err=%v", store.role, err)
	}
	if err := service.SetRolePermission(ctx, actor, ref, domain.PermissionTenantsRead, false); err != nil || store.role != (roleCall{act: "permission", roleID: customRoleID, version: 4, permission: domain.PermissionTenantsRead}) {
		t.Fatalf("revoke: %+v err=%v", store.role, err)
	}
	if err := service.DeleteRole(ctx, actor, ref); err != nil || store.role != (roleCall{act: "delete", roleID: customRoleID, version: 4}) {
		t.Fatalf("delete: %+v err=%v", store.role, err)
	}
	if err := service.UpdateRole(ctx, actor, ref, 3, "Readers", ""); !errors.Is(err, domain.ErrStale) || store.role.act != "delete" {
		t.Fatalf("an update from an old form: %v %+v", err, store.role)
	}
	store.err = domain.ErrStale
	if err := service.DeleteRole(ctx, actor, ref); !errors.Is(err, domain.ErrStale) {
		t.Fatalf("a stale act: %v", err)
	}
}

func TestRoleActsRefuseEscalationAtTheCell(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{customRoles: []domain.CustomRole{
		{ID: customRoleID, Name: "Reader", Version: 1, Permissions: []domain.Permission{domain.PermissionTenantsRead}},
		{ID: otherRoleID, Name: "Editor", Version: 1, Permissions: []domain.Permission{domain.PermissionTenantsEdit}},
	}}
	service := New(store, builtinHeldRoles)
	reader, editor := "custom:"+customRoleID, "custom:"+otherRoleID
	actor := rolesActor(domain.PermissionTenantsRead)
	refused := map[string]func() error{
		// Granting a permission the actor lacks, or one implying it.
		"grant edit":   func() error { return service.SetRolePermission(ctx, actor, reader, domain.PermissionTenantsEdit, true) },
		"grant manage": func() error { return service.SetRolePermission(ctx, actor, reader, domain.PermissionTeamManage, true) },
		// Touching a role that grants more than the actor holds, even to
		// take a permission away from it.
		"revoke beyond": func() error {
			return service.SetRolePermission(ctx, actor, editor, domain.PermissionTenantsEdit, false)
		},
		"rename beyond": func() error { return service.UpdateRole(ctx, actor, editor, 1, "Mine", "") },
		"delete beyond": func() error { return service.DeleteRole(ctx, actor, editor) },
		// Without roles.manage, nothing.
		"no roles.manage": func() error {
			return service.SetRolePermission(ctx, domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()[:1]}, reader, domain.PermissionTenantsRead, true)
		},
	}
	for name, call := range refused {
		if err := call(); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if store.role.act != "" {
		t.Fatalf("a refused act reached the store: %+v", store.role)
	}
	if err := service.SetRolePermission(ctx, actor, reader, domain.PermissionTenantsRead, true); err != nil || !store.role.granted {
		t.Fatalf("a held permission: %+v err=%v", store.role, err)
	}
}

func TestRoleActsRefuseBuiltinUnknownAndInvalid(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, builtinHeldRoles)
	admin := rolesActor(domain.Permissions()...)
	if err := service.SetRolePermission(ctx, admin, domain.RoleOperator, domain.PermissionTenantsEdit, true); !errors.Is(err, domain.ErrRefused) {
		t.Fatalf("a built-in role: %v", err)
	}
	for _, ref := range []string{"custom:" + customRoleID, "custom:nope", "owner:platform"} {
		if err := service.DeleteRole(ctx, admin, ref); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("%q: %v", ref, err)
		}
	}
	var validation *domain.ValidationError
	if err := service.SetRolePermission(ctx, admin, "custom:"+customRoleID, "tenants.purge", true); !errors.As(err, &validation) || validation.Field != "permission" {
		t.Fatalf("an unknown permission: %v", err)
	}
	if _, err := service.CreateRole(ctx, admin, domain.RoleAdmin, ""); !errors.As(err, &validation) || validation.Field != "name" {
		t.Fatalf("a built-in name: %v", err)
	}
	if store.role.act != "" {
		t.Fatalf("an invalid act reached the store: %+v", store.role)
	}
}

func TestRoleMatrixExplainsImpliedPermissions(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{customRoles: []domain.CustomRole{
		{ID: customRoleID, Name: "Reader", Version: 1, Permissions: []domain.Permission{domain.PermissionTenantsRead, domain.PermissionTenantsEdit}},
		{ID: otherRoleID, Name: "Team", Version: 1, Permissions: []domain.Permission{domain.PermissionTeamManage}},
	}}
	service := New(store, builtinHeldRoles)
	columns, err := service.RoleMatrix(ctx, rolesActor(domain.PermissionTenantsRead, domain.PermissionTenantsEdit))
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) != 4 || !columns[0].Builtin || columns[0].Ref != domain.RoleAdmin || columns[2].Name != "Reader" {
		t.Fatalf("columns %+v", columns)
	}
	reader := columns[2]
	if !reader.Explicit[domain.PermissionTenantsRead] || !slices.Equal(reader.Through[domain.PermissionTenantsRead], []domain.Permission{domain.PermissionTenantsEdit}) {
		t.Fatalf("an explicit and implied permission: %+v", reader)
	}
	if reader.Holds(domain.PermissionTeamRead) || !reader.Editable {
		t.Fatalf("reader %+v", reader)
	}
	team := columns[3]
	if !team.Holds(domain.PermissionTeamRead) || team.Explicit[domain.PermissionTeamRead] || team.Editable {
		t.Fatalf("team %+v", team)
	}
	if _, err := service.RoleMatrix(ctx, domain.Actor{PrincipalID: platformPrincipal, Permissions: []domain.Permission{domain.PermissionTenantsRead}}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("without team.read: %v", err)
	}
}

func TestSetRolePermissionDecidesAgainOnceAfterAConcurrentChange(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{customRoles: []domain.CustomRole{{ID: customRoleID, Name: "Reader", Version: 1}}, stale: 1}
	service := New(store, builtinHeldRoles)
	actor := rolesActor(domain.PermissionTenantsRead)
	ref := "custom:" + customRoleID
	if err := service.SetRolePermission(ctx, actor, ref, domain.PermissionTenantsRead, true); err != nil || store.permissionActs != 2 || !store.role.granted {
		t.Fatalf("after one concurrent change: acts=%d err=%v", store.permissionActs, err)
	}
	store.stale, store.permissionActs = 2, 0
	if err := service.SetRolePermission(ctx, actor, ref, domain.PermissionTenantsRead, true); !errors.Is(err, domain.ErrStale) || store.permissionActs != 2 {
		t.Fatalf("after two concurrent changes: acts=%d err=%v", store.permissionActs, err)
	}
}

func TestRoleMatrixOffersOnlyTheCellsTheActorMaySet(t *testing.T) {
	store := &platformStore{customRoles: []domain.CustomRole{{ID: customRoleID, Name: "Empty", Version: 1}}}
	columns, err := New(store, builtinHeldRoles).RoleMatrix(context.Background(), rolesActor(domain.PermissionTenantsRead, domain.PermissionTenantsEdit))
	if err != nil {
		t.Fatal(err)
	}
	empty := columns[2]
	if !empty.Editable || !empty.Settable[domain.PermissionTenantsEdit] || !empty.Settable[domain.PermissionTeamRead] {
		t.Fatalf("held permissions are not settable: %+v", empty.Settable)
	}
	if empty.Settable[domain.PermissionTenantsDelete] || empty.Settable[domain.PermissionTeamManage] {
		t.Fatalf("a permission beyond the actor is settable: %+v", empty.Settable)
	}
	if columns[0].Settable != nil {
		t.Fatal("a built-in role has settable cells")
	}
}

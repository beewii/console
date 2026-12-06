package service

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/beewii/console/internal/core/platform/domain"
)

// errNoRoles answers a role act on a service built without a role resolver.
var errNoRoles = errors.New("platform roles unavailable")

// RoleMatrix returns the built-in roles, then the custom ones by name, each
// with the permissions it grants explicitly and through implications.
func (s *Service) RoleMatrix(ctx context.Context, actor domain.Actor) ([]domain.RoleColumn, error) {
	if err := domain.Authorize(actor, domain.PermissionTeamRead); err != nil {
		return nil, err
	}
	if s.roles == nil {
		return nil, errNoRoles
	}
	custom, err := s.store.CustomRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform roles: %w", err)
	}
	var columns []domain.RoleColumn
	for _, role := range domain.BuiltinRoles() {
		columns = append(columns, s.roleColumn(domain.RoleColumn{Ref: role.Name, Builtin: true}, role.Permissions))
	}
	for _, role := range custom {
		column := s.roleColumn(domain.RoleColumn{Ref: role.Ref(), Name: role.Name, Role: role}, role.Permissions)
		column.Editable = s.mayEdit(actor, role) == nil
		if column.Editable {
			column.Settable = map[domain.Permission]bool{}
			for _, permission := range domain.Permissions() {
				column.Settable[permission] = column.Explicit[permission] || s.mayEdit(actor, withPermission(role, permission)) == nil
			}
		}
		columns = append(columns, column)
	}
	return columns, nil
}

func (s *Service) roleColumn(column domain.RoleColumn, explicit []domain.Permission) domain.RoleColumn {
	column.Explicit, column.Through = map[domain.Permission]bool{}, map[domain.Permission][]domain.Permission{}
	for _, permission := range explicit {
		column.Explicit[permission] = true
	}
	for _, permission := range s.roles.Closure(explicit) {
		column.Through[permission] = s.roles.ImpliedBy(explicit, permission)
	}
	return column
}

// mayEdit is the escalation guard of a role act: the actor holds
// roles.manage and every permission the role grants, implications included.
// A role act that changes the role's permissions checks the new set too.
func (s *Service) mayEdit(actor domain.Actor, role domain.CustomRole) error {
	if err := domain.Authorize(actor, domain.PermissionRolesManage); err != nil {
		return err
	}
	if s.roles == nil {
		return errNoRoles
	}
	for _, permission := range s.roles.Closure(role.Permissions) {
		if !actor.Can(permission) {
			return domain.ErrForbidden
		}
	}
	return nil
}

// editableRole reads a custom role the actor may change. A built-in role is
// code: it is refused, never found.
func (s *Service) editableRole(ctx context.Context, actor domain.Actor, ref string) (domain.CustomRole, error) {
	if err := domain.Authorize(actor, domain.PermissionRolesManage); err != nil {
		return domain.CustomRole{}, err
	}
	if domain.IsBuiltinRole(ref) {
		return domain.CustomRole{}, domain.ErrRefused
	}
	id, ok := domain.CustomRoleID(ref)
	if !ok {
		return domain.CustomRole{}, domain.ErrNotFound
	}
	role, err := s.store.CustomRole(ctx, id)
	if err != nil {
		return domain.CustomRole{}, fmt.Errorf("read platform role: %w", err)
	}
	if err := s.mayEdit(actor, role); err != nil {
		return domain.CustomRole{}, err
	}
	return role, nil
}

// CreateRole creates a custom role that grants nothing yet.
func (s *Service) CreateRole(ctx context.Context, actor domain.Actor, name, description string) (domain.CustomRole, error) {
	if err := domain.Authorize(actor, domain.PermissionRolesManage); err != nil {
		return domain.CustomRole{}, err
	}
	name, err := domain.NormalizeRoleName(name)
	if err != nil {
		return domain.CustomRole{}, err
	}
	if description, err = domain.NormalizeRoleDescription(description); err != nil {
		return domain.CustomRole{}, err
	}
	role, err := s.store.CreateRole(ctx, actor, name, description)
	if err != nil {
		return domain.CustomRole{}, fmt.Errorf("create platform role: %w", err)
	}
	return role, nil
}

// UpdateRole renames a custom role and replaces its description. Its grants
// name it by ID, so they keep it. version is the definition the form showed:
// another one returns ErrStale rather than overwrite a change unseen.
func (s *Service) UpdateRole(ctx context.Context, actor domain.Actor, ref string, version int64, name, description string) error {
	role, err := s.editableRole(ctx, actor, ref)
	if err != nil {
		return err
	}
	if version != role.Version {
		return domain.ErrStale
	}
	if name, err = domain.NormalizeRoleName(name); err != nil {
		return err
	}
	if description, err = domain.NormalizeRoleDescription(description); err != nil {
		return err
	}
	if err := s.store.UpdateRole(ctx, actor, role.ID, role.Version, name, description); err != nil {
		return fmt.Errorf("update platform role: %w", err)
	}
	return nil
}

// DeleteRole deletes a custom role no grant holds.
func (s *Service) DeleteRole(ctx context.Context, actor domain.Actor, ref string) error {
	role, err := s.editableRole(ctx, actor, ref)
	if err != nil {
		return err
	}
	if err := s.store.DeleteRole(ctx, actor, role.ID, role.Version); err != nil {
		return fmt.Errorf("delete platform role: %w", err)
	}
	return nil
}

// SetRolePermission makes a custom role grant permission explicitly or not.
// The actor must hold the role's permissions before and after the change,
// implications included, so nobody grants or takes away more than they hold.
// The form asks for a state, not for a version: when another act changed the
// role between the read and the store's lock, the act is decided again once
// on the new definition.
func (s *Service) SetRolePermission(ctx context.Context, actor domain.Actor, ref string, permission domain.Permission, granted bool) error {
	if !domain.KnownPermission(permission) {
		return &domain.ValidationError{Field: "permission", Message: "is not in the platform catalog"}
	}
	for attempt := 0; ; attempt++ {
		role, err := s.editableRole(ctx, actor, ref)
		if err != nil {
			return err
		}
		if granted {
			if err := s.mayEdit(actor, withPermission(role, permission)); err != nil {
				return err
			}
		}
		err = s.store.SetRolePermission(ctx, actor, role.ID, role.Version, permission, granted)
		if errors.Is(err, domain.ErrStale) && attempt == 0 {
			continue
		}
		if err != nil {
			return fmt.Errorf("set platform role permission: %w", err)
		}
		return nil
	}
}

// withPermission returns role granting permission explicitly as well.
func withPermission(role domain.CustomRole, permission domain.Permission) domain.CustomRole {
	role.Permissions = append(slices.Clone(role.Permissions), permission)
	return role
}

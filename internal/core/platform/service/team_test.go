package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/beewii/console/internal/core/platform/domain"
)

const teamMember = "00000000-0000-0000-0000-000000000402"

// teamCall is what the store received from the last team act.
type teamCall struct {
	act, email, principalID, role string
	assignable                    []string
}

func refs(roles []domain.AssignableRole) []string {
	var out []string
	for _, role := range roles {
		out = append(out, role.Ref)
	}
	return out
}

func (s *platformStore) Team(context.Context) ([]domain.Member, error) { return nil, s.err }
func (s *platformStore) TeamEvents(_ context.Context, limit int) ([]domain.TeamEvent, error) {
	s.limit = limit
	return nil, s.err
}
func (s *platformStore) AddMember(_ context.Context, _ domain.Actor, email, role string, assignable []domain.AssignableRole) error {
	s.team = teamCall{act: "add", email: email, role: role, assignable: refs(assignable)}
	return s.err
}
func (s *platformStore) ChangeMemberRole(_ context.Context, _ domain.Actor, principalID, role string, assignable []domain.AssignableRole) error {
	s.team = teamCall{act: "change", principalID: principalID, role: role, assignable: refs(assignable)}
	return s.err
}
func (s *platformStore) RevokeMember(_ context.Context, _ domain.Actor, principalID, email string, assignable []domain.AssignableRole) error {
	s.team = teamCall{act: "revoke", principalID: principalID, email: email, assignable: refs(assignable)}
	return s.err
}

// heldRoles assigns a role when the actor holds every permission its
// closure grants, like the access engine does over the platform catalog.
type heldRoles map[string][]domain.Permission

func (r heldRoles) AssignableRoles(held []domain.Permission, custom []domain.CustomRole) []string {
	within := func(permissions []domain.Permission) bool {
		for _, permission := range r.Closure(permissions) {
			if !slices.Contains(held, permission) {
				return false
			}
		}
		return true
	}
	var roles []string
	for _, name := range []string{domain.RoleAdmin, domain.RoleOperator} {
		if within(r[name]) {
			roles = append(roles, name)
		}
	}
	for _, role := range custom {
		if within(role.Permissions) {
			roles = append(roles, role.Ref())
		}
	}
	return roles
}

func (heldRoles) Closure(permissions []domain.Permission) []domain.Permission {
	set := map[domain.Permission]bool{}
	pending := slices.Clone(permissions)
	for len(pending) > 0 {
		permission := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if set[permission] || !domain.KnownPermission(permission) {
			continue
		}
		set[permission] = true
		pending = append(pending, domain.Implications()[permission]...)
	}
	var closed []domain.Permission
	for _, permission := range domain.Permissions() {
		if set[permission] {
			closed = append(closed, permission)
		}
	}
	return closed
}

func (r heldRoles) ImpliedBy(explicit []domain.Permission, permission domain.Permission) []domain.Permission {
	var sources []domain.Permission
	for _, grant := range explicit {
		if grant != permission && slices.Contains(r.Closure([]domain.Permission{grant}), permission) {
			sources = append(sources, grant)
		}
	}
	return sources
}

var builtinHeldRoles = heldRoles{
	domain.RoleAdmin:    domain.Permissions(),
	domain.RoleOperator: {domain.PermissionTenantsRead},
}

func TestTeamActsRefuseEscalationBeforeTheStore(t *testing.T) {
	ctx := context.Background()
	limited := domain.Actor{PrincipalID: platformPrincipal, Permissions: []domain.Permission{domain.PermissionTeamRead, domain.PermissionTeamManage, domain.PermissionTenantsRead}}
	store := &platformStore{customRoles: []domain.CustomRole{
		{ID: customRoleID, Name: "Reader", Version: 3, Permissions: []domain.Permission{domain.PermissionTenantsRead}},
		{ID: otherRoleID, Name: "Editor", Version: 1, Permissions: []domain.Permission{domain.PermissionTenantsEdit}},
	}}
	service := New(store, builtinHeldRoles)
	got, err := service.AssignableRoles(ctx, limited)
	if err != nil || !slices.Equal(refs(got), []string{domain.RoleOperator, "custom:" + customRoleID}) || got[1].Name != "Reader" || got[1].Version != 3 {
		t.Fatalf("assignable=%+v err=%v", got, err)
	}
	for name, call := range map[string]func() error{
		"add admin":    func() error { return service.AddMember(ctx, limited, "new@example.test", domain.RoleAdmin) },
		"change admin": func() error { return service.ChangeMemberRole(ctx, limited, teamMember, domain.RoleAdmin) },
		"add unknown":  func() error { return service.AddMember(ctx, limited, "new@example.test", "owner:platform") },
		"add editor":   func() error { return service.AddMember(ctx, limited, "new@example.test", "custom:"+otherRoleID) },
	} {
		if err := call(); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if store.team.act != "" {
		t.Fatalf("a refused act reached the store: %+v", store.team)
	}
	if err := New(refusingStore{}, nil).AddMember(ctx, domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}, "new@example.test", domain.RoleOperator); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("without a role catalog: %v", err)
	}
}

func TestTeamActsNormalizeAndPassTheAssignableRoles(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, builtinHeldRoles)
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	if err := service.AddMember(ctx, admin, "  New@Example.TEST ", domain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	if store.team.act != "add" || store.team.email != "new@example.test" || store.team.role != domain.RoleOperator {
		t.Fatalf("add: %+v", store.team)
	}
	if err := service.ChangeMemberRole(ctx, admin, teamMember, domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if store.team.act != "change" || store.team.role != domain.RoleAdmin || !slices.Equal(store.team.assignable, []string{domain.RoleAdmin, domain.RoleOperator}) {
		t.Fatalf("change: %+v", store.team)
	}
	if err := service.RevokeMember(ctx, admin, teamMember, " Member@Example.test"); err != nil {
		t.Fatal(err)
	}
	if store.team.act != "revoke" || store.team.email != "member@example.test" || len(store.team.assignable) != 2 {
		t.Fatalf("revoke: %+v", store.team)
	}
	if _, err := service.TeamEvents(ctx, admin); err != nil || store.limit != maxTeamEvents {
		t.Fatalf("events: limit=%d err=%v", store.limit, err)
	}
}

func TestTeamActsRefuseInvalidInput(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, builtinHeldRoles)
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	var validation *domain.ValidationError
	if err := service.AddMember(ctx, admin, "not an address", domain.RoleOperator); !errors.As(err, &validation) || validation.Field != "email" {
		t.Fatalf("bad address: %v", err)
	}
	if err := service.AddMember(ctx, admin, "new@example.test", ""); !errors.As(err, &validation) || validation.Field != "role" {
		t.Fatalf("no role: %v", err)
	}
	if err := service.RevokeMember(ctx, admin, teamMember, ""); !errors.As(err, &validation) || validation.Field != "confirm" {
		t.Fatalf("no confirmation: %v", err)
	}
	for _, id := range []string{"", "NOT-A-UUID", "00000000-0000-0000-0000-00000000040Z"} {
		if err := service.ChangeMemberRole(ctx, admin, id, domain.RoleOperator); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("change %q: %v", id, err)
		}
		if err := service.RevokeMember(ctx, admin, id, "member@example.test"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("revoke %q: %v", id, err)
		}
	}
	if store.team.act != "" {
		t.Fatalf("an invalid act reached the store: %+v", store.team)
	}
}

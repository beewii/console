package service

import (
	"context"
	"fmt"

	"github.com/beewii/console/internal/core/platform/domain"
)

// maxTeamEvents bounds the access journal of the team page.
const maxTeamEvents = 100

// Team lists the platform staff and every grant they hold.
func (s *Service) Team(ctx context.Context, actor domain.Actor) ([]domain.Member, error) {
	if err := domain.Authorize(actor, domain.PermissionTeamRead); err != nil {
		return nil, err
	}
	members, err := s.store.Team(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform team: %w", err)
	}
	return members, nil
}

// TeamEvents returns the newest records of the team's access journal.
func (s *Service) TeamEvents(ctx context.Context, actor domain.Actor) ([]domain.TeamEvent, error) {
	if err := domain.Authorize(actor, domain.PermissionTeamRead); err != nil {
		return nil, err
	}
	events, err := s.store.TeamEvents(ctx, maxTeamEvents)
	if err != nil {
		return nil, fmt.Errorf("list platform team events: %w", err)
	}
	return events, nil
}

// AssignableRoles returns the roles the actor may assign, change or revoke,
// none without team.manage: the built-in ones, then the custom ones, each
// with the definition the guard checked.
func (s *Service) AssignableRoles(ctx context.Context, actor domain.Actor) ([]domain.AssignableRole, error) {
	if domain.Authorize(actor, domain.PermissionTeamManage) != nil || s.roles == nil {
		return nil, nil
	}
	custom, err := s.store.CustomRoles(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform roles: %w", err)
	}
	var roles []domain.AssignableRole
	for _, ref := range s.roles.AssignableRoles(actor.Permissions, custom) {
		role := domain.AssignableRole{Ref: ref}
		for _, definition := range custom {
			if definition.Ref() == ref {
				role.Name, role.Version = definition.Name, definition.Version
			}
		}
		roles = append(roles, role)
	}
	return roles, nil
}

// assignable authorizes a team act and returns the roles the actor may touch.
// A role outside them is refused before the store is reached, which checks
// them again under its lock.
func (s *Service) assignable(ctx context.Context, actor domain.Actor, role string) ([]domain.AssignableRole, error) {
	if err := domain.Authorize(actor, domain.PermissionTeamManage); err != nil {
		return nil, err
	}
	roles, err := s.AssignableRoles(ctx, actor)
	if err != nil {
		return nil, err
	}
	if _, ok := domain.FindAssignable(roles, role); role != "" && !ok {
		return nil, domain.ErrForbidden
	}
	return roles, nil
}

// AddMember gives the person at email a console grant of role. Nobody needs
// to have signed in with the address: the grant waits on a pending principal
// until someone does with that verified address.
func (s *Service) AddMember(ctx context.Context, actor domain.Actor, email, role string) error {
	roles, err := s.assignable(ctx, actor, role)
	if err != nil {
		return err
	}
	if role == "" {
		return &domain.ValidationError{Field: "role", Message: "is required"}
	}
	email, err = domain.NormalizeMemberEmail(email)
	if err != nil {
		return err
	}
	if err := s.store.AddMember(ctx, actor, email, role, roles); err != nil {
		return fmt.Errorf("add platform team member: %w", err)
	}
	return nil
}

// ChangeMemberRole replaces the role of a member's console grant.
func (s *Service) ChangeMemberRole(ctx context.Context, actor domain.Actor, principalID, role string) error {
	roles, err := s.assignable(ctx, actor, role)
	if err != nil {
		return err
	}
	if role == "" {
		return &domain.ValidationError{Field: "role", Message: "is required"}
	}
	if _, err := domain.NormalizeID(principalID); err != nil {
		return domain.ErrNotFound
	}
	if err := s.store.ChangeMemberRole(ctx, actor, principalID, role, roles); err != nil {
		return fmt.Errorf("change platform team role: %w", err)
	}
	return nil
}

// RevokeMember removes a member's console grant once the actor has typed the
// member's address again.
func (s *Service) RevokeMember(ctx context.Context, actor domain.Actor, principalID, email string) error {
	roles, err := s.assignable(ctx, actor, "")
	if err != nil {
		return err
	}
	if _, err := domain.NormalizeID(principalID); err != nil {
		return domain.ErrNotFound
	}
	confirm, err := domain.NormalizeConfirmation(email)
	if err != nil {
		return err
	}
	if err := s.store.RevokeMember(ctx, actor, principalID, confirm, roles); err != nil {
		return fmt.Errorf("revoke platform team member: %w", err)
	}
	return nil
}

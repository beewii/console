package service

import (
	"context"
	"fmt"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

// DesignateContact makes the account holding an address a contact, creating it
// when there is none. A designation needs at least one function.
func (s *Service) DesignateContact(ctx context.Context, actor domain.Actor, contact domain.NewContact) error {
	actor, err := authorizeTenant(actor, domain.PermissionManageTenant)
	if err != nil {
		return err
	}
	identity, err := domain.NormalizeAccountIdentity(domain.AccountIdentity{DisplayName: contact.DisplayName, Email: contact.Email})
	if err != nil {
		return err
	}
	functions, err := domain.NormalizeContactFunctions(contact.Functions)
	if err != nil {
		return err
	}
	if len(functions) == 0 {
		return &domain.ValidationError{Field: "functions", Message: "must name at least one contact function"}
	}
	if err := s.store.DesignateContact(ctx, actor, domain.NewContact{Email: identity.Email, DisplayName: identity.DisplayName, Functions: functions}); err != nil {
		return fmt.Errorf("designate contact: %w", err)
	}
	return nil
}

// SetContactFunctions replaces a contact's functions. No function withdraws a
// designation; an owner stays a contact whatever it holds.
func (s *Service) SetContactFunctions(ctx context.Context, actor domain.Actor, userID string, functions []string) error {
	actor, err := authorizeTenant(actor, domain.PermissionManageTenant)
	if err != nil {
		return err
	}
	if userID, err = domain.NormalizeID("user_id", userID); err != nil {
		return err
	}
	if functions, err = domain.NormalizeContactFunctions(functions); err != nil {
		return err
	}
	if err := s.store.SetContactFunctions(ctx, actor, userID, functions); err != nil {
		return fmt.Errorf("set contact functions: %w", err)
	}
	return nil
}

// UpdateAccountIdentity changes another person's name and address. A new address
// removes their access until they sign in with it. A tenant owner cannot do this
// to themselves, which could lock the tenant out.
func (s *Service) UpdateAccountIdentity(ctx context.Context, actor domain.Actor, userID string, identity domain.AccountIdentity) error {
	actor, err := authorizeTenant(actor, domain.PermissionManageAccounts)
	if err != nil {
		return err
	}
	if userID, err = domain.NormalizeID("user_id", userID); err != nil {
		return err
	}
	if userID == actor.UserID {
		return domain.ErrForbidden
	}
	if identity, err = domain.NormalizeAccountIdentity(identity); err != nil {
		return err
	}
	if err := s.store.UpdateAccountIdentity(ctx, actor, userID, identity); err != nil {
		return fmt.Errorf("update account identity: %w", err)
	}
	return nil
}

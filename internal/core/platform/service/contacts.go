package service

import (
	"context"
	"fmt"

	"github.com/beewii/console/internal/core/platform/domain"
)

// Contacts reads a tenant's contacts for the operator. The store records the read
// with it, and returns nothing it could not record.
func (s *Service) Contacts(ctx context.Context, actor domain.Actor, tenantID string) ([]domain.Contact, error) {
	if err := domain.Authorize(actor, domain.PermissionContactsRead); err != nil {
		return nil, err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return nil, err
	}
	items, err := s.store.Contacts(ctx, actor, tenantID)
	if err != nil {
		return nil, fmt.Errorf("read tenant contacts: %w", err)
	}
	return items, nil
}

func normalizeNewContact(contact domain.NewContact) (domain.NewContact, error) {
	var err error
	if contact.Email, contact.DisplayName, err = domain.NormalizeContactAddress(contact.Email, contact.DisplayName); err != nil {
		return domain.NewContact{}, err
	}
	if contact.Functions, err = domain.NormalizeContactFunctions(contact.Functions); err != nil {
		return domain.NewContact{}, err
	}
	return contact, nil
}

// AddContact designates the account holding an address, creating it when there is
// none. A designation needs at least one function.
func (s *Service) AddContact(ctx context.Context, actor domain.Actor, tenantID string, contact domain.NewContact) error {
	if err := domain.Authorize(actor, domain.PermissionContactsManage); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if contact, err = normalizeNewContact(contact); err != nil {
		return err
	}
	if len(contact.Functions) == 0 {
		return &domain.ValidationError{Field: "functions", Message: "must name at least one contact function"}
	}
	if err := s.store.AddContact(ctx, actor, tenantID, contact); err != nil {
		return fmt.Errorf("add tenant contact: %w", err)
	}
	return nil
}

// AddOwner makes the account holding an address an active owner, creating it when
// there is none. It is how a tenant with no owner is recovered.
func (s *Service) AddOwner(ctx context.Context, actor domain.Actor, tenantID string, contact domain.NewContact) error {
	if err := domain.Authorize(actor, domain.PermissionOwnersAdd); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if contact, err = normalizeNewContact(contact); err != nil {
		return err
	}
	if err := s.store.AddOwner(ctx, actor, tenantID, contact); err != nil {
		return fmt.Errorf("add tenant owner: %w", err)
	}
	return nil
}

func normalizeContactTarget(tenantID, userID string) (string, string, error) {
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return "", "", err
	}
	if userID, err = domain.NormalizeUserID(userID); err != nil {
		return "", "", err
	}
	return tenantID, userID, nil
}

// SetContactFunctions replaces a contact's functions. No function withdraws a
// designation, which answers an objection; an owner stays a contact.
func (s *Service) SetContactFunctions(ctx context.Context, actor domain.Actor, tenantID, userID string, functions []string) error {
	if err := domain.Authorize(actor, domain.PermissionContactsManage); err != nil {
		return err
	}
	tenantID, userID, err := normalizeContactTarget(tenantID, userID)
	if err != nil {
		return err
	}
	if functions, err = domain.NormalizeContactFunctions(functions); err != nil {
		return err
	}
	if err := s.store.SetContactFunctions(ctx, actor, tenantID, userID, functions); err != nil {
		return fmt.Errorf("set contact functions: %w", err)
	}
	return nil
}

// CorrectContact replaces the name and address of a contact who never signed in.
// A new address for an owner also needs PermissionOwnersAdd, which the store
// asks for in the transaction that reads the contact.
func (s *Service) CorrectContact(ctx context.Context, actor domain.Actor, tenantID, userID, email, displayName string) error {
	if err := domain.Authorize(actor, domain.PermissionContactsManage); err != nil {
		return err
	}
	tenantID, userID, err := normalizeContactTarget(tenantID, userID)
	if err != nil {
		return err
	}
	if email, displayName, err = domain.NormalizeContactAddress(email, displayName); err != nil {
		return err
	}
	if err := s.store.CorrectContact(ctx, actor, tenantID, userID, email, displayName); err != nil {
		return fmt.Errorf("correct tenant contact: %w", err)
	}
	return nil
}

// SetContactStatus suspends or reactivates a contact, never the last active owner.
func (s *Service) SetContactStatus(ctx context.Context, actor domain.Actor, tenantID, userID string, status domain.Status) error {
	if err := domain.Authorize(actor, domain.PermissionContactsManage); err != nil {
		return err
	}
	tenantID, userID, err := normalizeContactTarget(tenantID, userID)
	if err != nil {
		return err
	}
	if status, err = domain.ParseStatus(string(status)); err != nil {
		return err
	}
	if err := s.store.SetContactStatus(ctx, actor, tenantID, userID, status); err != nil {
		return fmt.Errorf("set contact status: %w", err)
	}
	return nil
}

// RequeueContactEmail sends a contact's access email again.
func (s *Service) RequeueContactEmail(ctx context.Context, actor domain.Actor, tenantID, userID string) error {
	if err := domain.Authorize(actor, domain.PermissionContactsManage); err != nil {
		return err
	}
	tenantID, userID, err := normalizeContactTarget(tenantID, userID)
	if err != nil {
		return err
	}
	if err := s.store.RequeueContactEmail(ctx, actor, tenantID, userID); err != nil {
		return fmt.Errorf("requeue contact email: %w", err)
	}
	return nil
}

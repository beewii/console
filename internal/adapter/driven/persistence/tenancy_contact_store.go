package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

func (s *TenancyStore) ListContacts(ctx context.Context, tenantID string) ([]domain.Contact, error) {
	var result []domain.Contact
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := readContacts(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		for _, row := range rows {
			result = append(result, domain.Contact{UserID: row.UserID, Email: row.Email, DisplayName: row.DisplayName, TenantRole: domain.TenantRole(row.TenantRole), Functions: row.Functions, Status: domain.Status(row.Status)})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("query tenant contacts: %w", err)
	}
	return result, nil
}

// DesignateContact finds the account holding an address or creates it, under the
// tenant owner's name in the journal.
func (s *TenancyStore) DesignateContact(ctx context.Context, actor domain.Actor, contact domain.NewContact) error {
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "tenant", actor.TenantID, actor.TenantID); err != nil {
			return err
		}
		userID, created, err := findOrCreateAccount(ctx, tx, actor.TenantID, contact.Email, contact.DisplayName, domain.TenantRoleMember)
		if err != nil {
			return err
		}
		if created {
			if err := recordEvent(ctx, tx, actor, domain.EventAccountCreated, domain.SubjectAccount, userID); err != nil {
				return err
			}
		}
		action, err := setContactFunctions(ctx, tx, actor.TenantID, userID, contact.Functions)
		if err != nil || action == "" {
			return err
		}
		return recordEvent(ctx, tx, actor, action, domain.SubjectAccount, userID)
	})
	return tenancyContactError(err, "designate contact")
}

func (s *TenancyStore) SetContactFunctions(ctx context.Context, actor domain.Actor, userID string, functions []string) error {
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "member", actor.TenantID, userID); err != nil {
			return err
		}
		if _, err := lockContact(ctx, tx, actor.TenantID, userID); err != nil {
			return err
		}
		action, err := setContactFunctions(ctx, tx, actor.TenantID, userID, functions)
		if err != nil || action == "" {
			return err
		}
		return recordEvent(ctx, tx, actor, action, domain.SubjectAccount, userID)
	})
	return tenancyContactError(err, "set contact functions")
}

func (s *TenancyStore) UpdateAccountIdentity(ctx context.Context, actor domain.Actor, userID string, identity domain.AccountIdentity) error {
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		if err := RequireLiveResource(ctx, tx, "member", actor.TenantID, userID); err != nil {
			return err
		}
		changed, err := updateAccountIdentity(ctx, tx, actor.TenantID, userID, identity.DisplayName, identity.Email)
		if err != nil || !changed {
			return err
		}
		return recordEvent(ctx, tx, actor, domain.EventAccountUpdated, domain.SubjectAccount, userID)
	})
	return tenancyContactError(err, "update account identity")
}

func tenancyContactError(err error, operation string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, domain.ErrNotFound):
		return domain.ErrNotFound
	case errors.Is(err, domain.ErrDeleted):
		return err
	case errors.Is(err, errDeliveryUnderWay):
		return domain.ErrRefused
	case isUnique(err):
		return domain.ErrConflict
	}
	return fmt.Errorf("%s: %w", operation, err)
}

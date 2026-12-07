package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// Contacts writes its audit record in the same transaction as the read, so a read
// that cannot be recorded returns nothing.
func (s *PlatformStore) Contacts(ctx context.Context, actor platformdomain.Actor, tenantID string) ([]platformdomain.Contact, error) {
	var result []platformdomain.Contact
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenants WHERE id = $1)`, tenantID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return platformdomain.ErrNotFound
		}
		if err := recordPlatformTenantEvent(ctx, tx, actor, "tenant.contacts_read", tenantID); err != nil {
			return err
		}
		rows, err := readContacts(ctx, tx, tenantID)
		if err != nil {
			return err
		}
		for _, row := range rows {
			result = append(result, platformdomain.Contact{UserID: row.UserID, Email: row.Email, DisplayName: row.DisplayName, Owner: row.TenantRole == string(tenantdomain.TenantRoleOwner), Functions: row.Functions, Status: platformdomain.Status(row.Status), SignedIn: row.SignedIn, FirstSignInAt: timeOrZero(row.FirstSignInAt), LastSignInAt: timeOrZero(row.LastSignInAt), AccessEmail: row.AccessEmail})
		}
		return nil
	})
	if err != nil && !errors.Is(err, platformdomain.ErrNotFound) {
		return nil, fmt.Errorf("read tenant contacts: %w", err)
	}
	return result, err
}

// contactAct runs one act of the operator on a tenant's contacts, under the owner
// lock so the last-owner guard cannot lose a race. When the act changed something
// it is audited under the administrator, and the tenant's owners are told. An act
// that may send an access email needs an active tenant; withdrawing a designation
// or suspending a person stays possible on a suspended one.
func (s *PlatformStore) contactAct(ctx context.Context, actor platformdomain.Actor, tenantID, action string, needsActive bool, act func(pgx.Tx) (bool, error)) error {
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		if err := requireLivePlatformTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var suspended bool
		if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM tenants WHERE id = $1`, tenantID).Scan(&suspended); err != nil {
			return err
		}
		if needsActive && suspended {
			return platformdomain.ErrRefused
		}
		if err := lockTenantOwners(ctx, tx, tenantID); err != nil {
			return err
		}
		changed, err := act(tx)
		if err != nil || !changed {
			return err
		}
		if err := recordPlatformTenantEvent(ctx, tx, actor, action, tenantID); err != nil {
			return err
		}
		return notifyTenantOwners(ctx, tx, tenantID)
	})
	return platformContactError(err)
}

// platformContactError keeps the answers the shell explains, and wraps the rest.
func platformContactError(err error) error {
	err = lifecycleError(err)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, platformdomain.ErrNotFound), errors.Is(err, platformdomain.ErrRefused), errors.Is(err, platformdomain.ErrConflict), errors.Is(err, platformdomain.ErrOwnAddress), errors.Is(err, platformdomain.ErrLastOwner), errors.Is(err, platformdomain.ErrMemberLimit):
		return err
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, tenantdomain.ErrNotFound):
		return platformdomain.ErrNotFound
	case errors.Is(err, tenantdomain.ErrLastOwner):
		return platformdomain.ErrLastOwner
	case errors.Is(err, tenantdomain.ErrMemberLimit):
		return platformdomain.ErrMemberLimit
	case errors.Is(err, tenantdomain.ErrDeleted), errors.Is(err, errDeliveryUnderWay):
		return platformdomain.ErrRefused
	case isUnique(err):
		return platformdomain.ErrConflict
	}
	return fmt.Errorf("change tenant contact: %w", err)
}

// notifyTenantOwners queues the notice for each active owner who has signed in. An
// owner who never came has the access email, and a tenant with no such owner has
// only its journal. A notice already on its way covers this act too.
func notifyTenantOwners(ctx context.Context, tx pgx.Tx, tenantID string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO access_email_outbox (message_type, tenant_id, user_id)
		SELECT 'tenant_notice.send.v1', u.tenant_id, u.id FROM users u
		WHERE u.tenant_id = $1 AND u.tenant_role = 'owner' AND u.disabled_at IS NULL AND u.deleted_at IS NULL AND u.first_login_at IS NOT NULL
		ON CONFLICT (message_type, tenant_id, user_id) DO UPDATE SET
			status = 'pending', attempts = 0, available_at = now(), lease_expires_at = NULL,
			last_error_code = NULL, sent_at = NULL, updated_at = now()
		WHERE access_email_outbox.status NOT IN ('pending', 'processing')`, tenantID)
	if err != nil {
		return fmt.Errorf("queue tenant notice: %w", err)
	}
	return nil
}

// refuseOwnAddress keeps an administrator from granting themselves a way into a
// tenant through its contacts.
func refuseOwnAddress(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, email string) error {
	var own string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(email, '') FROM principals WHERE id = $1`, actor.PrincipalID).Scan(&own); err != nil {
		return err
	}
	if own == email {
		return platformdomain.ErrOwnAddress
	}
	return nil
}

// designateContact finds or creates the account holding an address and gives it its
// functions, journaled under the platform. It reports whether anything changed.
func designateContact(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, tenantID string, contact platformdomain.NewContact) (bool, error) {
	if err := refuseOwnAddress(ctx, tx, actor, contact.Email); err != nil {
		return false, err
	}
	userID, created, err := findOrCreateAccount(ctx, tx, tenantID, contact.Email, contact.DisplayName, tenantdomain.TenantRoleMember)
	if err != nil {
		return false, err
	}
	if created {
		if err := recordPlatformTenancyEvent(ctx, tx, actor, tenantID, tenantdomain.EventAccountCreated, tenantdomain.SubjectAccount, userID); err != nil {
			return false, err
		}
	}
	action, err := setContactFunctions(ctx, tx, tenantID, userID, contact.Functions)
	if err != nil {
		return false, err
	}
	if action != "" {
		if err := recordPlatformTenancyEvent(ctx, tx, actor, tenantID, action, tenantdomain.SubjectAccount, userID); err != nil {
			return false, err
		}
	}
	return created || action != "", nil
}

func (s *PlatformStore) AddContact(ctx context.Context, actor platformdomain.Actor, tenantID string, contact platformdomain.NewContact) error {
	return s.contactAct(ctx, actor, tenantID, "tenant.contact_added", true, func(tx pgx.Tx) (bool, error) {
		return designateContact(ctx, tx, actor, tenantID, contact)
	})
}

// createContact designates a contact during a tenant's creation, in its transaction.
// No owner has signed in yet, so nobody is told.
func createContact(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, tenantID string, contact platformdomain.NewContact) error {
	if _, err := designateContact(ctx, tx, actor, tenantID, contact); err != nil {
		return err
	}
	return recordPlatformTenantEvent(ctx, tx, actor, "tenant.contact_added", tenantID)
}

// AddOwner recovers a tenant with no owner as well as adding one. A suspended
// account at that address is reactivated, even one the customer removed: the act
// is recorded and the owners are told.
func (s *PlatformStore) AddOwner(ctx context.Context, actor platformdomain.Actor, tenantID string, contact platformdomain.NewContact) error {
	return s.contactAct(ctx, actor, tenantID, "tenant.owner_added", true, func(tx pgx.Tx) (bool, error) {
		if err := refuseOwnAddress(ctx, tx, actor, contact.Email); err != nil {
			return false, err
		}
		userID, created, err := findOrCreateAccount(ctx, tx, tenantID, contact.Email, contact.DisplayName, tenantdomain.TenantRoleOwner)
		if err != nil {
			return false, err
		}
		if created {
			return true, recordPlatformTenancyEvent(ctx, tx, actor, tenantID, tenantdomain.EventAccountCreated, tenantdomain.SubjectAccount, userID)
		}
		promoted, err := tx.Exec(ctx, `UPDATE users SET tenant_role = 'owner', updated_at = now() WHERE tenant_id = $1 AND id = $2 AND tenant_role <> 'owner'`, tenantID, userID)
		if err != nil {
			return false, err
		}
		if promoted.RowsAffected() == 1 {
			if err := recordPlatformTenancyEvent(ctx, tx, actor, tenantID, tenantdomain.EventAccountTenantRoleChanged, tenantdomain.SubjectAccount, userID); err != nil {
				return false, err
			}
		}
		reactivated, err := tx.Exec(ctx, `UPDATE users SET disabled_at = NULL, updated_at = now() WHERE tenant_id = $1 AND id = $2 AND disabled_at IS NOT NULL`, tenantID, userID)
		if err != nil {
			return false, err
		}
		if reactivated.RowsAffected() == 1 {
			if err := recordPlatformTenancyEvent(ctx, tx, actor, tenantID, tenantdomain.EventAccountStatusChanged, tenantdomain.SubjectAccount, userID); err != nil {
				return false, err
			}
		}
		return promoted.RowsAffected() == 1 || reactivated.RowsAffected() == 1, nil
	})
}

// SetContactFunctions with no function withdraws a designation. An owner stays a
// contact whatever it holds.
func (s *PlatformStore) SetContactFunctions(ctx context.Context, actor platformdomain.Actor, tenantID, userID string, functions []string) error {
	return s.contactAct(ctx, actor, tenantID, "tenant.contact_updated", false, func(tx pgx.Tx) (bool, error) {
		if _, err := lockContact(ctx, tx, tenantID, userID); err != nil {
			return false, err
		}
		action, err := setContactFunctions(ctx, tx, tenantID, userID, functions)
		if err != nil || action == "" {
			return false, err
		}
		return true, recordPlatformTenancyEvent(ctx, tx, actor, tenantID, action, tenantdomain.SubjectAccount, userID)
	})
}

// CorrectContact applies only until the person signs in. After that, rewriting
// the address would be a silent takeover: replacing them takes adding an owner and
// suspending the old one, two visible acts.
func (s *PlatformStore) CorrectContact(ctx context.Context, actor platformdomain.Actor, tenantID, userID, email, displayName string) error {
	return s.contactAct(ctx, actor, tenantID, "tenant.contact_corrected", true, func(tx pgx.Tx) (bool, error) {
		if err := refuseOwnAddress(ctx, tx, actor, email); err != nil {
			return false, err
		}
		contact, err := lockContact(ctx, tx, tenantID, userID)
		if err != nil {
			return false, err
		}
		if contact.SignedIn || contact.Disabled {
			return false, platformdomain.ErrRefused
		}
		// Moving an owner's access to another address grants owner access:
		// it needs the permission that adds an owner. A name alone does not.
		if contact.Owner && contact.Email != email {
			if err := platformdomain.Authorize(actor, platformdomain.PermissionOwnersAdd); err != nil {
				return false, err
			}
		}
		changed, err := updateAccountIdentity(ctx, tx, tenantID, userID, displayName, email)
		if err != nil || !changed {
			return false, err
		}
		return true, recordPlatformTenancyEvent(ctx, tx, actor, tenantID, tenantdomain.EventAccountUpdated, tenantdomain.SubjectAccount, userID)
	})
}

func (s *PlatformStore) SetContactStatus(ctx context.Context, actor platformdomain.Actor, tenantID, userID string, status platformdomain.Status) error {
	disabled := status == platformdomain.StatusSuspended
	return s.contactAct(ctx, actor, tenantID, "tenant.contact_status_changed", false, func(tx pgx.Tx) (bool, error) {
		contact, err := lockContact(ctx, tx, tenantID, userID)
		if err != nil {
			return false, err
		}
		if contact.Disabled == disabled {
			return false, nil
		}
		if disabled && contact.Owner {
			if err := requireAnotherTenantOwner(ctx, tx, tenantID, userID); err != nil {
				return false, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET disabled_at = CASE WHEN $3 THEN now() END, updated_at = now() WHERE tenant_id = $1 AND id = $2`, tenantID, userID, disabled); err != nil {
			return false, err
		}
		return true, recordPlatformTenancyEvent(ctx, tx, actor, tenantID, tenantdomain.EventAccountStatusChanged, tenantdomain.SubjectAccount, userID)
	})
}

// RequeueContactEmail sends the access email again. It changes nothing about the
// account, so it stays out of the tenant journal, whose account facts reach the
// applications, and tells no owner. The platform audit keeps it.
func (s *PlatformStore) RequeueContactEmail(ctx context.Context, actor platformdomain.Actor, tenantID, userID string) error {
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		if err := requireLivePlatformTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var suspended bool
		if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM tenants WHERE id = $1`, tenantID).Scan(&suspended); err != nil {
			return err
		}
		contact, err := lockContact(ctx, tx, tenantID, userID)
		if err != nil {
			return err
		}
		if suspended || contact.Disabled || contact.SignedIn {
			return platformdomain.ErrRefused
		}
		requeued, err := requeueAccessEmail(ctx, tx, tenantID, userID)
		if err != nil {
			return err
		}
		if !requeued {
			return platformdomain.ErrRefused
		}
		return recordPlatformTenantEvent(ctx, tx, actor, "tenant.contact_email_resent", tenantID)
	})
	return platformContactError(err)
}

func timeOrZero(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return *at
}

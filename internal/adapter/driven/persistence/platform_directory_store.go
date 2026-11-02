package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

func (s *PlatformStore) TenantDomains(ctx context.Context, tenantID string) ([]platformdomain.Domain, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT hostname, CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END
		FROM tenant_domains WHERE tenant_id = $1 ORDER BY created_at, hostname`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("query tenant domains: %w", err)
	}
	defer rows.Close()
	var result []platformdomain.Domain
	for rows.Next() {
		var item platformdomain.Domain
		if err := rows.Scan(&item.Hostname, &item.Status); err != nil {
			return nil, fmt.Errorf("scan tenant domain: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tenant domains: %w", err)
	}
	return result, nil
}

// TenantEvents matches the subject identifiers the platform writes: a tenant
// by its ID and a domain as tenant:hostname.
func (s *PlatformStore) TenantEvents(ctx context.Context, tenantID string, limit int) ([]platformdomain.Event, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT action, subject_id, occurred_at FROM platform_events
		WHERE (subject_type = 'tenant' AND subject_id = $1)
		   OR (subject_type = 'tenant_domain' AND split_part(subject_id, ':', 1) = $1)
		ORDER BY occurred_at DESC, id DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("query tenant events: %w", err)
	}
	defer rows.Close()
	var result []platformdomain.Event
	for rows.Next() {
		var item platformdomain.Event
		if err := rows.Scan(&item.Action, &item.SubjectID, &item.OccurredAt); err != nil {
			return nil, fmt.Errorf("scan tenant event: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate tenant events: %w", err)
	}
	return result, nil
}

func (s *PlatformStore) AddressTaken(ctx context.Context, slug, hostname string) (bool, error) {
	var taken bool
	err := s.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM tenants WHERE slug = $1)
		    OR EXISTS (SELECT 1 FROM tenant_domains WHERE hostname = $2)
		    OR EXISTS (SELECT 1 FROM app_tenant_sync s, unnest(s.hostnames) AS sent(host) WHERE split_part(sent.host, '.', 1) = $1)`, slug, hostname).Scan(&taken)
	if err != nil {
		return false, fmt.Errorf("query tenant address: %w", err)
	}
	return taken, nil
}

// initialEmailSelect reads the tenant's first account, the owner the platform
// created it with, and the state of its access email. It runs inside the
// tenant's row security context, which users require.
const initialEmailSelect = `
		SELECT u.id, COALESCE(q.status, 'not_queued'), u.disabled_at IS NULL AND u.deleted_at IS NULL, u.first_login_at IS NOT NULL, u.tenant_role = 'owner'
		FROM users u LEFT JOIN access_email_outbox q
		  ON q.tenant_id = u.tenant_id AND q.user_id = u.id AND q.message_type = 'access_email.send.v1'
		WHERE u.tenant_id = $1
		ORDER BY u.created_at, u.id LIMIT 1`

// withTenantContext runs operation in a transaction scoped to one tenant, as
// CreateTenant does for the rows it writes.
func (s *PlatformStore) withTenantContext(ctx context.Context, tenantID string, operation func(pgx.Tx) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tenant transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
		return fmt.Errorf("set tenant context: %w", err)
	}
	if err := operation(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func scanInitialEmail(row pgx.Row) (platformdomain.InitialEmail, error) {
	var email platformdomain.InitialEmail
	err := row.Scan(&email.UserID, &email.Status, &email.AccountActive, &email.SignedIn, &email.Owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.InitialEmail{}, platformdomain.ErrNotFound
	}
	return email, err
}

func (s *PlatformStore) InitialEmail(ctx context.Context, tenantID string) (platformdomain.InitialEmail, error) {
	var email platformdomain.InitialEmail
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		var err error
		email, err = scanInitialEmail(tx.QueryRow(ctx, initialEmailSelect, tenantID))
		return err
	})
	if err != nil && !errors.Is(err, platformdomain.ErrNotFound) {
		return platformdomain.InitialEmail{}, fmt.Errorf("read initial account: %w", err)
	}
	return email, err
}

// RequeueInitialEmail resets the first owner's access email after locking
// their account, under the same condition as the tenant console's resend.
func (s *PlatformStore) RequeueInitialEmail(ctx context.Context, actor platformdomain.Actor, tenantID string) error {
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		email, err := scanInitialEmail(tx.QueryRow(ctx, initialEmailSelect+` FOR UPDATE OF u`, tenantID))
		if err != nil {
			return err
		}
		if !email.CanRequeue() {
			return platformdomain.ErrConflict
		}
		requeued, err := requeueAccessEmail(ctx, tx, tenantID, email.UserID)
		if err == nil && !requeued {
			return platformdomain.ErrConflict
		}
		return err
	})
	if err != nil && !errors.Is(err, platformdomain.ErrNotFound) && !errors.Is(err, platformdomain.ErrConflict) {
		return fmt.Errorf("requeue initial access email: %w", err)
	}
	return err
}

// CorrectInitialOwner replaces the first owner's address. Clearing the principal
// link and any declared identity is what revokes access: a session or handoff
// resolves its account through that link. The message is locked with the
// account, so the worker, which skips locked rows, cannot start a delivery to
// the old address while this transaction runs; one it already started refuses
// the correction. A pending message reads the new address when it is delivered.
func (s *PlatformStore) CorrectInitialOwner(ctx context.Context, actor platformdomain.Actor, tenantID, email string) error {
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		if err := requireLivePlatformTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var suspended bool
		if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM tenants WHERE id = $1`, tenantID).Scan(&suspended); err != nil {
			return platformWriteError(err)
		}
		var actorEmail string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(email, '') FROM principals WHERE id = $1`, actor.PrincipalID).Scan(&actorEmail); err != nil {
			return platformWriteError(err)
		}
		if suspended || actorEmail == email {
			return platformdomain.ErrConflict
		}
		owner, err := scanInitialEmail(tx.QueryRow(ctx, initialEmailSelect+` FOR UPDATE OF u`, tenantID))
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT status FROM access_email_outbox WHERE message_type = 'access_email.send.v1' AND tenant_id = $1 AND user_id = $2 FOR UPDATE`, tenantID, owner.UserID).Scan(&owner.Status)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lock initial access email: %w", err)
		}
		if !owner.CanCorrect() {
			return platformdomain.ErrConflict
		}
		tag, err := tx.Exec(ctx, `
			UPDATE users SET email = $3, display_name = NULL, principal_id = NULL, identity_issuer = NULL, identity_subject = NULL, updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND email IS DISTINCT FROM $3`, tenantID, owner.UserID, email)
		if err != nil {
			return platformWriteError(err)
		}
		if tag.RowsAffected() == 1 {
			if _, err := tx.Exec(ctx, `SELECT record_platform_account_update($1, $2, $3)`, tenantID, owner.UserID, actor.RequestID); err != nil {
				return fmt.Errorf("record account correction: %w", err)
			}
			if err := recordPlatformTenantEvent(ctx, tx, actor, "tenant.owner_corrected", tenantID); err != nil {
				return err
			}
		}
		_, err = requeueAccessEmail(ctx, tx, tenantID, owner.UserID)
		return err
	})
	if err != nil && !errors.Is(err, platformdomain.ErrNotFound) && !errors.Is(err, platformdomain.ErrConflict) {
		return fmt.Errorf("correct initial owner: %w", err)
	}
	return err
}

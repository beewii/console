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
		    OR EXISTS (SELECT 1 FROM tenant_domains WHERE hostname = $2)`, slug, hostname).Scan(&taken)
	if err != nil {
		return false, fmt.Errorf("query tenant address: %w", err)
	}
	return taken, nil
}

// RequeueInitialEmail resets the access email of the tenant's first account,
// the owner the platform created it with. It writes inside the tenant's row
// security context like CreateTenant, and locks the account first.
func (s *PlatformStore) RequeueInitialEmail(ctx context.Context, actor platformdomain.Actor, tenantID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin initial email requeue: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
		return fmt.Errorf("set tenant context: %w", err)
	}
	var email platformdomain.InitialEmail
	err = tx.QueryRow(ctx, `
		SELECT u.id, COALESCE(q.status, 'not_queued'), u.disabled_at IS NULL AND u.deleted_at IS NULL, u.first_login_at IS NOT NULL
		FROM users u LEFT JOIN access_email_outbox q
		  ON q.tenant_id = u.tenant_id AND q.user_id = u.id AND q.message_type = 'access_email.send.v1'
		WHERE u.tenant_id = $1
		ORDER BY u.created_at, u.id LIMIT 1
		FOR UPDATE OF u`, tenantID).Scan(&email.UserID, &email.Status, &email.AccountActive, &email.SignedIn)
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read initial account: %w", err)
	}
	if !email.CanRequeue() {
		return platformdomain.ErrConflict
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO access_email_outbox (message_type, tenant_id, user_id) VALUES ('access_email.send.v1', $1, $2)
		ON CONFLICT (message_type, tenant_id, user_id) DO UPDATE SET
			status = 'pending', attempts = 0, available_at = now(), lease_expires_at = NULL,
			last_error_code = NULL, sent_at = NULL, updated_at = now()`, tenantID, email.UserID); err != nil {
		return fmt.Errorf("requeue initial access email: %w", err)
	}
	return tx.Commit(ctx)
}

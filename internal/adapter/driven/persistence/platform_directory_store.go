package persistence

import (
	"context"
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

// withTenantContext runs operation in a transaction scoped to one tenant, as
// CreateTenant does for the rows it writes. Like withTenant, it reads committed
// data whatever the connection default: the owner and member limit checks count
// after their lock and must see the previous holder's commit.
func (s *PlatformStore) withTenantContext(ctx context.Context, tenantID string, operation func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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

package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/internal/core/tenancy/service"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type LifecycleStore struct {
	pool   *pgxpool.Pool
	notice TenantPurgeNotice
}

// TenantPurgeNotice tells plugins that a tenant is about to be purged, with
// the plugins it enabled once. It reports nothing: the purge goes on.
type TenantPurgeNotice func(ctx context.Context, tenantID string, enabledOnce []string)

func NewLifecycleStore(pool *pgxpool.Pool) *LifecycleStore { return &LifecycleStore{pool: pool} }

// NewNoticingLifecycleStore is NewLifecycleStore whose PurgeDue calls notice
// before each tenant purge.
func NewNoticingLifecycleStore(pool *pgxpool.Pool, notice TenantPurgeNotice) *LifecycleStore {
	return &LifecycleStore{pool: pool, notice: notice}
}

// LockLifecycleWrites must precede row locks in every product mutation. Purge
// and deletion use the exclusive counterpart to freeze a complete export scope.
func LockLifecycleWrites(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(1935761755,2)`)
	return err
}

// RequireLiveResource protects a product's tenant and optional organization or
// member owner. Call after LockLifecycleWrites, inside the write transaction.
func RequireLiveResource(ctx context.Context, tx pgx.Tx, kind, tenant, id string) error {
	_, err := tx.Exec(ctx, `SELECT require_live_resource($1,$2,$3)`, kind, tenant, id)
	return lifecycleError(err)
}
func lifecycleError(err error) error {
	switch {
	case pgCode(err, "P7501"):
		return domain.ErrDeleted
	case pgCode(err, "P7504"):
		return domain.ErrNotFound
	case pgCode(err, "P7509"):
		return domain.ErrLastOwner
	case pgCode(err, "P7510"):
		return domain.ErrConflict
	case pgCode(err, "P7540"):
		return domain.ErrMemberLimit
	default:
		return err
	}
}

const deletionSQL = `SELECT resource_type,tenant_id,resource_id,deleted_at,purge_after,COALESCE(export_sha256,''),confirmed_at FROM resource_deletions WHERE resource_type=$1 AND tenant_id=$2 AND resource_id=$3`

func scanDeletion(row pgx.Row) (service.Deletion, error) {
	var d service.Deletion
	err := row.Scan(&d.ResourceType, &d.TenantID, &d.ResourceID, &d.DeletedAt, &d.PurgeAfter, &d.ExportSHA256, &d.ConfirmedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = domain.ErrNotFound
	}
	return d, lifecycleError(err)
}
func (s *LifecycleStore) ReadDeletion(ctx context.Context, kind, tenant, id string) (service.Deletion, error) {
	return scanDeletion(s.pool.QueryRow(ctx, deletionSQL, kind, tenant, id))
}
func (s *LifecycleStore) ScheduleDeletion(ctx context.Context, actor domain.ProvisioningActor, kind, tenant, id string, condition *domain.WriteCondition, retention time.Duration) (service.Deletion, error) {
	return s.transition(ctx, kind, tenant, id, condition, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT schedule_resource_deletion($1,$2,$3,$4,$5,$6)`, kind, tenant, id, actor.URI, actor.RequestID, int64((retention+time.Second-1)/time.Second))
		return err
	})
}
func (s *LifecycleStore) ConfirmExport(ctx context.Context, actor domain.ProvisioningActor, kind, tenant, id string, condition *domain.WriteCondition, digest string) (service.Deletion, error) {
	return s.transition(ctx, kind, tenant, id, condition, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT confirm_resource_export($1,$2,$3,$4,$5,$6)`, kind, tenant, id, digest, actor.URI, actor.RequestID)
		return err
	})
}
func (s *LifecycleStore) transition(ctx context.Context, kind, tenant, id string, condition *domain.WriteCondition, change func(pgx.Tx) error) (service.Deletion, error) {
	var d service.Deletion
	err := withTenantTx(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, tenant, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1935761755,2)`); err != nil {
			return err
		}
		table := map[string]string{"tenant": "tenants", "organization": "organizations", "member": "users"}[kind]
		if table == "" {
			return domain.ErrNotFound
		}
		query := `SELECT updated_at FROM ` + table + ` WHERE id=$1`
		args := []any{id}
		if kind != "tenant" {
			query += ` AND tenant_id=$2`
			args = append(args, tenant)
		}
		if err := checkWriteCondition(ctx, tx, condition, query+` FOR UPDATE`, args...); err != nil {
			return err
		}
		if err := change(tx); err != nil {
			return err
		}
		var err error
		d, err = scanDeletion(tx.QueryRow(ctx, deletionSQL, kind, tenant, id))
		return err
	})
	if err != nil {
		return service.Deletion{}, fmt.Errorf("transition resource lifecycle: %w", lifecycleError(err))
	}
	return d, nil
}

// PurgeDue processes a bounded batch with one transaction per resource. A failed
// product hook rolls back that scope and leaves it eligible for a later retry.
// Purges still waiting for the applications to receive their suspension are
// left out of the batch and counted as deferred, not as failures. With a
// notice, a tenant purge takes the exclusive lifecycle lock first, checks the
// purge is still due, calls the notice and purges in the same transaction:
// a deletion cancelled meanwhile is neither announced nor purged, and every
// tenant write of the instance waits for the notice.
func (s *LifecycleStore) PurgeDue(ctx context.Context) (purged, deferred int, err error) {
	rows, err := s.pool.Query(ctx, `SELECT resource_type,tenant_id,resource_id FROM pending_resource_purges()`)
	if err != nil {
		return 0, 0, err
	}
	type key struct{ kind, tenant, id string }
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.kind, &k.tenant, &k.id); err != nil {
			rows.Close()
			return 0, 0, err
		}
		keys = append(keys, k)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, err
	}
	var failures []error
	for _, k := range keys {
		var removed bool
		var err error
		if s.notice != nil && k.kind == "tenant" {
			removed, err = s.purgeNoticedTenant(ctx, k.tenant)
		} else {
			err = s.pool.QueryRow(ctx, `SELECT purge_resource($1,$2,$3)`, k.kind, k.tenant, k.id).Scan(&removed)
		}
		switch {
		// purge_awaits_app_sync now holds: a sync began, or recorded an
		// error, after the batch was selected.
		case pgCode(err, "P7520"):
		case err != nil:
			failures = append(failures, fmt.Errorf("purge %s: %w", k.kind, err))
		case removed:
			purged++
		}
	}
	if err := s.pool.QueryRow(ctx, `SELECT deferred_resource_purges()`).Scan(&deferred); err != nil {
		failures = append(failures, fmt.Errorf("count deferred purges: %w", err))
	}
	return purged, deferred, errors.Join(failures...)
}

// purgeNoticedTenant announces and purges one tenant under the exclusive
// lifecycle lock, which purge_resource takes again. A tenant no longer due
// is left for a later batch.
func (s *LifecycleStore) purgeNoticedTenant(ctx context.Context, tenantID string) (bool, error) {
	// Read committed, whatever the connection default: the check after the
	// lock must see a cancellation committed while this waited for it.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1935761755,2)`); err != nil {
		return false, err
	}
	var plugins []string
	if err := tx.QueryRow(ctx, `SELECT tenant_purge_plugins($1)`, tenantID).Scan(&plugins); err != nil {
		return false, err
	}
	if plugins == nil {
		return false, nil
	}
	s.notice(ctx, tenantID, plugins)
	var removed bool
	if err := tx.QueryRow(ctx, `SELECT purge_resource('tenant',$1,$1)`, tenantID).Scan(&removed); err != nil {
		return false, err
	}
	return removed, tx.Commit(ctx)
}

// PurgeReceipt is what stays of a purged resource: identifiers, the digest of the
// confirmed export, and for a tenant its generated reference. It holds no contact data,
// and it leaves at the end of audit retention.
type PurgeReceipt struct {
	Type         string          `json:"type"`
	ResourceType string          `json:"resource_type"`
	Key          json.RawMessage `json:"key"`
	Reference    string          `json:"reference,omitempty"`
	ExportSHA256 string          `json:"export_sha256"`
	PurgedAt     time.Time       `json:"purged_at"`
}

// PurgeReceipts reads the receipts still retained, oldest first.
func (s *LifecycleStore) PurgeReceipts(ctx context.Context) ([]PurgeReceipt, error) {
	rows, err := s.pool.Query(ctx, `SELECT resource_type, resource_key, COALESCE(reference, ''), export_sha256, occurred_at FROM resource_purge_events ORDER BY occurred_at, id`)
	if err != nil {
		return nil, fmt.Errorf("read purge receipts: %w", err)
	}
	defer rows.Close()
	var receipts []PurgeReceipt
	for rows.Next() {
		receipt := PurgeReceipt{Type: "purge_receipt"}
		if err := rows.Scan(&receipt.ResourceType, &receipt.Key, &receipt.Reference, &receipt.ExportSHA256, &receipt.PurgedAt); err != nil {
			return nil, fmt.Errorf("scan purge receipt: %w", err)
		}
		receipts = append(receipts, receipt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate purge receipts: %w", err)
	}
	return receipts, nil
}

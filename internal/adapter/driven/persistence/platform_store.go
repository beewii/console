package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	platformdriven "github.com/beewii/console/internal/core/platform/port/driven"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

type PlatformStore struct{ pool *pgxpool.Pool }

var _ platformdriven.Store = (*PlatformStore)(nil)

func NewPlatformStore(pool *pgxpool.Pool) *PlatformStore { return &PlatformStore{pool: pool} }

// platformTenantSelect reads a tenant with its first console domain, the status
// of its first owner's access email, and the state of its owners.
const platformTenantSelect = `
		SELECT t.id, t.slug, t.name,
			CASE WHEN t.deleted_at IS NOT NULL THEN 'deleted' WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END,
			COALESCE(d.hostname, ''), s.initial_email_status, s.owner_state, t.created_at
		FROM tenants t
		LEFT JOIN LATERAL (
			SELECT hostname FROM tenant_domains WHERE tenant_id = t.id ORDER BY created_at, hostname LIMIT 1
		) d ON true
		CROSS JOIN LATERAL tenant_owner_signal(t.id) s`

func (s *PlatformStore) Tenant(ctx context.Context, tenantID string) (platformdomain.Tenant, error) {
	var item platformdomain.Tenant
	err := s.pool.QueryRow(ctx, platformTenantSelect+` WHERE t.id = $1`, tenantID).Scan(&item.ID, &item.Slug, &item.Name, &item.Status, &item.Domain, &item.InitialEmailStatus, &item.OwnerState, &item.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.Tenant{}, platformdomain.ErrNotFound
	}
	if err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("read platform tenant: %w", err)
	}
	return item, nil
}

func (s *PlatformStore) ListTenants(ctx context.Context) ([]platformdomain.Tenant, error) {
	rows, err := s.pool.Query(ctx, platformTenantSelect+` ORDER BY t.name, t.id`)
	if err != nil {
		return nil, fmt.Errorf("query platform tenants: %w", err)
	}
	defer rows.Close()
	var result []platformdomain.Tenant
	for rows.Next() {
		var item platformdomain.Tenant
		if err := rows.Scan(&item.ID, &item.Slug, &item.Name, &item.Status, &item.Domain, &item.InitialEmailStatus, &item.OwnerState, &item.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan platform tenant: %w", err)
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate platform tenants: %w", err)
	}
	return result, nil
}

func (s *PlatformStore) CreateTenant(ctx context.Context, actor platformdomain.Actor, input platformdomain.CreateTenant) (platformdomain.Tenant, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("begin platform tenant creation: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var actorEmail string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(email, '') FROM principals WHERE id = $1`, actor.PrincipalID).Scan(&actorEmail); err != nil {
		return platformdomain.Tenant{}, platformWriteError(err)
	}
	var ownerPrincipalID *string
	if actorEmail == input.OwnerEmail {
		ownerPrincipalID = &actor.PrincipalID
	}
	item := platformdomain.Tenant{Slug: input.Slug, Name: input.Name, Domain: input.Domain, Status: platformdomain.StatusActive, InitialEmailStatus: "pending", OwnerState: platformdomain.OwnerNeverSignedIn}
	if err := tx.QueryRow(ctx, `INSERT INTO tenants (slug, name) VALUES ($1, $2) RETURNING id`, input.Slug, input.Name).Scan(&item.ID); err != nil {
		return platformdomain.Tenant{}, platformWriteError(err)
	}
	if input.Domain != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_domains (hostname, tenant_id) VALUES ($1, $2)`, input.Domain, item.ID); err != nil {
			return platformdomain.Tenant{}, platformWriteError(err)
		}
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, item.ID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("set new tenant context: %w", err)
	}
	var userID string
	if err := tx.QueryRow(
		ctx,
		`INSERT INTO users (tenant_id, email, tenant_role, principal_id) VALUES ($1, $2, $3, $4) RETURNING id`,
		item.ID,
		input.OwnerEmail,
		tenantdomain.TenantRoleOwner,
		ownerPrincipalID,
	).Scan(&userID); err != nil {
		return platformdomain.Tenant{}, platformWriteError(err)
	}
	var organizationID string
	if err := tx.QueryRow(
		ctx,
		`INSERT INTO organizations (tenant_id, slug, name) VALUES ($1, $2, $3) RETURNING id`,
		item.ID,
		platformdomain.InitialOrganizationSlug,
		platformdomain.InitialOrganizationName,
	).
		Scan(&organizationID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("create initial organization: %w", err)
	}
	tenantActor := tenantdomain.Actor{
		TenantID:   item.ID,
		UserID:     userID,
		TenantRole: tenantdomain.TenantRoleOwner,
		RequestID:  actor.RequestID,
	}
	if err := recordEvent(ctx, tx, tenantActor, tenantdomain.EventAccountCreated, tenantdomain.SubjectAccount, userID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record initial owner creation: %w", err)
	}

	if err := recordEvent(
		ctx,
		tx,
		tenantActor,
		tenantdomain.EventOrganizationCreated,
		tenantdomain.SubjectOrganization,
		organizationID,
	); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record initial organization creation: %w", err)
	}
	if _, err := tx.Exec(
		ctx,
		`INSERT INTO organization_memberships (tenant_id, organization_id, user_id, role) VALUES ($1, $2, $3, $4)`,
		item.ID,
		organizationID,
		userID,
		tenantdomain.OrganizationRoleOwner,
	); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("create initial organization membership: %w", err)
	}
	membershipSubjectID := organizationID + ":" + userID
	if err := recordEvent(
		ctx,
		tx,
		tenantActor,
		tenantdomain.EventMembershipGranted,
		tenantdomain.SubjectOrganizationMembership,
		membershipSubjectID,
	); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record initial organization membership: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO access_email_outbox (message_type, tenant_id, user_id) VALUES ('access_email.send.v1', $1, $2)`, item.ID, userID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("enqueue initial access email: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, request_id) VALUES ($1, 'tenant.created', 'tenant', $2, COALESCE(NULLIF($3, ''), replace(gen_random_uuid()::text, '-', '')))`, actor.PrincipalID, item.ID, actor.RequestID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record platform tenant creation: %w", err)
	}
	if input.Domain != "" {
		if _, err := tx.Exec(ctx, `INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, request_id)
 VALUES ($1, 'tenant_domain.created', 'tenant_domain', $2, COALESCE(NULLIF($3, ''), replace(gen_random_uuid()::text, '-', '')))`, actor.PrincipalID, item.ID+":"+input.Domain, actor.RequestID); err != nil {
			return platformdomain.Tenant{}, fmt.Errorf("record initial domain creation: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("commit platform tenant creation: %w", err)
	}
	return item, nil
}

func (s *PlatformStore) SetTenantStatus(ctx context.Context, actor platformdomain.Actor, tenantID string, status platformdomain.Status) error {
	disabled := status == platformdomain.StatusSuspended
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin tenant status change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return err
	}
	if err := RequireLiveResource(ctx, tx, "tenant", tenantID, tenantID); err != nil {
		return platformdomain.ErrConflict
	}
	var previouslyDisabled bool
	if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM tenants WHERE id = $1 FOR UPDATE`, tenantID).Scan(&previouslyDisabled); err != nil {
		return platformWriteError(err)
	}
	if previouslyDisabled == disabled {
		return tx.Commit(ctx)
	}
	tag, err := tx.Exec(ctx, `UPDATE tenants SET disabled_at = CASE WHEN $2 THEN COALESCE(disabled_at, now()) END, updated_at = now() WHERE id = $1`, tenantID, disabled)
	if err != nil {
		return platformWriteError(err)
	}
	if tag.RowsAffected() != 1 {
		return platformdomain.ErrNotFound
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, request_id) VALUES ($1, 'tenant.status_changed', 'tenant', $2, COALESCE(NULLIF($3, ''), replace(gen_random_uuid()::text, '-', '')))`, actor.PrincipalID, tenantID, actor.RequestID); err != nil {
		return fmt.Errorf("record tenant status change: %w", err)
	}
	return tx.Commit(ctx)
}

func (s *PlatformStore) RenameTenant(ctx context.Context, actor platformdomain.Actor, tenantID, name string) error {
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		if err := requireLivePlatformTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var current string
		if err := tx.QueryRow(ctx, `SELECT name FROM tenants WHERE id = $1 FOR UPDATE`, tenantID).Scan(&current); err != nil {
			return platformWriteError(err)
		}
		if current == name {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE tenants SET name = $2, updated_at = now() WHERE id = $1`, tenantID, name); err != nil {
			return platformWriteError(err)
		}
		return recordPlatformTenantEvent(ctx, tx, actor, "tenant.updated", tenantID)
	})
	if err != nil && !errors.Is(err, platformdomain.ErrNotFound) && !errors.Is(err, platformdomain.ErrConflict) {
		return fmt.Errorf("rename tenant: %w", err)
	}
	return err
}

// requireLivePlatformTenant takes the shared lifecycle lock and refuses a
// tenant pending deletion.
func requireLivePlatformTenant(ctx context.Context, tx pgx.Tx, tenantID string) error {
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return err
	}
	err := RequireLiveResource(ctx, tx, "tenant", tenantID, tenantID)
	if errors.Is(err, tenantdomain.ErrDeleted) {
		return platformdomain.ErrConflict
	}
	return err
}

// recordPlatformTenantEvent names the acting administrator in the platform
// audit. Publication depends on the action, see migration 000022.
func recordPlatformTenantEvent(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, action, tenantID string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, request_id) VALUES ($1, $2, 'tenant', $3, COALESCE(NULLIF($4, ''), replace(gen_random_uuid()::text, '-', '')))`, actor.PrincipalID, action, tenantID, actor.RequestID); err != nil {
		return fmt.Errorf("record %s: %w", action, err)
	}
	return nil
}

func (s *PlatformStore) SetDomainStatus(ctx context.Context, actor platformdomain.Actor, tenantID, hostname string, status platformdomain.Status) error {
	disabled := status == platformdomain.StatusSuspended
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin domain status change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return err
	}
	if err := RequireLiveResource(ctx, tx, "tenant", tenantID, tenantID); err != nil {
		return platformdomain.ErrConflict
	}
	var previouslyDisabled bool
	if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM tenant_domains WHERE tenant_id = $1 AND hostname = $2 FOR UPDATE`, tenantID, hostname).Scan(&previouslyDisabled); err != nil {
		return platformWriteError(err)
	}
	if previouslyDisabled == disabled {
		return tx.Commit(ctx)
	}
	tag, err := tx.Exec(ctx, `UPDATE tenant_domains SET disabled_at = CASE WHEN $3 THEN COALESCE(disabled_at, now()) END, updated_at = now() WHERE tenant_id = $1 AND hostname = $2`, tenantID, hostname, disabled)
	if err != nil {
		return platformWriteError(err)
	}
	if tag.RowsAffected() != 1 {
		return platformdomain.ErrNotFound
	}
	if _, err := tx.Exec(ctx, `INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, request_id) VALUES ($1, 'tenant_domain.status_changed', 'tenant_domain', $2, COALESCE(NULLIF($3, ''), replace(gen_random_uuid()::text, '-', '')))`, actor.PrincipalID, tenantID+":"+hostname, actor.RequestID); err != nil {
		return fmt.Errorf("record domain status change: %w", err)
	}
	return tx.Commit(ctx)
}

func platformWriteError(err error) error {
	if isUnique(err) {
		return platformdomain.ErrConflict
	}
	if isForeignKey(err) || errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.ErrNotFound
	}
	return fmt.Errorf("write platform state: %w", err)
}

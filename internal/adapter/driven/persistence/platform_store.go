package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	platformdriven "github.com/beewii/console/internal/core/platform/port/driven"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

type PlatformStore struct{ pool *pgxpool.Pool }

var _ platformdriven.Store = (*PlatformStore)(nil)

func NewPlatformStore(pool *pgxpool.Pool) *PlatformStore { return &PlatformStore{pool: pool} }

// platformTenantSelect reads a tenant with its first console domain and what
// tenant_follow_up reports: its reference, the state of its owners, and how it is
// adopted, in counts.
const platformTenantSelect = `
		SELECT t.id, t.slug, t.name,
			CASE WHEN t.deleted_at IS NOT NULL THEN 'deleted' WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END,
			COALESCE(d.hostname, ''), s.reference, s.owner_email_status, s.owner_state, t.created_at,
			s.active_users, s.suspended_users, s.never_signed_in_users, s.organization_count, s.last_sign_in_at
		FROM tenants t
		LEFT JOIN LATERAL (
			SELECT hostname FROM tenant_domains WHERE tenant_id = t.id ORDER BY created_at, hostname LIMIT 1
		) d ON true
		CROSS JOIN LATERAL tenant_follow_up(t.id) s`

func scanPlatformTenant(row pgx.Row) (platformdomain.Tenant, error) {
	var item platformdomain.Tenant
	var lastSignIn *time.Time
	err := row.Scan(&item.ID, &item.Slug, &item.Name, &item.Status, &item.Domain, &item.Reference, &item.OwnerEmailStatus, &item.OwnerState, &item.CreatedAt,
		&item.FollowUp.ActiveUsers, &item.FollowUp.SuspendedUsers, &item.FollowUp.NeverSignedInUsers, &item.FollowUp.Organizations, &lastSignIn)
	item.FollowUp.LastSignInAt = timeOrZero(lastSignIn)
	return item, err
}

func (s *PlatformStore) Tenant(ctx context.Context, tenantID string) (platformdomain.Tenant, error) {
	item, err := scanPlatformTenant(s.pool.QueryRow(ctx, platformTenantSelect+` WHERE t.id = $1`, tenantID))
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
		item, err := scanPlatformTenant(rows)
		if err != nil {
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
	// An administrator who names their own address owns the tenant at once; a
	// plugin has no principal to link.
	var ownerPrincipalID *string
	if actor.PrincipalID != "" {
		var actorEmail string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(email, '') FROM principals WHERE id = $1`, actor.PrincipalID).Scan(&actorEmail); err != nil {
			return platformdomain.Tenant{}, platformWriteError(err)
		}
		if actorEmail == input.OwnerEmail {
			ownerPrincipalID = &actor.PrincipalID
		}
	}
	item := platformdomain.Tenant{Slug: input.Slug, Name: input.Name, Domain: input.Domain, Status: platformdomain.StatusActive, OwnerEmailStatus: "pending", OwnerState: platformdomain.OwnerNeverSignedIn}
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
		`INSERT INTO users (tenant_id, email, display_name, tenant_role, principal_id) VALUES ($1, $2, NULLIF($3, ''), $4, $5) RETURNING id`,
		item.ID,
		input.OwnerEmail,
		input.OwnerName,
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
	// The new owner did not create their own tenant: the journal names the
	// platform, and the administrator stays in the platform audit.
	if err := recordPlatformTenancyEvent(ctx, tx, actor, item.ID, tenantdomain.EventAccountCreated, tenantdomain.SubjectAccount, userID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record initial owner creation: %w", err)
	}
	if err := recordPlatformTenancyEvent(ctx, tx, actor, item.ID, tenantdomain.EventOrganizationCreated, tenantdomain.SubjectOrganization, organizationID); err != nil {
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
	if err := recordPlatformTenancyEvent(ctx, tx, actor, item.ID, tenantdomain.EventMembershipGranted, tenantdomain.SubjectOrganizationMembership, organizationID+":"+userID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record initial organization membership: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO access_email_outbox (message_type, tenant_id, user_id) VALUES ('access_email.send.v1', $1, $2)`, item.ID, userID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("enqueue initial access email: %w", err)
	}
	if err := recordPlatformEvent(ctx, tx, actor, "tenant.created", platformdomain.SubjectTenant, item.ID); err != nil {
		return platformdomain.Tenant{}, fmt.Errorf("record platform tenant creation: %w", err)
	}
	if input.Domain != "" {
		if err := recordPlatformEvent(ctx, tx, actor, "tenant_domain.created", platformdomain.SubjectTenantDomain, item.ID+":"+input.Domain); err != nil {
			return platformdomain.Tenant{}, fmt.Errorf("record initial domain creation: %w", err)
		}
	}

	if _, err := updateProfileFields(ctx, tx, item.ID, input.Record.LegalName, input.Record.Country, input.Record.RegistrationNumber); err != nil {
		return platformdomain.Tenant{}, err
	}
	if _, err := updateExternalReference(ctx, tx, item.ID, input.Record.ExternalReference); err != nil {
		return platformdomain.Tenant{}, err
	}
	for _, contact := range input.Contacts {
		if err := createContact(ctx, tx, actor, item.ID, contact); err != nil {
			return platformdomain.Tenant{}, platformContactError(err)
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
		if errors.Is(err, tenantdomain.ErrNotFound) {
			return platformdomain.ErrNotFound
		}
		return platformdomain.ErrRefused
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
	if err := recordPlatformEvent(ctx, tx, actor, "tenant.status_changed", platformdomain.SubjectTenant, tenantID); err != nil {
		return fmt.Errorf("record tenant status change: %w", err)
	}
	return tx.Commit(ctx)
}

// ScheduleTenantDeletion takes no shared lifecycle lock first: the database function
// takes the exclusive one, and upgrading a shared lock could deadlock.
func (s *PlatformStore) ScheduleTenantDeletion(ctx context.Context, actor platformdomain.Actor, tenantID string, retention time.Duration) error {
	seconds := int64((retention + time.Second - 1) / time.Second)
	if actor.Plugin != "" {
		return s.tenantDeletionAct(ctx, actor, "tenant.deletion_scheduled", tenantID, `SELECT plugin_schedule_tenant_deletion($1, $2, $3, $4)`, tenantID, actor.Plugin, actor.RequestID, seconds)
	}
	return s.tenantDeletionAct(ctx, actor, "tenant.deletion_scheduled", tenantID, `SELECT platform_schedule_tenant_deletion($1, $2, $3)`, tenantID, actor.RequestID, seconds)
}

func (s *PlatformStore) CancelTenantDeletion(ctx context.Context, actor platformdomain.Actor, tenantID string) error {
	if actor.Plugin != "" {
		return s.tenantDeletionAct(ctx, actor, "tenant.deletion_cancelled", tenantID, `SELECT plugin_cancel_tenant_deletion($1, $2, $3)`, tenantID, actor.Plugin, actor.RequestID)
	}
	return s.tenantDeletionAct(ctx, actor, "tenant.deletion_cancelled", tenantID, `SELECT platform_cancel_tenant_deletion($1, $2)`, tenantID, actor.RequestID)
}

// SetTenantLimits changes no updated_at: the limit is not part of what
// applications receive, so the tenant's etag stays. It takes the lifecycle lock
// exclusively, as deletion does, so it waits for every product write in flight:
// without a limit the member limit trigger locks nothing, and a first limit
// must not miss an account a write is creating.
func (s *PlatformStore) SetTenantLimits(ctx context.Context, actor platformdomain.Actor, tenantID string, maxActiveMembers uint32) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin tenant limits change: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1935761755,2)`); err != nil {
		return fmt.Errorf("lock lifecycle writes: %w", err)
	}
	if err := requireLivePlatformTenant(ctx, tx, tenantID); err != nil {
		if errors.Is(err, tenantdomain.ErrNotFound) {
			return platformdomain.ErrNotFound
		}
		return err
	}
	var current int64
	if err := tx.QueryRow(ctx, `SELECT max_active_members FROM tenants WHERE id = $1 FOR NO KEY UPDATE`, tenantID).Scan(&current); err != nil {
		return platformWriteError(err)
	}
	if current == int64(maxActiveMembers) {
		return tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET max_active_members = $2 WHERE id = $1`, tenantID, int64(maxActiveMembers)); err != nil {
		return platformWriteError(err)
	}
	if err := recordPlatformTenantEvent(ctx, tx, actor, "tenant.limits_changed", tenantID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// tenantDeletionAct runs a function that reports whether it changed anything, and
// records the administrator only when it did.
func (s *PlatformStore) tenantDeletionAct(ctx context.Context, actor platformdomain.Actor, action, tenantID, query string, args ...any) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin %s: %w", action, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var changed bool
	if err := tx.QueryRow(ctx, query, args...).Scan(&changed); err != nil {
		if pgCode(err, "P7504") {
			return platformdomain.ErrNotFound
		}
		return fmt.Errorf("%s: %w", action, err)
	}
	if !changed {
		return nil
	}
	if err := recordPlatformTenantEvent(ctx, tx, actor, action, tenantID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *PlatformStore) TenantDeletion(ctx context.Context, tenantID string) (platformdomain.Deletion, error) {
	var deletion platformdomain.Deletion
	var confirmedAt *time.Time
	var digest *string
	err := s.pool.QueryRow(ctx, `SELECT deleted_at, purge_after, confirmed_at, export_sha256, awaits_applications FROM tenant_deletion_state($1)`, tenantID).
		Scan(&deletion.DeletedAt, &deletion.PurgeAfter, &confirmedAt, &digest, &deletion.AwaitsApplications)
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.Deletion{}, platformdomain.ErrNotFound
	}
	if err != nil {
		return platformdomain.Deletion{}, fmt.Errorf("read tenant deletion: %w", err)
	}
	deletion.ConfirmedAt = timeOrZero(confirmedAt)
	if digest != nil {
		deletion.ExportSHA256 = *digest
	}
	return deletion, nil
}

func (s *PlatformStore) TenantRecord(ctx context.Context, tenantID string) (platformdomain.Record, error) {
	var record platformdomain.Record
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT p.reference, t.name, COALESCE(p.legal_name, ''), COALESCE(p.country, ''), COALESCE(p.registration_number, ''), COALESCE(p.external_reference, '')
			FROM tenant_profiles p JOIN tenants t ON t.id = p.tenant_id WHERE p.tenant_id = $1`, tenantID).
			Scan(&record.Reference, &record.Name, &record.LegalName, &record.Country, &record.RegistrationNumber, &record.ExternalReference)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.Record{}, platformdomain.ErrNotFound
	}
	if err != nil {
		return platformdomain.Record{}, fmt.Errorf("read tenant record: %w", err)
	}
	return record, nil
}

// UpdateRecord audits each kind of change on its own. A new name reaches
// applications through its tenant journal row. An external reference is the
// operator's own and the tenant owner cannot see it, so it stays out of the
// journal rather than reporting a change the customer cannot find.
func (s *PlatformStore) UpdateRecord(ctx context.Context, actor platformdomain.Actor, tenantID string, record platformdomain.Record) error {
	err := s.withTenantContext(ctx, tenantID, func(tx pgx.Tx) error {
		if err := requireLivePlatformTenant(ctx, tx, tenantID); err != nil {
			return err
		}
		var name string
		if err := tx.QueryRow(ctx, `SELECT name FROM tenants WHERE id = $1 FOR UPDATE`, tenantID).Scan(&name); err != nil {
			return platformWriteError(err)
		}
		if name != record.Name {
			if _, err := tx.Exec(ctx, `UPDATE tenants SET name = $2, updated_at = now() WHERE id = $1`, tenantID, record.Name); err != nil {
				return platformWriteError(err)
			}
			if err := recordPlatformTenantEvent(ctx, tx, actor, "tenant.updated", tenantID); err != nil {
				return err
			}
			if err := recordPlatformTenancyEvent(ctx, tx, actor, tenantID, tenantdomain.EventTenantUpdated, tenantdomain.SubjectTenant, tenantID); err != nil {
				return fmt.Errorf("record tenant rename: %w", err)
			}
		}
		shared, err := updateProfileFields(ctx, tx, tenantID, record.LegalName, record.Country, record.RegistrationNumber)
		if err != nil {
			return err
		}
		external, err := updateExternalReference(ctx, tx, tenantID, record.ExternalReference)
		if err != nil {
			return err
		}
		if shared {
			if err := recordPlatformTenancyEvent(ctx, tx, actor, tenantID, tenantdomain.EventTenantRecordUpdated, tenantdomain.SubjectTenant, tenantID); err != nil {
				return fmt.Errorf("record tenant record change: %w", err)
			}
		}
		if shared || external {
			return recordPlatformTenantEvent(ctx, tx, actor, "tenant.record_updated", tenantID)
		}
		return nil
	})
	if err != nil && !errors.Is(err, platformdomain.ErrNotFound) && !errors.Is(err, platformdomain.ErrRefused) {
		return fmt.Errorf("update tenant record: %w", err)
	}
	return err
}

// updateProfileFields writes the record fields both shells can change, and
// reports whether any of them changed. The caller holds the tenant's scope.
func updateProfileFields(ctx context.Context, tx pgx.Tx, tenantID, legalName, country, registrationNumber string) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE tenant_profiles SET legal_name = NULLIF($2, ''), country = NULLIF($3, ''), registration_number = NULLIF($4, ''), updated_at = now()
		WHERE tenant_id = $1 AND (legal_name, country, registration_number) IS DISTINCT FROM (NULLIF($2, ''), NULLIF($3, ''), NULLIF($4, ''))`,
		tenantID, legalName, country, registrationNumber)
	if err != nil {
		return false, fmt.Errorf("update tenant record: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// updateExternalReference writes the operator's own reference, and reports whether it
// changed. The caller holds the tenant's scope.
func updateExternalReference(ctx context.Context, tx pgx.Tx, tenantID, reference string) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE tenant_profiles SET external_reference = NULLIF($2, ''), updated_at = now() WHERE tenant_id = $1 AND external_reference IS DISTINCT FROM NULLIF($2, '')`, tenantID, reference)
	if err != nil {
		return false, fmt.Errorf("update external reference: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// requireLivePlatformTenant takes the shared lifecycle lock and refuses a
// tenant pending deletion.
func requireLivePlatformTenant(ctx context.Context, tx pgx.Tx, tenantID string) error {
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return err
	}
	err := RequireLiveResource(ctx, tx, "tenant", tenantID, tenantID)
	if errors.Is(err, tenantdomain.ErrDeleted) {
		return platformdomain.ErrRefused
	}
	return err
}

// recordPlatformTenantEvent names the actor in the platform audit.
// Publication depends on the action, see migration 000023.
func recordPlatformTenantEvent(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, action, tenantID string) error {
	if err := recordPlatformEvent(ctx, tx, actor, action, platformdomain.SubjectTenant, tenantID); err != nil {
		return fmt.Errorf("record %s: %w", action, err)
	}
	return nil
}

// recordPlatformEvent writes one platform audit record: the acting
// administrator's principal, or the URI of a plugin, which has none.
func recordPlatformEvent(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, action, subjectType, subjectID string) error {
	_, err := tx.Exec(ctx, `INSERT INTO platform_events (actor_principal_id, actor_uri, action, subject_type, subject_id, request_id)
		VALUES (NULLIF($1, '')::uuid, NULLIF($2, ''), $3, $4, $5, COALESCE(NULLIF($6, ''), replace(gen_random_uuid()::text, '-', '')))`,
		actor.PrincipalID, actor.URI(), action, subjectType, subjectID, actor.RequestID)
	return err
}

// recordPlatformTenancyEvent enters an act of the administrator shell in the
// tenant journal under the fixed platform URI, or the act of a plugin under its
// own. The transaction must hold the tenant's scope.
func recordPlatformTenancyEvent(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, tenantID string, action tenantdomain.EventAction, subject tenantdomain.EventSubject, subjectID string) error {
	if actor.Plugin != "" {
		_, err := tx.Exec(ctx, `SELECT record_plugin_tenancy_event($1, $2, $3, $4, $5, $6)`, tenantID, actor.Plugin, string(action), string(subject), subjectID, actor.RequestID)
		return err
	}
	_, err := tx.Exec(ctx, `SELECT record_platform_tenancy_event($1, $2, $3, $4, $5)`, tenantID, string(action), string(subject), subjectID, actor.RequestID)
	return err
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
		return platformdomain.ErrRefused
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
	if err := recordPlatformEvent(ctx, tx, actor, "tenant_domain.status_changed", platformdomain.SubjectTenantDomain, tenantID+":"+hostname); err != nil {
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

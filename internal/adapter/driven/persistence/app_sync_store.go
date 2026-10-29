package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	appsyncdriven "github.com/beewii/console/internal/core/appsync/port/driven"
	tenancydomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// AppSyncStore backs outbound application synchronization. The worker uses it
// with the provisioner role; the platform page reads sync status with the
// application role, which may only call TenantSyncs.
type AppSyncStore struct {
	pool    *pgxpool.Pool
	changes *ChangeStore
}

var (
	_ appsyncdriven.DesiredState     = (*AppSyncStore)(nil)
	_ appsyncdriven.ChangeFeed       = (*AppSyncStore)(nil)
	_ appsyncdriven.SyncStore        = (*AppSyncStore)(nil)
	_ appsyncdriven.SyncStatusReader = (*AppSyncStore)(nil)
)

func NewAppSyncStore(pool *pgxpool.Pool) *AppSyncStore {
	return &AppSyncStore{pool: pool, changes: NewChangeStore(pool)}
}

func (s *AppSyncStore) TenantIDs(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text FROM tenants ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("query tenant IDs: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("scan tenant IDs: %w", err)
	}
	return ids, nil
}

// collect reads every row of query into a slice, scanning each with scan.
func collect[T any](ctx context.Context, tx pgx.Tx, query, tenantID string, scan func(pgx.CollectableRow) (T, error)) ([]T, error) {
	rows, err := tx.Query(ctx, query, tenantID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

// Snapshot reads a whole tenant in one repeatable-read, read-only transaction
// under the tenant's RLS context. ReadAt is taken first, in its own
// transaction, while holding the shared lifecycle lock: a deletion holds the
// exclusive lock from its stamp to its commit, so every deletion stamped
// before ReadAt has committed and is visible to the snapshot that follows.
func (s *AppSyncStore) Snapshot(ctx context.Context, tenantID string) (appsyncdomain.TenantSnapshot, error) {
	snapshot := appsyncdomain.TenantSnapshot{ID: tenantID}
	readAt, err := s.lifecycleBarrier(ctx)
	if err != nil {
		return appsyncdomain.TenantSnapshot{}, err
	}
	snapshot.ReadAt = readAt
	err = withTenantTx(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, tenantID, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT slug, name, `+lifecycleStatusExpression+` FROM tenants WHERE id = $1`, tenantID).Scan(&snapshot.Slug, &snapshot.Name, &snapshot.Status)
		if errors.Is(err, pgx.ErrNoRows) {
			return appsyncdomain.ErrTenantNotFound
		}
		if err != nil {
			return fmt.Errorf("read tenant: %w", err)
		}
		if snapshot.DomainStatuses, err = collect(ctx, tx, `SELECT `+statusExpression+` FROM tenant_domains WHERE tenant_id = $1 ORDER BY hostname`, tenantID, pgx.RowTo[string]); err != nil {
			return fmt.Errorf("read tenant domains: %w", err)
		}
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_domain_history WHERE tenant_id = $1)`, tenantID).Scan(&snapshot.HadConsoleDomain); err != nil {
			return fmt.Errorf("read tenant domain history: %w", err)
		}
		if snapshot.Organizations, err = collect(ctx, tx, `SELECT id::text, slug, name, `+lifecycleStatusExpression+` FROM organizations WHERE tenant_id = $1 ORDER BY id`, tenantID,
			func(row pgx.CollectableRow) (appsyncdomain.Organization, error) {
				var item appsyncdomain.Organization
				return item, row.Scan(&item.ID, &item.Slug, &item.Name, &item.Status)
			}); err != nil {
			return fmt.Errorf("read organizations: %w", err)
		}
		if snapshot.Members, err = collect(ctx, tx, memberSelect+` WHERE tenant_id = $1 ORDER BY id`, tenantID, scanMember); err != nil {
			return fmt.Errorf("read members: %w", err)
		}
		if snapshot.Memberships, err = collect(ctx, tx, `SELECT organization_id::text, user_id::text, role, `+statusExpression+` FROM organization_memberships WHERE tenant_id = $1 ORDER BY organization_id, user_id`, tenantID,
			func(row pgx.CollectableRow) (appsyncdomain.Membership, error) {
				var item appsyncdomain.Membership
				return item, row.Scan(&item.OrganizationID, &item.MemberID, &item.Role, &item.Status)
			}); err != nil {
			return fmt.Errorf("read memberships: %w", err)
		}
		if snapshot.Teams, err = collect(ctx, tx, `SELECT organization_id::text, id::text, slug, name, `+statusExpression+` FROM teams WHERE tenant_id = $1 ORDER BY organization_id, id`, tenantID,
			func(row pgx.CollectableRow) (appsyncdomain.Team, error) {
				var item appsyncdomain.Team
				return item, row.Scan(&item.OrganizationID, &item.ID, &item.Slug, &item.Name, &item.Status)
			}); err != nil {
			return fmt.Errorf("read teams: %w", err)
		}
		if snapshot.TeamMemberships, err = collect(ctx, tx, `SELECT organization_id::text, team_id::text, user_id::text, `+statusExpression+` FROM team_memberships WHERE tenant_id = $1 ORDER BY organization_id, team_id, user_id`, tenantID,
			func(row pgx.CollectableRow) (appsyncdomain.TeamMembership, error) {
				var item appsyncdomain.TeamMembership
				return item, row.Scan(&item.OrganizationID, &item.TeamID, &item.MemberID, &item.Status)
			}); err != nil {
			return fmt.Errorf("read team memberships: %w", err)
		}
		return nil
	})
	if errors.Is(err, appsyncdomain.ErrTenantNotFound) {
		return appsyncdomain.TenantSnapshot{}, appsyncdomain.ErrTenantNotFound
	}
	if err != nil {
		return appsyncdomain.TenantSnapshot{}, fmt.Errorf("read tenant snapshot: %w", err)
	}
	return snapshot, nil
}

// memberSelect reads the members as Plan sends them.
const memberSelect = `SELECT id::text, email, COALESCE(display_name, ''), locale, tenant_role, ` + lifecycleStatusExpression + ` FROM users`

func scanMember(row pgx.CollectableRow) (appsyncdomain.Member, error) {
	var item appsyncdomain.Member
	return item, row.Scan(&item.ID, &item.Email, &item.DisplayName, &item.Locale, &item.TenantRole, &item.Status)
}

// Member reads one member under the tenant's RLS context, for comparison
// with what an application returned.
func (s *AppSyncStore) Member(ctx context.Context, tenantID, memberID string) (appsyncdomain.Member, bool, error) {
	var members []appsyncdomain.Member
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, memberSelect+` WHERE tenant_id = $1 AND id = $2`, tenantID, memberID)
		if err != nil {
			return err
		}
		members, err = pgx.CollectRows(rows, scanMember)
		return err
	})
	if err != nil {
		return appsyncdomain.Member{}, false, fmt.Errorf("read member: %w", err)
	}
	if len(members) == 0 {
		return appsyncdomain.Member{}, false, nil
	}
	return members[0], true, nil
}

func (s *AppSyncStore) MemberETag(ctx context.Context, appID, tenantID, memberID string) (string, bool, error) {
	var etag string
	err := s.pool.QueryRow(ctx, `SELECT etag FROM app_member_sync WHERE app_id = $1 AND tenant_id = $2 AND member_id = $3`, appID, tenantID, memberID).Scan(&etag)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read member etag: %w", err)
	}
	return etag, true, nil
}

// SaveMemberETag drops the ETag of a member the console no longer has: the
// foreign key to users refuses it.
func (s *AppSyncStore) SaveMemberETag(ctx context.Context, appID, tenantID, memberID, etag string) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO app_member_sync (app_id, tenant_id, member_id, etag, updated_at) VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (app_id, tenant_id, member_id) DO UPDATE SET etag = EXCLUDED.etag, updated_at = EXCLUDED.updated_at`, appID, tenantID, memberID, etag)
	if err != nil && !isForeignKey(err) {
		return fmt.Errorf("record member etag: %w", err)
	}
	return nil
}

func (s *AppSyncStore) ForgetMemberETag(ctx context.Context, appID, tenantID, memberID string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM app_member_sync WHERE app_id = $1 AND tenant_id = $2 AND member_id = $3`, appID, tenantID, memberID); err != nil {
		return fmt.Errorf("forget member etag: %w", err)
	}
	return nil
}

func (s *AppSyncStore) lifecycleBarrier(ctx context.Context) (time.Time, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return time.Time{}, fmt.Errorf("begin snapshot barrier: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return time.Time{}, fmt.Errorf("wait for lifecycle writes: %w", err)
	}
	// The time must be read after the lock is granted: read before, a deletion
	// still holding the exclusive lock could carry an earlier stamp. A
	// deletion committed after this point but before the snapshot opens is
	// visible in the snapshot, and its stamp is later than ReadAt, so the
	// purge guard still waits for the next sync.
	var readAt time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&readAt); err != nil {
		return time.Time{}, fmt.Errorf("read snapshot time: %w", err)
	}
	return readAt, tx.Commit(ctx)
}

func (s *AppSyncStore) Position(ctx context.Context) (int64, error) {
	return s.changes.CaptureChangePosition(ctx)
}

func (s *AppSyncStore) TouchedTenants(ctx context.Context, after int64, limit int) (appsyncdomain.TouchedTenants, error) {
	page, err := s.changes.ReadChanges(ctx, after, limit)
	if errors.Is(err, tenancydomain.ErrChangeHistoryExpired) || errors.Is(err, tenancydomain.ErrInvalidChangePosition) {
		return appsyncdomain.TouchedTenants{}, appsyncdomain.ErrHistoryExpired
	}
	if err != nil {
		return appsyncdomain.TouchedTenants{}, err
	}
	touched := appsyncdomain.TouchedTenants{Next: page.NextSequence, HasMore: page.HasMore}
	seen := make(map[string]struct{}, len(page.Items))
	for _, change := range page.Items {
		tenantID := change.Key["tenant_id"]
		if _, ok := seen[tenantID]; ok || tenantID == "" {
			continue
		}
		seen[tenantID] = struct{}{}
		touched.TenantIDs = append(touched.TenantIDs, tenantID)
	}
	return touched, nil
}

type appLease struct{ conn *pgx.Conn }

// AcquireApp takes a session advisory lock on a dedicated connection outside
// the pool, so that a waiting standby worker holds no pool connection. The
// lock lasts as long as that connection. Each worker process therefore opens
// one extra provisioner connection per declared application.
func (s *AppSyncStore) AcquireApp(ctx context.Context, appID string) (appsyncdriven.AppLease, error) {
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig.Copy())
	if err != nil {
		return nil, fmt.Errorf("connect application sync lease: %w", err)
	}
	// A 64-bit key keeps two application IDs from sharing a lease; the
	// single-key lock space never meets the two-key lifecycle locks.
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended('appsync:' || $1, 0))`, appID); err != nil {
		_ = conn.Close(context.Background())
		return nil, fmt.Errorf("acquire application sync lease: %w", err)
	}
	return appLease{conn: conn}, nil
}

func (l appLease) Check(ctx context.Context) error { return l.conn.Ping(ctx) }

// Release closes the connection, which releases the lock with the session.
func (l appLease) Release() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = l.conn.Close(ctx)
}

// BeginTenant runs under the shared lifecycle lock, so a concurrent purge
// either sees the row and waits for a successful sync, or has already removed
// the tenant and nothing is inserted.
func (s *AppSyncStore) BeginTenant(ctx context.Context, appID, tenantID string, at time.Time) ([]string, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("begin tenant sync: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return nil, false, fmt.Errorf("wait for lifecycle writes: %w", err)
	}
	var sent []string
	err = tx.QueryRow(ctx, `INSERT INTO app_tenant_sync (app_id, tenant_id, attempted_at)
		SELECT $1, id, $3 FROM tenants WHERE id = $2
		ON CONFLICT (app_id, tenant_id) DO UPDATE SET hostnames = app_tenant_sync.hostnames
		RETURNING hostnames`, appID, tenantID, at).Scan(&sent)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("record tenant sync start: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, fmt.Errorf("commit tenant sync start: %w", err)
	}
	return sent, true, nil
}

func (s *AppSyncStore) AddHostname(ctx context.Context, appID, tenantID, hostname string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE app_tenant_sync SET hostnames = CASE WHEN $3::text = ANY(hostnames) THEN hostnames ELSE hostnames || $3::text END
		WHERE app_id = $1 AND tenant_id = $2`, appID, tenantID, hostname)
	if err != nil {
		return false, fmt.Errorf("record tenant hostname: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// RecordedAppIDs lists the applications that have sync records. A record of
// an application no longer declared holds its tenants' purges back.
func (s *AppSyncStore) RecordedAppIDs(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT app_id FROM app_tenant_sync ORDER BY app_id`)
	if err != nil {
		return nil, fmt.Errorf("query recorded applications: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("scan recorded applications: %w", err)
	}
	return ids, nil
}

func (s *AppSyncStore) Cursor(ctx context.Context, appID string) (int64, bool, error) {
	var position int64
	err := s.pool.QueryRow(ctx, `SELECT position FROM app_sync_cursors WHERE app_id = $1`, appID).Scan(&position)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read sync cursor: %w", err)
	}
	return position, true, nil
}

func (s *AppSyncStore) SaveCursor(ctx context.Context, appID string, position int64) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO app_sync_cursors (app_id, position, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (app_id) DO UPDATE SET position = EXCLUDED.position, updated_at = EXCLUDED.updated_at`, appID, position); err != nil {
		return fmt.Errorf("save sync cursor: %w", err)
	}
	return nil
}

// RecordTenant keeps the last successful snapshot time across later failures:
// the purge guard of migration 000018 relies on it, and the platform page
// shows it next to the error. A tenant purged since its snapshot was read has
// no row left to reference, so its outcome is dropped.
func (s *AppSyncStore) RecordTenant(ctx context.Context, outcome appsyncdomain.TenantSync) error {
	var code, synced any
	if outcome.ErrorCode != "" {
		code = outcome.ErrorCode
	}
	if !outcome.SyncedAt.IsZero() {
		synced = outcome.SyncedAt
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO app_tenant_sync (app_id, tenant_id, attempted_at, synced_at, error_code, completed_at)
		SELECT $1, id, $3, $4, $5, CASE WHEN $4::timestamptz IS NOT NULL THEN clock_timestamp() END FROM tenants WHERE id = $2
		ON CONFLICT (app_id, tenant_id) DO UPDATE SET attempted_at = EXCLUDED.attempted_at,
			synced_at = COALESCE(EXCLUDED.synced_at, app_tenant_sync.synced_at), error_code = EXCLUDED.error_code,
			completed_at = COALESCE(EXCLUDED.completed_at, app_tenant_sync.completed_at)`,
		outcome.AppID, outcome.TenantID, outcome.AttemptedAt, synced, code); err != nil {
		return fmt.Errorf("record tenant sync: %w", err)
	}
	return nil
}

func (s *AppSyncStore) TenantSyncs(ctx context.Context, tenantIDs []string) ([]appsyncdomain.TenantSync, error) {
	rows, err := s.pool.Query(ctx, `SELECT app_id, tenant_id::text, attempted_at, synced_at, COALESCE(error_code, ''), completed_at FROM app_tenant_sync
		WHERE tenant_id = ANY($1::uuid[]) ORDER BY tenant_id, app_id`, tenantIDs)
	if err != nil {
		return nil, fmt.Errorf("query tenant sync status: %w", err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (appsyncdomain.TenantSync, error) {
		var item appsyncdomain.TenantSync
		var synced, completed *time.Time
		if err := row.Scan(&item.AppID, &item.TenantID, &item.AttemptedAt, &synced, &item.ErrorCode, &completed); err != nil {
			return item, err
		}
		if synced != nil {
			item.SyncedAt = *synced
		}
		if completed != nil {
			item.CompletedAt = *completed
		}
		return item, nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan tenant sync status: %w", err)
	}
	return records, nil
}

func (s *AppSyncStore) EventCursor(ctx context.Context, appID string) (string, bool, error) {
	var cursor string
	err := s.pool.QueryRow(ctx, `SELECT cursor FROM app_event_cursors WHERE app_id = $1`, appID).Scan(&cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read event cursor: %w", err)
	}
	return cursor, true, nil
}

// RestartEvents stores a freshly captured cursor and stamps restarted_at.
func (s *AppSyncStore) RestartEvents(ctx context.Context, appID, cursor string) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO app_event_cursors (app_id, cursor, updated_at, restarted_at) VALUES ($1, $2, now(), clock_timestamp())
		ON CONFLICT (app_id) DO UPDATE SET cursor = EXCLUDED.cursor, updated_at = EXCLUDED.updated_at, restarted_at = EXCLUDED.restarted_at`, appID, cursor); err != nil {
		return fmt.Errorf("restart event cursor: %w", err)
	}
	return nil
}

// ObservationClock reads the database time, so that an observation horizon
// compares with the snapshot times of the sync records.
func (s *AppSyncStore) ObservationClock(ctx context.Context) (time.Time, error) {
	var now time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("read database time: %w", err)
	}
	return now, nil
}

// ApplyEvents records a page's observations and its next cursor in one
// transaction. Observed and external times are the database's, comparable
// with the snapshot times of the sync records. A non-zero caughtUpAt moves
// the observation horizon forward, never back.
func (s *AppSyncStore) ApplyEvents(ctx context.Context, appID string, observations []appsyncdomain.Observation, next string, caughtUpAt time.Time) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		for _, observation := range observations {
			if _, err := tx.Exec(ctx, `INSERT INTO app_tenant_observation (app_id, tenant_id, last_event_type, last_event_at, observed_at, external_at)
				SELECT $1, id, $3, $4, now(), CASE WHEN $5 THEN now() END FROM tenants WHERE id = $2
				ON CONFLICT (app_id, tenant_id) DO UPDATE SET last_event_type = EXCLUDED.last_event_type, last_event_at = EXCLUDED.last_event_at,
					observed_at = EXCLUDED.observed_at, external_at = COALESCE(EXCLUDED.external_at, app_tenant_observation.external_at)`,
				appID, observation.TenantID, observation.Type, observation.Time, observation.External); err != nil {
				return fmt.Errorf("record observation: %w", err)
			}
		}
		var horizon any
		if !caughtUpAt.IsZero() {
			horizon = caughtUpAt
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app_event_cursors (app_id, cursor, updated_at, observed_until) VALUES ($1, $2, now(), $3)
			ON CONFLICT (app_id) DO UPDATE SET cursor = EXCLUDED.cursor, updated_at = EXCLUDED.updated_at,
				observed_until = GREATEST(app_event_cursors.observed_until, EXCLUDED.observed_until)`, appID, next, horizon); err != nil {
			return fmt.Errorf("save event cursor: %w", err)
		}
		return nil
	})
}

func (s *AppSyncStore) TenantObservations(ctx context.Context, tenantIDs []string) ([]appsyncdomain.TenantObservation, error) {
	rows, err := s.pool.Query(ctx, `SELECT app_id, tenant_id::text, last_event_type, last_event_at, observed_at, external_at FROM app_tenant_observation
		WHERE tenant_id = ANY($1::uuid[]) ORDER BY tenant_id, app_id`, tenantIDs)
	if err != nil {
		return nil, fmt.Errorf("query tenant observations: %w", err)
	}
	observations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (appsyncdomain.TenantObservation, error) {
		var item appsyncdomain.TenantObservation
		var external *time.Time
		if err := row.Scan(&item.AppID, &item.TenantID, &item.LastEventType, &item.LastEventAt, &item.ObservedAt, &external); err != nil {
			return item, err
		}
		if external != nil {
			item.ExternalAt = *external
		}
		return item, nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan tenant observations: %w", err)
	}
	return observations, nil
}

// ObservationProgress reads each application's horizon and last restart, in
// database time like the sync records.
func (s *AppSyncStore) ObservationProgress(ctx context.Context) (map[string]appsyncdomain.ObservationProgress, error) {
	rows, err := s.pool.Query(ctx, `SELECT app_id, observed_until, restarted_at FROM app_event_cursors`)
	if err != nil {
		return nil, fmt.Errorf("query observation progress: %w", err)
	}
	defer rows.Close()
	progress := map[string]appsyncdomain.ObservationProgress{}
	for rows.Next() {
		var appID string
		var until *time.Time
		var item appsyncdomain.ObservationProgress
		if err := rows.Scan(&appID, &until, &item.RestartedAt); err != nil {
			return nil, fmt.Errorf("scan observation progress: %w", err)
		}
		if until != nil {
			item.Until = *until
		}
		progress[appID] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read observation progress: %w", err)
	}
	return progress, nil
}

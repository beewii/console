package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/console/internal/core/auth/domain"
)

// The sources of platform_role_assignments. A sign-in writes the config and
// idp rows, SyncConfiguredAdmins the config rows; the console rows belong to
// the team page.
const (
	sourceConfig = "config"
	sourceIdP    = "idp"
)

// The platform_member.* actions stay out of the publish_platform_event
// trigger list: they are audit only, and the change feed knows no such
// subject.
var platformGrantEvents = map[string][2]string{
	sourceConfig: {"platform_member.configured", "platform_member.unconfigured"},
	sourceIdP:    {"platform_member.idp_granted", "platform_member.idp_revoked"},
}

// lockPrincipalByEmail locks the principal holding a normalized address, or
// creates it. A concurrent creation of the same address is waited for and
// reused; a holder that moves away between the two statements is retried.
func lockPrincipalByEmail(ctx context.Context, tx pgx.Tx, email string, at time.Time) (id string, created bool, err error) {
	for range 3 {
		err = tx.QueryRow(ctx, `INSERT INTO principals (email, created_at, updated_at) VALUES ($1, $2, $2) ON CONFLICT (email) DO NOTHING RETURNING id`, email, at).Scan(&id)
		if err == nil {
			return id, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", false, err
		}
		err = tx.QueryRow(ctx, `SELECT id FROM principals WHERE email = $1 FOR UPDATE`, email).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return id, false, err
		}
	}
	return "", false, fmt.Errorf("principal address keeps moving: %w", err)
}

// takeAddress gives survivor a verified address. A pending principal holding
// it, with no identity and no account, is folded into survivor first, and
// the fold is audited as platform_member.folded, subject the pending
// principal and actor the survivor. Any other holder keeps the address and
// takeAddress reports a conflict, leaving the transaction usable.
func takeAddress(ctx context.Context, tx pgx.Tx, survivor, email string, at time.Time) (conflict bool, err error) {
	step, err := tx.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin address change: %w", err)
	}
	defer func() { _ = step.Rollback(ctx) }()
	var holder string
	err = step.QueryRow(ctx, `SELECT id FROM principals WHERE email = $1 AND id <> $2 FOR UPDATE`, email, survivor).Scan(&holder)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("query principal holding the address: %w", err)
	}
	if holder != "" {
		if _, err := step.Exec(ctx, `SELECT fold_pending_principal($1, $2)`, holder, survivor); err != nil {
			if pgCode(err, "P0002") {
				return true, nil
			}
			return false, fmt.Errorf("fold pending principal: %w", err)
		}
		if err := recordPlatformMemberEvent(ctx, step, survivor, "platform_member.folded", holder, at); err != nil {
			return false, err
		}
	}
	// A fold hands survivor assignments: stamp it like any grant.
	if _, err := step.Exec(ctx, `UPDATE principals SET email = $2, updated_at = GREATEST($3, statement_timestamp()) WHERE id = $1`, survivor, email, at); err != nil {
		if isUnique(err) {
			return true, nil
		}
		return false, fmt.Errorf("update principal email: %w", err)
	}
	if err := step.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit address change: %w", err)
	}
	return false, nil
}

// setPlatformGrant makes the config or idp row carry role, or removes it when
// role is empty, and audits a real change only, so granted_at stays the time
// of the grant. It never writes a grantor: console grants have their own
// writer. actor is empty when nobody signed in.
func setPlatformGrant(ctx context.Context, tx pgx.Tx, principalID, source, role, actor string, at time.Time) error {
	var previous string
	err := tx.QueryRow(ctx, `SELECT builtin_role FROM platform_role_assignments WHERE principal_id = $1 AND source = $2 FOR UPDATE`, principalID, source).Scan(&previous)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("query %s platform grant: %w", source, err)
	}
	if previous == role {
		return nil
	}
	if role == "" {
		_, err = tx.Exec(ctx, `DELETE FROM platform_role_assignments WHERE principal_id = $1 AND source = $2`, principalID, source)
	} else {
		_, err = tx.Exec(ctx, `
			INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (principal_id, source) DO UPDATE SET builtin_role = EXCLUDED.builtin_role, granted_by = NULL, granted_at = EXCLUDED.granted_at`,
			principalID, source, role, at)
	}
	if err != nil {
		return fmt.Errorf("write %s platform grant: %w", source, err)
	}
	// A grant is activity for the orphan retention, stamped with the
	// database clock however long the sign-in took. The principal is already
	// locked, which is what keeps a concurrent purge away from it.
	if _, err := tx.Exec(ctx, `UPDATE principals SET updated_at = GREATEST($2, statement_timestamp()) WHERE id = $1`, principalID, at); err != nil {
		return fmt.Errorf("stamp %s platform grant: %w", source, err)
	}
	granted, revoked := platformGrantEvents[source][0], platformGrantEvents[source][1]
	if previous != "" {
		if err := recordPlatformMemberEvent(ctx, tx, actor, revoked, principalID, at); err != nil {
			return err
		}
	}
	if role != "" {
		return recordPlatformMemberEvent(ctx, tx, actor, granted, principalID, at)
	}
	return nil
}

func recordPlatformMemberEvent(ctx context.Context, tx pgx.Tx, actor, action, principalID string, at time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, occurred_at) VALUES (NULLIF($1, '')::uuid, $2, 'platform_member', $3, $4)`, actor, action, principalID, at); err != nil {
		return fmt.Errorf("record %s: %w", action, err)
	}
	return nil
}

// syncPlatformRoles returns the distinct roles of every source and keeps
// principals.platform_role, read by replicas that predate the assignments,
// as admin:platform when a source grants it and NULL otherwise. An operator
// is never copied as an administrator.
func syncPlatformRoles(ctx context.Context, tx pgx.Tx, principalID string, at time.Time) ([]string, error) {
	var roles []string
	if err := tx.QueryRow(ctx, `SELECT `+platformRolesColumn+` FROM principals p WHERE p.id = $1`, principalID).Scan(&roles); err != nil {
		return nil, fmt.Errorf("query platform roles: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE principals SET platform_role = new.role, updated_at = CASE WHEN platform_role IS DISTINCT FROM new.role THEN $2 ELSE updated_at END
		FROM (SELECT CASE WHEN EXISTS (SELECT 1 FROM platform_role_assignments WHERE principal_id = $1 AND builtin_role = 'admin:platform') THEN 'admin:platform' END AS role) new
		WHERE id = $1`, principalID, at); err != nil {
		return nil, fmt.Errorf("synchronize legacy platform role: %w", err)
	}
	return roles, nil
}

// platformRolesColumn selects the sorted, distinct role references of
// principal p: a built-in role's name, or custom: and a custom role's ID.
const platformRolesColumn = `ARRAY(SELECT DISTINCT ` + roleRefExpr + ` FROM platform_role_assignments a WHERE a.principal_id = p.id ORDER BY 1)`

// roleRefExpr is the reference of the role assignment a holds.
const roleRefExpr = `COALESCE(a.builtin_role, 'custom:' || a.custom_role_id)`

// platformRoleGrantsColumn selects, as a JSON object, the explicit
// permissions of each custom role principal p holds, keyed by reference. A
// role without any permission maps to an empty list.
const platformRoleGrantsColumn = `COALESCE((
	SELECT jsonb_object_agg('custom:' || r.id, ARRAY(SELECT rp.permission FROM access_role_permissions rp WHERE rp.role_id = r.id ORDER BY 1))
	FROM access_roles r WHERE r.id IN (SELECT a.custom_role_id FROM platform_role_assignments a WHERE a.principal_id = p.id)), '{}'::jsonb)`

// SyncConfiguredAdmins makes the config grants match CONSOLE_PLATFORM_ADMIN_EMAILS:
// a listed address without a principal gets a pending one, which its first
// verified sign-in links, and an address no longer listed loses its config
// grant. The server runs it at startup; an advisory lock serializes replicas,
// which must carry the same list.
func (s *UserStore) SyncConfiguredAdmins(ctx context.Context, emails []string, at time.Time) error {
	// A sign-in folding a pending principal locks rows in another order;
	// PostgreSQL aborts one side of such a cycle, and startup tries again.
	err := s.syncConfiguredAdmins(ctx, emails, at)
	if pgCode(err, "40P01") {
		err = s.syncConfiguredAdmins(ctx, emails, at)
	}
	return err
}

func (s *UserStore) syncConfiguredAdmins(ctx context.Context, emails []string, at time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin configured admins synchronization: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('platform-config-admins', 0))`); err != nil {
		return fmt.Errorf("lock configured admins: %w", err)
	}
	listed := make([]string, 0, len(emails))
	for _, email := range emails {
		listed = append(listed, domain.NormalizeEmail(email))
	}
	for _, email := range listed {
		id, _, err := lockPrincipalByEmail(ctx, tx, email, at)
		if err != nil {
			return fmt.Errorf("resolve configured admin: %w", err)
		}
		if err := setPlatformGrant(ctx, tx, id, sourceConfig, domain.PlatformAdmin, "", at); err != nil {
			return err
		}
		if _, err := syncPlatformRoles(ctx, tx, id, at); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `
		SELECT p.id FROM principals p JOIN platform_role_assignments a ON a.principal_id = p.id AND a.source = 'config'
		WHERE p.email IS NULL OR NOT p.email = ANY($1)
		ORDER BY p.id FOR UPDATE OF p`, listed)
	if err != nil {
		return fmt.Errorf("query unconfigured admins: %w", err)
	}
	removed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read unconfigured admins: %w", err)
	}
	for _, id := range removed {
		if err := setPlatformGrant(ctx, tx, id, sourceConfig, "", "", at); err != nil {
			return err
		}
		if _, err := syncPlatformRoles(ctx, tx, id, at); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit configured admins synchronization: %w", err)
	}
	return nil
}

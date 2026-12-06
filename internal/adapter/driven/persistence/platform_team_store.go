package persistence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// Team reads every principal holding a platform grant. A principal without
// an identity is pending: nobody has signed in with its address yet. A
// provisioned principal may hold an identity provider grant without any
// address; its Email is then empty.
func (s *PlatformStore) Team(ctx context.Context) ([]platformdomain.Member, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, COALESCE(p.email, ''), a.source, `+roleRefExpr+`, COALESCE(r.name, ''), COALESCE(g.email, ''), g.id IS NULL, a.granted_at,
			NOT EXISTS (SELECT 1 FROM external_identities i WHERE i.principal_id = p.id),
			(SELECT max(i.last_login_at) FROM external_identities i WHERE i.principal_id = p.id)
		FROM platform_role_assignments a
		JOIN principals p ON p.id = a.principal_id
		LEFT JOIN access_roles r ON r.id = a.custom_role_id
		LEFT JOIN principals g ON g.id = a.granted_by
		ORDER BY p.email NULLS LAST, p.id, CASE a.source WHEN 'config' THEN 0 WHEN 'idp' THEN 1 ELSE 2 END`)
	if err != nil {
		return nil, fmt.Errorf("query platform team: %w", err)
	}
	defer rows.Close()
	var members []platformdomain.Member
	for rows.Next() {
		var member platformdomain.Member
		var grant platformdomain.Grant
		var lastSignIn *time.Time
		if err := rows.Scan(&member.PrincipalID, &member.Email, &grant.Source, &grant.Role, &grant.RoleName, &grant.GrantedBy, &grant.GrantorGone, &grant.GrantedAt, &member.Pending, &lastSignIn); err != nil {
			return nil, fmt.Errorf("scan platform team member: %w", err)
		}
		if n := len(members); n > 0 && members[n-1].PrincipalID == member.PrincipalID {
			members[n-1].Grants = append(members[n-1].Grants, grant)
			continue
		}
		member.LastSignInAt, member.Grants = timeOrZero(lastSignIn), []platformdomain.Grant{grant}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate platform team: %w", err)
	}
	return members, nil
}

// TeamEvents reads the newest platform_member records with the current
// addresses of their actor and subject; the records themselves hold IDs only.
func (s *PlatformStore) TeamEvents(ctx context.Context, limit int) ([]platformdomain.TeamEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT e.action, COALESCE(actor.email, ''), COALESCE(subject.email, ''), e.actor_principal_id IS NULL, subject.id IS NULL, e.occurred_at
		FROM (
			SELECT id, action, actor_principal_id, subject_id, occurred_at FROM platform_events
			WHERE subject_type = 'platform_member'
			ORDER BY occurred_at DESC, id DESC LIMIT $1
		) e
		LEFT JOIN principals actor ON actor.id = e.actor_principal_id
		-- Every platform_member record names a principal ID.
		LEFT JOIN principals subject ON subject.id = e.subject_id::uuid
		ORDER BY e.occurred_at DESC, e.id DESC`, limit)
	if err != nil {
		return nil, fmt.Errorf("query platform team events: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (platformdomain.TeamEvent, error) {
		var event platformdomain.TeamEvent
		err := row.Scan(&event.Action, &event.Actor, &event.Subject, &event.Unattributed, &event.SubjectGone, &event.OccurredAt)
		return event, err
	})
	if err != nil {
		return nil, fmt.Errorf("read platform team events: %w", err)
	}
	return events, nil
}

// teamAct runs one team act in a transaction that first takes the team lock,
// so that two acts, each leaving an admin:platform behind by itself, cannot
// together remove the last one. Under that lock the actor must still hold
// every role its permissions were resolved from: an act queued behind the
// demotion of its own actor is refused.
func (s *PlatformStore) teamAct(ctx context.Context, actor platformdomain.Actor, act func(pgx.Tx, time.Time) error) error {
	// The act locks the actor, then its target; startup and a fold lock
	// principals in their own order. PostgreSQL aborts one side of such a
	// cycle: try the act again once, which takes every lock and check again.
	err := s.teamActOnce(ctx, actor, act)
	if pgCode(err, "40P01") {
		err = s.teamActOnce(ctx, actor, act)
	}
	return err
}

func (s *PlatformStore) teamActOnce(ctx context.Context, actor platformdomain.Actor, act func(pgx.Tx, time.Time) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin platform team act: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('platform-team', 0))`); err != nil {
		return fmt.Errorf("lock platform team: %w", err)
	}
	if err := requireActorRoles(ctx, tx, actor); err != nil {
		return err
	}
	if err := act(tx, time.Now().UTC()); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit platform team act: %w", err)
	}
	return nil
}

func (s *PlatformStore) AddMember(ctx context.Context, actor platformdomain.Actor, email, role string, assignable []platformdomain.AssignableRole) error {
	return s.teamAct(ctx, actor, func(tx pgx.Tx, at time.Time) error {
		if err := requireAssignable(ctx, tx, assignable, role); err != nil {
			return err
		}
		principalID, _, err := lockPrincipalByEmail(ctx, tx, email, at)
		if err != nil {
			return fmt.Errorf("resolve platform team member: %w", err)
		}
		// A principal holds one console grant: changing its role is its own act.
		var held bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform_role_assignments WHERE principal_id = $1 AND source = 'console')`, principalID).Scan(&held); err != nil {
			return fmt.Errorf("query console platform grant: %w", err)
		}
		if held {
			return platformdomain.ErrConflict
		}
		builtin, custom := roleColumns(role)
		if _, err := tx.Exec(ctx, `INSERT INTO platform_role_assignments (principal_id, source, builtin_role, custom_role_id, granted_by, granted_at) VALUES ($1, 'console', $2, $3, $4, $5)`, principalID, builtin, custom, actor.PrincipalID, at); err != nil {
			return fmt.Errorf("write console platform grant: %w", err)
		}
		// A grant is activity for the orphan retention, as at sign-in.
		if _, err := tx.Exec(ctx, `UPDATE principals SET updated_at = GREATEST($2, statement_timestamp()) WHERE id = $1`, principalID, at); err != nil {
			return fmt.Errorf("stamp console platform grant: %w", err)
		}
		if err := recordTeamEvent(ctx, tx, actor, platformdomain.ActionMemberGranted, principalID, at); err != nil {
			return err
		}
		// Each console grant owns a fresh notice. The row of an earlier grant left
		// the queue when that grant was revoked; it starts again under a new id,
		// from which the sender derives the Message-ID, so a worker still holding
		// the old id can neither complete nor reschedule this one.
		if _, err := tx.Exec(ctx, `
			INSERT INTO access_email_outbox (message_type, principal_id) VALUES ('platform_access.send.v1', $1)
			ON CONFLICT (message_type, principal_id) WHERE principal_id IS NOT NULL DO UPDATE SET
				id = gen_random_uuid(), status = 'pending', attempts = 0, available_at = now(), lease_expires_at = NULL,
				last_error_code = NULL, sent_at = NULL, updated_at = now()`, principalID); err != nil {
			return fmt.Errorf("queue platform access notice: %w", err)
		}
		return nil
	})
}

func (s *PlatformStore) ChangeMemberRole(ctx context.Context, actor platformdomain.Actor, principalID, role string, assignable []platformdomain.AssignableRole) error {
	return s.teamAct(ctx, actor, func(tx pgx.Tx, at time.Time) error {
		_, current, err := lockConsoleGrant(ctx, tx, principalID, assignable)
		if err != nil || current == role {
			return err
		}
		if err := requireAssignable(ctx, tx, assignable, role); err != nil {
			return err
		}
		if current == platformdomain.RoleAdmin {
			if err := keepAnAdmin(ctx, tx, principalID); err != nil {
				return err
			}
		}
		builtin, custom := roleColumns(role)
		if _, err := tx.Exec(ctx, `UPDATE platform_role_assignments SET builtin_role = $2, custom_role_id = $3, granted_by = $4, granted_at = $5 WHERE principal_id = $1 AND source = 'console'`, principalID, builtin, custom, actor.PrincipalID, at); err != nil {
			return fmt.Errorf("change console platform grant: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE principals SET updated_at = GREATEST($2, statement_timestamp()) WHERE id = $1`, principalID, at); err != nil {
			return fmt.Errorf("stamp console platform grant: %w", err)
		}
		return recordTeamEvent(ctx, tx, actor, platformdomain.ActionMemberRoleChanged, principalID, at)
	})
}

func (s *PlatformStore) RevokeMember(ctx context.Context, actor platformdomain.Actor, principalID, email string, assignable []platformdomain.AssignableRole) error {
	return s.teamAct(ctx, actor, func(tx pgx.Tx, at time.Time) error {
		address, current, err := lockConsoleGrant(ctx, tx, principalID, assignable)
		if err != nil {
			return err
		}
		if address != email {
			return &platformdomain.ValidationError{Field: "confirm", Message: "must repeat the member's address"}
		}
		if current == platformdomain.RoleAdmin {
			if err := keepAnAdmin(ctx, tx, principalID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM platform_role_assignments WHERE principal_id = $1 AND source = 'console'`, principalID); err != nil {
			return fmt.Errorf("revoke console platform grant: %w", err)
		}
		// The notice lives only as long as the grant: a worker that has not read
		// its recipient yet finds it gone, and one already sending it cannot
		// complete it.
		if _, err := tx.Exec(ctx, `
			UPDATE access_email_outbox SET status = 'failed', lease_expires_at = NULL, last_error_code = 'grant_revoked', updated_at = now()
			WHERE message_type = 'platform_access.send.v1' AND principal_id = $1 AND status IN ('pending', 'processing')`, principalID); err != nil {
			return fmt.Errorf("withdraw platform access notice: %w", err)
		}
		// A revocation is activity too: the principal ages out of the orphan
		// retention from it, not from its last grant.
		if _, err := tx.Exec(ctx, `UPDATE principals SET updated_at = GREATEST($2, statement_timestamp()) WHERE id = $1`, principalID, at); err != nil {
			return fmt.Errorf("stamp console platform revocation: %w", err)
		}
		return recordTeamEvent(ctx, tx, actor, platformdomain.ActionMemberRevoked, principalID, at)
	})
}

// lockConsoleGrant locks a member's principal and reads its address and
// console role. A member holding other grants only is read-only, and a
// console role outside assignable is beyond the actor.
func lockConsoleGrant(ctx context.Context, tx pgx.Tx, principalID string, assignable []platformdomain.AssignableRole) (email, role string, err error) {
	if err := tx.QueryRow(ctx, `SELECT COALESCE(email, '') FROM principals WHERE id = $1 FOR UPDATE`, principalID).Scan(&email); errors.Is(err, pgx.ErrNoRows) {
		return "", "", platformdomain.ErrNotFound
	} else if err != nil {
		return "", "", fmt.Errorf("lock platform team member: %w", err)
	}
	var sources []string
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE(array_agg(a.source ORDER BY a.source), '{}'), COALESCE(max(`+roleRefExpr+`) FILTER (WHERE a.source = 'console'), '')
		FROM platform_role_assignments a WHERE a.principal_id = $1`, principalID).Scan(&sources, &role); err != nil {
		return "", "", fmt.Errorf("query platform grants: %w", err)
	}
	switch {
	case len(sources) == 0:
		return "", "", platformdomain.ErrNotFound
	case role == "":
		return "", "", platformdomain.ErrRefused
	}
	if err := requireAssignable(ctx, tx, assignable, role); err != nil {
		return "", "", err
	}
	return email, role, nil
}

// requireAssignable refuses a role outside assignable, and a custom role
// whose definition changed since the guard checked it. Every writer of a
// role definition holds the team lock, so the version read here holds until
// the act commits.
func requireAssignable(ctx context.Context, tx pgx.Tx, assignable []platformdomain.AssignableRole, ref string) error {
	role, ok := platformdomain.FindAssignable(assignable, ref)
	if !ok {
		return platformdomain.ErrForbidden
	}
	id, custom := platformdomain.CustomRoleID(ref)
	if !custom {
		return nil
	}
	var version int64
	err := tx.QueryRow(ctx, `SELECT version FROM access_roles WHERE id = $1`, id).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && version != role.Version {
		return platformdomain.ErrStale
	}
	if err != nil {
		return fmt.Errorf("read platform role version: %w", err)
	}
	return nil
}

// roleColumns splits a role reference into the builtin_role and
// custom_role_id of a grant, one of them NULL.
func roleColumns(ref string) (builtin, custom any) {
	if id, ok := platformdomain.CustomRoleID(ref); ok {
		return nil, id
	}
	return ref, nil
}

// requireActorRoles refuses an actor who no longer holds every role its
// permissions came from. Every assignment writer locks the principal first,
// so the share lock waits for a sign-in rewriting the actor's grants; the
// roles are read in a second statement, whose snapshot sees what that sign-in
// committed. A custom role's definition changes only under the team lock,
// which the act holds: each must still grant every permission the request
// read in it. An actor whose roles or their permissions only grew keeps its
// permissions, since a role set grants the union of its roles.
func requireActorRoles(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor) error {
	if len(actor.Roles) == 0 {
		return platformdomain.ErrForbidden
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM principals WHERE id = $1 FOR SHARE`, actor.PrincipalID); err != nil {
		return fmt.Errorf("lock platform team actor: %w", err)
	}
	var current []string
	var grants map[string][]string
	err := tx.QueryRow(ctx, `SELECT `+platformRolesColumn+`, `+platformRoleGrantsColumn+` FROM principals p WHERE p.id = $1`, actor.PrincipalID).Scan(&current, &grants)
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.ErrForbidden
	}
	if err != nil {
		return fmt.Errorf("read platform team actor: %w", err)
	}
	for _, role := range actor.Roles {
		if !slices.Contains(current, role) {
			return platformdomain.ErrForbidden
		}
		for _, permission := range actor.RoleGrants[role] {
			if !slices.Contains(grants[role], string(permission)) {
				return platformdomain.ErrForbidden
			}
		}
	}
	return nil
}

// keepAnAdmin refuses to take a console admin:platform from principalID when
// no other grant of any source, on any principal, keeps one. The team lock
// orders it against every other team act; sign-in and startup remove config
// and idp rows outside that lock, so the grant it relies on is share-locked
// until the act commits. A row removed while the lock waits is skipped, and
// the next one is tried.
func keepAnAdmin(ctx context.Context, tx pgx.Tx, principalID string) error {
	var holder string
	err := tx.QueryRow(ctx, `
		SELECT principal_id FROM platform_role_assignments
		WHERE builtin_role = 'admin:platform' AND NOT (principal_id = $1 AND source = 'console')
		LIMIT 1 FOR SHARE`, principalID).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.ErrLastAdmin
	}
	if err != nil {
		return fmt.Errorf("lock another platform admin: %w", err)
	}
	return nil
}

func recordTeamEvent(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, action, principalID string, at time.Time) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, occurred_at, request_id)
		VALUES ($1, $2, 'platform_member', $3, $4, COALESCE(NULLIF($5, ''), replace(gen_random_uuid()::text, '-', '')))`,
		actor.PrincipalID, action, principalID, at, actor.RequestID); err != nil {
		return fmt.Errorf("record %s: %w", action, err)
	}
	return nil
}

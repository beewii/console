package persistence

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// AuditEvents reads the platform journal across every subject. The records
// hold identifiers only: the actor's address and the subject's name are
// joined when the journal is read, and a plugin actor reads as its URI. A subject ID is opaque text, so its leading
// UUID is cast only once it has the shape of one.
func (s *PlatformStore) AuditEvents(ctx context.Context, filter platformdomain.AuditFilter, offset, limit int) ([]platformdomain.AuditEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT e.action, e.subject_type, e.subject_id,
		       COALESCE(actor.email, e.actor_uri, ''), e.actor_principal_id IS NULL AND e.actor_uri IS NULL,
		       COALESCE(tenant.name, role.name, member.email, ''),
		       tenant.id IS NULL AND role.id IS NULL AND member.id IS NULL,
		       e.occurred_at
		FROM (
			SELECT id, action, subject_type, subject_id, actor_principal_id, actor_uri, occurred_at,
			       CASE WHEN split_part(subject_id, ':', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
			            THEN split_part(subject_id, ':', 1)::uuid END AS subject_ref
			FROM platform_events
			WHERE ($1::uuid IS NULL OR actor_principal_id = $1::uuid)
			  AND ($2::text IS NULL OR action = $2::text)
			  AND ($3::timestamptz IS NULL OR occurred_at >= $3::timestamptz)
			  AND ($4::timestamptz IS NULL OR occurred_at < $4::timestamptz)
			ORDER BY occurred_at DESC, id
			LIMIT $5 OFFSET $6
		) e
		LEFT JOIN principals actor ON actor.id = e.actor_principal_id
		LEFT JOIN tenants tenant ON e.subject_type IN ('tenant', 'tenant_domain') AND tenant.id = e.subject_ref
		LEFT JOIN access_roles role ON e.subject_type = 'platform_role' AND role.id = e.subject_ref
		LEFT JOIN principals member ON e.subject_type = 'platform_member' AND member.id = e.subject_ref
		ORDER BY e.occurred_at DESC, e.id`,
		nullable(filter.ActorPrincipalID), nullable(filter.Action), nullableTime(filter.From), nullableTime(filter.To), limit, offset)
	if err != nil {
		return nil, fmt.Errorf("query platform audit: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (platformdomain.AuditEvent, error) {
		var event platformdomain.AuditEvent
		err := row.Scan(&event.Action, &event.SubjectType, &event.SubjectID, &event.Actor, &event.Unattributed, &event.SubjectName, &event.SubjectGone, &event.OccurredAt)
		return event, err
	})
	if err != nil {
		return nil, fmt.Errorf("read platform audit: %w", err)
	}
	return events, nil
}

// AuditActors reads every principal the platform journal names as an actor;
// a provisioned principal may have no address.
func (s *PlatformStore) AuditActors(ctx context.Context) ([]platformdomain.AuditActor, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT p.id, COALESCE(p.email, '')
		FROM (SELECT DISTINCT actor_principal_id FROM platform_events WHERE actor_principal_id IS NOT NULL) a
		JOIN principals p ON p.id = a.actor_principal_id
		ORDER BY p.email NULLS LAST, p.id`)
	if err != nil {
		return nil, fmt.Errorf("query platform audit actors: %w", err)
	}
	actors, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (platformdomain.AuditActor, error) {
		var actor platformdomain.AuditActor
		err := row.Scan(&actor.PrincipalID, &actor.Email)
		return actor, err
	})
	if err != nil {
		return nil, fmt.Errorf("read platform audit actors: %w", err)
	}
	return actors, nil
}

func nullable(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func nullableTime(value time.Time) *time.Time {
	if value.IsZero() {
		return nil
	}
	return &value
}

package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

// This file holds the directory reads the console pages compose: memberships
// across the tenant, a person's teams, an organization's owners and audit
// trail, the exact address lookup, and the access email retry.

// accountSelect reads an account with the state of its access email. The
// outbox keeps one message per account; a purged one reads as not_queued.
const accountSelect = `
			SELECT u.tenant_id, u.id, u.email, COALESCE(u.display_name, ''), u.tenant_role,
				CASE WHEN u.deleted_at IS NOT NULL THEN 'deleted' WHEN u.disabled_at IS NULL THEN 'active' ELSE 'suspended' END,
				u.first_login_at IS NOT NULL, COALESCE(q.status, 'not_queued')
			FROM users u LEFT JOIN access_email_outbox q
			  ON q.tenant_id = u.tenant_id AND q.user_id = u.id AND q.message_type = 'access_email.send.v1'`

func scanAccount(row pgx.Row) (domain.Account, error) {
	var item domain.Account
	err := row.Scan(&item.TenantID, &item.UserID, &item.Email, &item.DisplayName, &item.TenantRole, &item.Status, &item.FirstLoginCompleted, &item.AccessEmail)
	return item, err
}

func (s *TenancyStore) ListTenantMemberships(ctx context.Context, tenantID string) ([]domain.OrganizationMembership, error) {
	var result []domain.OrganizationMembership
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT tenant_id, organization_id, user_id, role, `+statusExpression+`
			FROM organization_memberships WHERE tenant_id = $1
			ORDER BY organization_id, user_id`, tenantID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.OrganizationMembership
			if err := rows.Scan(&item.TenantID, &item.OrganizationID, &item.UserID, &item.Role, &item.Status); err != nil {
				return err
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query tenant memberships: %w", err)
	}
	return result, nil
}

func (s *TenancyStore) ListAccountTeams(ctx context.Context, tenantID, userID string) ([]domain.AccountTeam, error) {
	var result []domain.AccountTeam
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT o.id, o.slug, o.name, t.id, t.slug, t.name,
				CASE WHEN tm.disabled_at IS NULL AND t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END
			FROM team_memberships tm
			JOIN teams t ON t.tenant_id = tm.tenant_id AND t.organization_id = tm.organization_id AND t.id = tm.team_id
			JOIN organizations o ON o.tenant_id = tm.tenant_id AND o.id = tm.organization_id
			WHERE tm.tenant_id = $1 AND tm.user_id = $2
			ORDER BY o.name, t.name, t.id`, tenantID, userID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.AccountTeam
			if err := rows.Scan(&item.OrganizationID, &item.OrganizationSlug, &item.OrganizationName, &item.TeamID, &item.TeamSlug, &item.TeamName, &item.Status); err != nil {
				return err
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query account teams: %w", err)
	}
	return result, nil
}

func (s *TenancyStore) ListOrganizationOwners(ctx context.Context, tenantID, organizationID string) ([]domain.Person, error) {
	var result []domain.Person
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT u.id, COALESCE(u.display_name, '')
			FROM organization_memberships m JOIN users u ON u.tenant_id = m.tenant_id AND u.id = m.user_id
			WHERE m.tenant_id = $1 AND m.organization_id = $2 AND m.role = 'owner'
			  AND m.disabled_at IS NULL AND u.disabled_at IS NULL AND u.deleted_at IS NULL
			ORDER BY u.display_name, u.id`, tenantID, organizationID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.Person
			if err := rows.Scan(&item.UserID, &item.DisplayName); err != nil {
				return err
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query organization owners: %w", err)
	}
	return result, nil
}

// ListOrganizationEvents matches the subject identifiers the console writes:
// an organization by its ID, a membership as organization:user, a team by its
// ID, and a team membership as team:user.
func (s *TenancyStore) ListOrganizationEvents(ctx context.Context, tenantID, organizationID string, limit int) ([]domain.Event, error) {
	var result []domain.Event
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT e.tenant_id, COALESCE(e.actor_user_id::text, ''), COALESCE(e.actor_uri, ''), e.request_id, e.action, e.subject_type, e.subject_id, e.occurred_at
			FROM tenancy_events e
			WHERE e.tenant_id = $1 AND (
				(e.subject_type = 'organization' AND e.subject_id = $2::uuid::text)
				OR (e.subject_type = 'organization_membership' AND split_part(e.subject_id, ':', 1) = $2::uuid::text)
				OR (e.subject_type IN ('team', 'team_membership') AND split_part(e.subject_id, ':', 1) IN (
					SELECT id::text FROM teams WHERE tenant_id = $1 AND organization_id = $2::uuid)))
			ORDER BY e.occurred_at DESC, e.id DESC LIMIT $3`, tenantID, organizationID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item domain.Event
			if err := rows.Scan(&item.TenantID, &item.ActorUserID, &item.ActorURI, &item.RequestID, &item.Action, &item.SubjectType, &item.SubjectID, &item.OccurredAt); err != nil {
				return err
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("query organization events: %w", err)
	}
	return result, nil
}

func (s *TenancyStore) FindAccountByEmail(ctx context.Context, tenantID, email string) (domain.Account, error) {
	var item domain.Account
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		var err error
		item, err = scanAccount(tx.QueryRow(ctx, accountSelect+` WHERE u.tenant_id = $1 AND u.email = $2`, tenantID, email))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Account{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Account{}, fmt.Errorf("query account by email: %w", err)
	}
	return item, nil
}

// requeueAccessEmailSQL resets or recreates an account's one outbox message.
// The status condition is evaluated on the current row, not on the snapshot
// the caller read it from: a message queued or claimed by the worker since
// that read is left alone, so a delivery under way is never reset and sent
// twice.
const requeueAccessEmailSQL = `
	INSERT INTO access_email_outbox (message_type, tenant_id, user_id) VALUES ('access_email.send.v1', $1, $2)
	ON CONFLICT (message_type, tenant_id, user_id) DO UPDATE SET
		status = 'pending', attempts = 0, available_at = now(), lease_expires_at = NULL,
		last_error_code = NULL, sent_at = NULL, updated_at = now()
	WHERE access_email_outbox.status NOT IN ('pending', 'processing')`

// requeueAccessEmail runs requeueAccessEmailSQL and reports false when the
// current message was already pending or processing.
func requeueAccessEmail(ctx context.Context, tx pgx.Tx, tenantID, userID string) (bool, error) {
	tag, err := tx.Exec(ctx, requeueAccessEmailSQL, tenantID, userID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RequeueAccessEmail locks the account so a concurrent sign-in or status
// change cannot interleave with the check, then resets or recreates its one
// outbox message.
func (s *TenancyStore) RequeueAccessEmail(ctx context.Context, actor domain.Actor, userID string) error {
	err := withTenant(ctx, s.pool, actor.TenantID, func(tx pgx.Tx) error {
		account, err := scanAccount(tx.QueryRow(ctx, accountSelect+` WHERE u.tenant_id = $1 AND u.id = $2 FOR UPDATE OF u`, actor.TenantID, userID))
		if err != nil {
			return err
		}
		if !domain.CanRequeueAccessEmail(account) {
			return domain.ErrConflict
		}
		requeued, err := requeueAccessEmail(ctx, tx, actor.TenantID, userID)
		if err == nil && !requeued {
			return domain.ErrConflict
		}
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if errors.Is(err, domain.ErrConflict) {
		return err
	}
	if err != nil {
		return fmt.Errorf("requeue access email: %w", err)
	}
	return nil
}

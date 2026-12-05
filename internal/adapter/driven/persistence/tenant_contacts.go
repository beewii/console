package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// contactSelect reads a tenant's contacts: every owner, and every account holding
// a designation. It is the only read that names accounts for the platform shell,
// and its condition is what keeps other members out. It needs the tenant's scope.
const contactSelect = `
	SELECT u.id, u.email, COALESCE(u.display_name, ''), u.tenant_role,
		CASE WHEN u.disabled_at IS NULL THEN 'active' ELSE 'suspended' END,
		u.first_login_at IS NOT NULL, u.first_login_at, u.last_login_at, COALESCE(q.status, 'not_queued'),
		COALESCE(array_agg(c.function ORDER BY c.function) FILTER (WHERE c.function IS NOT NULL), '{}')
	FROM users u
	LEFT JOIN tenant_contacts c ON c.tenant_id = u.tenant_id AND c.user_id = u.id
	LEFT JOIN access_email_outbox q ON q.tenant_id = u.tenant_id AND q.user_id = u.id AND q.message_type = 'access_email.send.v1'
	WHERE u.tenant_id = $1 AND u.deleted_at IS NULL AND (u.tenant_role = 'owner' OR c.user_id IS NOT NULL)
	GROUP BY u.id, q.status
	ORDER BY u.tenant_role = 'owner' DESC, u.email, u.id`

// contactRow is one row of contactSelect, for both shells.
type contactRow struct {
	UserID, Email, DisplayName, TenantRole, Status string
	SignedIn                                       bool
	FirstSignInAt, LastSignInAt                    *time.Time
	AccessEmail                                    string
	Functions                                      []string
}

func readContacts(ctx context.Context, tx pgx.Tx, tenantID string) ([]contactRow, error) {
	rows, err := tx.Query(ctx, contactSelect, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []contactRow
	for rows.Next() {
		var item contactRow
		if err := rows.Scan(&item.UserID, &item.Email, &item.DisplayName, &item.TenantRole, &item.Status, &item.SignedIn, &item.FirstSignInAt, &item.LastSignInAt, &item.AccessEmail, &item.Functions); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// lockedContact is what an act on a contact decides from.
type lockedContact struct {
	Owner, Disabled, SignedIn bool
	Email                     string
}

// lockContact locks one contact's account. An account that is not a contact reads
// as missing, so no act reaches a person the operator cannot see.
func lockContact(ctx context.Context, tx pgx.Tx, tenantID, userID string) (lockedContact, error) {
	var contact lockedContact
	err := tx.QueryRow(ctx, `
		SELECT u.tenant_role = 'owner', u.disabled_at IS NOT NULL, u.first_login_at IS NOT NULL, u.email
		FROM users u
		WHERE u.tenant_id = $1 AND u.id = $2 AND u.deleted_at IS NULL
		  AND (u.tenant_role = 'owner' OR EXISTS (SELECT 1 FROM tenant_contacts c WHERE c.tenant_id = u.tenant_id AND c.user_id = u.id))
		FOR UPDATE OF u`, tenantID, userID).Scan(&contact.Owner, &contact.Disabled, &contact.SignedIn, &contact.Email)
	return contact, err
}

// findOrCreateAccount returns the account holding an address, or creates it with
// its access email. An account pending deletion is refused with ErrDeleted. A
// typed name applies only to a new account: an existing person keeps theirs. The
// caller records the creation, under its own actor.
func findOrCreateAccount(ctx context.Context, tx pgx.Tx, tenantID, email, displayName string, role tenantdomain.TenantRole) (userID string, created bool, err error) {
	var deleted bool
	err = tx.QueryRow(ctx, `SELECT id, deleted_at IS NOT NULL FROM users WHERE tenant_id = $1 AND email = $2 FOR UPDATE`, tenantID, email).Scan(&userID, &deleted)
	switch {
	case err == nil && deleted:
		return "", false, tenantdomain.ErrDeleted
	case err == nil:
		return userID, false, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", false, err
	}
	if err := tx.QueryRow(ctx, `INSERT INTO users (tenant_id, email, display_name, tenant_role) VALUES ($1, $2, NULLIF($3, ''), $4) RETURNING id`, tenantID, email, displayName, role).Scan(&userID); err != nil {
		return "", false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO access_email_outbox (message_type, tenant_id, user_id) VALUES ('access_email.send.v1', $1, $2)`, tenantID, userID); err != nil {
		return "", false, fmt.Errorf("enqueue access email: %w", err)
	}
	return userID, true, nil
}

// setContactFunctions replaces an account's functions, and names the change for
// the journal. An empty action means nothing changed.
func setContactFunctions(ctx context.Context, tx pgx.Tx, tenantID, userID string, functions []string) (tenantdomain.EventAction, error) {
	if functions == nil {
		functions = []string{}
	}
	var before int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tenant_contacts WHERE tenant_id = $1 AND user_id = $2`, tenantID, userID).Scan(&before); err != nil {
		return "", err
	}
	removed, err := tx.Exec(ctx, `DELETE FROM tenant_contacts WHERE tenant_id = $1 AND user_id = $2 AND function <> ALL($3::text[])`, tenantID, userID, functions)
	if err != nil {
		return "", fmt.Errorf("remove contact functions: %w", err)
	}
	added, err := tx.Exec(ctx, `INSERT INTO tenant_contacts (tenant_id, user_id, function) SELECT $1::uuid, $2::uuid, unnest($3::text[]) ON CONFLICT DO NOTHING`, tenantID, userID, functions)
	if err != nil {
		return "", fmt.Errorf("add contact functions: %w", err)
	}
	switch {
	case removed.RowsAffected() == 0 && added.RowsAffected() == 0:
		return "", nil
	case before == 0:
		return tenantdomain.EventContactDesignated, nil
	case len(functions) == 0:
		return tenantdomain.EventContactWithdrawn, nil
	}
	return tenantdomain.EventContactUpdated, nil
}

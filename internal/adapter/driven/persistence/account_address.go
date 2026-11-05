package persistence

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// errDeliveryUnderWay refuses an address change while the worker may still be
// reaching the old address.
var errDeliveryUnderWay = errors.New("access email delivery under way")

// updateAccountIdentity writes a person's name and address, and reports whether
// either changed. The transaction must hold the tenant's scope.
//
// A new address means a new person may be behind the account. Clearing the
// principal link and any declared identity is what revokes access: a session or
// handoff resolves its account through that link, and sessions themselves belong
// to the person across tenants, so they stay. The sign-in dates reset, since this
// address has not signed in yet, and the access email goes to it unless the account
// is suspended, since nobody could use it. The message is
// locked with the account, so the worker, which skips locked rows, cannot start a
// delivery to the old address while this transaction runs. A pending message reads
// the new address when it is delivered.
func updateAccountIdentity(ctx context.Context, tx pgx.Tx, tenantID, userID, displayName, email string) (bool, error) {
	var currentEmail, currentName string
	var suspended bool
	if err := tx.QueryRow(ctx, `SELECT email, COALESCE(display_name, ''), disabled_at IS NOT NULL FROM users WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, userID).Scan(&currentEmail, &currentName, &suspended); err != nil {
		return false, err
	}
	if currentEmail == email {
		if currentName == displayName {
			return false, nil
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET display_name = NULLIF($3, ''), updated_at = now() WHERE tenant_id = $1 AND id = $2`, tenantID, userID, displayName); err != nil {
			return false, fmt.Errorf("update account name: %w", err)
		}
		return true, nil
	}
	var status string
	err := tx.QueryRow(ctx, `SELECT status FROM access_email_outbox WHERE message_type = 'access_email.send.v1' AND tenant_id = $1 AND user_id = $2 FOR UPDATE`, tenantID, userID).Scan(&status)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("lock access email: %w", err)
	}
	if status == "processing" {
		return false, errDeliveryUnderWay
	}
	if _, err := tx.Exec(ctx, `
		UPDATE users SET email = $3, display_name = NULLIF($4, ''), principal_id = NULL, identity_issuer = NULL, identity_subject = NULL,
			first_login_at = NULL, last_login_at = NULL, updated_at = now()
		WHERE tenant_id = $1 AND id = $2`, tenantID, userID, email, displayName); err != nil {
		return false, err
	}
	if suspended {
		return true, nil
	}
	if _, err := requeueAccessEmail(ctx, tx, tenantID, userID); err != nil {
		return false, fmt.Errorf("requeue access email: %w", err)
	}
	return true, nil
}

// stampAccountSignIn records a sign-in on the one account a session opened, never
// on the person's other tenants: "never signed in" decides what the operator may
// correct. A suspended account or tenant stays unstamped, since nobody got in. The
// transaction must hold the tenant's scope and the shared lifecycle lock.
func stampAccountSignIn(ctx context.Context, tx pgx.Tx, tenantID, principalID string, at time.Time) error {
	_, err := tx.Exec(ctx, `
		UPDATE users u SET first_login_at = COALESCE(u.first_login_at, $3), last_login_at = $3
		WHERE u.tenant_id = $1 AND u.principal_id = $2 AND u.disabled_at IS NULL AND u.deleted_at IS NULL
		  AND EXISTS (SELECT 1 FROM tenants t WHERE t.id = u.tenant_id AND t.disabled_at IS NULL AND t.deleted_at IS NULL)`, tenantID, principalID, at)
	if err != nil {
		return fmt.Errorf("stamp tenant account sign-in: %w", err)
	}
	return nil
}

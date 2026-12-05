package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// DetachWebhooks is operator-only maintenance after all servers and workers
// have stopped. It discards console secrets and delivery state, never resources,
// principals, browser sessions, the feed identity or retained facts.
func DetachWebhooks(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin detach: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A configured address grants admin:platform before anyone signs in with
	// it: only an administrator who has signed in can still run the console.
	var admin bool
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM platform_role_assignments a JOIN external_identities i ON i.principal_id = a.principal_id
			WHERE a.builtin_role = 'admin:platform' AND i.last_login_at IS NOT NULL)`).Scan(&admin); err != nil {
		return err
	}
	if !admin {
		return errors.New("detach requires a platform administrator who has signed in; sign in first with an admin:platform grant")
	}
	if _, err := tx.Exec(ctx, `LOCK TABLE webhook_subscriptions,webhook_deliveries IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM webhook_deliveries`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM webhook_subscriptions`); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit detach: %w", err)
	}
	return nil
}

func RequireDetachedWebhooks(ctx context.Context, pool *pgxpool.Pool) error {
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM webhook_subscriptions)`).Scan(&exists); err != nil {
		return fmt.Errorf("check webhook ownership: %w", err)
	}
	if exists {
		return errors.New("locally owned webhooks require an empty subscription store; stop workers and run provision detach --discard-webhooks")
	}
	return nil
}

package cli

import (
	"context"
	"log/slog"
	"time"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/config"
)

func purgeWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := persistence.NewLifecycleStore(pool)
	ticker := time.NewTicker(cfg.PurgePollInterval)
	defer ticker.Stop()
	for {
		count, deferred, err := store.PurgeDue(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			logger.ErrorContext(ctx, "resource purge failed")
		} else if count > 0 {
			logger.InfoContext(ctx, "resources purged", "count", count)
		}
		if deferred > 0 {
			logger.InfoContext(ctx, "resource purge waits for application sync", "count", deferred)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// retentionWorker applies the audit and publication retention where no managed worker
// does, through the function the managed worker maintains its history with. It runs at
// startup and hourly, and a failure is retried a minute later.
func retentionWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	store := persistence.NewWebhookStore(pool)
	for {
		now, delay := time.Now(), time.Hour
		err := store.Maintain(ctx, now.Add(-cfg.ChangeAuditRetention), now.Add(-cfg.ChangePublicationRetention), now.Add(-cfg.OrphanPrincipalRetention), now.Add(-cfg.WebhookDeliveryRetention))
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			logger.ErrorContext(ctx, "retention maintenance failed")
			delay = time.Minute
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

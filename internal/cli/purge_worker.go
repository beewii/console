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

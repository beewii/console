package cli

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/config"
)

func purgeWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	store, stop, err := purgeStore(ctx, cfg, logger, pool)
	if err != nil {
		return err
	}
	defer stop()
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

// purgeStore is the lifecycle store of the purge worker. With plugins, the
// worker starts its own, which serve their settings and activations as the
// server does, and tells them of each tenant purge before it runs; stop
// shuts them down after the last purge.
func purgeStore(ctx context.Context, cfg config.Config, logger *slog.Logger, pool *pgxpool.Pool) (*persistence.LifecycleStore, func(), error) {
	if cfg.PluginsDir == "" {
		return persistence.NewLifecycleStore(pool), func() {}, nil
	}
	appPool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return nil, nil, err
	}
	plugins, activation, err := startPlugins(ctx, cfg, logger, appPool, nil, nil)
	if err != nil {
		appPool.Close()
		return nil, nil, err
	}
	stop := func() {
		plugins.Shutdown()
		appPool.Close()
	}
	return persistence.NewNoticingLifecycleStore(pool, activation.NoticeTenantPurge), stop, nil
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

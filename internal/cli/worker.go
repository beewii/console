package cli

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/beewii/console/internal/adapter/driven/appcovenant"
	"github.com/beewii/console/internal/adapter/driven/persistence"
	smtpadapter "github.com/beewii/console/internal/adapter/driven/smtp"
	webhookadapter "github.com/beewii/console/internal/adapter/driven/webhook"
	"github.com/beewii/console/internal/config"
	mailservice "github.com/beewii/console/internal/core/accessmail/service"
	appsyncservice "github.com/beewii/console/internal/core/appsync/service"
	tenancyservice "github.com/beewii/console/internal/core/tenancy/service"
	webhookcore "github.com/beewii/console/internal/core/webhook"
	"github.com/beewii/console/internal/i18n"
)

func newWorkerCommand(options Options) *cobra.Command {
	return &cobra.Command{Use: "worker", Short: "Process access emails, externally owned webhooks, application sync, purges and retention", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		return options.Worker(cmd.Context(), cfg, newLogger(cfg, options.Err))
	}}
}

func worker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	if cfg.Ownership()["webhook_subscription"] == "local" {
		pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
		if err != nil {
			return err
		}
		err = persistence.RequireDetachedWebhooks(ctx, pool)
		pool.Close()
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers := []func(context.Context, config.Config, *slog.Logger) error{accessEmailWorker, purgeWorker}
	workers = append(workers, historyWorker(cfg))
	if len(cfg.Applications) > 0 {
		workers = append(workers, appSyncWorker)
	}
	results := make(chan error, len(workers))
	for _, run := range workers {
		go func() { results <- run(ctx, cfg, logger) }()
	}
	var failure error
	for range workers {
		err := <-results
		cancel()
		if err != nil && !errors.Is(err, context.Canceled) && failure == nil {
			failure = err
		}
	}
	return failure
}

// historyWorker is the one that applies the audit and publication retention: the webhook
// worker when a control plane owns webhooks, which also delivers them, and otherwise
// retentionWorker.
func historyWorker(cfg config.Config) func(context.Context, config.Config, *slog.Logger) error {
	if cfg.Ownership()["webhook_subscription"] == "control_plane" {
		return managedWorker
	}
	return retentionWorker
}

func accessEmailWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	locales, err := i18n.Load()
	if err != nil {
		return err
	}
	locale, ok := locales.Lookup(cfg.DefaultLocale)
	if !ok {
		return fmt.Errorf("default locale %q is not supported", cfg.DefaultLocale)
	}
	sender := smtpadapter.New(smtpadapter.Config{Address: cfg.SMTPAddress, From: cfg.SMTPFrom, Username: cfg.SMTPUsername, Password: cfg.SMTPPassword, StartTLS: cfg.SMTPStartTLS, BaseURL: cfg.BaseURL, PrivacyNoticeURL: cfg.PrivacyNoticeURL, Timeout: 15 * time.Second, Printer: locales.Printer(locale)})
	worker, err := mailservice.New(persistence.NewAccessEmailStore(pool), sender, logger, cfg.WorkerPollInterval, cfg.WorkerLease, cfg.WorkerMaxAttempts, cfg.AccessEmailRetention, cfg.OrphanPrincipalRetention)
	if err != nil {
		return err
	}
	return worker.Run(ctx)
}

// appSyncWorker reconciles the console's tenants into every declared
// application with the provisioner role, one loop per application. The same
// role adopts the language a person chose in an application.
func appSyncWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.ProvisioningDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	client, err := appcovenant.New(cfg.AppSyncClientCertFile, cfg.AppSyncClientKeyFile, cfg.AppSyncCAFile, cfg.AppSyncTimeout)
	if err != nil {
		return err
	}
	defer client.Close()
	store := persistence.NewAppSyncStore(pool)
	locales := localeAdopter{tenancy: tenancyservice.New(persistence.NewTenancyStore(pool))}
	warnUndeclaredApps(ctx, store, cfg.Applications, logger)
	syncers := make([]*appsyncservice.Syncer, 0, len(cfg.Applications))
	for _, app := range declaredApps(cfg.Applications) {
		syncer, err := appsyncservice.NewSyncer(app, store, store, store, client, locales, logger, cfg.AppSyncPollInterval, cfg.AppSyncFullInterval, cfg.AppSyncTimeout)
		if err != nil {
			return err
		}
		syncers = append(syncers, syncer)
	}
	results := make(chan error, len(syncers))
	for _, syncer := range syncers {
		go func() { results <- syncer.Run(ctx) }()
	}
	var failure error
	for range syncers {
		if err := <-results; err != nil && failure == nil {
			failure = err
		}
	}
	return failure
}

// warnUndeclaredApps reports applications with sync records that are no
// longer declared: their records hold the purges of their tenants back until
// an operator deletes them.
func warnUndeclaredApps(ctx context.Context, store interface {
	RecordedAppIDs(context.Context) ([]string, error)
}, declared []config.Application, logger *slog.Logger) {
	recorded, err := store.RecordedAppIDs(ctx)
	if err != nil {
		logger.WarnContext(ctx, "list recorded applications failed", "error", err)
		return
	}
	var undeclared []string
	for _, id := range recorded {
		if !slices.ContainsFunc(declared, func(app config.Application) bool { return app.ID == id }) {
			undeclared = append(undeclared, id)
		}
	}
	if len(undeclared) > 0 {
		logger.WarnContext(ctx, "undeclared applications hold tenant purges back; delete their app_tenant_sync rows once they are retired", "applications", undeclared)
	}
}

func managedWorker(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
	pool, err := persistence.Open(ctx, cfg.WebhookDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	var roots *x509.CertPool
	if cfg.WebhookCAFile != "" {
		roots, err = x509.SystemCertPool()
		if err != nil {
			return errors.New("load webhook system trust roots")
		}
		certs, err := os.ReadFile(cfg.WebhookCAFile)
		if err != nil {
			return errors.New("read webhook CA file")
		}
		if !roots.AppendCertsFromPEM(certs) {
			return errors.New("invalid webhook CA file")
		}
	}
	sender := webhookadapter.New(cfg.WebhookTimeout, roots)
	defer sender.Close()
	worker := webhookcore.NewWorker(persistence.NewWebhookStore(pool), sender, logger, webhookcore.WorkerOptions{Poll: cfg.WebhookPollInterval, Lease: cfg.WebhookLease, MaxAttempts: cfg.WebhookMaxAttempts, DeliveryLifetime: cfg.WebhookDeliveryLifetime, DeliveryRetention: cfg.WebhookDeliveryRetention, AuditRetention: cfg.ChangeAuditRetention, PublicationRetention: cfg.ChangePublicationRetention, OrphanRetention: cfg.OrphanPrincipalRetention})
	return worker.Run(ctx)
}

package cli

import (
	"context"
	"io"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/config"
	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	tenantservice "github.com/beewii/console/internal/core/tenancy/service"
)

type BuildInfo struct {
	Version string
	Commit  string
	Date    string
}

type Options struct {
	Export func(context.Context, config.Config, string) error
	// ExportTenant writes one tenant's end-of-contract file: tenant ID, then path.
	ExportTenant func(context.Context, config.Config, string, string) (TenantExport, error)
	// ConfirmExport attests that file for the tenant's deletion: tenant ID, then path.
	ConfirmExport func(context.Context, config.Config, string, string) (tenantservice.Deletion, error)
	// PurgeReceipts writes the retained purge receipts.
	PurgeReceipts func(context.Context, config.Config, io.Writer) error
	Detach        func(context.Context, config.Config) error
	Build         BuildInfo
	Out           io.Writer
	Err           io.Writer
	LoadConfig    func() (config.Config, error)
	Serve         func(context.Context, config.Config, *slog.Logger) error
	Migrate       func(context.Context, string, persistence.MigrationAction) (string, error)
	Provision     func(context.Context, config.Config, ProvisionRequest) (ProvisionSummary, error)
	Worker        func(context.Context, config.Config, *slog.Logger) error
	// UninstallPlugin runs a plugin's OnUninstall and deletes its data: the
	// plugin name follows the logger.
	UninstallPlugin func(context.Context, config.Config, *slog.Logger, string) error
	// OfferPlugin replaces the offer of a tenant plugin, from its current
	// revision.
	OfferPlugin func(context.Context, config.Config, *slog.Logger, pluginsdomain.Offer) error
}

func New(options Options) *cobra.Command {
	if options.Out == nil {
		options.Out = os.Stdout
	}
	if options.Err == nil {
		options.Err = os.Stderr
	}
	if options.LoadConfig == nil {
		options.LoadConfig = config.Load
	}
	if options.Migrate == nil {
		options.Migrate = persistence.Migrate
	}
	if options.Serve == nil {
		options.Serve = func(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
			return serve(ctx, cfg, logger, options.Build)
		}
	}
	if options.Provision == nil {
		options.Provision = provision
	}
	if options.Export == nil {
		options.Export = exportProvisioning
	}
	if options.ExportTenant == nil {
		options.ExportTenant = exportTenant
	}
	if options.ConfirmExport == nil {
		options.ConfirmExport = confirmTenantExport
	}
	if options.PurgeReceipts == nil {
		options.PurgeReceipts = writePurgeReceipts
	}
	if options.Detach == nil {
		options.Detach = detachProvisioning
	}
	if options.Worker == nil {
		options.Worker = worker
	}
	if options.UninstallPlugin == nil {
		options.UninstallPlugin = uninstallPlugin
	}
	if options.OfferPlugin == nil {
		options.OfferPlugin = offerPlugin
	}
	options.Serve = wrapWithAutoMigrate(options.Migrate, options.Serve)
	options.Worker = wrapWithAutoMigrate(options.Migrate, options.Worker)

	root := &cobra.Command{
		Use:           "console",
		Short:         "Minimal server-first Console foundation",
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.SetOut(options.Out)
	root.SetErr(options.Err)
	root.AddCommand(newServeCommand(options))
	root.AddCommand(newMigrateCommand(options))
	root.AddCommand(newProvisionCommand(options))
	root.AddCommand(newWorkerCommand(options))
	root.AddCommand(newPluginsCommand(options))
	root.AddCommand(newVersionCommand(options))
	return root
}

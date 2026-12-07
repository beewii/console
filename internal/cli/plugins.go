package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/console/internal/adapter/driving/http"
	"github.com/beewii/console/internal/config"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	platformservice "github.com/beewii/console/internal/core/platform/service"
	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	pluginsservice "github.com/beewii/console/internal/core/plugins/service"
	"github.com/beewii/console/pkg/pluginsdk"
)

// pluginUI hands the plugin manager to the HTTP adapter, which knows only its
// own target and errors.
type pluginUI struct {
	manager *pluginhost.Manager
}

// host returns nil without a manager, so the HTTP adapter registers no plugin
// route.
func (p pluginUI) host() httpadapter.PluginHost {
	if p.manager == nil {
		return nil
	}
	return p
}

func (p pluginUI) List() []httpadapter.PluginInfo {
	plugins := p.manager.Plugins()
	infos := make([]httpadapter.PluginInfo, len(plugins))
	for index, plugin := range plugins {
		infos[index] = httpadapter.PluginInfo{Name: plugin.Name, Version: plugin.Version, DisplayName: plugin.DisplayName, Description: plugin.Description, HasUI: plugin.HasUI, Manifest: plugin.Manifest}
	}
	return infos
}

func (p pluginUI) UITarget(ctx context.Context, name string, scope pluginsdk.Scope) (httpadapter.PluginTarget, error) {
	target, err := p.manager.UITarget(ctx, name, scope)
	switch {
	case errors.Is(err, pluginhost.ErrNotFound):
		return httpadapter.PluginTarget{}, fmt.Errorf("%w: %w", httpadapter.ErrPluginNotFound, err)
	case errors.Is(err, pluginhost.ErrUnavailable):
		return httpadapter.PluginTarget{}, fmt.Errorf("%w: %w", httpadapter.ErrPluginUnavailable, err)
	case err != nil:
		return httpadapter.PluginTarget{}, err
	}
	return httpadapter.PluginTarget{Port: target.Port, Token: target.Token, DisplayName: target.DisplayName, Routes: target.Routes, Permissions: target.Permissions, RedirectOrigins: target.RedirectOrigins}, nil
}

// pluginRuntime runs the lifecycle hooks of the plugins its manager loaded,
// and OnUninstall in a process of its own started with uninstall. The manager
// is set once built: it needs the activations of the service this runtime
// serves.
type pluginRuntime struct {
	*pluginhost.Manager
	uninstall pluginhost.Options
}

func (r *pluginRuntime) OnUninstall(ctx context.Context, plugin string) error {
	return pluginhost.Uninstall(ctx, r.uninstall, plugin)
}

// pluginOptions are the options every plugin manager of this process starts
// with, its settings and activations aside.
func pluginOptions(cfg config.Config, logger *slog.Logger) pluginhost.Options {
	return pluginhost.Options{Dir: cfg.PluginsDir, Env: cfg.PluginEnv, StartTimeout: cfg.PluginsStartTimeout, RestartCooldown: cfg.PluginsRestartCooldown, MemLimit: cfg.PluginsMemLimit, LogLevel: cfg.LogLevel, Logger: logger, SecretsEnabled: len(cfg.PluginsSecretKeyBytes()) > 0}
}

// pluginTenancy runs the tenancy commands of platform plugins through the
// platform service, under the actor of the calling plugin. A deletion keeps
// the retention the deployment configures.
type pluginTenancy struct {
	platform  *platformservice.Service
	retention time.Duration
}

func (p pluginTenancy) CreateTenant(ctx context.Context, plugin, requestID string, tenant pluginsdk.NewTenant) (string, error) {
	created, err := p.platform.PluginCreateTenant(ctx, platformdomain.PluginActor(plugin, requestID), tenant.Slug, tenant.Name, tenant.Domain, tenant.OwnerEmail)
	return created.ID, err
}

func (p pluginTenancy) SetTenantStatus(ctx context.Context, plugin, requestID, tenantID, status string) error {
	return p.platform.PluginSetTenantStatus(ctx, platformdomain.PluginActor(plugin, requestID), tenantID, platformdomain.Status(status))
}

func (p pluginTenancy) ScheduleTenantDeletion(ctx context.Context, plugin, requestID, tenantID string) error {
	return p.platform.PluginScheduleTenantDeletion(ctx, platformdomain.PluginActor(plugin, requestID), tenantID, p.retention)
}

func (p pluginTenancy) CancelTenantDeletion(ctx context.Context, plugin, requestID, tenantID string) error {
	return p.platform.PluginCancelTenantDeletion(ctx, platformdomain.PluginActor(plugin, requestID), tenantID)
}

func (p pluginTenancy) SetTenantLimits(ctx context.Context, plugin, requestID, tenantID string, maxActiveMembers uint32) error {
	return p.platform.PluginSetTenantLimits(ctx, platformdomain.PluginActor(plugin, requestID), tenantID, maxActiveMembers)
}

// startPlugins starts the plugins of cfg.PluginsDir with their settings and
// activations on pool, and returns them with the service that offers and
// activates them. platform, when set, runs the tenancy commands platform
// plugins declare: only the server passes it. The caller shuts the manager
// down.
func startPlugins(ctx context.Context, cfg config.Config, logger *slog.Logger, pool *pgxpool.Pool, grants pluginhost.Grants, platform *platformservice.Service) (manager *pluginhost.Manager, activation *pluginsservice.Service, err error) {
	settings, err := persistence.NewPluginSettingsStore(pool, cfg.PluginsSecretKeyBytes())
	if err != nil {
		return nil, nil, err
	}
	runtime := &pluginRuntime{}
	activation = pluginsservice.New(persistence.NewPluginActivationStore(pool), runtime, logger)
	options := pluginOptions(cfg, logger)
	options.Settings, options.Grants, options.Activations = settings, grants, activation
	if platform != nil {
		options.Tenancy, options.Ownership = pluginTenancy{platform: platform, retention: cfg.DeletionRetention}, cfg.Ownership()
	}
	manager = pluginhost.New(options)
	runtime.Manager = manager
	if err := manager.Start(ctx); err != nil {
		return nil, nil, err
	}
	return manager, activation, nil
}

func newPluginsCommand(options Options) *cobra.Command {
	command := &cobra.Command{Use: "plugins", Short: "Manage installed plugins"}
	command.AddCommand(&cobra.Command{Use: "uninstall <name>", Short: "Call a plugin's OnUninstall, then delete its offer, activations, audit, grants and settings", Long: "Call a plugin's OnUninstall, then delete its offer, activations, audit, grants and settings.\nStop every server and worker first, keep the binary for OnUninstall, then remove it before restarting them.\nThe plugin's schema and role stay.", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		if err := options.UninstallPlugin(cmd.Context(), cfg, newLogger(cfg, options.Err), args[0]); err != nil {
			return err
		}
		_, err = fmt.Fprintf(options.Out, "Plugin %s uninstalled; remove its binary from CONSOLE_PLUGINS_DIR before restarting the servers and workers.\n", args[0])
		return err
	}})
	command.AddCommand(newPluginsOfferCommand(options))
	return command
}

func newPluginsOfferCommand(options Options) *cobra.Command {
	var none, all bool
	var tenants []string
	command := &cobra.Command{Use: "offer <name> (--none | --all | --tenant <id>...)", Short: "Set which tenants may enable a tenant plugin", Long: "Set which tenants may enable a tenant plugin, replacing its offer.\nTenants it no longer covers lose the plugin, which is told with OnDisable.", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		offer := pluginsdomain.Offer{Plugin: args[0], Audience: pluginsdomain.AudienceListed, Tenants: tenants}
		switch {
		case none:
			offer.Audience = pluginsdomain.AudienceNone
		case all:
			offer.Audience = pluginsdomain.AudienceAll
		}
		if err := options.OfferPlugin(cmd.Context(), cfg, newLogger(cfg, options.Err), offer); err != nil {
			return err
		}
		_, err = fmt.Fprintf(options.Out, "Offer of plugin %s saved.\n", args[0])
		return err
	}}
	command.Flags().BoolVar(&none, "none", false, "offer the plugin to no tenant")
	command.Flags().BoolVar(&all, "all", false, "offer the plugin to every tenant")
	command.Flags().StringSliceVar(&tenants, "tenant", nil, "offer the plugin to this tenant ID; repeat for several")
	command.MarkFlagsMutuallyExclusive("none", "all", "tenant")
	command.MarkFlagsOneRequired("none", "all", "tenant")
	return command
}

// offerPlugin replaces the offer of a tenant plugin from its current
// revision. It starts the plugin alone, to check it is a tenant plugin and to
// tell the tenants the offer withdraws with OnDisable, then stops it once
// they are told. An offered plugin that does not start can still be
// withdrawn from every tenant, without the notices.
func offerPlugin(ctx context.Context, cfg config.Config, logger *slog.Logger, offer pluginsdomain.Offer) error {
	if cfg.PluginsDir == "" {
		return errors.New("plugins offer requires CONSOLE_PLUGINS_DIR")
	}
	pool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	settings, err := persistence.NewPluginSettingsStore(pool, cfg.PluginsSecretKeyBytes())
	if err != nil {
		return err
	}
	runtime := &lonePluginRuntime{}
	service := pluginsservice.New(persistence.NewPluginActivationStore(pool), runtime, logger)
	options := pluginOptions(cfg, logger)
	options.Settings, options.Activations = settings, service
	offers, err := service.Offers(ctx)
	if err != nil {
		return err
	}
	offered := false
	for _, current := range offers {
		if current.Plugin == offer.Plugin {
			offer.Revision, offered = current.Revision, true
		}
	}
	lone, startErr := pluginhost.StartAlone(ctx, options, offer.Plugin, "")
	switch {
	// Only an existing offer is withdrawn without its plugin: a mistyped
	// name must fail, not store an offer of its own.
	case startErr != nil && (offer.Audience != pluginsdomain.AudienceNone || !offered):
		return startErr
	case startErr != nil:
		logger.WarnContext(ctx, "plugin not started; the tenants it is withdrawn from are not told", "plugin", offer.Plugin, "error", startErr)
	default:
		defer lone.Close()
		if lone.Plugin().Manifest.Scope != pluginsdk.ScopeTenant {
			return fmt.Errorf("plugin %s is not a tenant plugin", offer.Plugin)
		}
		runtime.lone = lone
	}
	err = service.Offer(ctx, offer)
	service.Wait()
	if errors.Is(err, pluginsdomain.ErrStale) {
		return fmt.Errorf("the offer of plugin %s changed meanwhile; run the command again: %w", offer.Plugin, err)
	}
	return err
}

// lonePluginRuntime tells the one plugin a command started alone that it is
// off for a tenant, when it started; the command calls no other hook.
type lonePluginRuntime struct {
	lone *pluginhost.Lone
}

func (r *lonePluginRuntime) PlatformPlugins() []string { return nil }

func (r *lonePluginRuntime) OnDisable(ctx context.Context, _, tenantID string) error {
	if r.lone == nil {
		return errors.New("the plugin did not start")
	}
	return r.lone.OnDisable(ctx, tenantID)
}

func (r *lonePluginRuntime) OnEnable(context.Context, string, string) error {
	return errors.New("OnEnable is not available to this command")
}

func (r *lonePluginRuntime) OnTenantPurge(context.Context, string, string) error {
	return errors.New("OnTenantPurge is not available to this command")
}

func (r *lonePluginRuntime) OnUninstall(context.Context, string) error {
	return errors.New("OnUninstall is not available to this command")
}

// uninstallPlugin starts the plugin alone for OnUninstall and, once it
// succeeds, deletes everything the console keeps for it, as the database
// owner. A failing OnUninstall deletes nothing.
func uninstallPlugin(ctx context.Context, cfg config.Config, logger *slog.Logger, name string) error {
	if cfg.PluginsDir == "" {
		return errors.New("plugins uninstall requires CONSOLE_PLUGINS_DIR")
	}
	pool, err := persistence.Open(ctx, cfg.DatabaseMigrationURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	settings, err := persistence.NewPluginSettingsStore(pool, cfg.PluginsSecretKeyBytes())
	if err != nil {
		return err
	}
	runtime := &pluginRuntime{uninstall: pluginOptions(cfg, logger)}
	service := pluginsservice.New(persistence.NewPluginActivationStore(pool), runtime, logger)
	runtime.uninstall.Settings, runtime.uninstall.Activations = settings, service
	return service.Uninstall(ctx, name)
}

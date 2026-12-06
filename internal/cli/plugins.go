package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/console/internal/adapter/driving/http"
	"github.com/beewii/console/internal/config"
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

// startPlugins starts the plugins of cfg.PluginsDir with their settings and
// activations on pool, and returns them with the service that offers and
// activates them. The caller shuts the manager down.
func startPlugins(ctx context.Context, cfg config.Config, logger *slog.Logger, pool *pgxpool.Pool, grants pluginhost.Grants) (manager *pluginhost.Manager, activation *pluginsservice.Service, err error) {
	settings, err := persistence.NewPluginSettingsStore(pool, cfg.PluginsSecretKeyBytes())
	if err != nil {
		return nil, nil, err
	}
	runtime := &pluginRuntime{}
	activation = pluginsservice.New(persistence.NewPluginActivationStore(pool), runtime, logger)
	options := pluginOptions(cfg, logger)
	options.Settings, options.Grants, options.Activations = settings, grants, activation
	manager = pluginhost.New(options)
	runtime.Manager = manager
	if err := manager.Start(ctx); err != nil {
		return nil, nil, err
	}
	return manager, activation, nil
}

func newPluginsCommand(options Options) *cobra.Command {
	command := &cobra.Command{Use: "plugins", Short: "Manage installed plugins"}
	command.AddCommand(&cobra.Command{Use: "uninstall <name>", Short: "Call a plugin's OnUninstall, then delete its offer, activations, audit, grants and settings", Long: "Call a plugin's OnUninstall, then delete its offer, activations, audit, grants and settings.\nIts schema and role stay; remove its binary from CONSOLE_PLUGINS_DIR afterwards.", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		if err := options.UninstallPlugin(cmd.Context(), cfg, newLogger(cfg, options.Err), args[0]); err != nil {
			return err
		}
		_, err = fmt.Fprintf(options.Out, "Plugin %s uninstalled; remove its binary from CONSOLE_PLUGINS_DIR.\n", args[0])
		return err
	}})
	return command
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

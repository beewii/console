package pluginhost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

// PlatformPlugins lists the loaded platform plugins by name.
func (m *Manager) PlatformPlugins() []string {
	var names []string
	for _, plugin := range m.Plugins() {
		if plugin.Manifest.Scope == pluginsdk.ScopePlatform {
			names = append(names, plugin.Name)
		}
	}
	return names
}

// OnEnable tells a loaded tenant plugin that tenantID enables it.
func (m *Manager) OnEnable(ctx context.Context, plugin, tenantID string) error {
	return m.hook(ctx, plugin, isTenantPlugin, func(ctx context.Context, client pluginv1.PluginClient) error {
		_, err := client.OnEnable(ctx, &pluginv1.OnEnableRequest{TenantId: tenantID})
		return err
	})
}

// OnDisable tells a loaded tenant plugin that it is off for tenantID.
func (m *Manager) OnDisable(ctx context.Context, plugin, tenantID string) error {
	return m.hook(ctx, plugin, isTenantPlugin, func(ctx context.Context, client pluginv1.PluginClient) error {
		_, err := client.OnDisable(ctx, &pluginv1.OnDisableRequest{TenantId: tenantID})
		return err
	})
}

// OnTenantPurge tells a loaded plugin of either scope that tenantID is about
// to be purged.
func (m *Manager) OnTenantPurge(ctx context.Context, plugin, tenantID string) error {
	return m.hook(ctx, plugin, func(Plugin) bool { return true }, func(ctx context.Context, client pluginv1.PluginClient) error {
		_, err := client.OnTenantPurge(ctx, &pluginv1.OnTenantPurgeRequest{TenantId: tenantID})
		return err
	})
}

func isTenantPlugin(plugin Plugin) bool { return plugin.Manifest.Scope == pluginsdk.ScopeTenant }

// hook calls a lifecycle hook of the live process of a plugin that accepts
// serves, restarting it first like a UI request. One start timeout covers the
// wait for the process and the call: a restart in progress when it expires
// completes for the next caller, under its own bound, and the hook fails.
// Unimplemented means a plugin without the hook, which succeeds.
func (m *Manager) hook(ctx context.Context, name string, accepts func(Plugin) bool, call func(context.Context, pluginv1.PluginClient) error) error {
	ctx, cancel := context.WithTimeout(ctx, m.options.StartTimeout)
	defer cancel()
	_, client, _, err := m.acquire(ctx, name, func(Plugin) bool { return true }, accepts)
	if err != nil {
		return fmt.Errorf("plugin %s: %w", name, err)
	}
	return callHook(ctx, client, call)
}

func callHook(ctx context.Context, client pluginv1.PluginClient, call func(context.Context, pluginv1.PluginClient) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("hook not called: %w", err)
	}
	err := call(ctx, client)
	switch status.Code(err) {
	case codes.OK, codes.Unimplemented:
		return nil
	}
	return hookFailure(err)
}

// hookFailure keeps the message of a plugin error, which a plugin writes for
// the operator, and drops the gRPC wrapping.
func hookFailure(err error) error {
	if converted, ok := status.FromError(err); ok {
		message := strings.TrimSpace(converted.Message())
		if converted.Code() == codes.DeadlineExceeded {
			return fmt.Errorf("hook timed out: %w", context.DeadlineExceeded)
		}
		return errors.New(cmp.Or(message, converted.Code().String()))
	}
	return err
}

// Uninstall starts the plugin name of options.Dir alone, with
// pluginsdk.LifecycleEnv set to pluginsdk.LifecycleUninstall and its own
// variables only, calls OnUninstall under the start timeout and stops it. It
// runs the checks of Start on the directory and the file, so a plugin Start
// would skip is not run either; an unknown plugin is ErrNotFound. Its Host
// service serves options.Settings, and options.Grants is not seeded.
func Uninstall(ctx context.Context, options Options, name string) error {
	options.Grants = nil
	m := New(options)
	m.lifecycle = pluginsdk.LifecycleUninstall
	root, err := resolveChecked(options.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("plugin %s: %w", name, ErrNotFound)
	}
	if err == nil {
		err = checkDirectory(root)
	}
	if err != nil {
		return fmt.Errorf("plugins directory: %w", err)
	}
	found, err := inspect(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("plugin %s: %w", name, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("plugin %s: %w", name, err)
	}
	loaded, err := m.launch(ctx, found)
	if err != nil {
		return fmt.Errorf("plugin %s: %w", name, err)
	}
	defer loaded.client.Kill()
	ctx, cancel := context.WithTimeout(ctx, options.StartTimeout)
	defer cancel()
	return callHook(ctx, loaded.rpc, func(ctx context.Context, client pluginv1.PluginClient) error {
		_, err := client.OnUninstall(ctx, &pluginv1.OnUninstallRequest{})
		return err
	})
}

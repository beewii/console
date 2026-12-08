package pluginhost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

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
// serves, restarting it first like a UI request. One start timeout bounds
// the whole call, the wait for a restart included: a restart outliving it
// goes on in the background for the next caller, and the hook fails, so a
// caller holding a lock, such as the purge, holds it no longer. Unimplemented
// means a plugin without the hook, which succeeds.
func (m *Manager) hook(ctx context.Context, name string, accepts func(Plugin) bool, call func(context.Context, pluginv1.PluginClient) error) error {
	ctx, cancel := context.WithTimeout(ctx, m.options.StartTimeout)
	defer cancel()
	live, err := m.live(ctx, name, accepts)
	if err != nil {
		return err
	}
	return callHook(ctx, live.rpc, call)
}

// live returns the live process of a plugin that accepts serves, restarting
// it first like a UI request, waiting no longer than ctx: a restart outliving
// ctx goes on in the background for the next caller, so a caller holding a
// lock holds it no longer.
func (m *Manager) live(ctx context.Context, name string, accepts func(Plugin) bool) (process, error) {
	type acquired struct {
		live process
		err  error
	}
	ready := make(chan acquired, 1)
	go func() {
		live, err := m.acquire(ctx, name, func(Plugin) bool { return true }, accepts)
		ready <- acquired{live, err}
	}()
	select {
	case got := <-ready:
		if got.err != nil {
			return process{}, fmt.Errorf("plugin %s: %w", name, got.err)
		}
		return got.live, nil
	case <-ctx.Done():
		return process{}, fmt.Errorf("plugin %s: not reached: %w", name, ctx.Err())
	}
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

// Lone is one plugin started alone, outside the set of a Manager, for the
// commands that run a single hook of a single plugin. Close kills it.
type Lone struct {
	plugin  Plugin
	entry   *entry
	timeout time.Duration
}

// StartAlone starts the plugin name of options.Dir alone, with
// pluginsdk.LifecycleEnv set to lifecycle and its own variables only. It runs
// the checks of Start on the directory and the file, so a plugin Start would
// skip is not run either; an unknown plugin is ErrNotFound. Its Host service
// serves options.Settings and options.Activations, and options.Grants is not
// seeded.
func StartAlone(ctx context.Context, options Options, name, lifecycle string) (*Lone, error) {
	options.Grants = nil
	m := New(options)
	m.lifecycle = lifecycle
	root, err := resolveChecked(options.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("plugin %s: %w", name, ErrNotFound)
	}
	if err == nil {
		err = checkDirectory(root)
	}
	if err != nil {
		return nil, fmt.Errorf("plugins directory: %w", err)
	}
	found, err := inspect(root, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("plugin %s: %w", name, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", name, err)
	}
	loaded, err := m.launch(ctx, found)
	if err != nil {
		return nil, fmt.Errorf("plugin %s: %w", name, err)
	}
	plugin, _, _ := loaded.state()
	return &Lone{plugin: plugin, entry: loaded, timeout: options.StartTimeout}, nil
}

// Plugin describes the plugin as it started.
func (l *Lone) Plugin() Plugin { return l.plugin }

// OnDisable tells a tenant plugin that it is off for tenantID.
func (l *Lone) OnDisable(ctx context.Context, tenantID string) error {
	if !isTenantPlugin(l.plugin) {
		return fmt.Errorf("plugin %s: %w", l.plugin.Name, ErrNotFound)
	}
	return l.call(ctx, func(ctx context.Context, client pluginv1.PluginClient) error {
		_, err := client.OnDisable(ctx, &pluginv1.OnDisableRequest{TenantId: tenantID})
		return err
	})
}

// OnUninstall tells the plugin that the operator uninstalls it.
func (l *Lone) OnUninstall(ctx context.Context) error {
	return l.call(ctx, func(ctx context.Context, client pluginv1.PluginClient) error {
		_, err := client.OnUninstall(ctx, &pluginv1.OnUninstallRequest{})
		return err
	})
}

func (l *Lone) call(ctx context.Context, call func(context.Context, pluginv1.PluginClient) error) error {
	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()
	return callHook(ctx, l.entry.rpcClient(), call)
}

// Close stops the plugin.
func (l *Lone) Close() { l.entry.client.Kill() }

// Uninstall starts the plugin name alone with pluginsdk.LifecycleUninstall,
// calls OnUninstall under the start timeout and stops it.
func Uninstall(ctx context.Context, options Options, name string) error {
	lone, err := StartAlone(ctx, options, name, pluginsdk.LifecycleUninstall)
	if err != nil {
		return err
	}
	defer lone.Close()
	return lone.OnUninstall(ctx)
}

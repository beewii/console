package pluginhost

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

var (
	// ErrNotFound reports an unknown plugin or one that serves no UI.
	ErrNotFound = errors.New("plugin not found")
	// ErrUnavailable reports a plugin that is not running and cannot be
	// restarted now.
	ErrUnavailable = errors.New("plugin unavailable")
)

// Grants stores the roles each plugin permission is granted to.
type Grants interface {
	// Seed grants each declared permission key of plugin to its roles in
	// defaults, keeping the grants already stored.
	Seed(ctx context.Context, plugin string, defaults map[string][]string) error
}

// Options configure a Manager. Logger is required. Settings backs the Host
// service; SecretsEnabled reports that its secret methods have a key. Grants,
// when set, receives the default roles of each plugin before the plugin is
// served. Env holds the own variables of each plugin by plugin name, then by
// variable name.
type Options struct {
	Dir             string
	Env             map[string]map[string]string
	StartTimeout    time.Duration
	RestartCooldown time.Duration
	MemLimit        string
	LogLevel        slog.Level
	Logger          *slog.Logger
	Settings        Settings
	SecretsEnabled  bool
	Grants          Grants
	// Activations, when set, tells which tenants enabled a tenant plugin; a
	// tenant plugin reaches the tenant settings of those only, none without
	// it.
	Activations Activations
	// Tenancy, when set, runs the tenancy commands a platform plugin
	// declares, for the resource families Ownership says the console owns
	// ("local"). Without it every command is FailedPrecondition.
	Tenancy   Tenancy
	Ownership map[string]string
	// EventTimeout bounds DeliverEvent, the wait for a restart included.
	EventTimeout time.Duration
}

// Plugin describes a loaded plugin.
type Plugin struct {
	Name        string
	Version     string
	DisplayName string
	Description string
	HasUI       bool
	// Manifest is what the plugin declares, validated on load; the HTTP
	// adapter mounts its consoles and anonymous routes from it.
	Manifest pluginsdk.Manifest
}

// Target is where the UI of a running plugin listens, on 127.0.0.1, and the
// token each request to it must carry.
type Target struct {
	Port  uint32
	Token string
	// DisplayName is the one the process serving the target describes itself
	// with, or its name.
	DisplayName string
	// Routes and Permissions, with their default roles, are those of the
	// process serving the target.
	Routes      []pluginsdk.Route
	Permissions []pluginsdk.Permission
	// RedirectOrigins are the external origins the process serving the
	// target may redirect to.
	RedirectOrigins []string
}

// Manager runs the plugins of one directory.
type Manager struct {
	options Options
	// lifecycle is the operation every child starts for, empty to serve.
	lifecycle string

	mu      sync.Mutex
	root    string
	entries map[string]*entry
	started bool
	closed  bool
}

// entry is one plugin. restart serializes restarts, which can last a whole
// start timeout; mu guards the fields only briefly, so Plugins and Shutdown
// never wait for a restart.
type entry struct {
	restart sync.Mutex
	mu      sync.Mutex
	plugin  Plugin
	client  *goplugin.Client
	rpc     pluginv1.PluginClient
	// conn is the plugin connection, which also carries the extension
	// services the process declares.
	conn     grpc.ClientConnInterface
	target   Target
	launched time.Time
}

// process is a live plugin process: what it declares, its Plugin client,
// its connection and its UI target.
type process struct {
	plugin Plugin
	rpc    pluginv1.PluginClient
	conn   grpc.ClientConnInterface
	target Target
}

func (e *entry) rpcClient() pluginv1.PluginClient {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.rpc
}

func (e *entry) state() (Plugin, *goplugin.Client, Target) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.plugin, e.client, e.target
}

func New(options Options) *Manager {
	return &Manager{options: options, entries: map[string]*entry{}}
}

// Start launches every plugin found in the directory, once. An unreadable
// directory, or one writable by group or others, is an error. Start stops
// launching when ctx is done.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started || m.closed {
		m.mu.Unlock()
		return errors.New("plugin manager already started or shut down")
	}
	m.started = true
	m.mu.Unlock()
	logger := m.options.Logger
	root, candidates, err := scan(m.options.Dir, logger)
	if errors.Is(err, fs.ErrNotExist) {
		logger.WarnContext(ctx, "plugins directory not found, no plugin loaded", "dir", m.options.Dir)
		m.warnUnusedEnv(ctx, nil)
		return nil
	}
	if err != nil {
		return fmt.Errorf("scan plugins directory: %w", err)
	}
	if len(candidates) == 0 {
		logger.WarnContext(ctx, "no plugin found", "dir", m.options.Dir)
	}
	m.warnUnusedEnv(ctx, candidates)
	m.mu.Lock()
	m.root = root
	m.mu.Unlock()
	for _, found := range candidates {
		if ctx.Err() != nil || m.isClosed() {
			return nil
		}
		// The checks of the scan are repeated just before the launch: an
		// earlier plugin's handshake can take a whole start timeout.
		if err := checkDirectory(root); err != nil {
			// The plugins already launched would outlive a failed Start.
			m.Shutdown()
			return err
		}
		name := found.name
		found, err := inspect(root, name)
		if err != nil {
			logger.WarnContext(ctx, "plugin skipped", "plugin", name, "reason", err.Error())
			continue
		}
		started := time.Now()
		loaded, err := m.launch(ctx, found)
		if err != nil {
			logger.WarnContext(ctx, "plugin not loaded", "plugin", found.name, "error", err)
			continue
		}
		loaded.launched = started
		plugin := loaded.plugin
		m.mu.Lock()
		closed := m.closed
		if !closed {
			m.entries[found.name] = loaded
		}
		m.mu.Unlock()
		if closed {
			loaded.client.Kill()
			return nil
		}
		logger.InfoContext(ctx, "plugin loaded", "plugin", found.name, "version", plugin.Version, "ui", plugin.HasUI)
	}
	return nil
}

// Plugins lists the loaded plugins by name.
func (m *Manager) Plugins() []Plugin {
	m.mu.Lock()
	entries := make([]*entry, 0, len(m.entries))
	for _, loaded := range m.entries {
		entries = append(entries, loaded)
	}
	m.mu.Unlock()
	plugins := make([]Plugin, 0, len(entries))
	for _, loaded := range entries {
		plugin, _, _ := loaded.state()
		plugin.Manifest = plugin.Manifest.Clone()
		plugins = append(plugins, plugin)
	}
	slices.SortFunc(plugins, func(a, b Plugin) int { return strings.Compare(a.Name, b.Name) })
	return plugins
}

// UITarget returns the UI of a plugin, restarting the plugin first when its
// process has exited and the restart cooldown, counted from its previous
// start attempt, has elapsed. A plugin of another scope than scope is
// ErrNotFound, like an unknown one; the scope is checked on the process that
// owns the target, before and after a restart.
func (m *Manager) UITarget(ctx context.Context, name string, scope pluginsdk.Scope) (Target, error) {
	live, err := m.acquire(ctx, name, func(plugin Plugin) bool { return plugin.HasUI }, func(plugin Plugin) bool {
		return plugin.HasUI && plugin.Manifest.Scope == scope
	})
	if err != nil {
		return Target{}, err
	}
	return liveTarget(live.plugin, live.target), nil
}

// acquire returns the live process of a plugin that eligible accepts, on the
// description last accepted, and serves accepts, on the live one. A plugin
// whose process has exited is restarted first when the restart cooldown,
// counted from its previous start attempt, has elapsed. A plugin accepts
// refuses is ErrNotFound, like an unknown one, checked on the process that
// answers, before and after a restart; without a live process of its own, a
// request accepts would refuse learns nothing, never ErrUnavailable.
func (m *Manager) acquire(ctx context.Context, name string, eligible, accepts func(Plugin) bool) (process, error) {
	m.mu.Lock()
	loaded, root := m.entries[name], m.root
	m.mu.Unlock()
	if loaded == nil {
		return process{}, ErrNotFound
	}
	loaded.restart.Lock()
	defer loaded.restart.Unlock()
	loaded.mu.Lock()
	plugin, client, current := loaded.plugin, loaded.client, process{plugin: loaded.plugin, rpc: loaded.rpc, conn: loaded.conn, target: loaded.target}
	loaded.mu.Unlock()
	if !eligible(plugin) {
		return process{}, ErrNotFound
	}
	unavailable := func() error {
		if !accepts(plugin) {
			return ErrNotFound
		}
		return ErrUnavailable
	}
	// A request cancelled while it waited gets no process and must not use
	// up the cooldown.
	if ctx.Err() != nil {
		return process{}, unavailable()
	}
	// The scope of an exited process says nothing of its replacement, which
	// a request from either mount may start: a live process, or the
	// restarted one, decides.
	if !client.Exited() {
		if !accepts(plugin) {
			return process{}, ErrNotFound
		}
		return current, nil
	}
	if m.isClosed() || time.Since(loaded.launched) < m.options.RestartCooldown {
		return process{}, unavailable()
	}
	loaded.launched = time.Now()
	logger := m.options.Logger
	logger.WarnContext(ctx, "plugin exited, restarting", "plugin", name)
	err := checkDirectory(root)
	var found candidate
	if err == nil {
		found, err = inspect(root, name)
	}
	if err != nil {
		logger.WarnContext(ctx, "plugin not restarted", "plugin", name, "error", err)
		return process{}, unavailable()
	}
	// The restart serves every request waiting on loaded.restart and has used
	// up the cooldown, so the request that started it must not cancel it; the
	// start timeout still bounds it.
	restarted, err := m.launch(context.WithoutCancel(ctx), found)
	if err != nil {
		logger.WarnContext(ctx, "plugin not restarted", "plugin", name, "error", err)
		return process{}, unavailable()
	}
	client.Kill()
	// Shutdown sets closed before it takes mu, so a client published here
	// after the check is killed by Shutdown.
	loaded.mu.Lock()
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if !closed {
		loaded.plugin, loaded.client, loaded.target, loaded.rpc, loaded.conn = restarted.plugin, restarted.client, restarted.target, restarted.rpc, restarted.conn
	}
	loaded.mu.Unlock()
	if closed {
		restarted.client.Kill()
		return process{}, unavailable()
	}
	logger.InfoContext(ctx, "plugin restarted", "plugin", name)
	if !accepts(restarted.plugin) {
		return process{}, ErrNotFound
	}
	return process{plugin: restarted.plugin, rpc: restarted.rpc, conn: restarted.conn, target: restarted.target}, nil
}

// liveTarget completes target with what plugin, the process serving it,
// declares.
func liveTarget(plugin Plugin, target Target) Target {
	target.DisplayName = cmp.Or(plugin.DisplayName, plugin.Name)
	target.Routes = slices.Clone(plugin.Manifest.Routes)
	target.Permissions = slices.Clone(plugin.Manifest.Permissions)
	target.RedirectOrigins = slices.Clone(plugin.Manifest.RedirectOrigins)
	for index := range target.Permissions {
		target.Permissions[index].DefaultRoles = slices.Clone(target.Permissions[index].DefaultRoles)
	}
	return target
}

func (m *Manager) isClosed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.closed
}

// Shutdown stops every plugin concurrently, without waiting for a restart in
// progress, which kills its own child. Later starts and restarts are refused.
func (m *Manager) Shutdown() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	entries := make([]*entry, 0, len(m.entries))
	for _, loaded := range m.entries {
		entries = append(entries, loaded)
	}
	m.mu.Unlock()
	var stopping sync.WaitGroup
	for _, loaded := range entries {
		stopping.Go(func() {
			loaded.mu.Lock()
			defer loaded.mu.Unlock()
			loaded.client.Kill()
		})
	}
	stopping.Wait()
	m.options.Logger.Info("plugins stopped", "count", len(entries))
}

// warnUnusedEnv logs, by plugin name only, the variables of a plugin that is
// not among candidates.
func (m *Manager) warnUnusedEnv(ctx context.Context, candidates []candidate) {
	for _, name := range slices.Sorted(maps.Keys(m.options.Env)) {
		if !slices.ContainsFunc(candidates, func(found candidate) bool { return found.name == name }) {
			m.options.Logger.WarnContext(ctx, "plugin variables ignored, no plugin has their name", "plugin", name)
		}
	}
}

// launch starts one plugin and runs Describe and Initialize under the start
// timeout, then seeds its grants under that timeout too. ctx bounds only
// these calls: the child outlives it.
func (m *Manager) launch(ctx context.Context, found candidate) (*entry, error) {
	cmd := exec.Command(found.path)
	cmd.Env = pluginEnv(m.options.LogLevel, m.options.MemLimit, m.lifecycle, m.options.Env[found.name])
	bindToHost(cmd)
	client := goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig: pluginsdk.Handshake(),
		// The protocol versions the host accepts. go-plugin refuses a plugin
		// built for any other version before the host dispenses it.
		VersionedPlugins: map[int]goplugin.PluginSet{pluginsdk.ProtocolVersion: pluginsdk.Plugins()},
		Cmd:              cmd,
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		AutoMTLS:         true,
		SkipHostEnv:      true,
		StartTimeout:     m.options.StartTimeout,
		Logger:           pluginLogger(m.options.Logger, found.name, m.options.LogLevel),
	})
	host := &hostServer{plugin: found.name, settings: m.options.Settings, secrets: m.options.SecretsEnabled, activations: m.options.Activations, tenancy: m.options.Tenancy, ownership: m.options.Ownership, logger: m.options.Logger}
	loaded, err := handshake(ctx, client, host, m.options.StartTimeout)
	if err != nil {
		client.Kill()
		return nil, err
	}
	// The grants hold the declaration before any request reaches it.
	if m.options.Grants != nil {
		defaults := map[string][]string{}
		for _, permission := range loaded.plugin.Manifest.Permissions {
			defaults[permission.Key] = permission.DefaultRoles
		}
		seedCtx, cancel := context.WithTimeout(ctx, m.options.StartTimeout)
		err := m.options.Grants.Seed(seedCtx, found.name, defaults)
		cancel()
		if err != nil {
			client.Kill()
			return nil, fmt.Errorf("grants: %w", err)
		}
	}
	return loaded, nil
}

// handshake serves host only once the plugin has described itself under the
// name host is bound to.
func handshake(ctx context.Context, client *goplugin.Client, host *hostServer, timeout time.Duration) (*entry, error) {
	name := host.plugin
	protocol, err := client.Client()
	if err != nil {
		return nil, fmt.Errorf("start: %w", err)
	}
	raw, err := protocol.Dispense(pluginsdk.PluginKey)
	if err != nil {
		return nil, fmt.Errorf("dispense: %w", err)
	}
	plugin, ok := raw.(*pluginsdk.Client)
	if !ok {
		return nil, fmt.Errorf("unexpected plugin client %T", raw)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	descriptor, err := plugin.Plugin.Describe(ctx, &pluginv1.DescribeRequest{})
	if err != nil {
		return nil, fmt.Errorf("describe: %w", err)
	}
	if descriptor.GetName() != name {
		return nil, fmt.Errorf("the plugin describes itself as %q, not as its file name", descriptor.GetName())
	}
	// The declaration is checked before the Host service starts for it.
	if err := validateManifest(descriptor); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	if err := refuseUnserved(descriptor); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	host.tenantScope = descriptor.GetScope() != pluginv1.Scope_SCOPE_PLATFORM
	host.commands = map[string]bool{}
	for _, command := range descriptor.GetCommands() {
		host.commands[command] = true
	}
	brokerID := plugin.Broker.NextId()
	go plugin.Broker.AcceptAndServe(brokerID, func(options []grpc.ServerOption) *grpc.Server {
		server := grpc.NewServer(options...)
		pluginv1.RegisterHostServer(server, host)
		return server
	})
	token := rand.Text()
	response, err := plugin.Plugin.Initialize(ctx, &pluginv1.InitializeRequest{HostBrokerId: brokerID, UiToken: token})
	if err != nil {
		return nil, fmt.Errorf("initialize: %w", err)
	}
	if response.GetUiPort() > 65535 {
		return nil, fmt.Errorf("initialize: UI port %d is not a TCP port", response.GetUiPort())
	}
	if err := validateRoutesPort(descriptor, response.GetUiPort()); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	return &entry{
		plugin: Plugin{
			Name:        descriptor.GetName(),
			Version:     descriptor.GetVersion(),
			DisplayName: descriptor.GetDisplayName(),
			Description: descriptor.GetDescription(),
			HasUI:       response.GetUiPort() != 0,
			Manifest:    pluginsdk.ManifestFromProto(descriptor),
		},
		client: client,
		rpc:    plugin.Plugin,
		conn:   plugin.Conn,
		target: Target{Port: response.GetUiPort(), Token: token},
	}, nil
}

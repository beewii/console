// Package pluginhost is the driven adapter that runs plugins: executables
// found in one directory, each started as a child process that talks gRPC
// through hashicorp/go-plugin and the plugin SDK.
//
// The package targets Unix-like systems: the checks below follow POSIX paths
// and modes.
//
// Start scans the directory once, without recursion. The configured path is
// resolved one component at a time, following each link and applying ".."
// to the directory reached, as the kernel does, and that directory is the
// one scanned. A candidate is a regular
// executable file, not writable by group or others, whose name has at most 63
// bytes and matches ^[a-z](-?[a-z0-9])*$; a symbolic link must point straight at a regular
// file directly in the directory, with no other link on the way. A missing or empty directory is only a warning, and a candidate that fails
// any check or the handshake is skipped with a warning. The plugin name in
// Describe must equal the file name, so names are unique.
//
// The manifest of the descriptor is validated before the Host service starts
// for the plugin: an unspecified scope is TENANT, every enum must hold a
// defined value, a TENANT plugin declares no base-host route and no command,
// a PLATFORM plugin no tenant-host route, and prefixes, permissions, navigation, slots, event types and origins
// follow their grammar, and commands are among the pluginsdk.Command* names, each once. A permission key starts with the plugin
// name and a dot, a default role is one of the pluginsdk.Role* names, the
// base host serves anonymous, principal and admin routes and a tenant host
// anonymous, member and admin routes, and a member or admin route names a
// declared permission while an anonymous one names none. A slot is a host
// slot declared once with an empty or declared permission, by a TENANT plugin
// only; an event type is declared once; an extension service is a full gRPC
// service name, declared once and never one of the shared protocol. A data
// schema version, which this host does not serve yet, is refused, so no
// plugin runs with part of its manifest ignored. After Initialize, a plugin that declares routes must
// report a UI port, and Options.Grants, when set, is seeded with the default
// roles of each permission under the start timeout before the plugin is
// published, at start and on every restart; a failure skips the plugin.
// Plugins returns a copy of each manifest, so a caller never changes the
// accepted one; a refused restart keeps it. A target carries the display name, the
// routes and the permissions, with their default roles, of the process that
// serves it.
//
// Each child runs with go-plugin's own variables, LogLevelEnv, GOMEMLIMIT when
// configured, and its own variables only: SkipHostEnv keeps the database URLs
// and keys of the host out of it. Options.Env holds the variables of each
// plugin by plugin name; Start logs, by plugin name only, those of a plugin
// it did not find. The handshake allows gRPC only, with AutoMTLS, and
// accepts pluginsdk.ProtocolVersion alone (VersionedPlugins): go-plugin
// refuses a plugin built for another version before Describe. On Linux
// the kernel kills the child when the host dies. Plugin log lines reach the
// injected logger at their level; the package never uses slog.Default.
//
// After Describe, the host serves the Host service on the broker connection
// of that plugin, so a call is bound to the plugin that makes it, and passes
// its broker ID with a random UI token, regenerated on every start, to
// Initialize. The Host service validates each request (canonical tenant UUID,
// secret key format, 64 KiB payloads) before Settings sees it, and refuses
// secret calls with FailedPrecondition when no key is configured. A tenant
// plugin reaches only the tenants that enabled it, as Options.Activations
// reports from committed state: any other tenant, an unknown one included, is
// FailedPrecondition, and so is every tenant call without Activations. Store errors
// map to NotFound for an unknown tenant, FailedPrecondition for a tenant
// pending deletion and Internal, logged without values, otherwise. Every
// plugin is trusted with the data of every tenant; the operator controls the
// directory.
//
// The tenancy commands reach Options.Tenancy with the verified plugin name and
// a fresh request ID, only for a platform plugin whose serving process
// declares the command, while Options.Ownership has every resource family the
// command writes local: CreateTenant writes tenant, tenant_domain,
// organization, member and organization_membership, the others tenant. An
// undeclared command or a tenant plugin is PermissionDenied, a process without
// Tenancy (only the server sets it) or a family not owned locally
// FailedPrecondition, all before Tenancy is called. Failures map to
// InvalidArgument, NotFound, AlreadyExists for a taken slug or domain,
// FailedPrecondition for a state that refuses the act, and Internal.
//
// Every directory relied on and every plugin must be owned by root or by the
// account running the host. The plugins directory itself must not be
// writable by group or others,
// since replacing a file needs write access to the directory only, nor any
// parent without the sticky bit, which could swap the whole directory.
//
// UITarget returns the UI of a plugin of the scope the caller mounts it for,
// with the routes, permissions and redirect origins the serving process
// declares;
// another scope is ErrNotFound, checked on the live process and again on a
// restarted one, so a request never reaches a plugin of another scope. The
// Host service serves tenant and instance settings to a plugin of either
// scope, bound to its connection.
//
// UITarget restarts a dead plugin on demand, at most once per restart
// cooldown counted from its previous start attempt, under a per-plugin
// restart lock. The request that starts a restart cannot cancel it, since the
// others wait on it and the cooldown is spent. Start runs once and stops launching when its context is done;
// when it fails after launching plugins, it stops them first.
// Shutdown stops every plugin concurrently, without waiting for a restart in
// progress, and refuses later starts and restarts.
//
// OnEnable, OnDisable and OnTenantPurge call a lifecycle hook of the live
// process, restarted first like a UI request; one start timeout bounds the
// call and the wait for a restart, which goes on in the background past it.
// The first two reach tenant plugins only. Unimplemented is success, and a
// plugin's own error keeps its message. StartAlone starts one plugin alone,
// with the checks of Start, the given PLUGIN_LIFECYCLE and no grants, for a
// command that sends it OnDisable or OnUninstall; Uninstall starts it with
// PLUGIN_LIFECYCLE=uninstall, calls OnUninstall and kills it. A Manager sets
// PLUGIN_LIFECYCLE empty.
//
// RenderSlot asks a live TENANT process that declares the slot for its HTML,
// under the caller's context, once the caller's grant function, given the
// permissions that process declares, grants the slot's permission; anything
// else is ErrNotFound. Extension returns the connection of
// a live process that declares the service, confined to the methods of that
// service: any other method is PermissionDenied. DeliverEvent hands one event
// to a live process subscribed to its type, and of the scope the caller
// checked the event for, under Options.EventTimeout, and Unimplemented is
// success. Each waits for a restart under its own deadline.
//
// A Dispatcher, which only the server runs, follows the change feed for each
// plugin that subscribes to events, through an EventStore whose lease
// excludes other replicas and fences the cursor writes; no delivery follows a
// wait without a read under the lease, and a page read while the subscribed
// types changed is read again. Delivery is at least
// once and in order: an event is retried after a delay doubling from 5s to
// 15m until MaxAttempts, then recorded as a failure, and the next event
// waits meanwhile. The attempts belong to the event at the cursor's next
// sequence, so an event the plugin dropped passes them to no other. A TENANT
// plugin receives the events of the tenants that enable it, read again
// before each attempt; a process of another scope than the one checked gets
// nothing, and the subscription is read again. A cancelled context records
// nothing, so the event is delivered again on the next run.
package pluginhost

# Plugins

A plugin extends the console without changing its core. It is a separate
executable that `serve` starts as a child process and talks to over gRPC
through [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin). Plugins
build against the plugin SDK, `github.com/beewii/console/pkg/pluginsdk`, a
separate Apache-2.0 module described in
[its README](../../pkg/pluginsdk/README.md); the gRPC contract is
[`pluginv1/plugin.proto`](../../pkg/pluginsdk/pluginv1/plugin.proto).

## License

The core is AGPL-3.0-only. [LICENSE-EXCEPTION](../../LICENSE-EXCEPTION) lets a
plugin use any license when it:

1. runs in a process separate from the console;
2. communicates with it only through the SDK gRPC services and, for a plugin
   that serves a user interface, the HTTP requests the host forwards under the
   SDK contract;
3. incorporates no source code of the core other than the SDK.

Bundled plugins under `plugins/` are part of the core: they are AGPL
`package main` programs of the root module. Like a private plugin, they build
against the SDK only and import no other package of the root module, tests
included; third-party modules such as templ and shadcn-templ stay allowed.
`make architecture` enforces it with `scripts/check-pluginsdk.sh`, plugin by
plugin, so no plugin imports another, with `CGO_ENABLED=0` for Linux, the
system of the image, and for the system `make plugins` builds on.

## Lifecycle

Plugins run on Unix-like systems: the directory checks follow POSIX paths and
modes, and Linux alone kills a plugin when the host dies.

1. `serve` scans `CONSOLE_PLUGINS_DIR` once, without recursion. An empty value
   disables plugins; a missing or empty directory is only a warning.
2. Each candidate starts as a child process, one after another, before the
   HTTP servers accept requests. The handshake allows gRPC only, with mutual
   TLS negotiated by go-plugin. `CONSOLE_PLUGINS_START_TIMEOUT` bounds each
   plugin's start and, separately, its `Describe` and `Initialize` calls; a
   stop signal during a start waits for that bound.
3. The host calls `Describe`. The plugin name must equal the file name, so
   names are unique, and the [manifest](#manifest) must be consistent.
4. The host calls `Initialize` with the broker ID of the Host service and a
   random UI token, regenerated on every start. A plugin that declares routes
   must report a UI port.
5. A plugin that fails any step is skipped with a warning; the others start.
6. A dead plugin with a UI is restarted when its UI is next requested, at most
   once per `CONSOLE_PLUGINS_RESTART_COOLDOWN` counted from its previous start
   attempt, successful or not. Other requests for that plugin wait for the
   restart, up to three times the start timeout per attempt (the start, the
   handshake and the grants); when the cooldown is
   shorter than that, a failed attempt can be followed by another one they
   also wait for. A restart completes even when the request that started it
   goes away.
7. On shutdown the host stops every plugin after the HTTP servers have drained
   and before the database pools close. On Linux the kernel also kills a plugin
   when the host dies.

The handshake is `pluginsdk.Handshake()`. Its cookie only tells a binary that
a host started it; `ProtocolVersion` carries compatibility. A breaking change
to the contract increments it: the `pluginv1` services, the handshake, the UI
headers or the variables a plugin receives. The host declares the versions it
accepts (`VersionedPlugins`), and go-plugin refuses a plugin built for any
other one before it is described; the plugin is skipped with the usual
warning. The current version is 2, so a plugin built for version 1 must be
rebuilt against the SDK before the host is upgraded. `pluginv1` stays the name
of the protobuf package: it is not the negotiated version.

The contract is product-neutral: the cookie is `PLUGIN_HOST`, the UI headers
share the `X-Plugin-` prefix and the log level variable is `PLUGIN_LOG_LEVEL`.
Every product built from this template keeps the SDK as it is, under its
canonical module path `github.com/beewii/console/pkg/pluginsdk`: `make rename`
never rewrites `pkg/pluginsdk` nor that path, so one plugin binary runs in all
of them. The SDK is tagged `pkg/pluginsdk/vX.Y.Z`.

## Manifest

`Describe` returns the identity of the plugin and, in
`pluginsdk.Descriptor.Manifest`, everything it declares it does. The host
validates and records it (`Plugin.Manifest` of `pluginhost`) and serves the
signed-in routes on the [pages](#pages) of their access level, behind their
[permissions](#permissions), the [navigation](#navigation) entries in the
console shells, the [redirect origins](#redirects-to-a-provider), and the
anonymous routes as [public routes](#public-routes), runs the declared
[tenancy commands](#tenancy-commands), renders the [slots](#slots), delivers
the [events](#events) and hands the [extension services](#extension-services)
to the product's code. It refuses a data schema version until it serves it:
no plugin runs with part of its manifest ignored.

| Field | Meaning and rule |
| --- | --- |
| `Scope` | `ScopeTenant` (the zero value, and what a plugin that declares nothing gets) serves the tenants that enable it; `ScopePlatform` serves the platform only and stays invisible to tenants. Any other value is refused. |
| `Routes` | `Prefix`, `Host` (`RouteHostBase` or `RouteHostTenant`, required), `Access` (`RouteAccessAnonymous`, `RouteAccessPrincipal`, `RouteAccessMember` or `RouteAccessAdmin`, required) and `Permission`. A prefix is `/` or an absolute path of lower-case letters, digits and hyphens with no empty segment and no trailing slash, such as `/privacy-policy`; a prefix appears once per host. The base host serves anonymous, principal and admin routes, a tenant host anonymous, member and admin routes. A member or admin route names a declared permission, a principal route may, an anonymous route names none. `FullDocument` marks a route whose pages are whole documents the host relays instead of framing them. A tenant plugin declares no base-host route and a platform plugin no tenant-host route, and a plugin with routes must serve a UI. |
| `Permissions` | `Key`, the plugin name, a dot and a dotted lower-case action, unique in the plugin, such as `billing.invoices.read`, and `DefaultRoles`, among `tenant:owner`, `tenant:member`, `organization:owner`, `organization:admin`, `organization:member` and `admin:platform` (the `pluginsdk.Role*` constants). |
| `Navigation` | `Label` by language tag, with a non-empty `en`; `Path`, a route prefix or a path below one; `Permission`, empty or a declared key. The host links an entry in the shell of the access level of its route (see [navigation](#navigation)). |
| `Slots` | `Name`, a host slot (`SlotTenantHome` or `SlotTenantConsoleOverview`) unique in the plugin, and `Permission`, empty or a declared key. Only a tenant plugin declares any. |
| `EventTypes` | Application events, `<resource>.<action>.v<n>` with `n` from 1, such as `member.updated.v1`, each once. |
| `RedirectOrigins` | Bare https origins, such as `https://pay.example.com` or `https://pay.example.com:8443`: a lower-case host name (an IP address matches no CSP source), no wildcard, user, path, trailing slash, query or fragment. The plugin may redirect to them (see [redirects](#redirects-to-a-provider)). |
| `Commands` | Host commands the plugin calls, each once, among the `pluginsdk.Command*` constants: `CreateTenant`, `SetTenantStatus`, `ScheduleTenantDeletion`, `CancelTenantDeletion` and `SetTenantLimits`. Only a platform plugin declares any; another name is refused. |
| `DataSchemaVersion` | The version of the plugin's own database schema; 0 means none. |
| `ExtensionServices` | Full names of the product gRPC services the plugin serves next to `Plugin`, such as `acme.billing.v1.Invoices`: a package of at least one dotted segment and the service, each once, never a service of the shared protocol (`pluginsdk.ReservedServiceName`). |

The host checks the manifest right after `Describe`, before it serves the Host
service to the plugin, and the routes against the UI port after `Initialize`.
An inconsistent manifest skips the plugin with the usual `plugin not loaded`
warning naming the field, such as `manifest: routes[0].prefix: ...` or
`manifest: data_schema_version: this host does not serve this declaration yet`; on a
restart it is `plugin not restarted`, and the manifest last accepted stays.
The other plugins load. A plugin built against an SDK without the manifest
declares nothing and loads as a tenant plugin that serves no page; a plugin
that declares a value the host does not define is refused, so upgrade the
host before its plugins.

```go
// A tenant plugin with its settings in the tenant administration space and
// pages for the members of each organization.
pluginsdk.Manifest{
	Routes: []pluginsdk.Route{
		{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "billing.manage"},
		{Prefix: "/invoices", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessMember, Permission: "billing.invoices.read"},
	},
	Permissions: []pluginsdk.Permission{
		{Key: "billing.manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}},
		{Key: "billing.invoices.read", DefaultRoles: []string{pluginsdk.RoleOrganizationAdmin, pluginsdk.RoleOrganizationOwner}},
	},
}

// A platform plugin with a public page at the site root.
pluginsdk.Manifest{
	Scope: pluginsdk.ScopePlatform,
	Routes: []pluginsdk.Route{
		{Prefix: "/", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAnonymous, FullDocument: true},
	},
}
```

## Environment and limits

A plugin never inherits the host environment, so it never sees the database
URLs or keys of the host. It receives only go-plugin's own variables,
`PLUGIN_LOG_LEVEL`, `GOMEMLIMIT` when `CONSOLE_PLUGINS_MEM_LIMIT` is set, and
its own variables.

The operator gives a plugin its own settings, such as a database URL or a
provider key, as `CONSOLE_PLUGIN_<NAME>__<VAR>` host variables: plugin
`<name>` receives each one as `<VAR>`, and no other plugin sees it. `<NAME>`
is the plugin name in upper case, with `-` as `_`, and two underscores end
it, so `CONSOLE_PLUGIN_MY_PLUGIN__DATABASE_URL=postgres://...` reaches
`my-plugin` as `DATABASE_URL`. A plugin name has no `--` and no trailing `-`,
so the key names its plugin whatever the directory holds. The plural
`CONSOLE_PLUGINS_*` settings are the host's own.

- Every command refuses to start on a malformed key: no `__`, a `<NAME>` that
  is not a plugin name, a `<VAR>` that is not upper case, digits and
  underscores starting with a letter, or a `<VAR>` the host sets itself
  (`GOMEMLIMIT` or any `PLUGIN_*`). A NUL in a value is refused too. An error
  names the key, never the value.
- `serve` logs the name of a plugin that has variables but is not in the
  directory, and ignores them.
- A symbolic link gives its name, and so the variables of that name, to the
  file it points at: `example -> example-1.2.0` runs `example-1.2.0` with the
  `EXAMPLE` variables. Only the account running `serve` and root can change
  the directory, and they hold every variable already.
- The values are read when the host starts; a restarted plugin gets the same
  ones.

`pluginsdk.Serve` points `slog.Default` at stderr in the format go-plugin
forwards, so plugin log records reach the host log at their level.

## Offers and activation

A tenant plugin is off for every tenant until the platform offers it and the
tenant enables it. Platform staff holding `plugins.offer` (which implies
`plugins.use` and `tenants.read`; admin holds it, operator is granted it) set
the offer of each loaded tenant plugin on `/platform/plugins`: to no tenant,
to every tenant, or to listed tenants. Each save carries the revision the
form showed: a change made meanwhile is refused with 409 and the current
offer, so two editors never overwrite each other. In either mode, managed
included, where that page is absent, `console plugins offer <name>` with
`--none`, `--all` or `--tenant <id>` (repeated) replaces the offer from its
current revision; it starts the plugin alone to check it is a tenant plugin
and to send the withdrawal notices. `--none` withdraws an offered plugin that
does not start too, without the notices, which it logs; an unknown name is
refused. The offer is not recorded in the
platform journal.

The tenant owner (`manage_plugins`) lists the plugins offered to the tenant on
`/admin/plugins` and enables or disables each. Until it is enabled, a tenant
plugin is absent from every tenant surface: its console, member and public
pages answer the 404 of an unknown plugin before its process is reached, the
shells and `/admin/plugins` link none of its pages, its Host calls for that
tenant answer `FailedPrecondition`.
A failure to read the activation is a `no-store` 500, never an open page.
Every enable, disable and withdrawal is recorded in
`plugin_activation_events`, with the acting user when there is one, and never
in `tenancy_events`. Disabling keeps the settings of the plugin.

Narrowing an offer withdraws the plugin from every tenant it no longer covers,
a tenant pending deletion included: the activation is removed in the same
transaction, a `withdrawn` event is recorded, and the plugin gets `OnDisable`
for each such tenant after the response, one tenant after another; a server
that stops delivers the notices still running first. A tenant pending
deletion refuses enable and disable (409).

### Lifecycle hooks

The host calls the hooks a plugin implements (`pluginsdk.Enabler`,
`Disabler`, `TenantPurger`, `Uninstaller`), each idempotent, under
`CONSOLE_PLUGINS_START_TIMEOUT`, restarting a dead plugin first as for a page;
a plugin that does not implement one succeeds (`Unimplemented`).

| Hook | When | On failure |
| --- | --- | --- |
| `OnEnable` | a tenant enables a tenant plugin, before the activation is written | nothing is written and the owner sees a 502 page; the plugin stays off |
| `OnDisable` | after a disable or a withdrawal is committed, and after an `OnEnable` whose activation was then refused | logged; the plugin stays off |
| `OnTenantPurge` | before a tenant purge, for every plugin the tenant ever enabled and every platform plugin | logged; the purge goes on |
| `OnUninstall` | `console plugins uninstall <name>` | nothing is deleted |

`OnEnable` and `OnDisable` never run while the host holds a database
connection, so their Host calls and a restart of their plugin always find
one. `OnTenantPurge` runs inside the purge transaction, under the exclusive
lifecycle lock: a tenant settings write from it waits for that lock until
the hook times out, so the hook must not rely on one. While `OnEnable` runs,
the tenant has not enabled the plugin yet: its Host calls for that tenant
answer `FailedPrecondition`, so a plugin checks a remote account there, not
its own settings. The activation is then written in a short transaction
that holds the offer, so an offer change waits for it and withdraws what it
no longer covers; an activation refused there (offer withdrawn, deletion
scheduled meanwhile) is followed by `OnDisable`.

Within one process, the hooks of one tenant and plugin run one at a time,
each with the change it follows, and an `OnDisable` reads the state again
first and is skipped once the plugin is on again, so the last hook matches
the committed state. Across replicas, a re-enable that commits between that
read and the notice can still be followed by a stale `OnDisable`, and two
enables of the same plugin can both call `OnEnable`, the second possibly
after the first committed, when its Host calls succeed: the plugin's hooks
are idempotent, and the owner disables and enables again to recover.

The purge worker starts its own plugin processes, as `serve` does, when
`CONSOLE_PLUGINS_DIR` is set. It takes the exclusive lifecycle lock, checks
again that the deletion is confirmed and due, calls `OnTenantPurge`, then
purges, all in one transaction, so a deletion cancelled meanwhile gets no
notice. Tenant writes, enables included, wait for the hooks of that purge:
one start timeout bounds each, the wait for a restart of the plugin
included; a restart that outlives it goes on in the background, and the
hook fails.

To uninstall a plugin, stop every server and worker first: a running plugin
keeps its Host connection and could write its settings back after they are
deleted. Keep the binary, run `console plugins uninstall <name>`, then remove
the binary from `CONSOLE_PLUGINS_DIR` before restarting them. The command
starts the plugin alone, with `PLUGIN_LIFECYCLE=uninstall` and its own
variables, as the database owner (`CONSOLE_DATABASE_MIGRATION_URL`), and
calls `OnUninstall`, where the plugin drops its [schema](#data) through its own
`DATABASE_URL`. Once it succeeds, it deletes the offer, the activations
and their audit, the role grants and every configuration and secret of the
plugin. The host never drops the plugin's schema or role: the operator drops
the role afterwards. Any other start sets `PLUGIN_LIFECYCLE` empty.

## Settings

The Host service stores, per tenant, one configuration JSON object and named
secrets for each plugin, and the same once per instance, shared by every
tenant (`GetInstanceConfig`, `SaveInstanceConfig`, `GetInstanceSecret`,
`SetInstanceSecret`, `DeleteInstanceSecret`), for a plugin of either scope: a
platform plugin keeps its provider keys there. The host takes the plugin name
from the plugin connection, never from the request, so a plugin reaches its
own settings only. The instance calls take no tenant and follow the rules
below otherwise; an instance secret is sealed with `instance`, the plugin and
the key as additional data, so it never opens as a tenant secret. A host
older than these calls answers them `Unimplemented`.

This host serves the configuration and secret calls, per tenant and per
instance, and the [tenancy commands](#tenancy-commands).

- Tenant IDs are lowercase UUIDs; secret keys match `^[a-z][a-z0-9_.-]{0,62}$`.
- Configuration JSON and secret values are limited to 64 KiB; a configuration
  also once stored, as it reads back, so a document read can always be saved
  again. A configuration jsonb cannot hold, such as one with `\u0000`, an unpaired
  surrogate escape or an out-of-range number, is
  `InvalidArgument`.
- Secrets are sealed with AES-256-GCM under `CONSOLE_PLUGINS_SECRET_KEY`
  (standard base64 of 32 bytes), with the tenant, plugin and key as additional
  data, so a row moved to another place no longer opens. Without a key the
  secret calls fail with `FailedPrecondition`; configuration still works.
- Key rotation is not supported: changing the key makes every stored secret
  unreadable.
- Every call of a tenant plugin for a tenant that has not enabled it, an
  unknown tenant included, is `FailedPrecondition`. Otherwise every call for
  an unknown tenant is `NotFound`. The check reads committed state, so a write
  racing a disable lands as if made just before it, and the disable keeps it. A tenant pending deletion
  keeps its settings readable and refuses every write, deleting a missing
  secret included (`FailedPrecondition`). Other failures are `Internal`
  without details. The tenant purge removes the settings.
- Settings are not part of the provisioning export, so they must never hold
  personal data.

## Tenancy commands

A platform plugin administers tenants through `pluginsdk.TenancyCommands`,
which the `HostClient` implements, for instance to open the tenant of a
customer who signed up and paid. The host runs a command only when the plugin
declares it in `Manifest.Commands`, as the process that calls declared it:
anything else is `PermissionDenied`, a tenant plugin included. It runs them
only while the console owns the resources locally: `CreateTenant` needs
`tenant`, `tenant_domain`, `organization`, `member` and
`organization_membership` owned locally, the four others `tenant`
(`CONSOLE_DEPLOYMENT_MODE` and `CONSOLE_RESOURCE_OWNERSHIP`, see
[configuration](../operations/configuration.md));
otherwise `FailedPrecondition`. Only the server runs commands: a plugin the
purge worker, `console plugins offer` or `console plugins uninstall` started
gets `FailedPrecondition`.

| Command | Effect |
| --- | --- |
| `CreateTenant` | Opens a tenant as an administrator does: the slug, the name and the owner address are checked the same way, the owner account receives the access email, and the tenant gets its Home organization with the owner in it. An empty `Domain` gives the tenant `<slug>.<shared application host>`, like a tenant the platform pages create. The owner is never linked to a principal and the tenant has no other contact. A taken slug or domain is `AlreadyExists`. Returns the tenant ID. |
| `SetTenantStatus` | `active` or `suspended`. A tenant pending deletion is `FailedPrecondition`. |
| `ScheduleTenantDeletion` | Starts the offboarding with `CONSOLE_DELETION_RETENTION`: access stops at once and the purge waits for the export the operator confirms, as for an administrator ([resource lifecycle](../operations/resource-lifecycle.md#offboarding-a-local-tenant)). A plugin confirms no export. Repeating it changes nothing. |
| `CancelTenantDeletion` | Takes the deletion back until the purge. The tenant stays suspended. Without a deletion it changes nothing. |
| `SetTenantLimits` | Sets how many active members the tenant may have, 0 for no limit. |

Every change goes to applications through the change feed, as an
administrator's does, never from the plugin. The host records each one under
the actor `urn:console:actor:plugin:<name>`: in the platform journal, which the
platform audit shows with that URI, and in the tenant journal for the facts it
writes there. What the tenant sees, its activity pages and its end-of-contract
export, reads those facts as the platform operator's and never names the
plugin. One request ID connects the records of one call. An unknown
tenant is `NotFound`, except for `CancelTenantDeletion`, which then changes
nothing; an invalid argument is `InvalidArgument`, and any other failure
`Internal` without details.

**Member limit.** An account counts while it is neither suspended nor
deleted, an owner and a person who never signed in included. Beyond the
limit, the console refuses to create or reactivate an account, whatever the
path: the console pages and their contacts (`notice.member_limit`), the
platform pages and the provisioning API (`409 member_limit`). A change to an
account that already counts goes through. The database enforces
it, so it holds whether the plugin runs or not, and across replicas: two
writers never both take the last seat. A limit below the current count
suspends nobody and blocks growth only. A limit change waits for the
member writes in flight, as a deletion does. The limit is the console's own
business: `tenant.limits_changed` enters the platform journal only, so it
reaches no application, no change feed and no view of `plugin_api_v1`.

## Data

A plugin keeps its own data in PostgreSQL, apart from the core, and reads the
core through views only. The operator provisions it (see
[Deployment](../operations/deployment.md#plugin-roles)):

- the login role `console_plugin_<name>`, with the plugin name as is, hyphens
  included, so at most 48 bytes, `NOSUPERUSER NOBYPASSRLS NOCREATEDB
  NOCREATEROLE`, and a member of exactly one group: `console_plugin` for a
  tenant plugin, `console_plugin_platform` for a platform plugin. No plugin
  named `platform` or `api-v<n>` gets a role, since those names are a group
  and a schema of the core;
- the schema `plugin_<name>`, with `-` as `_`, owned by that role;
- its URL as `CONSOLE_PLUGIN_<NAME>__DATABASE_URL`, which the plugin receives
  as `DATABASE_URL`. Every command refuses one that is not a `postgres://` or
  `postgresql://` URL naming the user `console_plugin_<name>`, so no host
  credential reaches a plugin by mistake.

The plugin opens its own `*sql.DB` with a driver of its choice and migrates
its schema with `pluginsdk.Migrator`: `Up` before `Serve`, and `DropSchema`
in `OnUninstall`, where `PLUGIN_LIFECYCLE=uninstall` makes `Up` do nothing.
The role reaches no core table and no definer function of the core but
`plugin_activated_tenants`, which the tenant views call.

### Views of the core

Migration `000037_plugin_api_v1` serves these views in the schema
`plugin_api_v1`. Their columns are frozen: an incompatible change (a removed,
renamed or retyped column, or another meaning) goes to a new `plugin_api_v2`
next to v1. No view exposes an email, display name, locale or contact.

| View | Columns | Readers |
| --- | --- | --- |
| `tenants` | `id`, `slug`, `name`, `status` | tenant plugins |
| `domains` | `tenant_id`, `hostname`, `status` | tenant plugins |
| `organizations` | `tenant_id`, `id`, `slug`, `name`, `status` | tenant plugins |
| `members` | `tenant_id`, `id`, `role` (`owner`, `member`), `status` | tenant plugins |
| `memberships` | `tenant_id`, `organization_id`, `member_id`, `role` (`owner`, `admin`, `member`), `status` | tenant plugins |
| `teams` | `tenant_id`, `organization_id`, `id`, `slug`, `name`, `status` | tenant plugins |
| `team_memberships` | `tenant_id`, `organization_id`, `team_id`, `member_id`, `status` | tenant plugins |
| `platform_tenants` | `id`, `slug`, `name`, `status` | platform plugins |
| `platform_domains` | `tenant_id`, `hostname`, `status` | platform plugins |

IDs are `uuid`, the other columns `text`. A status is `active` or
`suspended`, or `deleted` for a tenant, organization or member pending
deletion. A tenant view returns the rows of one tenant, the one the
transaction selects in `app.tenant_id`, and only while that tenant has the
plugin enabled. The activation is read with the snapshot of the statement:
under read committed, the default, the next statement after a disable or a
withdrawal returns nothing; a repeatable read or serializable transaction
sees the change in its next transaction only. Without a selected tenant the
views return nothing.

```go
tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
if err != nil {
	return err
}
defer tx.Rollback()
if _, err := tx.ExecContext(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantID); err != nil {
	return err
}
rows, err := tx.QueryContext(ctx, `SELECT id, role, status FROM plugin_api_v1.members`)
```

## Pages

A plugin built with `pluginsdk.ServeWithUI(impl, handler)` serves pages. At
`Initialize` the SDK listens on a loopback port of the plugin process and
reports it. The host mounts the signed-in pages by scope and access level;
the anonymous ones are [public routes](#public-routes):

| Scope | Access | Mount | Who | Roles | Identity headers |
| --- | --- | --- | --- | --- | --- |
| tenant | admin | `/plugins/<name>/` | the tenant owner (`manage_plugins`) | `tenant:<role>` | `X-Plugin-Tenant-Id`, `X-Plugin-User-Id` |
| tenant | member | `/o/<organization>/plugins/<name>/` | a member of that organization | `tenant:<role>`, `organization:<role>` | `X-Plugin-Tenant-Id`, `X-Plugin-User-Id`, `X-Plugin-Organization-Id` |
| platform | principal | `/me/plugins/<name>/` on the base host | any signed-in principal, with or without a tenant | `admin:platform` for platform staff holding `plugins.use`, in standalone mode | `X-Plugin-Principal-Id` |
| platform | admin | `/platform/plugins/<name>/` on the base host, standalone mode only | platform staff holding `plugins.use` | `admin:platform` | `X-Plugin-Principal-Id`, `X-Plugin-Platform-Role` |

The tenant mounts follow the tenant of the request, on its host or on the
base host once a tenant is selected. The organization resolves through the
membership of the user, so anyone else, a tenant owner included, gets the
ordinary 404. A mount serves only the routes of its access level: the most
specific live route covering the path decides, and a path no route of that
level covers is 404, so a member page never opens in the console nor the
reverse. A path whose escaped slash would lead a router that splits the
escaped path, such as `ServeMux`, to another route than the decoded one is
404 too. A plugin of the other scope is 404 under a mount, like an unknown
one, so a platform plugin stays invisible to every tenant role: `/admin/plugins` lists
tenant plugins only, while `/platform/plugins` lists every plugin with its
scope, routes, permissions and events. In managed mode the platform mount and
list are absent, even with locally owned administration resources, and a
platform plugin still runs. Every global protection of the host applies
first: authentication, the access check, the security headers, the 1 MiB body
limit and the cross-origin check. Redirects stay confined under the mount,
except to the origins the manifest declares (see
[redirects](#redirects-to-a-provider)).

A console built before the platform scope refuses a platform plugin, and one
built before permissions refuses a plugin that declares any: upgrade the
console before installing such a plugin. No admin or member manifest loads
on both sides of the permissions upgrade, since the older console refuses a
route permission and the newer one requires it: upgrade the console and
rebuild every installed plugin with admin or member pages against the new
SDK together, or the console skips the plugin until it is replaced. A page checks
`Request.HasPermission`, or `Request.PlatformRole` on a platform console page,
itself, so it refuses a request without it.

The host forwards the method, the path below the base path, the query and the
body, and these headers:

- injected: the identity headers of the mount, `X-Plugin-Permissions` on a
  signed-in mount, `X-Plugin-Locale`, `X-Plugin-Base-Path` (the mount),
  `X-Plugin-Request-Id`, `X-Plugin-Source-URL`, `X-Plugin-Theme` (`light`,
  `dark` or `system`, the viewer's choice) and `X-Plugin-Token`;
- removed from the client request: every `X-Plugin-*` header, `Cookie`,
  `Authorization`, `Proxy-Authorization` and any trailer, so the plugin
  never sees the session;
- unchanged: the `HX-*` headers.

The SDK refuses a request without the UI token, which only the host knows and
which changes on every plugin start, removes it, and hands the handler the
`HostClient` and the `Request` (`pluginsdk.RequestFromContext`) in the request
context.

A plugin answers the content of its page, the same for a direct load and an
`HX-Request`: no document, `<title>`, header or `main` landmark. The host
renders that content in the console shell of the mount (the user shell for
the tenant console, an organization and the principal pages, the platform
shell for the platform console, a bare page for a public route), with its
navigation and the plugin navigation, titled with the display name of the
plugin: a full document for a direct load, the fragment of the page for an
`HX-Request`, which still reaches the plugin unchanged. The public frame
states no identity, even to a signed-in visitor. The host frames an HTML
answer only (inline `text/html`, in UTF-8 when it names a charset) of a
status that carries a whole body, keeping that status, such as 422 for a
form error, and reads it whole, up to 4 MiB, else 502; it drops the length,
validators, digests and `Accept-Ranges` of the plugin content, also for a
`HEAD`. A request on such a route asks for a whole, unconditional answer
the host can decode: `Range` and `If-Range` are removed, and so are
`If-None-Match` and `If-Modified-Since` on a `GET` or `HEAD` (a write keeps
its preconditions), and `Accept-Encoding` becomes `gzip` when the client
accepts it, else `identity`. The host decodes a gzip page it frames,
and answers 502 to a page in any other encoding or to a partial one.
Redirects, 204 and 205 answers, attachments, HTML in another charset and
every other type, such as the assets a plugin serves under its base path,
stream unchanged. Serve an asset that needs ranges or revalidation, such as
a video, under a `FullDocument` route: the host relays every request and
answer of such a route as is. A route marked
`FullDocument`, such as a showcase page, answers its whole document, or the
fragment of an `HX-Request`, which the host relays as is. Links and form actions in
its HTML are public paths, built under `Request.BasePath`; redirect and HTMX
navigation targets are plugin paths, such as `/?saved=1`, which the host maps
under the base path. On the way back the host drops `Set-Cookie`,
`Clear-Site-Data`, `Refresh`, `Service-Worker-Allowed`, every security
header, every `X-Plugin-*` header and the cache headers, so its own headers
are the only ones and every plugin page is `Cache-Control: no-store`.
Interim (1xx) responses and trailers are not relayed. The host maps
`Location` and the HTMX navigation headers (`HX-Redirect`, `HX-Location`,
also in its JSON form, `HX-Push`, `HX-Push-Url`, `HX-Replace-Url`; `false`
passes unchanged in the history headers) under the base path, keeping
escaped segments. An absolute target on the plugin's own loopback origin
counts as a plugin path, `/` when it has none. A `Location` on another
origin, or with an escaped dot segment, is a 502; such an HTMX header is
dropped, except for the redirect origins declared below. A plugin response cut off midway aborts the client connection, and
a whole exchange with a plugin, body included, lasts at most 30 seconds.

A page that shows tenant settings sets `hx-history="false"` on an element of
its body, as the example does: htmx then keeps no snapshot of it in local
storage, so going back always reaches the host, which checks the permission
again.

A plugin ships its own UI copy. It embeds one flat JSON object of strings per
language, named after its tag (`fr.json`, `pt-BR.json`, `x-demo.json`),
`en.json` first, which defines the key set, and loads them with
`pluginsdk.LoadCatalogs`. `Catalogs.For(Request.Locale)` returns the
`Localizer` of the same tag, then of its base language, then of English; its
`Tag` is the page language, and `T(key, args...)` falls back to the English
text, then to the key. The host states a language it supports, so a plugin
gives a catalog for each host language to be translated in all of them. The
host catalogs hold no plugin key: `/admin/plugins` lists a plugin with the
display name, or the name, and the description of its descriptor, untranslated.

The host Content Security Policy applies unchanged: scripts, styles, images
and fonts from the host origin only (`/assets` or the plugin base path), no
inline script or style, and `frame-ancestors 'none'`, so plugin pages are
full navigations, never frames. A framed page uses the host assets and
theme. A `FullDocument` page of a bundled plugin renders
`@components.Scripts()` from the same shadcn-templ module as the host, so its
document mounts the same hashed bundle the host serves from `/assets/js/` in
the same build; a third-party plugin ships its own JS under its base path.
Such a page follows `Request.Theme` on the `html` element like the host
layout. Only
`form-action` grows, on the framed pages of a plugin with redirect origins.

### Redirects to a provider

A plugin leads the visitor to an external provider it declares in
`RedirectOrigins`, such as a hosted payment page. A `Location`, or an
`HX-Redirect`, to an https URL on one of those origins passes unchanged: the
host compares the host name without case and the port by its number, 443
when missing.
`HX-Location`, which HTMX fetches, and the history headers stay on the host
origin. Any other origin is still a 502 for `Location` and a dropped header
for HTMX.

The browser checks a redirect that follows a form submission against the
`form-action` of the page that holds the form, so the framed pages of that
plugin carry the host policy with its declared origins added to
`form-action`. Its `FullDocument` pages, an answer the host relays unframed
(such as HTML in another charset), the pages of other plugins, the host pages
and the host error pages keep the shared policy: the host does not control
how a full document is left. A form that leads to a provider therefore lives
on a framed route, public ones included.

A boosted navigation swaps a page into the current document, which keeps the
policy it was loaded with, so those framed pages are full navigations both
ways: the host answers a boosted `GET` to one of them with an `HX-Redirect`
to the same URL, and their document turns boosting off, so leaving the page
loads the next one with its own policy; the browser sends no fragment, so a
link to such a page lands at its top. Content that turns boosting back on,
with `hx-boost="true"`, would carry the extended policy into the next page:
such a plugin keeps its content unboosted. A boosted form is a fetch, which
follows no redirect to another origin: a page that keeps one answers an HTMX
request with `HX-Redirect`. The host cannot replay a boosted `POST` as a
navigation, so the plugin answers one, once its write is done, with an
`HX-Redirect` to the `GET` page that holds the provider form.

An unknown plugin, one without pages, or a tenant plugin the tenant has not
enabled, is a 404; a plugin that is not
running and cannot restart yet is a 503; a plugin that fails to answer is a
502, and a viewer without `manage_plugins` gets a 403. Each is rendered as a
host page or fragment with `Cache-Control: no-store`. A boosted GET is also
answered with `HX-Redirect` to the same URL, so htmx loads the notice as a
full page in any document, the plugin's own included. Other HTMX requests,
such as a plugin's polling, keep htmx's handling, and a boosted form that
fails is not swapped unless the document installs a handler like the
console's, so a plugin that boosts its forms should handle it.

A `FullDocument` page carries its own document head, without the console's
scripts, and may load its own assets there: the console links such a page,
and every page of a plugin with redirect origins, with `hx-boost="false"`,
and a link from it back into the console sets `hx-boost="false"`, so each
side loads with its own head. A framed page lives in the console document and
keeps boosting.

## Slots

A tenant plugin adds a block to a host page through a slot it declares and
`SlotRenderer`:

| Slot | Page | Request |
| --- | --- | --- |
| `tenant.home` | `/` of a tenant host, for every signed-in visitor | `OrganizationSlug` and the organization role only when the visitor belongs to a single organization |
| `tenant.console.overview` | `/admin`, the tenant console overview | no organization |

On each render, the host asks every plugin the tenant enabled that declares
the slot, when the visitor's roles are granted the slot's `Permission` (or it
names none), with the permissions of the plugin the visitor is granted. The
grants count against the roles the serving process declares, as on its
pages. The plugins render concurrently, and `CONSOLE_PLUGINS_SLOT_TIMEOUT`
(500ms by default) bounds the whole, from the activation read to the last
answer; blocks come in plugin name order; a plugin that fails, times out or answers
nothing leaves its block out, and the page renders anyway, as a full
document or as the fragment of an `HX-Request`. The host inserts the HTML as
it is, in a `div` carrying `data-plugin`, under its Content Security Policy:
no inline script or style runs, and a plugin needs no route to render a slot.
A platform plugin declares no slot.

## Events

A plugin that lists `EventTypes` and implements `EventHandler` follows the
change feed of the console (`change_publication`), which carries
identifiers only: the event ID, its sequence, type, tenant, resource type
and key, its ETag and time, never a name, an email or application data.

Only `console serve` delivers events, with one dispatcher per subscribed
plugin. The worker and the plugin commands never do.

- A dispatcher holds a PostgreSQL session advisory lock on its plugin for as
  long as it follows the feed, on a dedicated connection that also writes the
  plugin's cursor. With several replicas one delivers to each plugin, and a
  replica that lost its session can no longer move the cursor.
- A new subscriber starts at the current end of the feed (its horizon), not
  at the start of history. The cursor (`plugin_event_cursors`) moves forward
  only.
- Delivery is at least once and in order. An event is retried until the
  plugin accepts it, after 5s, then a doubling delay capped at 15 minutes,
  and the next event waits. After `CONSOLE_PLUGINS_EVENT_MAX_ATTEMPTS`
  attempts (10 by default), the host records the failure and moves on.
  `HandleEvent` runs under `CONSOLE_PLUGINS_EVENT_TIMEOUT` (10s by default)
  and must be idempotent on `Event.ID`.
- A tenant plugin receives the events of the tenants that enabled it, read
  again before each attempt: an event of a tenant that disables it in the
  meantime is skipped. A platform plugin receives the events of every
  tenant. The scope is checked again on the process that receives the event:
  a replacement of another scope gets nothing until the dispatcher has read
  its subscription again.
- An event the plugin does not subscribe to any more (a restart with
  another manifest) is skipped, and its pending attempts go with it: the
  next event starts with none. A plugin that does not implement
  `HandleEvent` accepts every event.
- History pruned by the retention before its delivery is recorded as an
  `expired` failure, and the cursor resumes at the oldest change kept.
- The host keeps the 100 most recent failures of each plugin
  (`plugin_event_failures`): the sequence, the event ID and type, the number
  of attempts and the reason (`failed`, `timeout`, `unavailable` or
  `expired`), never the plugin's error message. `/platform/plugins` shows,
  for each subscriber, its position in the feed, the retry it waits for and
  its latest failures. `forget_plugin` deletes the cursor and the failures
  with the plugin's other data.
- A shutdown during a delivery records nothing: the event is delivered again
  after the restart.
- No delivery shares a lock with a purge. An event read before a purge can
  still reach a plugin after `OnTenantPurge` for its tenant, or after the
  resource it names was purged, while the dispatcher works through a page it
  holds in memory. A plugin must ignore an event of a tenant it has purged,
  and must not recreate data of a purged tenant from an event.
- A purge that removes the event a dispatcher waits to retry ends the retry
  without a failure record: the next read no longer returns the event, which
  is not delivered, and `/platform/plugins` shows the plugin caught up.

## Extension services

A product adds its own extension points as gRPC services of its own
protocol, outside `plugin.proto`. A plugin lists their full names in
`ExtensionServices` and serves them with `ServeWithServices`, on its
connection with the host. The product's code reaches one through
`Manager.Extension(ctx, plugin, service)` of `pluginhost`, which answers a
`grpc.ClientConnInterface` for a running plugin that declares the service,
and `pluginhost.ErrNotFound` otherwise. The connection carries the methods of
that service only: any other method, including those of the shared
protocol, fails with `PermissionDenied`. The host checks no activation for an
extension call: the product's code decides which tenant it calls a plugin
for, and must not hand the plugin application data.

## Control-plane invariant

Plugins extend the console only. The console stays off every application's
data path, and so do its plugins: the host never hands a plugin application
data, only what the console itself holds about tenants: the IDs, the locale
and the theme of the request it serves, and its own settings. A tenancy
command changes what the console holds, which applications then receive from
the console like any other change. The worker
starts plugins only to notify a tenant purge, and never delivers events, `console plugins offer` only to
send withdrawal notices, and `console plugins uninstall` only to call
`OnUninstall`.

## Permissions

A plugin declares its permissions and the roles each is granted to by
default; a route names the permission a visitor needs. The core permissions
and roles stay closed: plugin keys live apart, in `plugin_role_grants`.
Whenever the host starts a plugin, at start or on a restart, it adds the
default roles of its manifest there, under the start timeout, before the
plugin serves a request; it never removes a row. A plugin whose grants
cannot be written is not loaded.

On every request to a signed-in mount the host reads the stored grants of
the roles the visitor holds there (see the table above; a stored role the
host does not know counts as none). A key counts when the serving process
declares it and also grants it by default to one of those roles: the
manifest is authoritative, so a replica revokes a dropped permission or
default role as soon as it serves the new binary, and a row stored by a
replica on another binary or by hand never widens it. During a rolling
upgrade, a replica still on the older binary keeps its grants: the
revocation holds everywhere once every replica serves the new one. The route is refused with 403
when its permission does not count. The host sends the counted keys,
comma-separated, in `X-Plugin-Permissions`, which the SDK reads into
`Request.Permissions`: a plugin checks a finer action with
`Request.HasPermission` and caches no grant. A route without a permission,
only a principal one, opens for any signed-in principal. The consoles link a
plugin at the shortest admin route the visitor is granted.

## Navigation

The host links the navigation entries of the listed plugins in its shells,
each in the shell of the access level of the route covering its path:

| Route | Shell |
| --- | --- |
| tenant admin | the Plugins group of the user shell on a tenant host, or on the base host once a tenant is selected, for `manage_plugins` |
| tenant member | a group named after each organization of the viewer, in the user shell on a tenant host, or on the base host once a tenant is selected |
| base principal | the tenant selector (`/tenants`) and the Plugins group of the user shell on the base host |
| base admin | the Plugins group of the platform shell, standalone only |

A tenant entry shows only for a plugin the tenant enabled. An entry shows
when the visitor is granted the permission of its route and
the entry permission, when it names one, as the proxy counts them; its label
is the one of the page language, else of its base language, else English.
A link is a convenience: the proxy checks every request again on the live
process. The shell marks the entry of the current page.

## Public routes

The anonymous routes of the [manifest](#manifest) are public pages, such as a
showcase, a privacy policy, pricing or a payment callback. The host mounts
them when it starts:

| Plugin | Route host | Public path |
| --- | --- | --- |
| platform | base | `/` (the root exactly) and `/<segment>` (with what lies below) directly, any deeper prefix at `/p/<plugin><prefix>` |
| tenant | tenant | `/p/<plugin><prefix>` on the host of every active tenant that enabled it |

A platform plugin never serves a tenant host, and a tenant plugin never the
base host. The plugin receives the path with its declared prefix, such as
`/pricing/annual`, and `X-Plugin-Base-Path` is `/` for a direct claim or
`/p/<plugin>/`.

- A direct claim on a path the host keeps (`account`, `admin`, `assets`,
  `auth`, `health`, `locale`, `me`, `o`, `oauth`, `oidc`, `organizations`,
  `p`, `platform`, `plugins`, `search`, `sign-in`, `sign-out`, `tenants`,
  `theme`, or any path the host routes) is
  refused, and so are both plugins when two claim the same path, the root
  included. Each refusal is a `plugin route refused` warning at start; the
  plugin keeps its other routes. A plugin owning the root replaces the home
  page of the base host; when the root is refused, the home page stays.
- Only anonymous routes are public; the most specific declared prefix
  decides, so `/pricing/private` declared for signed-in principals stays
  private under a public `/pricing`; it opens on its own mount, behind its
  [permission](#permissions).
- A public request states no user, even for a signed-in visitor, whose
  account language still sets `X-Plugin-Locale`: on a tenant host it carries
  `X-Plugin-Tenant-Id` only, on the base host no identity.
  `Cookie`, `Authorization` and every client `X-Plugin-*` header are removed,
  as for the consoles.
- The response keeps the plugin's `Cache-Control` (`no-store` when it sends
  none) and gains `Vary: HX-Request`; console pages stay `no-store`. A shared
  cache may serve a public page of a tenant plugin until it expires after the
  tenant disables it.
- Every host protection applies: the security headers and CSP, the 1 MiB body
  limit, the cross-origin check (a browser POST from another site is refused;
  a provider callback without `Origin` passes, with its signature headers and
  raw body forwarded unchanged, which the plugin verifies), and a rate
  limiter per client, of the sign-in kind but with buckets of its own.
- A direct mount refuses a service worker script (`Service-Worker` request
  header), and so does the slashless `/p/<plugin>`: there it would control
  the host pages or other plugins; public responses vary on
  `Service-Worker`. A path with an escaped slash or backslash, or with a dot
  or empty segment, or a segment still escaped, once decoded, is refused on
  every public mount, so the plugin cannot split it otherwise than the host.
  A literal `//`, `.` or `..` segment is redirected first, like on every host
  route, to its canonical path with a `307`, which keeps the method; the
  canonical path is checked when the client follows it. A refusal on a public
  mount is `no-store`.
- Routes are read at start: a plugin restarted with other routes keeps the
  mounts of the start, and a mount whose declared prefix the new process no
  longer declares anonymous answers 404, whatever deeper routes it declares.

## Trust model

A plugin runs under the account of the console, unsandboxed, and is trusted
with the data of every tenant: it can read what that account can read,
including the environment of the console process. Its database role keeps an
honest plugin to its own schema and its views, but does not contain a hostile
one, which could read the host's credentials from that environment. Install only plugins you
would trust as code running as that account. The host authenticates the gRPC
connection (mutual TLS) and binds each Host service call to the plugin that
makes it, so a plugin reaches only its own settings, for any tenant ID; the
processes are not isolated from one another. Only the operator
may write to the plugins directory.

## Build, name and install

- Name: at most 63 characters matching `^[a-z](-?[a-z0-9])*$` (no `--`, no
  trailing `-`; a plugin named so before is now skipped with a `plugin
  skipped` warning: rename it before upgrading, and save its settings and
  secrets again under the new name, since they are stored and sealed per
  plugin name), equal to the executable file name and to the
  `Name` returned by `Describe`.
- Build a bundled plugin with `make plugin-<name>` or all of them with
  `make plugins`, into `bin/plugins/` (`CGO_ENABLED=0`, `-trimpath`).
- Ship: the image builds every bundled plugin into `/plugins`, owned by root
  and read-only, and sets `CONSOLE_PLUGINS_DIR=/plugins`. A derived image adds
  a third-party plugin with `COPY --chown=0:0 --chmod=0555`.
- Install: put the executable directly in `CONSOLE_PLUGINS_DIR`. In
  development, `bin/plugins` is a build output of `make plugins`, which
  removes any file that is not a bundled plugin: point `CONSOLE_PLUGINS_DIR`
  at another directory to try other plugins. It must be a
  regular executable file, not writable by group or others; a symbolic link
  must point straight at a regular file directly in the directory, with no
  other link on the way. The directory itself must not be
  writable by group or others, nor any directory on its path, including those that
  hold a symbolic link followed on the way, unless it has the sticky bit (as
  `/tmp` does). The plugins, the directory and every directory on its path
  must be owned by root or by the account running `serve`. Otherwise `serve`
  refuses to start, or skips the plugin.

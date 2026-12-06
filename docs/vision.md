# Vision

The Beewii console is the out-of-band control plane of the Beewii
applications. It is the one place where people administer tenants,
organizations, teams, members and rights. Every application implementing
App Covenant then receives that configuration. Xolo is the first such
application. Any service that serves the contract can be declared next to it.

This page states the intent that every change must respect.

## Out of band, not a gateway

Applications are the data plane. They serve their users directly: requests,
prompts, replies, files, usage and spend go from the user to the application
and back. The console is never on that path.

The console reaches an application through two channels only:

- writes: App Covenant `/v1` over mTLS, as idempotent PUTs of resources whose
  UUIDs the console chooses;
- reads: the application's manifest, health, ownership and event feed, polled
  with a cursor the console stores.

Each application stores what it receives and does not ask the console again.
When the console is down, nothing new is provisioned and nothing changes
configuration, but every application keeps serving its users with the state
it already has. On restart the console catches up from its own change feed.

## What the console does

- Application registry: the platform operator declares each application in
  configuration. The console shows its reachability, its contract version,
  the capabilities it declares, and who has write authority over each
  resource family (the console or the application).
- Outbound provisioning: the console reconciles its tenancy model into every
  declared application: tenant, domain, organizations, members, organization
  memberships, teams and team memberships. A full pass runs at start and on a
  fixed interval. Between passes the console follows its change feed. The
  platform pages show each tenant's last outcome per application.
- Tenant settings: a tenant owner sees the tenant's record and can change its
  name, legal name, country and registration number. The generated reference is
  immutable, and the slug and domains stay with the platform, because every
  application host depends on them.
- Contacts: a tenant has contacts, who are accounts of the tenant. Every owner is
  one, and the tenant owner or the operator can designate others under a closed list
  of functions. A designation reaches no application, though an account created for
  it does, like any member.
- Launcher: on a tenant host, a signed-in user sees the tenant's applications
  with their status and opens one in a new tab on the tenant's host in that
  application. The console then steps aside. Tenant owners also get the
  settings deep links each application declares, for example Xolo providers,
  models and quotas.
- Observation: the console reads back each application's event feed and
  records, per tenant, the last event type and time without payload contents.
  It flags drift between desired and effective state. A tenant is ready when
  every application has synced and observed it.
- Tenant page: a platform administrator opens a tenant and sees its record,
  domains, lifecycle, and provisioning in each application (sync, observation,
  drift, errors, service bindings). The administrator shell shows no organization by
  name, and no quota, budget, or content of a tenant. It names people on one tab only,
  its Contacts, under legitimate interest: customer relationship, service quality and
  security. Each opening is recorded with the read. Every other member stays out of
  reach, and no act can target one.
- Follow-up: an administrator judges a tenant's adoption from counts of users and
  organizations and its last sign-in, in the tenant list and on a Follow-up tab that
  names nobody.
- Operator's acts: an administrator corrects the record, adds a contact or an owner,
  corrects the address of a contact who never signed in, suspends a contact except
  the last active owner, and recovers a tenant with no owner. They never rewrite the
  address of a person who has signed in, which would be a silent takeover: replacing
  someone takes adding an owner and suspending the old one, two visible acts. Each
  act enters the tenant's journal under `urn:console:actor:platform`, and owners who
  have signed in receive a notice with no detail. An administrator also schedules a
  tenant's deletion and cancels it until the purge, and only an operator who holds the
  export can make it irreversible
  ([Resource lifecycle](operations/resource-lifecycle.md#offboarding-a-local-tenant)). The support reads
  (`CONSOLE_APP_<ID>_SUPPORT_READS`) are read by the core but no page renders
  them.
- Platform team: platform staff work as a team on `/platform/team`, the one platform
  page that lists staff, and never tenant members. It lists everyone who holds a
  platform role and where each grant comes from: declared in configuration
  (`CONSOLE_PLATFORM_ADMIN_EMAILS`), managed by the identity provider, or granted in
  the console. Only a console grant changes here. A team manager adds a person by
  email with a role, changes it and revokes it by typing the address again, and only
  for a role whose permissions they hold themselves. Beside the built-in roles, the
  team defines custom ones from the permission matrix on `/platform/roles`, again
  only within the permissions each editor holds. The instance always keeps an
  `admin:platform`. The person receives a notice with the sign-in link and no tenant
  name, and gets the role at their first sign-in with that verified address.
- Platform audit: `/platform/audit` reads the platform journal, every act on a
  tenant, the team or a role, with the address of who acted read at that moment,
  and exports it as CSV. It writes nothing: the journal stays append-only.
- Plugins: out-of-process programs extend the console itself. A platform plugin
  serves the whole instance from the platform pages. A tenant plugin is offered by
  the platform and enabled by each tenant owner, and serves only the tenants that
  enabled it. Plugin pages render inside the console shell, with their own
  navigation, behind permissions granted to console roles. A plugin can keep its own
  data, receive the console's change events, render blocks in console pages, and,
  for a platform plugin, run declared tenancy commands under its own actor. Plugins
  extend the control plane, never an application
  ([Plugins](development/plugins.md)).

## Invariants

- The console sends identifiers, names, slugs, roles and statuses, never
  application content. Sync state and logs hold identifiers and error codes
  only, never emails.
- Revocation is suspension. Suspending or deleting something in the console is
  a PUT with `status: suspended` in every application. Nothing is deleted
  remotely.
- Applications are declared in configuration (`CONSOLE_APPS` and
  `CONSOLE_APP_<ID>_*`), not through a registration API. Every field has a
  default and a validation rule.
- The contract is the only integration surface. Application-specific behavior
  lives in configuration and adapters, never in core packages, which keep
  depending on the standard library only.
- One unreachable or incompatible application never hides or blocks the
  others.
- A transient failure is retried with backoff. A rejected write is recorded on
  the tenant, and the next full pass retries it.
- No application data ever reaches a plugin. A plugin receives identifiers,
  names, slugs, roles and statuses from the console, like an application does.
- A plugin never receives the console's credentials, its environment, or access
  to a core table. It owns one database role and one schema, and reads the core
  only through the frozen views of `plugin_api_v1`, which expose no email,
  display name or locale.
- A tenant plugin is off for a tenant until that tenant enables it. Its pages,
  settings, events and views reach the tenants that enabled it only.
- Plugin processes are started by the server, which also delivers their events,
  by the purge worker to notify a tenant purge, by `console plugins offer` to
  tell withdrawn tenants, and by `console plugins uninstall` to call the
  plugin's uninstall hook. No other job starts a plugin.

## Foundations

The control plane rests on the console's tenancy model, row-level security,
audit trail, change publication feed, resource lifecycle and authentication
through direct OAuth/OIDC providers. The change feed drives outbound
provisioning, and every remote write derives from the console's own state.

The console also serves App Covenant itself. In `standalone` mode it owns its
tenancy writes and administers them in its own pages. In `managed` mode a
higher control plane, such as billing or onboarding, owns some resource
families and writes them through the console's provisioning API. In both modes
the console is the control plane of the applications it declares: what it
receives from above, it propagates below.

## Non-goals

- No request proxy, gateway or relay of application traffic.
- No identity provider management. The console does not create passwords or
  register OIDC clients in an identity provider. Each application signs its
  users in itself.
- No demo stack in this repository.
- No billing, payment, or display of spend.
- No impersonation of a user inside an application.
- No editing of an application's business settings from the console beyond
  the resources of the contract. Deep links hand the user over to the
  application.

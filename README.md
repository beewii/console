# Beewii Console

The Beewii console is the out-of-band control plane of the Beewii
applications. People administer tenants, organizations, teams, members and
rights in one place. The console then configures every application that
implements App Covenant through idempotent PUTs over mTLS and observes it
through its event feed. It is never on an application's data path: when the
console is down, applications keep serving their users. See [Vision](docs/vision.md)
for the intent and [Roadmap](docs/roadmap.md) for the planned slices.

It is a server-first Go application with a Cobra CLI, PostgreSQL row-level
security, tenant and organization provisioning, direct OAuth/OpenID Connect
authentication, templ and HTMX pages, Tailwind CSS, HTTP safety middleware,
and one explicit CI pipeline.

A tenant is the customer, configuration, and isolation boundary. An
organization is a workspace inside one tenant. Accounts, organizations, and
memberships are tenant-scoped. Provider identities belong to a minimal global
principal, and browser sessions are global records bound to one exact hostname.
Authorization has two orthogonal axes: a tenant role (`owner`, `member`)
supervises the tenant without reading any organization's contents, and an
organization role (`owner`, `admin`, `member`) applies inside one organization.
Every tenancy change is recorded in an append-only audit trail. No billing,
tenant-specific identity provider or background-job abstraction is included.
Scheduled resource deletion requires retention and an explicit export receipt
before the worker purges data; see [Resource lifecycle](docs/resource-lifecycle.md).
In standalone mode a tenant is offboarded without SQL: an administrator schedules or
cancels the deletion in the browser, and an operator exports and confirms from the
command line.

## Local development

Requirements are Go 1.27.3, Node.js 24, Docker with Compose, Bash, and Make.

```sh
make setup
make dev
```

`make dev` recreates generated assets, starts PostgreSQL and Mailpit, ensures
the four development database roles, applies migrations, and starts the HTTP
server, Tailwind watcher, and access-email worker. It deliberately provisions
no tenant: the first standalone journey uses the platform console. Set
`CONSOLE_DEV_PLATFORM_ADMIN_EMAIL` to the verified email returned by a local
provider, sign in at the base URL, then create the first tenant and owner. Each
new standalone tenant starts with one active `home` organization named `Home`;
the first owner receives `tenant:owner` and an active `org:owner` membership.
When the platform administrator uses their own verified email as that owner,
the account is linked to the current principal immediately and the tenant is
available from the existing selector without another authentication. This
does not derive tenant permissions from `admin:platform`; the roles remain
independent. The access email is queued in both the self-owned and invited-owner
flows.
`.localhost` and all its descendants resolve to the loopback address in modern
browsers and operating systems.

| Service | URL |
|---|---|
| Shared application and OIDC callbacks | <http://localhost:8080> |
| Mailpit | <http://localhost:8025> |

For GitHub development, register exactly
`http://localhost:8080/oauth/github/callback`. Google uses
`/oidc/google/callback`; generic OIDC uses `/oidc/callback`. Direct GitHub and
Google providers are rejected in production. See
[Authentication](docs/authentication.md).

`make setup` and `make dev` create `.env` from `.env.dist` only when it is
missing. The Go process never reads `.env`; outside Make, inject `CONSOLE_*`
variables with the shell, orchestrator, or secret manager.

## Commands and verification

```sh
go run ./cmd/console serve
go run ./cmd/console worker
go run ./cmd/console migrate up
go run ./cmd/console migrate down
go run ./cmd/console migrate down --all
go run ./cmd/console migrate version

go run ./cmd/console provision ensure \
  --tenant-id 00000000-0000-0000-0000-000000000101 \
  --tenant-slug demo --tenant-name "Demo tenant" \
  --domain demo.localhost \
  --organization-id 00000000-0000-0000-0000-000000000102 \
  --organization-slug main --organization-name "Main organization"

go run ./cmd/console version
```

The optional member group requires `--member-id`, `--member-email`, and
`--member-display-name` together. `--member-tenant-role` and
`--member-organization-role` both default to `owner`: nothing else can appoint
the first tenant owner, and without one the tenant console has no reachable
route. The command uses `CONSOLE_PROVISIONING_DATABASE_URL`, composes the same
ensure use cases as the JSON API, and never prints email or display name.

Common Make targets:

```sh
make tools
make up
make roles
make down
make generate
make proto
make proto-check
make plugins
make plugin-example
make assets
make fmt
make vet
make lint
make architecture
make test
make test-integration
make test-contract COVENANT_DIR=../app-covenant
make build
make docker-build
make verify
make release RELEASE=patch
```

`make proto` regenerates the plugin SDK gRPC code in `pkg/pluginsdk/pluginv1`
with buf and the pinned protoc plugins; no system `protoc` is needed.
`make proto-check`, part of `make verify`, fails when the committed code is
stale. The SDK is a nested module, so `fmt`, `vet`, `lint`, `vuln` and `test`
run in it too, and `make architecture` also runs `scripts/check-pluginsdk.sh`:
the SDK depends on no root package, shares the root Go version and plugin
stack, carries the Apache-2.0 SPDX header on every hand-written source, its
proto declares no option such as `go_package`, and its generated code names
no module path.

`make plugins` builds every bundled plugin under `plugins/` into
`bin/plugins/`; `make build` and `make verify` run it, and `make dev` rebuilds
the plugins and restarts `serve` after any Go, module or `pkg/pluginsdk/`
change, since bundled plugins may import `internal/`. `make plugins` also
removes every other file from `bin/plugins`, which holds bundled plugins only.
`.env.dist` points `CONSOLE_PLUGINS_DIR` at `bin/plugins`; an existing `.env`
needs `CONSOLE_PLUGINS_DIR=./bin/plugins` added by hand. A Dependabot update of
the protobuf generators needs `make proto` committed on its branch. The image
builds the same plugins into `/plugins`, owned by root and read-only (`0555`),
and sets `CONSOLE_PLUGINS_DIR=/plugins`: the `nonroot` user runs them but
cannot change them. Set `CONSOLE_PLUGINS_DIR` to an empty value to disable
them. Plugins extend the console only and never receive application data. The
tenant console lists the loaded plugins at `/admin/plugins`, and a plugin with
pages opens at `/plugins/<name>/` for the tenant owner (`manage_plugins`); the
bundled `example` shows a greeting setting and a write-only token, which needs
`CONSOLE_PLUGINS_SECRET_KEY`. See [Plugins](docs/plugins.md).

`make test-integration` owns an isolated `postgres-test` Compose service with a
tmpfs data directory and fixed test-only roles. It always removes the service.
The integration packages share that database, so they run one at a time. There
`console` is a superuser, which row security never binds, so a second service,
`postgres-test-restricted`, runs the same migrations under the production owner for
the `TestRestrictedOwner` tests. The
`internal/cli` resilience test runs the real application sync worker against a
controlled mTLS App Covenant server: the application keeps its state while the
worker is stopped, a member added meanwhile stays pending and arrives after the
restart, a later member arrives through the change feed alone, the console's
own writes are never taken for drift, and a change made in the application is
flagged and reconciled.
`make verify` includes this gate, so Docker is an explicit verification
dependency. The GitHub Actions jobs call the same repository targets, except
that the `image` job builds the same Dockerfile through Buildx to use its cache.

CI keeps one cache per job for the Go modules, `.tmp/go-build` and
`.tmp/staticcheck`, keyed on the Go version and both `go.sum` files, and the BuildKit
layers of the image in the GitHub Actions cache. Tests that depend on something
outside the Go test cache, such as a database, must pass `-count=1` to keep
running against a restored cache.

## Release

`make release RELEASE=patch` (or `minor`, `major`, or an explicit
`vX.Y.Z[-prerelease]`) runs `scripts/release.sh`. On a `main` without
uncommitted changes and equal to `origin/main`, it computes the next version
from the latest stable `vX.Y.Z` tag, refuses a version that is not greater or
already exists, asks for confirmation (`RELEASE_YES=1` skips it), then pushes
two annotated tags on the same commit atomically: `vX.Y.Z` for the
application and `pkg/pluginsdk/vX.Y.Z`, so that third-party plugins can
`go get` the SDK at that version. A v2 or later release needs the SDK module
path to end in `/v2` first.

The `vX.Y.Z` tag starts the [release workflow](.github/workflows/release.yaml).
It checks that the tag points to a commit of `main`, builds the image with the
version, commit and date of the tag, scans it like the `image` CI job, and
only then pushes it to `ghcr.io/beewii/console` with provenance and SBOM
attestations, and with a GitHub build attestation that anyone can check with
`gh attestation verify oci://ghcr.io/beewii/console:1.4.2 -R beewii/console`. The
CycloneDX SBOM is also uploaded as a workflow artifact. A release `v1.4.2` is
tagged `1.4.2`, `1.4`, `1` and `latest`; a `v0` release gets no major tag, and
a prerelease only its exact version. The image is public:
`docker pull ghcr.io/beewii/console:1.4.2`. GHCR creates a new package as
private, so set its visibility to public once, in the package settings, after
the first release. Deploy it with `CONSOLE_SOURCE_URL` set to the source of the tag, such as
`https://github.com/beewii/console/tree/v1.4.2`.

## Architecture

```text
cmd/console/                                  entry point
internal/core/auth/                           tenant accounts, provider flows, handoffs, sessions
internal/core/platform/                       standalone tenant lifecycle
internal/core/accessmail/                     bounded access-email delivery
internal/core/tenancy/                        tenants, domains, organizations, memberships, teams
internal/core/appsync/                        declared applications controlled out of band
internal/adapter/driven/persistence/          pgx stores, tenant transactions, embedded migrations
internal/adapter/driven/github/               direct GitHub OAuth adapter
internal/adapter/driven/oidc/                 Google and generic OIDC adapter
internal/adapter/driven/smtp/                 informational access email
internal/adapter/driven/appcovenant/          outbound mTLS App Covenant client
internal/adapter/driven/pluginhost/           plugin processes started by serve
internal/adapter/driving/http/                public host routing and server-rendered pages
internal/adapter/driving/http/ui/             user and administrator shells, application components
internal/adapter/driving/provisioning/        mTLS JSON control plane
internal/cli/                                 commands, composition, and coordinated lifecycle
internal/config/                              CONSOLE_* configuration
internal/i18n/                                embedded message catalogs and language negotiation
pkg/pluginsdk/                                plugin SDK, a nested Apache-2.0 module
plugins/                                      bundled plugins, AGPL package main
assets/                                       embedded CSS, fonts, HTMX, shadcn-templ bundle, console.js
docs/                                         extension and operational guidance
```

Core contexts do not import each other. HTTP, CLI, and persistence compose them
through narrow consumer-owned contracts. `make architecture` enforces that
core code imports only the standard library and packages from its own bounded
context.

Every tenant-scoped store operation begins a pgx transaction, calls
`set_config('app.tenant_id', tenantID, true)`, performs its reads or writes,
then commits or rolls back. The value is transaction-local and cannot leak to
a reused pooled connection. PostgreSQL enables and forces RLS on accounts,
organizations, memberships, teams, team memberships, and tenant audit events. Missing context denies
access. Global identity tables are reached through narrow principal-scoped
functions and never expose organization data.

## Public host routing

Host dispatch happens before session authentication:

- the hostname in `CONSOLE_BASE_URL` is the shared application and callback origin;
- an active `tenant_domains` row identifies a tenant host;
- malformed, unknown, suspended-tenant, and suspended-domain hosts receive the
  same 404 response;
- health, assets, and the shadcn-templ script remain globally reachable.

Resolutions are memoized for `CONSOLE_TENANT_CACHE_TTL`, unknown hostnames
included, so a request flood cannot turn into one query per request. A
provisioning change becomes visible after at most that window.

Tenant routes:

| Route | Purpose |
|---|---|
| `GET /` | redirect to sign-in or the zero/one/many organization outcome |
| `GET /sign-in` | list configured instance-wide providers |
| `POST /sign-in/{provider}` | create a hostname-bound sign-in start |
| `GET /auth/complete` | consume a one-minute browser-bound handoff |
| `POST /sign-out` | delete the tenant session and optionally end the provider session |
| `GET /organizations` | choose from active accessible organizations |
| `GET /o/{organizationSlug}/` | authenticated organization landing page |
| `GET` and `POST /o/{organizationSlug}/members` | organization member list and changes, for `org:owner` and `org:admin` |
| `GET` and `POST /o/{organizationSlug}/teams`, `/teams/{teamSlug}`, plus `POST .../status`, `.../delete`, `.../members` and `.../members/{userID}/delete` | flat teams of organization members, for `org:owner` and `org:admin` |
| `GET /admin` | tenant console: organizations, for `tenant:owner` |
| `GET` and `POST /admin/organizations` and `/admin/organizations/{organizationSlug}/status` | create and suspend organizations |
| `GET` and `POST /admin/organizations/{organizationSlug}/members` | supervise one organization's memberships |
| `GET` and `POST /admin/accounts`, plus `POST /admin/accounts/{userID}/status` and `/role` | pre-provision accounts, lifecycle, and tenant role |
| `GET /admin/audit` | append-only tenancy audit trail |

The tenant console never reads an organization's contents. `GET /o/{slug}/`
requires an active membership, so a `tenant:owner` without one gets the same
404 as anybody else; granting itself a membership is how it gains access, and
that grant appears in the audit trail. The standalone bootstrap grants only the
first owner access to `Home`; because it is then the account's sole accessible
organization, `GET /` redirects directly to `/o/home/`. Standalone enables
console writes by default; managed defaults to control-plane writes and never
creates an implicit organization or membership. `CONSOLE_RESOURCE_OWNERSHIP`
overrides ownership by resource type; reads and the audit trail remain available.

Teams group members of one organization. They are flat, carry no roles and
grant no access by themselves; `manage_teams` (held by `org:owner` and
`org:admin`) manages them. A team membership requires the account's
organization membership in the same organization, whatever its status, and
removing that membership removes the account from its teams with one
`team_membership.deleted` fact per team. Suspension never cascades. A team can
be deleted only once it has no members. The `team` and `team_membership`
ownership keys are independent; neither enables platform administration.

An `admin:platform` may supply their own verified principal email as the first
owner during standalone tenant creation. That exact account is linked at
creation and appears immediately in `GET /tenants`; a different owner email
stays unlinked until a provider returns that verified email. Platform authority
alone still grants no tenant or organization access.

The base origin also serves `GET /tenants`, tenant selection, the invisible
`GET /oidc/continue` bridge, generic `GET /oidc/callback`, and the
development-only Google and GitHub callbacks. The bridge atomically consumes
the sign-in start, sets the base-origin browser binding, and immediately
redirects to the configured provider. When local administration is enabled, the base origin serves
the administrator shell under `/platform` (see [Console shells](#console-shells)). Every
initiating host, including the base origin, consumes its own handoff and
creates its own hostname-bound session. Redirect origins use configuration,
never raw `Host`.

## Console shells

The interface follows the design "BeeWii Console - UX des deux shells" on the
BeeWii design system (`assets/css/beewii.css`, self-hosted fonts in
`assets/fonts/`). The theme follows the operating system's light or dark
setting until the viewer chooses Light or Dark in the account menu or under
the sign-in card. `POST /theme` stores the choice in the per-browser
`console_theme` cookie (not account data, no session needed), and the layout
renders it as `data-theme` on the html element, so the first paint already has
the chosen colors. The content security policy refuses inline style attributes, so the
pages use classes only.

The interface and the access email are available in English, French, and
Spanish. Each request resolves its language once, in this order: on a page
that requires a session, the signed-in account's locale (`users.locale`); then
the `console_locale` cookie set by the language switch next to the theme
switch (`POST /locale`), the `Accept-Language` header, then
`CONSOLE_DEFAULT_LOCALE`. A stored account tag the console does not offer,
such as `pt-BR`, is kept and served in the closest supported language (`en-GB`
renders English, `es-419` Spanish), or in `CONSOLE_DEFAULT_LOCALE` when none
is close; the cookie and `Accept-Language` apply only to an account without a
stored locale. `POST /locale` always sets the cookie;
while signed in it also stores the choice on the account
(`SetOwnLocale`: an `account.updated` audit record and a `member.updated.v1`
event in the same transaction, nothing on the same value), whatever the
ownership of the member family, so every App Covenant `0.1.0-draft.3`
application follows it. Signed out, it stays cookie only.
Responses carry `Content-Language` and `Vary: Accept-Language, Cookie`. The
access email uses `CONSOLE_DEFAULT_LOCALE`. Logs, the CLI, and the
provisioning API stay in English. Templates and handlers reference stable
message keys, never literal copy. English (`internal/i18n/locales/en.json`)
is the source catalog; to add a language, copy it to
`internal/i18n/locales/<tag>.json`, named after the canonical BCP 47 tag, and
translate every value. It is discovered, offered in the switch, and
negotiated without code changes; tests fail on a missing or unused key or a
changed formatting verb.

The user shell runs on tenant hosts and calls the tenant a workspace:

| Route | Who | Page |
|---|---|---|
| `/` | everyone | home: launcher, what the role should handle, the viewer's access |
| `/admin` | tenant owner | overview: figures, queue, owners, recent activity |
| `/admin/accounts`, `/admin/accounts/{userID}` | tenant owner | people (filters, bulk actions), person (access, sign-in, resend access email, suspension with impact) |
| `/admin/accounts/new` | tenant owner | Add people: addresses, access, review, per-person result |
| `/admin/organizations`, `/admin/organizations/{slug}/members` | tenant owner | organizations with composition; one organization, join as owner |
| `/admin/access` | tenant owner | people by organizations matrix |
| `/admin/audit` | tenant owner | activity in sentences, filtered by kind and person |
| `/admin/applications` | tenant owner | applications and their settings links per organization |
| `/admin/settings` | tenant owner | the tenant's record: edit its name, legal name, country and registration number; read its reference, address and domains; manage contacts |
| `/o/{slug}/overview`, `/members`, `/members/{userID}`, `/members/new`, `/teams`, `/activity` | organization owner or admin | organization pages; add member by exact address |
| `/account/access`, `/account` | everyone | why each organization and application is open; profile |
| `/search?q=` | everyone | people the viewer manages, for the Ctrl K dialog |

The administrator shell runs on the base host under `/platform` with the
`admin:platform` permission in standalone mode: Operations (`/platform`),
Tenants (`/platform/tenants`, with views and search), a tenant page with tabs,
the record form (`/platform/tenants/{id}/edit`), Create tenant
(`/platform/tenants/new`), and Applications. Creation goes through server-rendered
steps: identity, with a live address check and a slug suggested from the name; first
owner and up to three contacts; address; review. Values travel between steps in POST
bodies and nothing is stored before the last one, which writes everything in one
transaction. Suspending a tenant requires typing its slug, and suspending a domain its
hostname. Both shells are sidebar layouts collapsible with Ctrl B; Ctrl K opens search.

An owner hands a tenant over in two steps. They appoint another owner from that person's
page, then remove their own role from their own page, which offers this only while
another active owner exists and returns them to `/`. The last-owner guard in the store
still decides. A tenant owner appoints an organization's owner from
`/admin/organizations/{slug}/members`.

The access email of an account that never signed in can be sent again from the person
page or, for a contact, from the tenant's Contacts tab. A resend is not written to the
tenant audit, whose account events are published to the applications as member
changes.

A tenant's contacts are every owner and each account designated under a closed list of
functions (`administrative`, `technical`, `security`, `privacy`). The Contacts tab,
`/platform/tenants/{id}/contacts`, is the one platform page that names people; each
opening is recorded with the read, and an act on any other account answers 404. From it
the administrator adds a contact or an owner, which recovers a tenant with none, changes
functions, suspends a contact except the last active owner, and resends the access
email. They correct an address only until that person signs in. Replacing someone who
has signed in takes adding an owner and suspending the old one. Their own address is
refused. These forms follow the `member` resource. Each act enters the tenant journal
under `urn:console:actor:platform`, and owners who have signed in receive a notice with
no detail. A tenant owner manages contacts in `/admin/settings`, and changes another
person's name and address on their page, never their own; a new address removes that
person's access until they sign in with it.

Each tenant has a record, whichever path created it: a generated, immutable
reference such as `BW-2026-00042`, the name, and optional legal name, country,
registration number and external reference. Both shells edit it, except that the
external reference belongs to the operator and the tenant owner never sees it. Only
a new name reaches applications; the rest stays in the console, so editing it moves
neither the ETag nor the change feed. Lists and search find a tenant by its
reference. The tenant owner reads the platform's acts in `/admin/audit` under
`urn:console:actor:platform`, including the tenant's creation. The tenant page shows
whether owners can reach the tenant as a state (`active`, `never_signed_in`,
`no_active_owner`), which migration `000023_tenant_record` reads one tenant at a
time, never who they are. A tenant whose owners never came and have no access
email on its way needs attention, even once that email's record has reached its
retention.

## Application registry

The console declares the applications it controls out of band through
`CONSOLE_APPS` and the `CONSOLE_APP_<ID>_*` variables (see `.env.dist`). This
is the one place the console reads configuration names that are only known at
runtime; every field still has a default and a validation rule. Declared
applications require `CONSOLE_APPSYNC_CLIENT_CERT_FILE`, `_CLIENT_KEY_FILE`
and `_CA_FILE`. `/platform/applications` lists each application with its
status (`reachable`, `unhealthy`, `incompatible` or `unreachable`, with a fixed
code), contract version, capabilities, and write authority per resource
family. They are read over mutual TLS 1.3 when the page loads, within
`CONSOLE_APPSYNC_TIMEOUT` per application and 20 seconds for the whole page,
below the public server's 30-second write timeout. Nothing is stored, and an
unreachable application never hides the others. The page belongs to the
platform pages, so it exists only with local administration; otherwise
`serve` logs that the declared applications are not listed.

Each application also has its own page, `/platform/applications/{appID}`,
with its contract, capabilities, write authority per family, the service
bindings the console writes to it, and where each tenant stands in it. The
other platform pages reuse the last read for up to 30 seconds; an unreachable
application raises a banner on every platform page.

A tenant's page, `/platform/tenants/{tenantID}`, shows its identity, domains,
lifecycle (created, provisioned, observed, invited), contacts on their own tab with
their sign-in dates, a follow-up tab, provisioning per application, and platform
activity. The follow-up tab and the tenant list count active, suspended and
never-signed-in accounts and organizations, and show the last sign-in, naming nobody.
No page names another member or an organization, or shows quotas or content. The core
still reads
`CONSOLE_APP_<ID>_SUPPORT_READS` for a future support mode, but no page
renders them.

On a tenant host, in both deployment modes, the home page `/` is the
launcher: one tile per declared application with its status for the tenant,
read from the console's own sync records (`ready`, `pending` until the first
successful sync, `updating` while drift is reconciled, or `error <code>`,
which keeps the link). A tile opens the application in a new tab on
`<slug>.<application public host>` at `CONSOLE_APP_<ID>_LAUNCH_PATH`; the
console is not involved afterwards. Tenant owners find each application's
`CONSOLE_APP_<ID>_SETTINGS_LINKS` deep links, per organization, on
`/admin/applications`. If the sync records cannot be read, the home shows a
notice instead of the launcher. `/o/{organizationSlug}/` now leads an
organization manager to its overview and anyone else to the home. A tenant
created on the platform without a console domain gets
`<slug>.<base URL hostname>`, so every owner has a tenant host and a launcher.

The worker reconciles every console tenant into each declared application, in
both deployment modes, with the provisioner role: the tenant, one domain
`<slug>.<application public host>`, its service bindings, its organizations,
members, organization memberships, teams and team memberships, as idempotent
PUTs over mutual TLS. An application that declares
`CONSOLE_APP_<ID>_BINDINGS` gets one App Covenant
[service binding](docs/gateway.md) per target and tenant
(`/v1/tenants/{tenantID}/service-bindings/{targetID}`): the endpoint
`<scheme>://<slug>.<target public host>[:port]<CONSOLE_APP_<TARGET>_API_PATH>`,
the audience `CONSOLE_APP_<TARGET>_AUDIENCE`, and a status suspended whenever
the tenant or its host is. A binding removed from the configuration is
suspended while the application keeps at least one; removing the last one
leaves it as it was, which is harmless since a binding grants no right. See
[Gateway](docs/gateway.md) and its
[implementation plan](docs/implement_gateway.md).
It runs a full pass at start and every `CONSOLE_APPSYNC_FULL_INTERVAL`, and
between passes follows the change publication feed from a cursor stored per
application (migration `000018_app_sync`). Suspension and deletion are always
sent as `status: suspended`; a membership, team or team membership removed in
the console is found in the application's lists and suspended there, as is
the previous incarnation of a purged tenant whose UUID is provisioned again.
Identities are never sent, and logs carry identifiers and codes, never emails.
Network errors, `429`, `5xx` and `parent_not_found` back off from 2 to 60
seconds; other rejections are recorded on the tenant and retried by the next
full pass. A tenant that fails transiently is retried on its own backoff while
the other tenants and newer changes go on; a failure of the whole application
stops the pass, which then resumes where it stopped. Only one worker syncs an application at a time:
another `worker` process waits on a PostgreSQL session lock, on one dedicated
provisioner connection per declared application outside the pool, and takes over
when the first stops, after `CONSOLE_APPSYNC_TIMEOUT` plus three seconds.
A `429` is retried in place after its `Retry-After` before the pass stops. A
slug change suspends the previous application hostnames. Deleting a tenant's
last console domain suspends its application host; a tenant that never had a
console domain keeps an active one. Content errors without a response status, such as an invalid list
page, are rejections too, so one tenant never blocks an application. The
tenant list and tenant page show each tenant's last outcome per application:
`Ready`, `Synced HH:MM UTC, not observed yet`, `Drift`, `Pending`, or
`Error <code>`, followed by the last event read back from the application. A purge waits
until every application that received the tenant has its suspension; see
[Resource lifecycle](docs/resource-lifecycle.md).

The same worker observes each application's event feed under the same lease,
from a cursor stored per application (migration `000019_app_observation`),
every `CONSOLE_APPSYNC_POLL_INTERVAL`. Per tenant it keeps the last event's
type and time and when it was observed, never an event's content. Every write
carries a request ID the console issued, which the application stamps on the
resulting event; an event with another request ID is a change the console did
not make. The tenant then shows `Drift` and is reconciled at once, and the drift
ends when that succeeds. Request IDs live in the worker's memory, so after a
restart or a lease moving to another worker the events of earlier writes read
as external once. A tenant is ready in an application once its last
successful sync completed after observation last restarted and the observer
has caught up with the feed past that completion. The launcher shows `ready`
only then; an event the application has not published yet may still arrive. Writes to an application wait until its event cursor is
captured, so their events are always read.
An expired cursor resumes from the current end of the feed and triggers a
full pass, which reconciles whatever changed while it was not observed.

An application whose manifest declares `0.1.0-draft.3` (or a later draft or
release of `0.1`) also receives each member's `locale`, omitted when empty;
one on draft.2 is neither written a locale nor read for one. For those
applications the worker follows App Covenant's instance-written locale:

- Every member PUT carries `If-Match` with the ETag recorded for the
  console's last write of that member to that application (migration
  `000021_member_sync_etags`, identifiers and opaque ETags only), and the
  returned ETag is recorded in the same step.
- A member event with the console's request ID or that recorded ETag is its
  own write. Any other member event is read back: equal to the desired
  member, its ETag is recorded as the console's; different only by `locale`,
  the person chose a language there, and the console adopts it
  (`AdoptMemberLocale`, audited under `urn:console:app:<id>`), which
  publishes a member change that every other draft.3 application then
  receives through the change feed, never back to the one that made the
  choice. Any other difference is drift, reconciled as above.
- A `412 precondition_failed` is read back and the same rule applied before
  writing again, so a concurrent choice in the application is adopted rather
  than overwritten. A member PUT that got no response is sent again with the
  same body, condition and request ID before anything else for that member,
  and that member's events wait meanwhile: the event cursor does not move
  past them. Any other refusal, such as `409`, is recorded on the tenant like
  any rejected write and leaves the adopted value in place.

Applications keep a suspended resource's slug or email reserved, as App
Covenant requires. Reusing, in the console, the slug of a deleted team, or the
slug or email of a purged tenant, organization or member, or a tenant slug
another tenant used before, makes that write fail with `Error conflict` in
every application that still holds the old resource. To recover, give the new
resource another slug or email in the console; the next pass succeeds.

The shared layout mounts `@components.Scripts()` exactly once and serves the
matching shadcn-templ bundle from `/assets/js/`, built by `make assets`. Edit `.templ` and
`assets/css/globals.css`, then use repository generation targets; do not edit
generated templ or compiled CSS.

## Database roles and configuration

The database role names are fixed:

- `console` owns and runs migrations, and should be `NOSUPERUSER NOBYPASSRLS`, so
  that forced row security also binds what it runs. Migration
  `000025_principal_accounts` gives it one exception: reading and attaching accounts
  across tenants, which the functions behind sign-in and orphan maintenance need;
- `console_app` runs the public data plane and is `NOBYPASSRLS`;
- `console_provisioner` runs the control plane and CLI and is `NOBYPASSRLS`;
- `console_webhook` runs managed delivery and is `NOBYPASSRLS`, without access
  to accounts, sessions or public application data.

The migration history starts with this repository. Migrations `000004` to
`000017` name the `console*` roles directly; no database was ever migrated
with the template's earlier role names, so no upgrade migration exists for
them. A database created from the template must be recreated.

Roles are a deployment prerequisite, not a migration step. Migration `000004`
aborts when any of the three roles is missing, so create them and their
credentials before running migrations, in every environment including a fresh
install. The migration grants minimum table/function privileges; it does not
create credentials. Migration `000011` additionally requires the fourth role;
create it with CONNECT on the database and USAGE on public before upgrading.
Production configuration requires four distinct PostgreSQL usernames and
`sslmode=verify-full` on all four URLs. Principal account resolution uses hardened,
fixed-search-path functions that are not executable by `PUBLIC`.

`scripts/postgres/ensure-roles.dev.sql` covers local development only: it sets
well-known passwords published in this repository and resets them on every run.
`make dev` applies it through Compose. Production creates the roles with real
credentials by another means.

Important variables:

| Variable | Default |
|---|---|
| `CONSOLE_HTTP_ADDRESS` | `:8080` |
| `CONSOLE_DATABASE_URL` | local `console_app` URL |
| `CONSOLE_DATABASE_MIGRATION_URL` | local `console` owner URL |
| `CONSOLE_PROVISIONING_DATABASE_URL` | local `console_provisioner` URL |
| `CONSOLE_DATABASE_MAX_CONNS` | `0` (pgx default) |
| `CONSOLE_DATABASE_AUTO_MIGRATE` | `true` |
| `CONSOLE_DELETION_RETENTION` | `720h`; one second through 3650 days, fixed at deletion |
| `CONSOLE_PURGE_POLL_INTERVAL` | `1m`; one second through one hour |
| `CONSOLE_DEPLOYMENT_MODE` | `standalone` (`standalone` or `managed`) |
| `CONSOLE_RESOURCE_OWNERSHIP` | empty; comma-separated `resource:local` or `resource:control_plane` overrides |
| `CONSOLE_BASE_URL` | `http://localhost:8080` |
| `CONSOLE_SOURCE_URL` | empty; development only, otherwise an absolute https URL of at most 2048 characters |
| `CONSOLE_SESSION_TTL` | `336h` |
| `CONSOLE_TENANT_CACHE_TTL` | `5s` (`0` disables, maximum `1m`) |
| `CONSOLE_DEFAULT_LOCALE` | `en`; must name a catalog in `internal/i18n/locales` |
| `CONSOLE_PLUGINS_DIR` | empty (plugins disabled) |
| `CONSOLE_PLUGINS_START_TIMEOUT` | `10s`; one second through two minutes |
| `CONSOLE_PLUGINS_RESTART_COOLDOWN` | `30s`; one second through one hour |
| `CONSOLE_PLUGINS_MEM_LIMIT` | empty, or a `GOMEMLIMIT` size such as `512MiB` |
| `CONSOLE_PLUGINS_SECRET_KEY` | empty (plugin secrets refused), or standard base64 of 32 bytes |
| `CONSOLE_AUTH_OIDC_PLATFORM_PERMISSIONS_CLAIM` | `permissions` |
| `CONSOLE_DEV_PLATFORM_ADMIN_EMAIL` | empty; development only |
| `CONSOLE_AUTH_REQUEST_TTL` | `10m` |
| `CONSOLE_AUTH_HANDOFF_TTL` | `1m` (maximum one minute) |
| `CONSOLE_AUTH_DISCOVERY_TIMEOUT` | `10s` |
| `CONSOLE_AUTH_PROVIDER_TIMEOUT` | `15s` |
| `CONSOLE_AUTH_RATE_LIMIT_PER_CLIENT` | `30` per tenant, client, and minute |
| `CONSOLE_AUTH_RATE_LIMIT_GLOBAL` | `6000` per tenant and minute |
| `CONSOLE_TRUSTED_PROXIES` | empty (direct exposure, forwarding headers ignored) |
| `CONSOLE_PROVISIONING_HTTP_ADDRESS` | empty (listener disabled) |
| `CONSOLE_SMTP_ADDRESS` | `localhost:1025` |
| `CONSOLE_WORKER_MAX_ATTEMPTS` | `5` |
| `CONSOLE_ACCESS_EMAIL_RETENTION` | `720h` |
| `CONSOLE_PRIVACY_NOTICE_URL` | empty; an `https` URL shown at sign-in and in every email |
| `CONSOLE_ORPHAN_PRINCIPAL_RETENTION` | `720h` |
| `CONSOLE_APPS` | empty; declared application IDs, see `.env.dist` |
| `CONSOLE_APPSYNC_TIMEOUT` | `10s`; one second through one minute |
| `CONSOLE_APPSYNC_POLL_INTERVAL` | `2s`; 100ms through one minute |
| `CONSOLE_APPSYNC_FULL_INTERVAL` | `5m`; one minute through 24 hours, above the poll interval |

Provider variables are listed in `.env.dist`. Empty complete credential sets
disable providers; partial sets fail startup. Production requires HTTPS for
the base URL and OIDC issuer, permits only generic OIDC, requires four distinct
PostgreSQL usernames, requires `sslmode=verify-full` on all database URLs, and
requires `CONSOLE_SMTP_STARTTLS=true` when SMTP credentials are set.

## Provisioning API and mTLS

The common provisioning contract and independent harness now live in
[App Covenant](https://github.com/beewii/app-covenant), a public repository in
the Beewii organization. The local sibling directory is `../app-covenant`.
Its `0.1.0-draft.3` contract remains a draft; supported capabilities are verified
by the applicable conformance profile.

`make test-contract COVENANT_DIR=../app-covenant` builds that directory's harness
and starts a real managed instance with temporary mTLS certificates and a
separate Compose project using an ephemeral PostgreSQL port. It requires
Docker Compose, OpenSSL, curl, and setsid. Readiness is bounded; exit, error,
and interruption clean up the process, certificates, and Compose resources.
The technical integration test verifies the five tenancy writes, durable values,
unchanged timestamps on retries, conflicts, and tenant isolation. Separately,
it runs the `provisioning` profile scenarios S-01-S-13 with all certificate
variants and a second authorized URI for rate-limit checks. Every applicable
provisioning assertion
must pass and the harness must exit with code 0. Nonconformance, blocked
coverage, transport failures and invalid reports fail the target. The full
report is retained in `.tmp/contract-report.json`. Fixtures use disposable data
and are removed after the run.

Deferred assertions concern GET, ETag and event capabilities or observations
unavailable to the black-box runner. PostgreSQL tests additionally check rejected
writes without mutation, stable timestamps and owner protection across concurrent
provisioning and console writes. The `provisioning` profile verifies only the
runner's applicable assertions;
full contract behavior requires application tests. Application extensions do
not become part of the common contract through this integration.

The [CI workflow](.github/workflows/ci.yaml) runs four independent jobs in parallel:
`checks`, `integration`, `contract` and `image`, which builds and scans the production
image. One failure hides no other result. The `contract` job checks out App Covenant at
immutable commit `c2296d73736f30b612cb2c3963cb50be16cda113` into `.tmp/app-covenant`
and runs `make test-contract COVENANT_DIR=.tmp/app-covenant`.
The JSON report is uploaded when available, including on test failure, and
retained for 30 days. Updating the contract requires an explicit revision change.
The pinned runner supports the `provisioning` profile. Publish App Covenant
changes before updating the SHA in this README and the workflow, then validate
the conformance check on pull requests and `main`. Verify local paired changes
with `make test-contract COVENANT_DIR=../app-covenant`.

App Covenant is checked out anonymously, without credentials, so pull requests
from forks run this check too.

The minimal manifest, request IDs and strict body validation are
implemented, as are per-URI rate limiting and concurrent last-owner protection.

The application provides the full discovery profile at
`GET /v1/manifest?profile=console-v1`: build commit, registered resources,
event types and role/permission catalogues shared with authorization.
The default manifest stays compatible with the strict common draft. Product
adapters can register typed PUT/GET/list resources from the composition root;
migration `000014_resource_publication` lets their writes publish through the
existing transactional audit, feed and webhooks without importing tenancy into
the product core. The example resource exists only in tests. See
[Provisioning discovery and resource extensions](docs/provisioning-resources.md)
for the profile, registration contract, migration and rollback boundaries.
The application supports per-resource ownership, authenticated reads before
adoption,
`provision export --output <new-file>` and an explicit webhook detachment
command. Adoption preserves existing UUIDs and the database. Migration
`000015_leaf_resource_deletion` permits conditional deletion of domains and
organization memberships, preserving the last-owner guard and atomic facts.
See [Adopting and detaching an instance](docs/provisioning-adoption.md) for the
maintenance procedure, export format and remaining scope boundaries.

Resource lifecycle supports scheduled DELETE for tenants, organizations and
members, read-only `deleted` representations, an explicit version-bound export acknowledgement,
and atomic worker purge after retention. Migration `000016_resource_lifecycle`
requires a coordinated rollout. The worker uses narrow maintenance functions
without runtime table DELETE grants. Product cleanup runs in the same transaction;
failure preserves the scope for retry. See [Resource lifecycle](docs/resource-lifecycle.md)
for routes, defaults, product hooks, terminal events and backup limitations.

Migration `000027_tenant_offboarding` lets the public role schedule and cancel a tenant's
deletion through two narrow functions. It still cannot confirm an export or purge. Those
steps are `provision export --tenant <id> --output <new-file>`, which writes the
end-of-contract file with the record, contacts and journal, and
`provision confirm-export --tenant <id> --export <file>`, which refuses a file that is
modified or was exported before this deletion. `provision purges` prints the receipts,
which leave with audit retention, so save them elsewhere. Applications keep their data
after a purge: they only receive the suspension.
Migration `000017_teams` adds teams and team memberships under forced RLS; a
pending organization or member deletion freezes them, and purges remove them
with their parent. Its down migration refuses to run while teams exist.

The provisioning API implements unit GET, paginated resource lists, ETags,
the change feed, and conditional PUTs (`If-Match`).
`make test-contract` also exercises these application checks against PostgreSQL
and mTLS, including traversal of more than 1000 members, suspended resources,
isolation and representation/ETag consistency under concurrent writes. The
App Covenant runner checks the `provisioning` profile; deferred assertions do
not certify these capabilities. The application synchronization simulator
captures a cursor before enumeration, catches writes during pagination, replays
duplicate deliveries after interrupted reads, and rebuilds after retention
expiration. It compares the result with a complete settled enumeration, including
suspended resources. The change journal supplies transactional audit and
publication records for effective provisioning writes and local-console facts.
Webhooks provide subscriptions, signed delivery, managed maintenance and delivery
status. Application tests exercise a real managed worker and an HTTPS receiver;
the independent runner covers only the `provisioning` profile.

The change journal uses migration `000009_change_journal` and requires
PostgreSQL 18.
Each effective PUT appends one created/updated fact; identical normalized PUTs
append none. Resource, audit and publication commit or roll back together.
The audit records the authenticated URI SAN and selected request ID. The CLI
uses `urn:console:cli:provision` with one generated ID per invocation; the
`urn:console:` namespace cannot be authorized as a certificate identity.
`/admin/audit` displays both account and URI actors. Local console writes carry
the HTTP request ID and retain their per-fact semantics; a membership role and
status change emits two facts. Standalone bootstrap records all five created
resources, omitting the domain fact when no domain was supplied.

Restricted database triggers publish facts from `tenancy_events` and
`platform_events` into the global `change_publication` table. Its records
contain only resource keys, resulting ETags, event IDs/types, sequence, request
ID and timestamp. Internal `account.*` facts map to contract `member.*.v1`
types. Runtime roles cannot write publication directly; the provisioner and dedicated
webhook worker can read it. Historical audit rows are preserved but are not backfilled as
new changes or assigned reconstructed ETags.

A shared sequence and nonblocking horizon protect replay from transactions
that commit out of order. `refresh_change_horizon()` must run in a short,
separate read-committed transaction; subsequent feed reads must stay at or below
its result. An open writer keeps the previous horizon; commit or rollback lets
it advance. Sequence gaps are valid, and sequence order is not commit order.
The event reader releases the horizon lock before opening a read-only,
repeatable-read transaction for the floor, horizon and publication page. A
concurrent retention purge cannot produce a successful page with missing facts.

Stop old writers before applying migration 000009 and starting the new binary.
Its down migration destroys publication history and URI-attributed audit facts.
The managed webhook worker performs retention; standalone deployments schedule
owner maintenance. See
[change journal maintenance](docs/security-maintenance.md#change-journal-maintenance).
The App Covenant runner covers the `provisioning` profile; journal behavior is
covered by application PostgreSQL and mTLS integration tests.

The current API is described below.

Managed mode requires `CONSOLE_PROVISIONING_HTTP_ADDRESS`; standalone mode
allows it for discovery and reads while locally owned resources reject writes.
Any explicit `control_plane` ownership also requires this listener. It
requires its database URL plus:

- `CONSOLE_PROVISIONING_TLS_CERT_FILE`;
- `CONSOLE_PROVISIONING_TLS_KEY_FILE`;
- `CONSOLE_PROVISIONING_CLIENT_CA_FILE`;
- `CONSOLE_PROVISIONING_ALLOWED_CLIENT_URI_SANS` (comma-separated allowlist).

The listener uses TLS 1.3 and `RequireAndVerifyClientCert`. A client certificate
must contain exactly one URI SAN and it must exactly match the allowlist.
Common Name and forwarded certificate headers are ignored.

Every authorized request on this listener, including discovery, health checks
and invalid requests, consumes the URI's budget before body decoding or service
calls. `CONSOLE_PROVISIONING_RATE_LIMIT_PER_URI` defaults to 600 and must be
positive. `CONSOLE_PROVISIONING_RATE_LIMIT_WINDOW` defaults to `1m` and must be
between `1s` and `1m`. Each URI has an independent fixed window starting with
its first request. Certificates sharing a URI share the same budget, regardless
of IP address or forwarded headers. Rejections return `429 rate_limited` and
`Retry-After` rounded up to positive seconds, without reading the body or
mutating state. The selected request ID is echoed and logged as usual.
Counters are in memory, local to each process/replica, and reset on restart;
they are not a fleet-wide quota. Clients should retry with jitter after the
supplied delay. The integration fixture uses 500 requests per 15 seconds for
each URI; its second URI exceeds that budget while the primary suite stays
below it. PostgreSQL checks verify that rejected PUTs preserve all five stored
representations and their timestamps.

The provisioning listener preserves a single incoming `X-Request-ID` containing
exactly 32 lowercase hexadecimal characters. Missing, multiple, uppercase or
malformed values are replaced with a random ID. The selected ID is echoed on
success and error responses and carried into service contexts and logs;
rejected header values are never logged.

`GET /v1/manifest` is available only on this provisioning listener,
behind the same certificate authorization and request middleware as the PUTs.
It returns exactly `name` (`console`), `version` (the build's application version,
`dev` for local builds, `unknown` if unavailable), and `contract_version`
(`0.1.0-draft.3`), with `Cache-Control: no-store`. It has no database reads or
writes. The contract version identifies the target wire draft and permits the
harness to run; the manifest alone does not certify conformance.

| Method and route | Complete JSON representation |
|---|---|
| `PUT /v1/tenants/{tenantID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/domains/{hostname}` | `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/members/{memberID}` | `email`, optional `display_name`, optional `locale`, `tenant_role`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/members/{memberID}` | `role`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}` | `slug`, `name`, `status` |
| `PUT /v1/tenants/{tenantID}/organizations/{organizationID}/teams/{teamID}/members/{memberID}` | `status` |

Team slugs are unique within an organization and team UUIDs never move to
another organization or tenant (`409 conflict`). A team membership whose team
or organization membership is missing returns `404 parent_not_found`. As a
console extension, `DELETE` removes a team membership, or a team without
memberships (`409 conflict` otherwise); both are idempotent when absent and
publish `team_membership.deleted.v1` or `team.deleted.v1`.

Each PUT path also supports GET, returning the same normalized representation
without IDs or timestamps in the body. Successful unit GET and PUT return
`ETag: W/"u-<unix-microseconds>"` from the same stored row as the representation.
No-op writes, sign-ins and identity attachment preserve the validator. The
microsecond timestamp collision limitation from the contract still applies.

Every PUT accepts optional `If-Match: *` or a comma-separated list of entity
tags. Without it, the write remains unconditional. A matching existing resource
is updated normally; a matching no-op returns 200 without a new audit fact.
A missing resource or stale validator returns `412 precondition_failed`, even
for an otherwise identical body. Malformed header syntax returns
`400 invalid_precondition`. A syntactically valid unknown tag simply does not
match. As specified by this contract, weak and strong forms compare by their
opaque value (`W/"u-42"` matches `"u-42"`); this intentionally differs from
standard HTTP strong comparison for If-Match. The condition is checked under
the write transaction's row/scope locks before last-owner enforcement, so a
failed condition changes neither the resource nor its journal. Treat validators
as opaque values, never as an ordering or a client-side timestamp.

Collection GET paths are:

- `/v1/tenants`;
- `/v1/tenants/{tenantID}/domains`;
- `/v1/tenants/{tenantID}/organizations`;
- `/v1/tenants/{tenantID}/members`;
- `/v1/tenants/{tenantID}/organizations/{organizationID}/members`.

Pass `limit` (1-1000, default 100) and then repeat that effective limit with
`cursor` from the previous page. Each page is
`{"items":[{"key":{...},"representation":{...},"etag":"..."}],"next_cursor":null}`;
a non-null `next_cursor` indicates continuation. Keys sort ascending by UUID or
bytewise hostname, independent of names, emails and statuses. Lists include
suspended resources. A missing unit returns `404 not_found`; a missing list
parent returns `404 parent_not_found`; an empty collection has `items: []`
and `next_cursor: null`.
Unsupported or repeated query parameters are rejected.

```sh
curl --cacert ca.pem --cert client.pem --key client.key \
  'https://localhost:8443/v1/tenants?limit=100'
```

List cursors are signed and bound to the database instance, collection, parent
scope and page size. They expire 24 hours after the first page; continuation
does not extend that lifetime. A malformed, modified or wrong-scope token
returns `400 invalid_cursor`; an expired recognized token returns
`410 cursor_expired`. Start a fresh traversal after expiration. Pages are not
one snapshot; use the change feed to reconcile writes during traversal.

Migration `000008_provisioning_reads` preserves account timestamps during
identity attachment and initializes a cursor key accessible only to the
provisioning role and migration owner. Apply migrations before running the new
binary. Replicas sharing the database can resume each other's cursors across
restarts. A rollback removes the key and invalidates existing cursors; a cloned
independent instance must receive a different key. Cursor keys and response
bodies must stay out of logs. GET responses use `Cache-Control: no-store`.

`GET /v1/events/cursor` accepts no query parameters and returns
`{"cursor":"..."}` at the safe publication horizon. Capture it before reading
any resource collection. `GET /v1/events?cursor=...&limit=100` requires that
cursor; `limit` defaults to 100 and accepts 1-1000. The response is
`{"items":[...],"next_cursor":"...","has_more":false}`. Follow `next_cursor`
until `has_more` is false, then retain it for the next poll. Empty pages still
return a usable cursor, including advancement through settled sequence gaps.
The feed has the same mTLS, URI rate limit, request ID and no-store protections
as resource reads. Unknown or repeated parameters are rejected.

Each item is a CloudEvents 1.0 envelope with `id`, `source`, `type`, `time`,
`datacontenttype: application/json`, `sequence` (a decimal JSON string),
`requestid`, and `data`. Data contains exactly `resource_type`, `key`, and
`etag`; it excludes actor identity and resource representations. Deduplicate
deliveries by `(source, id)`, not by resource key: multiple facts about the same
resource remain distinct. GET the resource's current representation when
processing a fact; replaying an old event must not overwrite newer state.

Migration `000010_change_feed_identity` persists the CloudEvents source as a
UUID URN, independent of hostnames and identical on replicas sharing the
database. Event cursors are signed with the persistent cursor key and bound to
this feed identity. They are distinct from list cursors and independent of page
size. They have no renewable wall-clock deadline: the durable retention floor
determines expiration. Malformed, modified or wrong-instance cursors return
`400 invalid_cursor`; a recognized position below that floor returns
`410 cursor_expired`, even after the publication table becomes empty.

Full reconstruction belongs to the consumer:

1. Capture `C0`, then start a new local generation and enumerate all tenants,
   domains, organizations, members, organization memberships, teams and team
   memberships, including suspended resources. Follow every collection cursor.
2. Replay events from `C0`, upserting current GET representations. For a newly
   discovered tenant, organization or team, also enumerate its child collections.
   Acknowledge a page only after all its reads and local writes succeed; retries
   may redeliver facts and must be idempotent.
3. Once caught up, publish the new local generation and continue polling from
   its durable checkpoint, including after downtime without a webhook notice.
4. On 410 from either a list or event traversal, abandon the whole in-progress
   generation and its deduplication state. Capture a fresh `C0` and restart all
   collections; retaining an old partial generation can retain stale resources.

No snapshot endpoint or server-side console cache is needed. Existing resources
without publication history are recovered by enumeration. Configure publication
retention longer than the required offline recovery and reconstruction windows.
Apply migration 000010 before starting the new binary, and stop older writers
before enabling conditional clients: old binaries ignore `If-Match`. Rolling
back 000010 preserves journal rows but reapplying it changes the feed identity
and invalidates old event cursors. An independent database clone must receive
both a new feed UUID and a new cursor signing key before accepting traffic;
replicas and ordinary restarts retain both.

Statuses are `active` or `suspended`. `tenant_role` is `owner` or `member`, and
a membership `role` is `owner`, `admin`, or `member`. Both are required: an
identical `PUT` converges every mutable field, so an omitted role would demote
an owner. JSON must use `application/json`, contain
one value, use no unknown fields, and stay below 1 MiB. An omitted or empty
`display_name` clears it and is omitted from the returned representation;
explicit `display_name: null` returns `400 invalid_representation` without a
write. `locale` follows the same rules: trimmed, kept as given when it is a
canonical draft.3 tag (2-3 lowercase letters, optional script, optional
region, at most 12 bytes; case is significant), even for a language the
console does not offer, and `400 invalid_representation` otherwise. A later
control-plane PUT replaces a locale the person chose in the console: the last
write wins. Incorrect JSON field types return `400 invalid_json`. Create, update, and
no-op requests all return `200 OK` with the normalized representation. Stable
error envelopes use 400, 404, 409, 410, 412, 415, or 500 without database details.

Demoting or suspending the last active tenant or organization owner returns
`409 last_owner`, without changing any fields, timestamps or audit events.
Bootstrap before the first owner remains valid, as do owner-preserving no-ops
and suspension of the tenant or organization itself. Tenant counts use active
owner accounts; organization counts use active owner memberships, independently
of account or ancestor status. An inactive owner or an owner of another scope
cannot satisfy the guard.

Provisioning and console mutations share transaction-scoped PostgreSQL advisory
locks keyed by tenant or organization. Counts and writes run in the same
read-committed transaction after acquiring the lock, so concurrent removals of
different owners cannot both succeed, even across replicas. The change needs
no schema migration. During rollout, suspend owner-changing writes until all
replicas run this version; older binaries do not participate in these locks.

The provisioning listener uses no CORS, browser sessions or HTMX. GET/list reads
and all lifecycle routes share its authentication and middleware.
Member PUTs support explicit provider identities or verified-email pre-provisioning and never enqueue
application email; the managed control plane owns onboarding communication.

Without an explicit identity, changing a member's normalized email detaches its
principal atomically with the update and audit event. Existing sessions and
pending sign-in handoffs lose access to that account; other tenant accounts
remain usable. The member keeps its ID, roles and memberships. The replacement
must sign in with a verified matching email before access is restored. Identical
normalized retries preserve the link and ETag. See
[Authentication](docs/authentication.md) for session and owner semantics.
This requires no migration. Pause email-changing provisioning writes until all
replicas run the fix. It prevents new stale bindings but cannot infer historical
reassignments: review previously changed accounts separately.

Member provisioning supports the optional field
`"identity":{"issuer":"https://issuer.example/","subject":"subject"}`.
The mTLS control plane asserts this exact provider identity; contact email is
not used to merge people. PUT, GET and lists return the declaration. Retain it
on replacement PUTs: omission removes the declaration and detaches the account;
explicit null is rejected. Retaining identity while changing contact email
preserves the link. Changes participate in ETags and the identifier-only feed.
Conflicts return `409 identity_conflict` for another principal already linked
to the account, or `409 principal_conflict` for a second account in one tenant.
No account or identity state is committed on failure.

Apply migration `000012_provisioned_identities` with provisioning and sign-ins
paused, then replace all replicas before resuming. It rejects duplicate legacy
principal bindings within a tenant. Rollback requires resolving principals
without verified emails, then discards declared identity metadata. See
[Authentication](docs/authentication.md#explicit-provisioned-identities) for
trust, validation, email fallback, conflicts and rollback semantics. This is an
application extension of the current contract draft; the independent harness
covers only the `provisioning` profile.

Authentication implements OIDC back-channel logout on
`POST /oidc/backchannel-logout` at the base origin, with principal-wide session
and handoff revocation, strict signed-token validation, durable replay guards
and worker purge. Migration `000013_backchannel_logout` is required. Deploy all
replicas before activating provider delivery; see
[authentication](docs/authentication.md#oidc-back-channel-logout) for registration,
the five-minute token profile, concurrency guarantees and rollback. The legacy
tenant-identity fallback is removed from production authentication.

## Privacy lifecycle

A global principal intentionally correlates one identity across tenants. The
outbox identifiers are transient personal data. The required purpose,
transparency, rights-search, purge, and retention decisions are documented in
[the security and GDPR checklist](docs/security-privacy-checklist.md), with
current EDPB and CNIL sources. Validate the 30-day operational defaults against
the deployed product's actual legal and backup requirements before production.

Certificates load at startup. Rotate a server certificate with a rolling
restart. Rotate a client CA by deploying an old+new bundle, rotating clients,
then deploying the new-only bundle. One replica may briefly lose provisioning
availability; retrying idempotent PUTs is safe.

## Upgrade and rollback boundary

`CONSOLE_SOURCE_URL` is required outside development since the move to
AGPL-3.0-only. Every command that loads the configuration (`serve`, `worker`,
`migrate` and the others) fails validation without it. Set it to the public
https location of the source code of the deployed build, including your own
changes: every page links to it, as AGPLv3 section 13 requires. This change
ships in the same release as the plugin SDK (`pkg/pluginsdk`), which
`LICENSE-EXCEPTION` names. Before the release, check anonymously that the link
on the sign-in page serves the source of the released revision.

Migration `000006` is not compatible with old binaries. Stop replicas, back up
the database, apply it with the owner URL, deploy the new server and worker,
then verify every callback and hostname. The migration preserves accounts and
consolidates existing identity links; it explicitly aborts if one provider
subject maps to contradictory normalized emails. All old sessions and pending
browser flows are invalidated.

Migration `000007` is a forward-compatible repair required after `000006`. It
restores database-generated IDs for newly linked provider identities and grants
the application worker permission to delete expired outbox rows. Apply it
before accepting new sign-ins or running the standalone worker.

The standalone Home bootstrap is an application-only change and applies only
to tenants created after deployment. It requires no migration and does not
backfill existing tenants. During a multi-replica rollout, briefly suspend
standalone tenant creation until every replica runs the new binary, so an older
replica cannot create a tenant without `Home`.

Rolling back 000006 discards new sessions, platform audit, and outbox history
and expands global identity links back onto tenant accounts. Treat rollback as
a maintenance operation and prefer a forward fix after production writes.

See [Security maintenance](docs/security-maintenance.md), the
[security and GDPR checklist](docs/security-privacy-checklist.md), and
[Add a vertical slice](docs/adding-a-vertical-slice.md) before extending the
console.


## Managed webhooks

Webhook management exposes `PUT` and
`GET /v1/webhook-subscriptions/{subscriptionID}`, plus
`GET /v1/webhook-subscriptions`. These routes share the provisioning listener's
mTLS authorization, URI budget and request logging. IDs are canonical UUIDs.
List pagination has the same 100/1000 limits, fixed 24-hour cursor lifetime,
immutable UUID ordering and key/representation/etag envelope as other lists.
These subscription endpoints are an application extension: App Covenant's
current draft specifies the delivery wire protocol, not subscription CRUD.

A full PUT body contains `url`, `status` (`active` or `suspended`) and `secrets`.
The URL must use HTTPS, have no credentials or fragment, and fit in 2048 bytes.
Supply one or two distinct secrets, each `whsec_` followed by canonical padded
base64 encoding of 32 cryptographically random bytes. Generate them outside the
application and provision over mTLS. Secrets are never returned: GET, PUT and
list representations contain only `url` and `status`. Do not copy a GET body
back to PUT without restoring the secrets from the console's secret store.
`If-Match` has the same optional semantics as other PUTs. Rotating or reordering
secrets preserves the public ETag; changing URL or status updates it. Secret-only
updates therefore require coordination by the authorized control plane and are
not protected against another secret-only update by the public ETag.

New subscriptions begin at the current safe publication horizon. They receive
future published facts, not a historical backfill. The console still captures
its own feed cursor before reconstruction and polls independently of webhooks.
Suspension pauses claims and preserves the checkpoint. Resuming catches up from
retained publication. The subscription applies to all seven resource families;
there are no filters or subscription deletion endpoint.

Run `console worker` as a separate process. In every mode it processes access
emails using `CONSOLE_DATABASE_URL`, including mail queued before adoption, and applies
`CHANGE_AUDIT_RETENTION` and `CHANGE_PUBLICATION_RETENTION` hourly. **Its first start after
upgrading a standalone deployment deletes, for good, what is older than these two
periods: set them first.**
When `webhook_subscription` is owned by `control_plane`, it also runs webhook
delivery using `CONSOLE_WEBHOOK_DATABASE_URL`. Locally owned webhooks require an
empty subscription store; detach explicitly before restarting that worker.
The webhook loop copies one immutable CloudEvent
at a time per subscription from the safe publication prefix into
`webhook_deliveries`, advancing its enqueue checkpoint in the same transaction.
There is at most one pending/processing row per subscription, so a disconnected
receiver cannot create an unbounded pending queue. Delivery rows survive pruning
of the publication source. Terminal rows are retained for diagnostics.

Workers claim with `SKIP LOCKED` and an expiring, uniquely identified lease.
Network calls run after commit. Only the current lease and configuration
revision can acknowledge a row; an old worker cannot acknowledge a newer
attempt. Configuration changes take effect on the next claim. An HTTP request
already in flight can still reach the former destination or use the former
keys, so allow an overlap window during rotation.

Delivery uses HTTPS POST and `application/cloudevents+json`, with the event UUID
as `webhook-id`. Following
[Standard Webhooks 1.0.0](https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md),
HMAC-SHA256 signs the exact `id.timestamp.body` bytes. Retries preserve the body
and ID while refreshing the Unix-second attempt timestamp and signature. During
rotation supply both old and new keys, accept either signature at the receiver,
then PUT only the new key after cutover. Receivers verify before decoding, reject
attempt timestamps outside the contract's +/-300-second window, and deduplicate
by `(source, id)`. A 2xx must acknowledge durable acceptance.

The client verifies TLS using system roots, optionally extended by the PEM file
`CONSOLE_WEBHOOK_CA_FILE`. It never follows redirects or ambient HTTP proxies;
responses are bounded to 64 KiB and headers to 16 KiB. Allow outbound HTTPS to the
trusted console in deployment network policy. Authorized mTLS operators control
the destination; do not expose subscription management to tenant users.

Transport failures, 408, 429 and 5xx retry with exponential delay from 5 seconds,
capped at 15 minutes plus 0-25% jitter. Other non-2xx responses fail permanently.
Retry-After does not override this bounded schedule. Default limits are:

| Setting (all prefixed `CONSOLE_`) | Default | Validation |
| --- | --- | --- |
| `WEBHOOK_POLL_INTERVAL` | `1s` | positive, at most 1 minute |
| `WEBHOOK_TIMEOUT` | `10s` | positive, at most 1 minute |
| `WEBHOOK_LEASE` | `30s` | greater than timeout, at most 10 minutes |
| `WEBHOOK_MAX_ATTEMPTS` | `24` | 1-100 |
| `WEBHOOK_DELIVERY_LIFETIME` | `24h` | greater than lease |
| `WEBHOOK_DELIVERY_RETENTION` | `168h` | positive |
| `CHANGE_AUDIT_RETENTION` | `2160h` | positive |
| `CHANGE_PUBLICATION_RETENTION` | `168h` | positive |

Attempt and lifetime limits also cover abandoned leases. Cancellation stops
claims and interrupts HTTP; interrupted work becomes available after its lease.
A receiver offline for an hour remains within the default retry schedule. Its
correct recovery still depends on polling the feed, or rebuilding on 410.

`GET /v1/webhook-subscriptions/{subscriptionID}/delivery-status` exposes pending
and failed counts, unqueued retained event count, oldest pending and unqueued
fact times, last successful delivery time, enqueue sequence (a string), and
`history_lost_at`. It accepts no query parameters. The enqueue sequence is not
the console's replay checkpoint. If retention overtakes an idle subscription,
the worker records `history_lost_at` before advancing to the retained floor;
that sticky marker calls for consumer reconstruction. Monitor it, nonzero failed
counts and increasing oldest-event age. Status reads contain no signing secrets
or event bodies. Counts of terminal failures decrease when retention purges them.

Each attempt logs subscription/event IDs, attempt, fixed result code, duration,
queue age and event age. Aggregate successful `event_age_ms` values for a p95
latency measure; polling interval alone is not an end-to-end SLA under backlog,
retries or slow receivers. The status endpoint exposes lag even when no delivery
succeeds. No metrics dependency or generic job engine is introduced.

Apply migration `000011_webhooks` before deploying this server and worker.
In production, run migrations separately, set `CONSOLE_DATABASE_AUTO_MIGRATE=false`
and keep owner credentials out of runtime processes.
Its rollback destroys subscriptions, secrets, queue rows and checkpoints;
stop workers first. It preserves the event feed and resource data. The managed
worker performs audit/publication, orphan-principal and terminal-delivery
maintenance at startup and hourly. Review retention values for the deployment
before first startup, and protect database backups containing signing secrets.

## License

The Console core is distributed under the [AGPL-3.0-only](LICENSE.md) license,
with the additional permission granted by [LICENSE-EXCEPTION](LICENSE-EXCEPTION):
a plugin may be distributed under any license when it

1. runs as its own executable, outside the console;
2. communicates with it only through the plugin SDK gRPC services and, for a
   plugin that serves a user interface, the HTTP requests the host forwards
   under the SDK contract;
3. incorporates no source code of the core other than the SDK.

The permission does not cover changes to the core, dynamic loading, direct
database access, undocumented internal interfaces, or forks; see the LIMITS
section of the exception.

- The plugin SDK (`pkg/pluginsdk`) is distributed under the Apache License 2.0.
- Bundled plugins under `plugins/` are part of the core and are AGPL-3.0-only.
- Section 13 of the AGPLv3 requires offering the corresponding source code to
  every user who interacts with the console over a network:
  `CONSOLE_SOURCE_URL` is that offer, linked from every page.
- The container image carries `LICENSE.md`, `LICENSE-EXCEPTION` and the SDK
  license (`pkg/pluginsdk/LICENSE`) in `/usr/share/doc/console/`.
- Revisions committed before this change remain available under the MIT
  license they were committed with.

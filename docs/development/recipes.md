# Extension recipes

These recipes describe decisions to make, not premature code. Each product must
choose according to its users, risk, and operating model.

## Authentication

Sign-in, sessions, and identity mapping are already decided: the console
supports direct GitHub, Google, and generic OpenID Connect providers, described
in [Authentication](../reference/authentication.md). What is left open:

1. The managed control plane may assert an explicit `(issuer, subject)` on a
   member, or leave verified-email matching as the default. Document who may
   perform these privileged writes. Browser sign-in never creates organization
   access. See Authentication for conflicts and identity removal semantics.
2. Decide what happens when someone is removed at the provider. Nothing
   revokes existing sessions today: they simply expire. Add revocation when the
   delay matters.
3. Configure only providers the product needs. `external_identities` allows
   several verified links per global principal. Production permits generic
   OIDC only; direct GitHub and Google adapters are development conveniences.
4. Extend roles by permission, never by role name. Tenant and organization
   roles are a closed enum plus the enumerable role catalogue in
   `internal/core/tenancy/domain`, used by both `Permits` and provisioning
   discovery. Platform roles resolve through the `access` context: add a
   platform permission to `internal/core/platform/domain`, give it a label in
   every catalog, and its resource one when it is new, classify it for
   `operator:platform` (a test fails until you do), and gate its route with
   `requirePlatformPermission` and its service method with `Authorize`. The
   Roles page lists it and custom roles may grant it without further change.
   Removing a permission leaves its stored key in custom roles, where it grants
   nothing.
5. Keep `http.CrossOriginProtection`; authentication does not replace protection
   for state-changing requests.
6. Add tests for session fixation, sign-out, expiration, and access control.

## Extend tenancy

The console defines a tenant as the customer/isolation boundary and an
organization as a workspace. Accounts belong to tenants and memberships grant
organization entry. Extend that model deliberately:

1. Put every business row under `tenant_id`; organization-owned data also gets
   `organization_id` and a composite foreign key.
2. Run every tenant-scoped store operation through the transaction-local RLS
   helper, including reads and maintenance queries.
3. Keep the two authorization axes separate. A tenant role supervises the tenant
   and never opens an organization; an organization role works inside one
   organization and never supervises the tenant.
4. Add custom-domain ownership proof before customer self-service; storing a
   domain alone does not prove control.
5. Configure export, suspension and deletion retention through the
   [resource lifecycle](../operations/resource-lifecycle.md). Product adapters must participate
   in the write barrier, export their descendants and supply transactional cleanup
   through the migration-owned purge hook before parent deletion is enabled.

Do not derive tenant context from a path/query parameter or unverified host.
Resolve the normalized hostname through `tenant_domains`, then resolve the
organization and membership independently.

## Email and jobs

The console sends access emails and tenant notices through its SMTP adapter
and the `worker` outbox; Mailpit receives them in the development stack. Reuse
that adapter for a new message rather than adding a mailer.

Defer a new durable effect only when it must not run in the request. Choose its
engine in the application: keep PostgreSQL as the source of truth with an
outbox when task creation must be atomic with a business transaction, and do
not add a generic jobs API to the console.

See [Compose background jobs](background-jobs.md) for Asynq and PostgreSQL
recipes, idempotency, incident recovery, and the worker lifecycle.

## Plugins

A plugin adds behavior without a core change; see [Plugins](plugins.md) for
the contract. To bundle one, add `plugins/<name>/main.go` as `package main`:
call `pluginsdk.Serve`, or `pluginsdk.ServeWithUI` with an `http.Handler` for
pages. `plugins/example` is the model for pages: it imports the SDK only,
embeds its own `locales/<tag>.json` catalogs for every host language, loads
them with `pluginsdk.LoadCatalogs`, translates in the language of
`pluginsdk.Request.Locale`, follows `Request.Theme`, renders templ components
like the host (full document, or fragment for an `HX-Request`), posts forms to
`Request.BasePath` and redirects after a write. Its descriptor names it and
declares its manifest; the console lists it under `/admin/plugins` with that
display name and description, and `make plugins` builds it. Plugin settings go
through the `HostClient`, never through the database, and a plugin never
receives application data.

## Observability

The console already provides `slog` logs, request IDs, and two health checks.
Before adding a platform:

1. define the operational questions it must answer;
2. add a few RED metrics (rate, errors, duration) at useful boundaries;
3. propagate trace and request IDs without personal data;
4. instrument PostgreSQL and external calls before local functions;
5. define cardinality budgets, sampling, and retention;
6. connect alerts and service objectives to a clear human action.

OpenTelemetry becomes useful when several processes or services must be
correlated.

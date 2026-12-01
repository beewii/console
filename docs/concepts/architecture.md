# Architecture

## Overview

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
before the worker purges data; see [Resource lifecycle](../operations/resource-lifecycle.md).
In standalone mode a tenant is offboarded without SQL: an administrator schedules or
cancels the deletion in the browser, and an operator exports and confirms from the
command line.

## Source layout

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

## Tenant transactions

Every tenant-scoped store operation begins a pgx transaction, calls
`set_config('app.tenant_id', tenantID, true)`, performs its reads or writes,
then commits or rolls back. The value is transaction-local and cannot leak to
a reused pooled connection. PostgreSQL enables and forces RLS on accounts,
organizations, memberships, teams, team memberships, and tenant audit events. Missing context denies
access. Global identity tables are reached through narrow principal-scoped
functions and never expose organization data.

## Boundaries

A tenant is the customer, configuration, and PostgreSQL RLS boundary. An
organization is a workspace inside one tenant. A `users` row is an account in
one tenant; an `organization_memberships` row grants that account access to one
organization. A `teams` row groups members of one organization; a
`team_memberships` row requires the account's organization membership and
grants no access by itself. Teams are flat and carry no roles.

Authentication has a deliberately smaller global layer. A `principals` row
represents one provider-backed person and an `external_identities` row maps the
globally unique `(issuer, subject)`. A verified provider email attaches that
principal to matching pre-provisioned accounts. This allows tenant selection
without granting any cross-tenant business-data read.

A contact is an account of the tenant that someone can reach about it: every owner,
and every account with a row in `tenant_contacts`, which names its functions. It
grants no access by itself. The platform shell reads contacts and no other account.

The authorization axes remain independent:

- `tenant:owner` supervises accounts, organizations, and tenant audit metadata,
  and holds `manage_tenant` for the tenant's record and `manage_plugins` for
  the plugin pages;
- `org:owner`, `org:admin`, and `org:member` control one organization; owners
  and admins hold `manage_teams` for its teams;
- `admin:platform` is a global opaque permission used by local
  `/platform` routes.

A platform administrator is not implicitly a tenant account. The actor may name
their own verified email as the first owner; the new tenant account is then
linked to that principal in the same transaction, so the tenant is available to
the current session without another provider authentication. `admin:platform`
itself still grants no tenant or organization access, and managed provisioning
does not use this bootstrap behavior.

## Host and session rules

`CONSOLE_BASE_URL`, such as `https://monapp.fr`, is both the shared application
origin and the only production OIDC callback origin. Active rows in
`tenant_domains` identify additional tenant hosts. Unknown, malformed,
suspended-domain, and suspended-tenant hosts return the same 404.

Every sign-in starts on its target host, continues through `/oidc/continue` on
the base origin, and returns through a browser-bound one-time handoff to
`/auth/complete` on the target host. The continuation is an invisible GET that
atomically consumes its single-use start, sets the base-origin binding, and
redirects to the configured provider without rendering a page. The base origin
uses the same handoff.

The session cookie carries only an opaque token. Its server row stores the
principal, exact hostname, optional active tenant, provider, and expiry. The
base origin uses `active_tenant_id`; a tenant host uses its resolved tenant and
ignores the selection. A token copied to any other hostname fails lookup.

## RLS and global tables

RLS is enabled and forced on:

- `users`;
- `organizations`;
- `organization_memberships`;
- `teams`;
- `team_memberships`;
- `tenancy_events`;
- `tenant_profiles`;
- `tenant_contacts`.

One exception exists, on `users` and for the owner only. The principal functions
below read and attach one person's accounts across tenants, so `console` may read and
update `users` with no tenant in scope. It already owns the table and could lift
`FORCE`, so this grants it no new power. Inserting and deleting stay under the scope.
Every role that serves traffic has no exception.

Every operation on those tables runs in a transaction with transaction-local
`app.tenant_id`. Organization-owned foreign keys include the tenant ID so a
cross-tenant relationship cannot be stored.

The global tables are `principals`, `external_identities`, `auth_requests`,
`session_handoffs`, `sessions`, `platform_events`, and the operational
`access_email_outbox`, plus `provisioning_cursor_key`, `change_publication`, and
`change_publication_state`. Publication is populated only by restricted audit
triggers; the public role has no direct read/write grant. The provisioner reads
it behind the safe publication horizon. Both audit journals share one sequence;
older audit rows have no sequence and are not replayed. Tenant audit retains
exactly one account or URI actor. The two principal account-resolution functions are
`SECURITY DEFINER`, have `pg_catalog` search paths, are revoked from `PUBLIC`,
and return account metadata for one supplied principal only. They return no
organization rows.

## Deployment ownership

`CONSOLE_DEPLOYMENT_MODE` supplies ownership defaults: standalone is local,
managed is control-plane owned. `CONSOLE_RESOURCE_OWNERSHIP` overrides each
resource type. Standalone can open the mTLS listener for reads before adoption;
managed and any explicit control-plane ownership require it. Public mutations
accept only local ownership, provisioning mutations only control-plane ownership.
Reads remain available. `/platform` is mounted for local administration; tenant
bootstrap requires all five participating families to be local. Team and
webhook ownership never enable platform administration.

Workers drain access emails in both modes, including previously queued work.
Provisioning PUTs never enqueue onboarding email. Webhook delivery runs only
when subscriptions are control-plane owned. Ownership changes require stopping
all writers and restarting with one policy; SQL grants are not a mode boundary.
See [adoption and detachment](../operations/provisioning-adoption.md).

Application and control-plane user authentication may share an IdP, but they
must use separate OIDC clients, secrets, and audiences. Browser OIDC sessions
never authorize the provisioning listener, which accepts only TLS 1.3 client
certificates with one allowed URI SAN.

## Standalone lifecycle

The platform administrator creates a tenant, optional domain, and first
`tenant:owner` account atomically. The transaction also appends a global audit
event and queues `access_email.send.v1` with only tenant and account IDs. The
owner signs in with the verified invited email, creates organizations in
`/admin`, then pre-provisions more accounts through `POST /admin/accounts`.
Organization roles can be assigned before first login.

The email is informational and contains only a link to
`CONSOLE_BASE_URL/sign-in`; there is no invitation token. `first_login_at`
distinguishes invited from accepted accounts. It is stamped only on the account of
the tenant a session enters, and a new address clears it.

The platform administrator recovers a tenant with no owner by adding one from its
Contacts tab, when the console owns members. A notice with no detail tells owners who
have signed in about each act of the operator; a tenant with no such owner only has
its journal.

## Migration boundary

Migration 000006 preserves tenant accounts, consolidates existing identity
links by normalized email and `(issuer, subject)`, and aborts on contradictory
email mappings. Old sessions, pending requests, and handoffs are deleted because
their tenant-scoped format cannot be upgraded to hostname binding safely.

Migration 000007 repairs the global identity UUID default and gives the
data-plane worker the outbox deletion privilege required by the documented
retention lifecycle.

Rollback of 000006 is destructive for new sessions, platform audit, and outbox
history. Schedule a maintenance window and stop old replicas before applying
it. Old and new binaries must not share the schema.

## Privacy consequence

The global principal creates intentional cross-tenant correlation and the
identifier-only outbox remains transient personal data. Purge and transparency
requirements are specified in
[the security and GDPR checklist](../development/security-privacy-checklist.md); they must be
validated for the concrete controller, purpose, and jurisdiction before
production.

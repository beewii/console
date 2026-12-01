# Security maintenance

This repository enforces controls that can be tested in code and CI. A release
owner must verify deployment controls against the real environment.

## Release gates

- Set `CONSOLE_ENVIRONMENT=production`, use an HTTPS shared public
  `CONSOLE_BASE_URL`, and set `sslmode=verify-full` on migration, data-plane,
  provisioning, and webhook PostgreSQL URLs. Startup requires four distinct usernames.
- Set `CONSOLE_SOURCE_URL` to the public HTTPS location of the source code of
  the deployed build, local changes included (AGPLv3 section 13). Startup
  requires it outside development.
- Create `console`, `console_app`, `console_provisioner` and the non-superuser
  `console_webhook` (with CONNECT and schema USAGE) before running migrations.
  Runtime roles stay `NOBYPASSRLS`; public traffic never uses the migration owner.
- Run the owner as `NOSUPERUSER NOBYPASSRLS` too, and check every role:
  `SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname LIKE 'console%';`
  Only `make test-integration` covers this owner: `make dev` and `postgres-test` run it as a superuser, which hides such defects.
- Terminate public TLS at a trusted edge, redirect HTTP to HTTPS, and enable
  `Strict-Transport-Security` there. Verify base-origin and tenant DNS/TLS
  independently; wildcard tenant TLS does not cover arbitrary custom domains.
- Apply trusted-edge authentication rate limits. The application keys its
  limiter by socket peer. Behind a reverse proxy, list the proxy addresses in
  `CONSOLE_TRUSTED_PROXIES`, otherwise every client shares the proxy's budget;
  `X-Forwarded-For` is read only from those peers. Each listed proxy must
  append that header, and the listed prefixes must not cover client
  addresses, or clients fall back to sharing the proxy's budget.
- If provisioning is enabled, verify TLS 1.3 mTLS rejects missing, expired,
  unknown-CA, multiple-URI-SAN, and unauthorized-URI-SAN clients before the
  control plane sends requests.
- Review the CycloneDX SBOM and Trivy image/secret scans produced by CI. High or
  critical fixable image findings fail CI.
- Publish only through `make release`: the release workflow scans the image
  like CI before it pushes it, with provenance and SBOM attestations.

## Rollback

Down migrations refuse to discard tenant data they cannot restore. Prepare a
forward-fix artifact and a decision owner; do not write destructive rollback
SQL during an incident.

## Provisioning certificate rotation

Certificates load at process startup.

- Server certificate: deploy the new secret and roll replicas progressively.
- Client CA: deploy an old+new trust bundle, rotate clients, then deploy the
  new-only bundle.
- Single replica: expect brief provisioning unavailability and retry only the
  idempotent PUT representation.

Never authorize a Common Name or forwarded certificate header. Logs may contain
the authorized URI SAN and resource UUIDs, but never certificate contents,
request bodies, email, display name, or tokens. The provisioning request ID is
validated before being reused: a single 32-character lowercase hexadecimal
value is accepted; all other inputs are replaced. Log only the selected ID,
never the rejected header value.

## Vulnerability response

- Critical exploitable finding: block release immediately; patch or mitigate
  within 24 hours.
- High finding: patch or document verified non-exploitability within 7 days and
  before the next public release.
- Medium finding: patch within 30 days. Review low findings in the next
  dependency-maintenance cycle.
- Dependabot checks Go modules, npm, GitHub Actions, and Docker weekly. Preserve
  immutable action SHAs and image digests when updating readable versions.

## Secret response

CI scanning cannot rotate a secret or prove older Git history harmless. If a
credential enters Git, revoke it first, replace the deployed secret, verify the
old value no longer works, then decide separately whether coordinated history
rewriting is necessary. Never reuse development database, OAuth, OIDC, or mTLS
credentials in production.

## Tenant, account, and session response

Use the control plane to suspend a tenant, domain, organization, account, or
membership. Repeated suspension preserves its first timestamp; reactivation
clears it. Account or tenant suspension removes the active selection on the
base origin and invalidates access on a tenant host at the next resolution.
Copying an opaque token to another hostname must remain indistinguishable from
an unknown session.
Tenant/domain suspension hides the public host; organization/membership
suspension hides workspace access.

Scheduled deletion and export-gated purge follow the
[resource lifecycle](resource-lifecycle.md) procedure. Verify retention, export
acknowledgement, worker access and product cleanup before enabling DELETE. External logs and backups
expire through their own storage policies; a database purge does not erase them.

## Change journal maintenance

The change journal requires PostgreSQL 18. The down migration of
`000009_change_journal` discards the entire publication history and every
URI-attributed tenant audit fact.

Every deployment runs this through `console worker`, at startup and hourly, with the
dedicated webhook role; its narrowly granted `maintain_webhook_history`
function calls the same pruning function, deletes orphan principals, and removes
terminal delivery rows. Direct pruning remains revoked from runtime roles. It
accepts only non-null past cutoffs, sets
RLS context for each tenant, and restores the caller's tenant context. No table
DELETE privilege is added to a runtime role. Choose and record the two retention
periods before production. The defaults are 90 days for audit, 7 days for
publication and terminal deliveries, and 30 days for orphan principals. These
engineering defaults require deployment review.

**Each worker start deletes, for good, the audit and publication older than
`CONSOLE_CHANGE_AUDIT_RETENTION` and `CONSOLE_CHANGE_PUBLICATION_RETENTION`: set both
before the first start.**

Run maintenance in a short read-committed transaction with deployment-appropriate
statement/lock timeouts. Audit expiration uses its own cutoff. Publication
expiration removes only a contiguous settled prefix, advances `retention_floor`,
and preserves newer predecessors even when later sequence timestamps are older.
An in-flight writer prevents the horizon from advancing, so it cannot be pruned
past. The event API rejects cursors below the retained floor with 410, even if
all publication rows were removed, and requires a fresh synchronization.
Each page reads the floor and publication rows from one read-only snapshot;
concurrent pruning cannot silently truncate a successful page.
Do not prune before a consumer's required
recovery window; backups and externally collected logs have separate schedules.

The feed has a persistent UUID URN shared by database replicas and independent
of the public hostname. Rolling back `000010_change_feed_identity` preserves
audit/publication rows, but reapplying it creates a new source and invalidates
event cursors. When creating an independent instance from a
database clone, replace both `change_feed_identity.id` and the
`provisioning_cursor_key` signing key under the owner role before startup.
Ordinary replicas and restarts retain those values. Never log signing keys or
cursor tokens. Event cursors expire through retention, not a refreshed time-to-live;
list cursors retain their fixed 24-hour traversal deadline.

Request IDs are correlation identifiers, never free-form user content. Keep
personal names and secrets out of certificate URI SANs. Publication excludes
actor identity, email, display name and resource representations; identifiers
and domain names still require restricted access and a retention policy.


## Webhook secrets and operations

The console stores recoverable HMAC keys in `webhook_subscriptions`, readable
by the control plane, the dedicated worker, and the owner, never `console_app`.
They are write-only at the HTTP boundary and excluded from ETags, delivery rows,
logs and error responses. Protect database volumes, backups and operator access;
database encryption at rest is a deployment responsibility. Rotate with a two-key
PUT, switch receiver trust, then retire the old key with a one-key PUT. Allow the
configured lease and HTTP timeout for attempts already in flight.

The worker verifies receiver TLS, disables redirects/proxies and bounds HTTP
calls. Provide private roots with `CONSOLE_WEBHOOK_CA_FILE` when required; never
disable certificate verification. Restrict outbound connectivity to the console.
Monitor per-subscription delivery status, failed counts, oldest fact age and
history-loss markers. A history-loss marker requires full console reconstruction;
webhooks cannot restore publication already pruned. The console must poll on
startup, reconnect and periodically even if no webhook arrives.

Before rolling back migration 000011, stop managed workers. It destroys
subscriptions and queued notifications but preserves journal/publication data.
Re-register subscriptions and reconcile through the feed after restoring them.

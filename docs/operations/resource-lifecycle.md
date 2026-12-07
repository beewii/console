# Resource deletion and purge

Resource lifecycle supports scheduled deletion for tenants, organizations and
members. Domains, organization memberships, team memberships and empty teams
retain their immediate leaf DELETE. The browser offers one parent deletion, of a local tenant, see
[Offboarding a local tenant](#offboarding-a-local-tenant). Organizations and members
have no such form.

## State and ownership

Active and suspended resources accept a DELETE on their provisioning unit path.
The call sets `deleted_at`, preserves or sets `disabled_at`, changes the ETag and
records one atomic `*.deleted.v1` fact. It returns 202 and deletion metadata.
The last active tenant owner cannot be deleted individually, nor can the last
non-deleted owner membership's account in an organization that is not deleted.
Deleting the parent is allowed: the whole scope is being retired.

GET and lists keep returning the complete representation with `status: deleted`
until purge. Export includes these rows too. Descendant statuses remain their
own declared states; parent access checks make the entire subtree inaccessible.
Member deletion removes access to that account, preserving a principal's access
to other tenants. Organization deletion blocks workspace entry. Tenant host
resolution observes deletion after the existing tenant cache TTL. Requests that
were already authorized can finish; the operation cannot retract a response or
an email/webhook already sent.

Locally owned types reject lifecycle mutations with `409 resource_owned_locally`.
All routes retain mTLS, URI rate limiting, request IDs and no-store responses.
This API has no cancellation or resurrection: only the administrator shell can cancel,
and only the deletion of a local tenant. PUT on a deleted resource or inside
a deleted parent returns `410 resource_deleted`; console mutation paths refuse
it too and hide the corresponding existing forms. Unique keys stay reserved
until physical purge. After purge GET is 404; PUT may create a fresh resource,
including reusing a former UUID. Event consumers always re-read current state.

## Wire profile

The full `console-v1` manifest advertises `lifecycle.resources`,
`deletion_suffix` and `confirmation_suffix`, plus deleted/export_confirmed/purged
event types. The minimal App Covenant manifest stays unchanged. Lifecycle is an
application extension; the independent harness covers only the `provisioning`
profile.
Consumers must support the new read-only status before enabling deletion.
PUT still accepts only active or suspended, never deleted.

Let `{unit}` be `/v1/tenants/{tenantID}`, that tenant's
`/organizations/{organizationID}`, or `/members/{memberID}`:

| Request | Result |
| --- | --- |
| `DELETE {unit}` | 202 with metadata; optional existing If-Match semantics |
| `GET {unit}/deletion` | 200 metadata, or 404 when no deletion is scheduled |
| `POST {unit}/purge-confirmation` | 200 metadata after export acknowledgement |

DELETE requires an empty body. These endpoints accept no query parameters.
Metadata contains `resource_type`, `tenant_id`, `resource_id`, `deleted_at`,
`purge_after`, and, after acknowledgement, `export_sha256` and `confirmed_at`.
Its ETag is the deleted resource version. Repeated unconditional DELETE preserves
both version and deadline. Missing parents return 404; missing/stale conditional
targets return 412. The leaf DELETE's idempotent-absence semantics are unchanged.

Confirmation requires `Content-Type: application/json`, a bounded strict body:

```json
{"export_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}
```

and `If-Match` with an explicit version read after DELETE. Missing If-Match or
`*` returns 428; stale versions return 412. A non-deleted resource or replacement
of an already accepted digest returns 409. Retrying the same digest is idempotent.
Confirmation emits one `*.export_confirmed.v1` fact without changing the deleted
representation's ETag. The digest is not included in public change events.

## Export gate

1. DELETE the selected resource and retain its new ETag.
2. Read/export its frozen scope, including product data and descendants needed
   for restoration. The built-in `provision export --output <new-file>` exports
   all seven tenancy families; it does not export product data, sessions or secrets.
3. Verify and securely persist the export. For the built-in NDJSON export, use
   the validated completion footer's SHA-256. A product-specific archive may use
   its own complete artifact digest, also SHA-256 over explicitly defined bytes.
4. Send the digest and deleted ETag to the confirmation endpoint. This is an
   authenticated attestation that the control plane durably received the complete
   export. The application cannot inspect an externally held archive. A successful
   file export alone never acknowledges or authorizes a purge.
5. Keep the worker running. Without confirmation, resources remain deleted but
   are never purged, even after their retention deadline.

A parent deletion supersedes pending child purges: the tenant export receipt
covers its whole subtree, and child work waits for the tenant purge. Operators
must include all product data in the export before attesting. Deleting an
organization also removes its memberships and teams; deleting a member removes
its memberships, team memberships and access-email work. Teams and team
memberships of a deleted organization or member are frozen like other descendants. Neither deletes global principals directly.

## Offboarding a local tenant

In standalone mode, or wherever `tenant` is owned locally, a tenant is deleted without
SQL. The steps stay split between two kinds of people on purpose: a platform
administrator starts and can stop the deletion, and only someone holding the
provisioner's database credentials and the file can make it irreversible.

1. **Schedule.** On the tenant's Overview tab, an administrator repeats its slug.
   Access stops, every application receives the suspension, and the purge date is
   fixed from `CONSOLE_DELETION_RETENTION`. The journal records
   `urn:console:actor:platform` and the platform audit records the administrator.
   A platform plugin that declares `ScheduleTenantDeletion` starts it the same way;
   both journals then record `urn:console:actor:plugin:<name>`
   ([Plugins](../development/plugins.md#tenancy-commands)), which the export
   below writes as `urn:console:actor:platform`.
2. **Export.** `console provision export --tenant <id> --output <new-file>` writes
   the frozen tenant in the `console-tenant-export-v1` format: the seven families, then
   `tenant_record`, `tenant_contact` and `tenant_event`, which the purge destroys. It
   has no feed cursor, because it is not an adoption export. It prints the digest. The
   file holds personal data: hand it to the customer over an authenticated encrypted
   channel, and delete it according to the deployment's schedule.
3. **Confirm.** `console provision confirm-export --tenant <id> --export <file>`
   checks the file is complete and unmodified and that it was exported from this
   deletion, then records its digest under `urn:console:cli:provision`. The tenant's
   ETag in the file refuses one exported before the deletion, or before a cancelled one.
   The command prints the purge date, so a shortened grace period shows before it is
   too late. It refuses when the tenant is not owned locally.
4. **Purge.** The worker purges once the date has passed, the export is confirmed and
   every application holds the suspension. The tenant's page says which of these still
   holds the purge back. With `CONSOLE_PLUGINS_DIR` set, the worker first tells every
   plugin the tenant ever enabled, and every platform plugin, through `OnTenantPurge`,
   in the purge transaction; a plugin that fails is logged and the purge goes on. The
   plugin owns the erasure of its own data
   ([Plugins](../development/plugins.md#lifecycle-hooks)).
5. **Keep the proof.** `console provision purges` prints the retained receipts as
   NDJSON: resource key, generated reference, export digest and purge time, with no
   contact data. They leave with `CONSOLE_CHANGE_AUDIT_RETENTION`, so save the output
   elsewhere within that period. The purge removes the journal and the platform audit
   of the tenant, so this is the only record left, along with the file.

**Cancelling.** Until the purge, the tenant's page cancels the deletion, even after an
export was confirmed, and so does a platform plugin that declares
`CancelTenantDeletion`, under its own actor. Both go through
`cancel_resource_deletion()`, the counterpart of `schedule_resource_deletion()`,
which takes tenants only. The tenant comes back suspended whatever it was before, its
confirmed digest is forgotten, and reactivating it is a separate act. A `tenant.updated`
fact makes applications read it again.

**What this does not cover.**

- The proof covers the console only. Applications receive a suspension and keep their
  data, so erasure at the end of a contract is not complete while applications hold
  that tenant's data.
- The console does not notify the customer.
- Forcing a purge past an application that refuses the tenant still takes SQL, see
  below.
- A purged tenant's slug can read as available while applications still hold the
  suspended tenant, and a new tenant under it then ends in `Error conflict`.

## Worker and database boundaries

`CONSOLE_DELETION_RETENTION` defaults to `720h` (30 days); valid values are one
second through 3650 days. Fractional seconds round up. The deadline is fixed when DELETE commits; changing
configuration never shortens an existing deadline. The lower bound permits
short isolated tests; production policy must choose an appropriate value.
`CONSOLE_PURGE_POLL_INTERVAL` defaults to `1m`, between one second and one hour.
The worker checks at startup and each interval in both deployment modes.

The purge loop uses `CONSOLE_WEBHOOK_DATABASE_URL`, even when webhook delivery
is disabled. That role can execute narrow owner functions and list at most 100
due keys through a function; it has no direct DELETE or account/session reads.
The public role cannot confirm or purge. It schedules and cancels the deletion of a
tenant only, through `platform_schedule_tenant_deletion` and
`platform_cancel_tenant_deletion`, which fix the actor URI, and it reads the state through
`tenant_deletion_state`. Its own grants do not reach `resource_deletions`. An intent
consumed by the worker would add no protection, since the worker would honor whatever a
compromised public role deposited. The real barrier is the confirmation: a compromised
public role can freeze tenants and pass a short grace period, but it cannot make anything
be purged. Each scope is purged in its
own transaction. A failing scope rolls back and retries on a later poll; the
rest of the current batch can proceed. Cancellation reaches database calls.
Apply database statement/lock timeouts appropriate to deployment size.

Normal built-in mutations take a shared advisory lifecycle lock before row
locks. Deletion and purge take the exclusive counterpart. This deliberately
serializes infrequent lifecycle changes with writers across the instance while
reads continue. Frozen state is also protected by triggers. Lifecycle columns
are writable only through owner functions; HTTP ownership is still a startup
policy rather than a SQL grant boundary. Operator SQL is maintenance authority.

Physical purge removes:

- Tenant: domains, accounts, organizations, memberships, teams, mail outbox, scoped
  auth requests/handoffs, tenant-host sessions, and tenant/platform audit facts.
  Base-origin sessions survive with their active tenant cleared.
- Organization: its memberships, teams, resource row and matching audit facts.
- Member: its memberships, team memberships, outbox and row; retained audit actions on other
  resources replace the actor with `urn:console:actor:erased`. Global principal,
  provider links and other tenant sessions follow existing orphan retention.
- Every scope: matching publication history and materialized webhook deliveries,
  including deliveries whose publication was already pruned. Product keys must
  carry their tenant and applicable organization/member identifiers.

A global `resource_purge_events` audit row publishes the terminal `*.purged.v1`
fact atomically. It retains identifiers, last deleted ETag and export digest,
never contact data. Existing audit retention removes these terminal audit rows;
publication retention removes terminal notifications. Purge creates intentional
holes in older publication history; terminal invalidations tell consumers to
forget the scope and re-read if its keys have been recreated. Subscriptions
behind removed history receive the existing sticky history-loss marker.
In-flight HTTP notifications cannot be recalled; receivers reconcile via reads.

With applications declared (`CONSOLE_APPS`), a purge also waits until every
application that ever received the tenant has been reconciled from a snapshot
read after the deletion, because only then has it received the suspension
(migration `000018_app_sync`). Such a purge is deferred, not failed: it is
left out of the purge batch, so it never delays purges that are ready, and the
loop logs `resource purge waits for application sync` with a count on every
poll. The platform page shows which application is behind. The worker warns
at startup about applications that still have rows but are no longer
declared, since their rows hold their tenants' purges back.

An application that keeps rejecting a tenant, for example over a value it
refuses, holds that tenant's purges back for as long as it rejects. The
platform page shows `Error <code>` for it. Fix the cause in the console or in
the application. To purge anyway, knowingly leaving the suspension
undelivered, record the application as synced through the owner connection:
`UPDATE app_tenant_sync SET synced_at = now(), error_code = NULL WHERE app_id
= '<id>' AND tenant_id = '<tenant>'`.

To retire an application:

1. Decide whether its pending suspensions still matter. If the application
   will keep serving users, wait until the platform page shows every tenant
   synced in it, so it holds every suspension sent so far.
2. Remove it from `CONSOLE_APPS` and restart the worker and the server.
3. Through the owner connection, run
   `DELETE FROM app_tenant_sync WHERE app_id = '<id>'` and
   `DELETE FROM app_sync_cursors WHERE app_id = '<id>'`. Deferred purges
   that only waited for it run on the next poll. Rolling back `000018` refuses while any
deletion still waits for an application.

A blocked purge logs `resource purge failed`; successful batches log a count.
Use the deletion metadata to detect overdue confirmed work. An operator may
inspect `resource_deletions` through the owner connection, and reads
`resource_purge_events` with `console provision purges`. Repair a failing product hook or dependency, then allow a retry;
do not grant runtime table DELETE to work around it.

## Product extension

Every product write must call `persistence.LockLifecycleWrites` before row locks
and `persistence.RequireLiveResource` for its tenant and applicable organization
or member, in the same RLS transaction. Product cores keep their own ports and
do not import another core context. Product export must include all descendants
before the control plane sends its acknowledgement.

A product migration replaces `purge_product_resources(kind, scope, target)` to
delete its own descendants in dependency order within the caller's transaction.
The built-in implementation removes nothing; migration `000018_app_sync` makes
it defer the purge (`P7520`) until the applications have the suspension, and a
replacement must keep that guard. Keep the fixed search path
and revoke PUBLIC execution. Never make external calls or commit from this hook.
Unknown product foreign keys make purge fail closed. Tests exercise a real
product FK, prove rollback, replace the hook and retry successfully. Product
migrations must restore their previous hook on rollback; refuse rolling back
console migrations until dependent product migrations have been removed.

## Logs, backups and rollback

Deletion in this database does not erase logs, exports, replicas managed outside
the transaction or backups. Before production, record an explicit maximum age
for each copy and configure its storage lifecycle. An engineering baseline is
30 days for external logs and 35 days for rolling backups, subject to the actual
deployment's documented policy. Verify the configured expiry, not just this text.
Exports require their own access controls and deletion schedule.

Keep a restricted record of completed purges, from `console provision purges`, outside
a restored backup's time window. Restore backups into an isolated environment, replay those removals and
validate the result before reopening traffic or restarting delivery workers.
Never claim that a live database purge has already erased an older backup.

The down migration refuses while deletion requests remain. Complete them or
ship a forward fix. Once purges have completed, rollback can drop lifecycle
metadata and terminal audit, but cannot restore removed data. Coordinate rollback
with all writers stopped; use reviewed backups for recovery when appropriate.

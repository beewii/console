# Roadmap: the control plane by functional slice

Status: plan, 2026-10-19. Slices 0 to 6 are implemented.

This plan brings the control-plane capabilities of [Vision](vision.md) into the
console. `../demo/console-demo` (`docs/demo.md`, slices 2, 3, 6, 8 and 10) is
the reference implementation. Port its code with the `CONSOLE_DEMO_` prefix
changed to `CONSOLE_`, and leave out its demo stack, its Dex integration and
its payment webhook. Its gateway configuration (D8) is replaced by the service
bindings of D6.

One reviewable change per slice. Every slice follows [AGENTS.md](../AGENTS.md):
numbered up/down migration pairs, every middleware active on new routes, full
document and HTMX fragment tests, documentation and `doc.go` updated with any
structural change, and `make verify`.

## Starting point (2026-10-19)

- The console serves App Covenant (manifest, PUT/GET/DELETE, ETags, events with
  cursor, signed webhooks, lifecycle) in `standalone` and `managed` modes.
- Teams and team memberships are built-in tenancy families.
- Tenancy changes are published as identifier-only facts in
  `change_publication` (`ChangeStore.ReadChanges`).
- No outbound App Covenant client. Latest migration: `000017_teams`.

## Decisions

- D1 Suspension: every revocation in an application is a PUT with
  `status: suspended`; the console never deletes remotely.
- D2 Registry: applications are declared in configuration (`CONSOLE_APPS`),
  not through a registration API.
- D3 Observation: the console polls each application's `/v1/events` with a
  stored cursor. Webhook reception from applications is not planned.
- D4 Spend and usage are never read or displayed.
- D5 Identity: the console never sends `identity`. Applications link
  provisioned members by verified email at sign-in.
- D6 Service bindings: an application that calls another one, such as chat
  calling Xolo, receives per tenant an App Covenant service binding, an
  extension outside the draft
  (`../app-covenant/contract/extensions/service-binding.md`): the provider's
  endpoint on the tenant host, the audience its tokens carry, and a status.
  Bindings are enabled by configuration (`CONSOLE_APP_<ID>_BINDINGS`), never
  carry a credential and grant no right.

## Slice 0: product identity (0.5 day)

Outcome: the repository is the Beewii console, not a renamable template.

- Remove `make rename`, `scripts/rename/` and `.rename.json`, and the
  "Use this repository as a template" README section.
- Check: `make verify`; no reference to `rename` remains outside git history.

## Slice 1: application registry (2 days)

Outcome: `/platform/applications` lists each declared application with its
reachability, contract version, capabilities and write authority per resource
family, read over mTLS when the page loads. An unreachable application never
hides the others.

- `internal/core/appsync` (standard library only): domain `App`, port
  `AppReader`, service `Directory`.
- `internal/adapter/driven/appcovenant`: mTLS client (TLS 1.3, client
  certificate, CA pool, no redirects, bounded bodies, random `X-Request-ID`,
  `{"error":{"code"}}` envelope, opaque ETags). This slice uses GET manifest,
  health and ownership only.
- Configuration: `CONSOLE_APPS` (comma list, IDs `^[a-z][a-z0-9]{0,15}$`,
  unique, at most 8); per application `CONSOLE_APP_<ID>_NAME`,
  `_PROVISIONING_URL` (`https` origin without path), `_PUBLIC_URL` (`http(s)`
  origin, host differs from the console, `https` in production),
  `_HEALTH_PATH` and `_OWNERSHIP_PATH` (optional absolute paths);
  `CONSOLE_APPSYNC_CLIENT_CERT_FILE`, `_CLIENT_KEY_FILE`, `_CA_FILE` (required
  when `APPS` is set), `CONSOLE_APPSYNC_TIMEOUT` (`10s`, 1s to 1m).
- Statuses: `reachable`, `unhealthy`, `incompatible` (contract outside the
  supported range), `unreachable`, each with a fixed code such as
  `connection_failed`, `timeout`, `tls_failed` or `http_<status>`.
- Check: with one application stopped, the page shows it unreachable and still
  renders the others.
- Scope: the page belongs to the platform pages, so it exists only with local
  administration; elsewhere `serve` logs that declared applications are not
  listed. Their configuration is validated in every mode, because slice 2
  provisions them in both. The page stops all reads after 20s, below the 30s
  write timeout, whatever `CONSOLE_APPSYNC_TIMEOUT` says.

## Slice 2: outbound provisioning (3 days)

Outcome: creating a tenant provisions its tenant, domain
`<slug>.<application public host>`, organizations, members, organization
memberships, teams and team memberships into every application. The platform
pages show per application `Synced HH:MM UTC`, `Pending` or `Error <code>`.
Suspending in the console suspends in every application.

- `appsync` domain: `TenantSnapshot`, `Plan(snapshot, app) []Write`, ordered
  tenant, domains, organizations, members and memberships with active owners
  first (avoids `409 last_owner`), then teams and team memberships. Tenants
  that exist only in an application are ignored.
- One error type `RequestError{Code, Status, RetryAfter}`; `Transient`
  decides retry.
- Worker loop per application in `internal/cli/worker.go`: full pass at start,
  after an expired cursor and every full interval; otherwise read touched
  tenants from `change_publication`, reconcile each whole tenant, checkpoint.
  Manifest checked before any write. Network errors, 429, 5xx and
  `parent_not_found` back off from 2s to 60s without checkpoint. 400, 403 and
  409 are recorded on the tenant and the cursor advances.
- Configuration: `CONSOLE_APPSYNC_POLL_INTERVAL` (`2s`, 100ms to 1m),
  `CONSOLE_APPSYNC_FULL_INTERVAL` (`5m`, 1m to 24h, greater than the poll).
- Migration `000018_app_sync`: `app_sync_cursors(app_id, position,
  updated_at)`, `app_tenant_sync(app_id, tenant_id, attempted_at, synced_at,
  error_code)`, cascading on tenant purge; privileges to the provisioner role,
  `SELECT` on `app_tenant_sync` to the application role.
- Store `app_sync_store.go` with one repeatable-read, read-only tenant
  transaction per snapshot.
- Check: create a tenant, then `GET /v1/tenants/{id}` on each application with
  the console certificate returns it; suspend its domain, each returns
  `suspended`. Logs contain no email.
- Differences from the plan: the console deletes organization memberships,
  teams and team memberships as rows, which a snapshot cannot show. After the
  planned writes, the worker lists these collections in the application and
  suspends every active item the console no longer declares, so a removal in
  the console is a suspension everywhere (D1) without storing what was sent.
  The migration is `000018_app_sync`; `RecordTenant` drops the outcome of a
  tenant purged during its reconciliation.
- A purge removes what is left to suspend, so migration `000018` makes the
  purge hook wait until every application that received the tenant has synced
  a snapshot read after the deletion. `synced_at` is that snapshot time, read
  under the lifecycle lock.
- Content errors without an HTTP status (`invalid_response`,
  `response_too_large`, `invalid_request`, `invalid_destination`) are
  rejections, not transient: they no longer block an application's pass.
- The syncer records the tenant (`BeginTenant`) under the lifecycle lock
  before reading its snapshot, so an interrupted sync, or a child deleted
  after the snapshot, still holds the purge back. Only one worker syncs an
  application, through a PostgreSQL session lock checked every second with a
  one-second deadline; a new holder waits the client timeout plus three
  seconds before writing.
- A `429` is retried in place after its `Retry-After`, up to five times. A full
  pass stopped by an application-wide failure resumes at the first tenant left
  unfinished.
- Purges waiting for a sync are left out of the purge batch, the worker warns
  about undeclared applications that still hold purges back, and rolling back
  `000018` refuses while a suspension is undelivered.
- A rejected write never stops the tenant's other writes. A write refused with
  `conflict` is retried after them, in rounds while a round makes progress; a
  `parent_not_found` that follows a rejection is set aside and sent again once
  the conflicts are resolved. The first rejection is recorded and stale
  suspensions are still sent, except below an organization the console does
  not declare active: applications refuse to suspend its last owner
  membership, and its children grant no access.
- A deleted tenant's application hostnames are suspended before its purge, so
  a purged UUID provisioned again under another slug finds its old host
  suspended.
- The contract has no domain list, so `app_tenant_sync.hostnames` keeps every
  hostname sent: a slug change suspends the previous ones.
  `tenant_domain_history`, filled by a trigger on `tenant_domains`, records
  that a tenant has had a console hostname; deleting its last one suspends the
  application host, because a deleted domain leaves no status to tell a
  suspended one from an active one. A tenant that never had a console
  hostname keeps an active host.
- A tenant-level transient failure is retried on its own backoff by the
  incremental passes; the pass and the cursor go on. Only a failure of the
  whole application stops a pass.
- Stale suspensions are sent even when a planned write is rejected. The
  syncer also lists the tenant's organizations and members, so a purged
  tenant whose UUID is provisioned again has its previous incarnation
  suspended. A console failure before any write is recorded as
  `console_error`.
- Open: an owner transfer combined with an email move between the same two
  members may be refused by an application's last-owner rule; done in two
  steps in the console, it converges.
- Open: App Covenant keeps a suspended resource's slug or email reserved and
  has no release operation. Reusing a deleted team's slug, or a purged
  resource's slug or email, in the console leaves `Error conflict` in the
  applications that still hold the old resource. Recovery: give the new
  resource another slug or email.

## Slice 3: launcher and settings links (1.5 days)

Outcome: a signed-in user on a tenant host sees the tenant's applications with
their status and opens one in a new tab. Tenant owners also see the settings
deep links each application declares.

- Configuration per application: `CONSOLE_APP_<ID>_LAUNCH_PATH` (default `/`,
  absolute path) and `_SETTINGS_LINKS` (optional comma list `label=path`; a
  path may contain `{organization}`).
- `/o/{organizationSlug}/` on a tenant host becomes the launcher, built from
  configuration and `app_tenant_sync`. A card opens once the tenant has synced
  at least once; before that it shows `pending`. A later error shows
  `error <code>` and keeps the link. Without declared applications the page
  keeps its current content.
- A tenant created without a console domain gets `<slug>.<base URL hostname>`,
  so every owner has a tenant host and a launcher.
- Check: full document and HTMX fragment tests for each card state and for
  owner and member views.
- Differences from the plan: the launcher works in both deployment modes, so
  serve builds the application directory whenever applications are declared;
  only `/platform/applications` needs local administration. The shared base
  origin, which resolves no tenant slug, keeps the setup steps. The default
  domain applies to tenants created on the platform page.

## Slice 4: observation (2 days)

Outcome: the platform pages show, per tenant and application, the last event
read back from the application and flag drift between desired and effective
state.

- `appsync`: a second loop per application reading `GET /v1/events` with its
  own cursor (`GET /v1/events/cursor` at start or after expiry), recording the
  last event type and time per tenant without payload contents.
- Migration `000019_app_observation`: `app_event_cursors`,
  `app_tenant_observation(app_id, tenant_id, last_event_type, last_event_at)`.
- A tenant is ready when every application has synced and observed it; the
  platform pages and the launcher use this state.
- Check: a change made in an application on a family it owns appears for the
  tenant within the poll interval.
- Differences from the plan: drift is a change the console did not make. The
  syncer issues the `X-Request-ID` of every write, the application stamps it
  on the event it causes, and an event carrying another request ID marks the
  tenant as drifting and triggers its immediate reconciliation; the drift ends
  when that succeeds. Request IDs are remembered in memory for an hour, so
  after a restart the events of earlier writes read as external once. The
  observer runs under the syncer's lease and applies each page with its
  checkpoint in one transaction. `app_tenant_observation` also keeps
  `observed_at` and `external_at`, in database time, and
  `app_event_cursors.observed_until`, the horizon: the database time taken
  before requesting a page that caught up with the feed. A tenant counts as
  observed once the horizon is past the end of its last successful sync,
  `app_tenant_sync.completed_at`, recorded by the database after the last
  write (the snapshot time precedes the writes), so tenants synced before
  observation started, and syncs that changed nothing, are ready too. The feed's end is captured before
  a lease's first write, which waits for it; an expired or missing cursor
  restarts at the feed's end, records `restarted_at` and triggers a full pass,
  and only a sync completed after the restart counts as observed. Readiness
  covers what the application has published: an event held behind one of its
  unsettled lower sequences may still arrive after a tenant shows ready. A
  catch-up reads at most 100 pages before waiting one poll interval, and a page
  with more to read that keeps its cursor is rejected. The launcher shows
  `updating` while a drift waits for its reconciliation. The launcher badge shows `ready` once
  synced and observed, and the link still opens once synced.
  Drift does not yet take each family's write authority into account; that
  comes with restricting writes to the families an application declares
  `control_plane`.

## Slice 5: support view (1.5 days)

Outcome: a platform administrator opens a tenant and sees its state in each
application, sync errors, health and readable settings, without any content.

- Read-only page `/platform/tenants/{id}` using the App Covenant client:
  `GET /v1/tenants/{id}`, member count, and the application reads its manifest
  declares (for Xolo, quotas and alerts). Spend stays absent (D4).
- Check: page tests prove no content field is rendered.
- Differences from the plan: the minimal manifest declares no reads, so each
  application's readable settings are declared in configuration,
  `CONSOLE_APP_<ID>_SUPPORT_READS=label=path|field|...`. A path must contain
  `{tenant}` and may contain `{organization}`; only the named fields' scalar
  values are shown. The tenant's representation is reduced to slug, name and
  status, and members are counted from their status alone. The no-content
  guarantee is enforced where values leave the App Covenant adapter, and the
  page tests render exactly those values.

Superseded in the console shells slice: the page keeps the tenant's
identity and provisioning and no longer renders member counts or support
reads, which the administrator shell must not show.

## Slice 6: resilience (0.5 day)

Outcome: proof of the out-of-band argument without a demo stack.

- Integration test with a controlled App Covenant server: the worker
  provisions a tenant; with the worker stopped, a member added in the console
  stays pending while the application keeps its state; after restart the
  member is provisioned from the change feed.
- Differences from the plan: a new lease always starts with a full pass, so
  the pending member arrives through the restart's full pass; the change feed
  is proven by a later member added once that pass is observed, the full
  interval being an hour. The test, in `internal/cli` and part of
  `make test-integration`, also proves that the console's own
  writes are not taken for drift and that a change made in the application is
  flagged and reconciled. The worker is stopped only once its last sync is
  observed: request IDs are kept in memory, so events left unread at a stop
  read as external after the restart and cost one reconciliation.

## Order and effort

| Slice | Depends on | Days |
|---|---|---|
| 0 Product identity | - | 0.5 |
| 1 Application registry | - | 2 |
| 2 Outbound provisioning | 1 | 3 |
| 3 Launcher | 2 | 1.5 |
| 4 Observation | 2 | 2 |
| 5 Support view | 1 | 1.5 |
| 6 Resilience | 2 | 0.5 |
| 7 Console shells | 0-6 | - |
| 8 Interface language across applications | 2, 4 | - |
| 9 Correct a tenant | 7 | 3-4 |

## Slice 7: console shells

Outcome: the two shells of the design "BeeWii Console - UX des deux shells"
(canvas v3), on the BeeWii design system and shadcn-templ v2 beta.15.

- User shell on tenant hosts: a full-screen home (launcher, a queue of what
  the role should handle, the viewer's access), then a collapsible sidebar
  with the Workspace group (overview, people, person page, Add people, bulk
  actions, organizations, access review, activity in sentences,
  applications), the Organization group (overview, members with inline roles
  and Undo, member panel, add member by exact address, teams, activity), and
  You (Your access, profile). Ctrl K searches pages, actions, and the people
  the viewer manages. "Workspace" names the tenant in this shell.
- Administrator shell under `/platform`: Operations (queue, application
  health, tenants by state), Tenants (views, search, pages), a tenant page
  with lifecycle, provisioning (polled while it settles), domains, and
  activity, a creation form with a live address check, a typed confirmation
  to suspend, and a page per application.
- New reads and writes: access email state per account and its resend for a
  tenant owner and for the platform (not audited: an account event is
  published to applications as a member change), tenant memberships, a
  person's teams, organization owners by name, organization activity, the
  exact address lookup, tenant creation time, domains, platform activity, and
  the address check. No migration.

## Slice 8: interface language across applications

Status: implemented on branch `feat/member-locale`. The synchronization model is
described in [Applications](operations/applications.md#interface-language).

- `users.locale` (migration `000020_user_locale`) is the person's choice,
  chosen in the console (`POST /locale` while signed in) or adopted from an
  application, and renders the console for that account.
- The console speaks App Covenant `0.1.0-draft.3`: member `locale` on the
  provisioning API, and outbound to the applications that declare draft.3.
- Per application and member, the ETag of the console's last write
  (migration `000021_member_sync_etags`) tells its own events from a
  person's; a language chosen in an application is adopted and written to the
  other draft.3 applications with `If-Match`, never back to its origin.

## Slice 9: tenant record

Status: implemented on branch `feat/tenant-corrections`. It replaces the first
version of this slice, which wrote the first owner's address blind.

- Outcome: each tenant has a reference and a record both shells can correct, at
  `/platform/tenants/{id}/edit` and `/admin/settings` (permission `manage_tenant`).
  Search finds a tenant by its reference, and a conflict page no longer answers for
  a refusal.
- Migration `000023_tenant_record`: `tenant_profiles` under forced row security, with
  a trigger giving every tenant a row; `tenant_follow_up` reads the reference and the
  owner state for one tenant at a time; `record_platform_tenancy_event` writes the
  tenant journal under the fixed `urn:console:actor:platform`, for a closed list of
  acts. `tenant.record_updated` stays out of publication, and a rename is published
  once, by its tenant journal row.
- The platform pages rest on the owner state rather than the outbox: a failed
  email no longer stops flagging a tenant when its row reaches its retention.
- Limits: the address check reads the hostnames applications received
  (`app_tenant_sync.hostnames`) and not `tenant_domain_history`, which holds tenant
  IDs only. A purged tenant takes those rows with it, so its slug still reads as
  available while an application keeps it reserved; the limit noted in slice 2
  stands.

## Slice 10: tenant contacts

Status: implemented on branch `feat/tenant-corrections`.

- Outcome: the operator sees and corrects a tenant's contacts and recovers a tenant
  with no owner, and the customer is told. A tenant owner manages contacts in
  `/admin/settings`, and another person's name and address on their page.
- A sign-in stamps only the tenant it entered, in `HandoffStore.Complete` and
  `SessionStore.SelectTenant`. "Never signed in" now means it, and it decides what
  the operator may correct. Dates written before this fix over-report sign-ins,
  which fails safe: a correction is refused and replacement applies.
- Migration `000024_tenant_contacts`: `tenant_contacts` under forced row security,
  removed by cascade with its account; the outbox message type
  `tenant_notice.send.v1`; contact facts stay out of publication; more acts allowed
  in `record_platform_tenancy_event`.
- `CONSOLE_PRIVACY_NOTICE_URL` appears at sign-in and in every email.

## Slice 10b: tenant follow-up

Status: implemented on branch `feat/tenant-corrections`.

- Outcome: the operator judges a tenant's adoption without seeing its members, in the
  tenant list and on a Follow-up tab. The Contacts tab adds each contact's sign-in dates.
- Migration `000026_tenant_volumes`: `tenant_follow_up` adds active, suspended and
  never-signed-in accounts, the organization count and the last sign-in.

## Slice 10c: tenant journeys

Status: implemented on branch `feat/tenant-corrections`.

- Outcome: no dead end at creation or when changing an owner. No migration.
- Creation goes through server-rendered steps: identity, first owner and contacts,
  address, review. Nothing is stored before the last one, which writes the tenant, its
  record and its contacts in one transaction.
- Owner handover: an owner removes their own role once another active owner exists, the
  last-owner page leads to People, and an organization page appoints an owner.
- Suspending a domain asks for its hostname, as suspending a tenant asks for its slug.
- Check: create a tenant with contacts, recover a tenant with no owner, and hand a
  tenant over to another owner in a browser.

## Slice 11: standalone offboarding

Status: implemented, with the cancellation it gave to slice 15. The procedure is in
[Resource lifecycle](operations/resource-lifecycle.md#offboarding-a-local-tenant).

- Outcome: a tenant is deleted without SQL, with proof, and a mistake can be undone until
  the purge.
- An administrator schedules the deletion on the Overview tab by repeating the slug, and
  cancels it from a panel on every tab of the tenant. The panel gives the purge date and
  what holds it back: the export, the grace period or an application.
- The operator exports with `provision export --tenant`, confirms with
  `provision confirm-export`, and reads the receipts with `provision purges`.
- The worker applies the audit and publication retention in standalone too.
- Migration `000027_tenant_offboarding`.
- Check: schedule, cancel, reactivate; schedule again, export, confirm an older file
  (refused) then the right one, see the purge and read its receipt.

## Next slices

Not started. Effort is an order of magnitude, to confirm when each slice is scoped.

| Slice | Content | Outcome | Days |
|---|---|---|---|
| 12 Application erasure | Erasure propagated to applications at the end of a contract (GDPR Art. 17, 19 and 28.3.g) | End of contract reaches the applications | to estimate |
| 13 Customer information | Self-service per-tenant export for the owner through a job, a per-tenant privacy notice URL, platform acts visible to the customer | Self-service export | to estimate |
| 14 Per-application activation | No activation, no write; deactivation suspends. Opt-in for new tenants, existing ones stay active. Not billing | Data only goes to the applications in use | 3-4 |
| 15 Explained suspension | Closed list of reasons (`contract_end`, `security`, `customer_request`, `non_compliance`), owners notified, the host stays 404 for anonymous visitors | Customer informed | 1.5 |
| 16 Addresses | Add, remove and choose the primary domain on the platform, domains read-only in `/admin/settings`, slug change with a preview of hostnames and quarantined former slugs | Domains and slug can be changed | 4-5 |

## Deviations from repository rules (to document when implemented)

1. The console reads the application list dynamically (`CONSOLE_APP_<ID>_*`);
   every field keeps a default and a validation rule. Documented in
   [Configuration](operations/configuration.md) and `internal/config/doc.go` (slice 1).
2. The provisioner role also runs outbound sync and observation. Documented
   in [Applications](operations/applications.md) and `internal/cli/doc.go` (slice 2).
3. `app_tenant_sync`, `app_sync_cursors` and the observation tables carry no
   RLS, like `tenants`, because they hold identifiers and codes only.
   Documented in migration `000018_app_sync` and
   `internal/adapter/driven/persistence/doc.go` (slice 2).

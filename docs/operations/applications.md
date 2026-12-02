# Applications

The console declares the applications it controls, provisions them out of band and observes them. It never sits on their data path; see [Vision](../vision.md).

## Registry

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
reads `CONSOLE_APP_<ID>_SUPPORT_READS`, but no page renders them.

## Launcher

On a tenant host, in both deployment modes, the home page `/` is the launcher:
one tile per declared application that is not headless, with its status for
the tenant, read from the console's own sync records (`ready`, `pending` until
the first successful sync, `updating` while drift is reconciled, or `error
<code>`, which keeps the link). A tile opens the application in a new tab on
`<slug>.<application public host>` at `CONSOLE_APP_<ID>_LAUNCH_PATH`; the
console is not involved afterwards. Tenant owners find each application's
`CONSOLE_APP_<ID>_SETTINGS_LINKS` deep links, per organization, on
`/admin/applications`. If the sync records cannot be read, the home shows a
notice instead of the launcher. `/o/{organizationSlug}/` now leads an
organization manager to its overview and anyone else to the home. A tenant
created on the platform without a console domain gets `<slug>.<base URL
hostname>`, so every owner has a tenant host and a launcher.

An application declared with `CONSOLE_APP_<ID>_HEADLESS=true` has no page for
its users, such as a bridge that turns the console's writes into accounts of an
identity provider. The launcher and `/admin/applications` leave it out, and a
home whose declared applications are all headless shows the empty state. The
console still provisions and observes it, and the platform pages still list it
with its status. Its sync errors show there only: a tenant owner's overview
counts and flags the applications of the launcher. `PUBLIC_URL` stays
required, because the console sends each application the tenant's host below
it. A headless application cannot declare `SETTINGS_LINKS`.

## Outbound provisioning

The worker reconciles every console tenant into each declared application, in
both deployment modes, with the provisioner role: the tenant, one domain
`<slug>.<application public host>`, its service bindings, its organizations,
members, organization memberships, teams and team memberships, as idempotent
PUTs over mutual TLS. An application that declares
`CONSOLE_APP_<ID>_BINDINGS` gets one App Covenant
service binding per target and tenant
(`/v1/tenants/{tenantID}/service-bindings/{targetID}`): the endpoint
`<scheme>://<slug>.<target public host>[:port]<CONSOLE_APP_<TARGET>_API_PATH>`,
the audience `CONSOLE_APP_<TARGET>_AUDIENCE`, and a status suspended whenever
the tenant or its host is. A binding removed from the configuration is
suspended while the application keeps at least one; removing the last one
leaves it as it was, which is harmless since a binding grants no right.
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
[Resource lifecycle](resource-lifecycle.md).

## Observation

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

## Interface language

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

## Reserved slugs and emails

Applications keep a suspended resource's slug or email reserved, as App
Covenant requires. Reusing, in the console, the slug of a deleted team, or the
slug or email of a purged tenant, organization or member, or a tenant slug
another tenant used before, makes that write fail with `Error conflict` in
every application that still holds the old resource. To recover, give the new
resource another slug or email in the console; the next pass succeeds.

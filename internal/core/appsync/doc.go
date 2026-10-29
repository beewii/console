// Package appsync owns the console's view of the applications it controls out
// of band. Applications are declared in configuration, never registered at
// runtime. The directory reads each application's App Covenant manifest,
// optional health and optional write authority on demand, within a per-call
// budget, and stores nothing. An unreachable application never hides the
// others. The context knows App Covenant only through the narrow AppReader
// port; transport, TLS and response decoding belong to an adapter.
//
// The Syncer reconciles the console's tenants into one application as
// idempotent whole-tenant PUTs planned by domain.Plan: parents first, active
// owners first, teams last, suspension instead of removal, never an identity.
// An application declared with bindings also gets one App Covenant service
// binding per target after the domains (domain.Binding): the target's endpoint
// on the tenant host, its audience, and a status suspended with the tenant or
// its host. Bindings carry no credential and grant no right.
// The console deletes organization memberships, teams and team memberships as
// rows, and a purged tenant's UUID may come back, so after the plan the Syncer
// lists the tenant's organizations and members and the child collections of
// every organization either side has, and suspends every active item the
// console no longer declares (domain.Stale), even when a write of the plan was
// rejected; a list whose parent is missing holds nothing. Children of an
// organization the console does not declare active are left alone: they grant
// no access, and suspending a last owner membership is always refused. The
// service bindings are listed, and a binding removed from the configuration
// suspended, only while the application declares at least one binding: one
// that serves none may not serve the extension and would answer 404, so
// removing an application's last binding leaves it as it was, which is
// harmless since a binding grants no right. Organizations and
// members are never removed before their deleted status has been sent. A
// console failure before any write is recorded as console_error. The Syncer follows the change feed between
// full passes and only checkpoints after every touched tenant was handled.
// A transient failure of one tenant is recorded and the tenant is retried on
// its own backoff, from 2s to 60s and honoring Retry-After, by the following
// incremental passes; the pass, the cursor and the other tenants go on. This
// includes a console error confined to that tenant, such as its snapshot. A
// failure of the whole application (no response, 429, incompatible contract)
// stops the pass at once and backs off, as does a failure to save the cursor; the next attempt of
// a full pass resumes at the tenant it stopped at. A 429 is first retried in
// place, up to five times after its Retry-After, so a tenant larger than one
// rate-limit window still completes. A rejected write never stops the
// tenant's other writes; a write refused with a conflict is retried after them,
// in rounds while one makes progress, which lets an email move between
// members, and a parent_not_found that follows a rejection is set aside and
// sent again once every conflict is resolved. The first rejection is recorded on the tenant and retried by
// the next full pass. An owner transfer combined
// with an email move between the same two members can still be refused by an
// application's last-owner rule; it shows as an error on the platform page and
// converges once done in two steps in the console.
//
// Before reading a tenant's snapshot, the Syncer records that the application
// may hold it (BeginTenant), so the purges of the tenant and of its children
// wait for a successful sync. It also keeps every hostname it sent, because
// the contract has no domain list, so a slug change suspends the previous
// hostnames. The console records every tenant that has had a console
// hostname (tenant_domain_history), so deleting the last one suspends the
// application host even when that domain's suspension was never sent, and
// even before the application first synced the tenant. Only one worker syncs
// an application at a time (AppLease):
// writes are idempotent, but snapshots read at different times are not safe
// to interleave, since an older one could undo a newer suspension. Each lease
// check has its own one-second deadline, so a lost or hung lock connection
// cancels the pass within LeaseLossDetection; a new holder waits the client
// timeout plus LeaseLossDetection plus one second before its first write.
//
// Launches builds the launcher cards of one organization from the recorded
// sync outcomes, never calling the applications: an application opens on the
// tenant host once the tenant has been synced into it at least once, and keeps
// opening after a later failed sync.
//
// Under the same lease, the Syncer observes the application's event feed from
// a cursor stored per application, captured at the current end of the feed at
// first and after it expires. It records, per tenant, the last event's type
// and time and when it was observed, never an event's content, and applies
// each page together with its checkpoint. Every write carries a request ID
// the Syncer issued, and the application stamps it on the event it causes;
// an event with another request ID is a change the console did not make. It
// marks the tenant as drifting and schedules its immediate reconciliation,
// whose success ends the drift. The feed's end is captured before the first
// write of a lease, and writes wait until it is, so no event of the lease's
// writes is missed; when events are missed anyway, after an expired cursor or
// a lost one, observation restarts at the feed's end, records the restart and
// asks for a full pass, which reconciles whatever changed unobserved. A
// catch-up reads at most 100 pages back to back before waiting one poll
// interval, and a page that has more to read must move the cursor. The observation horizon is the
// store time taken before requesting a page that caught up with the feed: every
// event published by then has been read. A tenant is ready in an application
// once its last successful sync completed after observation last restarted and
// the horizon is past that completion, recorded in store time after the last
// write. This covers tenants synced before observation started and syncs that
// changed nothing. The horizon only covers what the application has published:
// an event held behind one of its unsettled lower sequences may arrive after a
// tenant is ready.
//
// An application whose manifest declares a contract carrying member locale
// (domain.SupportsMemberLocale: 0.1.0-draft.3 or later) is sent each
// member's locale, omitted when empty; one on draft.2 is never sent nor read
// for one. For such an application every member step is serialized under one
// lock (member.go): a PUT carries If-Match with the ETag recorded for the
// console's last write of that member there (SyncStore.MemberETag) and records
// the ETag it gets back in the same step. The observer handles each member
// event on its own: one with the console's request ID or the recorded ETag is
// its own; any other is read back (AppWriter.Member) and compared with the
// desired member read then (DesiredState.Member). Equal records the ETag as
// the console's own; a difference by locale only is the person's choice and
// is adopted through the LocaleAdopter, which publishes a member change: every
// other application then receives it through the change feed, and the
// application that made the choice is not written back while it still holds
// the adopted representation. Any other difference, including a locale the
// console refuses (domain.ErrLocaleRefused), is drift. A 412 on a member PUT
// is read back and the same rule applied before writing again; a read-back
// equal to the refused body is the console's own earlier write. A member PUT
// that got no response is kept in memory and sent again with the same body,
// condition and request ID before anything else for that member, and that
// member's events wait: the page is not applied, so the cursor never passes
// them. Once it succeeds, the desired member is written after it when it has
// moved on since. A reconciliation that no longer sends a member, such as
// after a purge, drops its unanswered write, so its events stop waiting. The
// manifest is read before observation starts, so the observer handles member
// events this way from its first page. Each application has its own lease and worker, so steps of one member
// are serialized within an application; across applications the desired
// value lives in the console and every adoption is a change-feed entry each
// application's Syncer reconciles after it, so all of them end on the last
// adopted value. The adopted representations are forgotten whenever events
// may have been missed or a new lease starts, so the next pass writes every
// member.
//
// Support reads one tenant's state in every application: reachability, the
// tenant's representation reduced to slug, name and status, its member count
// by status, and the support reads an application is declared with, each
// showing only its named fields' scalar values. Every read is tenant-scoped,
// bounded and read-only. No page renders it: the administrator shell shows
// no member count or declared read, and the read is kept for a future support
// mode under its own control.
package appsync

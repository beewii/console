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
// The console deletes organization memberships, teams and team memberships as
// rows, so after the plan the Syncer lists those collections in the
// application and suspends every active item the console no longer declares
// (domain.Stale); organizations and members are never removed before their
// deleted status has been sent. The Syncer follows the change feed between
// full passes and only checkpoints after every touched tenant was handled.
// A transient failure of one tenant is recorded and the pass goes on, so one
// tenant never holds back the others; the pass then backs off from 2s to 60s,
// honoring Retry-After, without checkpointing. A failure of the whole
// application (no response, 429, incompatible contract, console database)
// stops the pass at once. Rejections are recorded on the tenant and retried by
// the next full pass.
//
// Before its first remote write for a tenant, the Syncer records that the
// application may hold it (BeginTenant), so the tenant's purges wait for a
// successful sync. It also keeps every hostname it sent, because the contract
// has no domain list: a slug change suspends the previous hostnames, and a
// tenant without console hostnames keeps the suspension the application
// already holds. Only one worker syncs an application at a time (AppLease):
// writes are idempotent, but snapshots read at different times are not safe
// to interleave, since an older one could undo a newer suspension.
package appsync

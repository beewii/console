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
// stops the pass at once; the next attempt of a full pass resumes at the first
// tenant left unfinished. A 429 is first retried in place, up to five times
// after its Retry-After, so a tenant larger than one rate-limit window still
// completes. A
// write refused with a conflict is retried once after the tenant's other
// writes, which lets an email move between two members. Rejections are
// recorded on the tenant and retried by the next full pass.
//
// Before reading a tenant's snapshot, the Syncer records that the application
// may hold it (BeginTenant), so the purges of the tenant and of its children
// wait for a successful sync. It also keeps every hostname it sent, because
// the contract has no domain list, so a slug change suspends the previous
// hostnames. It records whether the tenant has had a console hostname, so
// deleting the last one suspends the application host even when the
// suspension of that domain was never sent. Only one worker syncs an application at a time (AppLease):
// writes are idempotent, but snapshots read at different times are not safe
// to interleave, since an older one could undo a newer suspension. Each lease
// check has its own one-second deadline, so a lost or hung lock connection
// cancels the pass within LeaseLossDetection; a new holder waits the client
// timeout plus LeaseLossDetection plus one second before its first write.
package appsync

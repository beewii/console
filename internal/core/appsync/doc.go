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
// Transient failures stop the pass and back off from 2s to 60s, honoring
// Retry-After; rejections are recorded on the tenant and retried by the next
// full pass. A single worker per database is assumed: concurrent workers stay
// correct, because writes are idempotent, but repeat each other's work.
package appsync

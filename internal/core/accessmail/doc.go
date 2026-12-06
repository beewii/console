// Package accessmail processes the PostgreSQL access-email outbox. Messages
// contain identifiers only; recipient data is resolved at claim time and must
// never be logged. Three message types share the outbox and its retention: the
// access email to one tenant account, a notice telling a tenant's owners that
// the platform operator acted, which carries no detail, and the platform access
// notice telling a principal that the platform team gave it a console grant. The
// first two carry a tenant and an account and name the tenant; the platform
// notice carries a principal only, names no tenant, and is delivered only while
// that console grant still exists when the worker reads its recipient: a
// revocation withdraws it from the queue. A grant revoked between that read
// and the send does not stop the mail: it grants nothing, and the person's
// next sign-in finds no platform role. The worker then finds the row gone from
// processing, and leaves it as it is.
package accessmail

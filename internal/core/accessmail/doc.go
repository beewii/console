// Package accessmail processes the PostgreSQL access-email outbox. Messages
// contain tenant and account identifiers only; recipient data is resolved at
// claim time and must never be logged. Two message types share the outbox and its
// retention: the access email to one account, and a notice telling a tenant's
// owners that the platform operator acted, which carries no detail.
package accessmail

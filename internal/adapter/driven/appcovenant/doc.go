// Package appcovenant is the console's outbound App Covenant client. It speaks
// to each declared application's provisioning API over mutual TLS 1.3 with the
// console client certificate and a private CA pool. It never follows
// redirects or ambient proxies, bounds every response body, and sends a random
// X-Request-ID. Failures surface as appsync RequestError values with fixed
// codes: the application's own error code from the {"error":{"code"}}
// envelope, http_<status>, timeout, tls_failed, connection_failed or
// invalid_response, plus the HTTP status and a Retry-After delay in seconds.
// Errors never carry URLs, response bodies or credentials.
//
// Tenant reads GET /v1/tenants/{id} and keeps slug, name and status only.
// Settings reads a support read's collection within 5 pages and 200 rows and
// keeps the named fields as display values: cleaned, shortened strings,
// numbers and booleans as written, null as "none", and "(structured)" in
// place of any object or array. Nothing else of a representation leaves the
// adapter.
//
// Put sends the caller's request ID as X-Request-ID when it has the contract's
// syntax, a random one otherwise. EventCursor captures the end of the event
// feed; Events reads one page after a cursor and keeps each event's type,
// time, request ID and canonical tenant ID only, mapping 410 to
// domain.ErrCursorExpired. Cursors are opaque but bounded to 2048 printable
// ASCII characters before they are stored.
//
// Put sends unconditional JSON writes: every write is a whole idempotent
// representation, so no ETag or If-Match is needed and response ETags are
// ignored. ListPage reads one page of a child collection at the default page
// size, so the caller can retry a rate-limited page alone and bound the
// traversal; a page without items or with an empty cursor is
// invalid_response. It accepts only canonical lowercase UUID keys, as the
// contract requires, or application IDs for a NamedKey collection such as the
// service bindings extension, because they become path segments, and keeps
// only the contract fields the caller names, so extension fields are never
// written back.
//
// The minimal manifest does not advertise ownership, so each application
// declares its own ownership path. Ownership accepts two documents: a
// {"families":{family:owner}} map, such as Xolo's /v1/xolo/ownership, and a
// profile manifest whose resources each carry a type and an ownership, such as
// the console's own /v1/manifest?profile=console-v1. A document carrying both
// shapes, or repeating a resource type, is invalid. The minimal manifest has
// exactly three fields in the contract; capabilities are read when an
// application adds them, as Xolo does, and are otherwise empty.
package appcovenant

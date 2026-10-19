// Package appcovenant is the console's outbound App Covenant client. It speaks
// to each declared application's provisioning API over mutual TLS 1.3 with the
// console client certificate and a private CA pool. It never follows
// redirects or ambient proxies, bounds every response body, and sends a random
// X-Request-ID. Failures surface as appsync RequestError values with fixed
// codes: the application's own error code from the {"error":{"code"}}
// envelope, http_<status>, timeout, tls_failed, connection_failed or
// invalid_response. Errors never carry URLs, response bodies or credentials.
//
// The minimal manifest does not advertise ownership, so each application
// declares its own ownership path. Ownership accepts two documents: a
// {"families":{family:owner}} map, such as Xolo's /v1/xolo/ownership, and a
// profile manifest whose resources each carry a type and an ownership, such as
// the console's own /v1/manifest?profile=console-v1. A document carrying both
// shapes, or repeating a resource type, is invalid. The minimal manifest has exactly three fields in the
// contract; capabilities are read when an application adds them, as Xolo
// does, and are otherwise empty. This slice only reads;
// writes and their ETags come with outbound provisioning.
package appcovenant

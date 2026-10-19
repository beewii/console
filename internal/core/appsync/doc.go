// Package appsync owns the console's view of the applications it controls out
// of band. Applications are declared in configuration, never registered at
// runtime. The directory reads each application's App Covenant manifest,
// optional health and optional write authority on demand, within a per-call
// budget, and stores nothing. An unreachable application never hides the
// others. The context knows App Covenant only through the narrow AppReader
// port; transport, TLS and response decoding belong to an adapter.
package appsync

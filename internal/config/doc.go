// Package config loads and validates the application configuration.
//
// The process reads only environment variables carrying the CONSOLE_ prefix;
// it never reads .env files itself. Every new field gets a sensible default
// in its env tag and an explicit rule in Validate. Configuration stays a
// plain value type with no behavior beyond validation, except for values that
// are strictly derived from another field, such as provider callback URIs.
// Production keeps migration, data-plane, provisioning and webhook database identities
// distinct, and refuses SMTP credentials without STARTTLS because net/smtp
// would reject them at send time. TrustedProxies stays empty for direct
// exposure; TrustedProxyPrefixes parses it for the HTTP adapter. Standalone allows
// an optional mTLS provisioning listener; managed requires it. ResourceOwnership
// overrides mode defaults per built-in type with local or control_plane. Any
// explicit control_plane owner requires the listener. Ownership returns a fresh
// effective map; LocalAdministration derives platform/auth composition. Provisioning budgets default to
// 600 requests per URI per minute. The limit must be positive and the window
// between one second and one minute to keep retry delays bounded.
// Managed webhooks have independent polling, timeout, lease, attempts and
// retention settings. The lease exceeds the timeout; optional PEM roots extend
// system trust. Startup validates all four database URLs, including in standalone.
//
// This package deliberately imports tenancy/domain for hostname normalization
// so the configured base hostname is accepted by exactly the same rule as a
// provisioned tenant hostname. Two implementations would drift, and a host the
// configuration accepts but the resolver rejects is a startup that looks
// healthy and serves nothing. Keep this the only core dependency here; anything
// beyond validation helpers belongs in an adapter.
//
// DefaultLocale must name a catalog of internal/i18n by its canonical tag; it
// is the language of last resort for pages and the language of access emails.
// Apps lists declared application IDs; Load reads each one's
// CONSOLE_APP_<ID>_* variables into Applications with the same parser,
// because their names are only known at runtime. Declared applications need
// the application sync client certificate, key and CA, an https provisioning
// origin, and a public origin whose hostname differs from the base URL.
// AppSyncTimeout bounds all reads of one application (one second to one minute).
// The applications page applies its own shorter overall budget; the range stays
// wider for outbound provisioning. Declared applications are validated in every
// mode because outbound provisioning runs in both.
// SupportReads entries are label=path|field|... with a 1 to 40 character
// label, an absolute path that must contain {tenant} and whose only other
// placeholder is {organization}, and 1 to 12 lowercase field names.
// Bindings name other declared applications, each once and never the
// application itself; a binding target needs an APIPath, an absolute path
// without query, and an Audience of 1 to 255 bytes without surrounding
// spaces or control characters. Binding IDs are trimmed when loaded.
// LaunchPath defaults to / and must be an absolute path; SettingsLinks entries
// are label=path with a 1 to 40 character label and an absolute path whose only
// placeholder is {organization}. Headless defaults to false; a headless
// application has no launcher card and declares no SettingsLinks.
// AppSyncPollInterval (2s, 100ms to one minute) paces the worker's change-feed
// reads; AppSyncFullInterval (5m, one minute to 24 hours) paces full passes and
// must exceed the poll interval. These application sync settings are validated
// only when applications are declared, because nothing reads them otherwise.
// DeletionRetention defaults to 30 days (one second through ten years); it is
// persisted when deletion is scheduled. PurgePollInterval defaults to one minute
// (one second through one hour). Expiry alone never authorizes a purge.
// SourceURL is the AGPLv3 section 13 source offer. It may be empty only in
// development; otherwise it must be an absolute https URL of at most 2048
// characters, without credentials, fragment, out-of-range port or surrounding
// whitespace.
// Validation errors never echo the value.
// PluginsDir enables plugins when set and must carry no NUL or surrounding
// whitespace. PluginsStartTimeout (one second through two minutes) bounds a
// plugin handshake; PluginsRestartCooldown (one second through one hour)
// spaces restarts; PluginsMemLimit is empty or a GOMEMLIMIT size.
// PluginsEventTimeout (one second through two minutes, 10s) bounds one event
// delivery; PluginsEventMaxAttempts (1 through 100, 10) is how many times an
// event is tried before it is recorded as failed; PluginsSlotTimeout (50ms
// through five seconds, 500ms) bounds the slots of one page.
// PluginEnv holds every CONSOLE_PLUGIN_<NAME>__<VAR> variable, read from the
// process environment by Load, by plugin name (NAME in lower case with '_' as
// '-') and then by VAR, with its value verbatim; the plugin host passes them
// to that plugin only. A key without "__", a NAME that is not a plugin name,
// a VAR that is not upper case, digits and underscores starting with a
// letter, a VAR the host sets (GOMEMLIMIT, PLUGIN_*) or a NUL in a value is
// refused, and the error names the key only.
// PluginsSecretKey is empty, which refuses plugin secrets, or standard base64
// of exactly 32 bytes; PluginsSecretKeyBytes decodes it.
package config

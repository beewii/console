// Package cli is the application's only composition root. It assembles the
// Cobra commands and concrete adapters, and owns the server lifecycle:
// configuration loading, logger construction, optional owner-role migration,
// provisioning composition, coordinated public/control-plane startup, and
// graceful shutdown of both listeners. Options.Build supplies the application
// version exposed by the provisioning manifest. The composition root also
// loads the persistent provisioning cursor key and feed UUID, and injects both
// resource and change read services into the managed listener.
// provision ensure supplies the reserved urn:console:cli:provision actor and one
// generated request ID for all of its resource writes.
// The worker always drains access emails and performs their maintenance. When
// subscriptions are control-plane owned it also runs HTTPS webhook delivery
// using a separate database identity, with coordinated cancellation. Local
// subscription ownership refuses residual subscriptions at worker startup.
// With applications declared, in either mode, the worker also runs one appsync
// loop per application, with its event observer under the same lease, using
// the provisioner identity and the outbound App Covenant client; serve gives the directory the application identity to read
// the recorded outcomes. The same provisioner identity adopts a member's locale
// chosen in an application through the tenancy service (localeAdopter), under
// the reserved urn:console:app:<id> actor.
// provision export captures a feed cursor before a consistent resource snapshot,
// writing personal data only to a new 0600 NDJSON file with a completion digest.
// provision detach requires explicit webhook discard and owner credentials;
// operators must stop all writers first. Neither operation remaps identifiers.
// provision export --tenant writes one tenant's end-of-contract file, with no feed
// cursor and with what its purge destroys. provision confirm-export takes that file, not
// a digest, so nobody attests an export they do not hold: it checks the file is complete
// and unmodified, and the tenant's ETag in it refuses one exported before this deletion.
// It refuses a tenant the console does not own. provision purges prints the retained
// receipts, which hold no contact data.
// HTTP ownership derives from the same validated configuration for both listeners.
// With declared applications, serve loads the outbound App Covenant client
// certificate once and gives the HTTP adapter an appsync Directory, in every
// mode: tenant hosts show the launcher from it, and the platform pages list
// applications with it under local administration. A certificate that cannot
// be loaded stops startup. Without local administration serve logs that only
// the platform applications page is unavailable.
//
// Every external dependency (config loading, serving, migrations, output
// streams) is injected through Options so commands stay testable without a
// database or network. The composition root also owns the bounded, no-redirect
// HTTP client shared by identity-provider adapters. New commands must follow
// the same pattern instead of reaching for globals.
// Build commit is injected into the full manifest profile. Product adapters
// register additional provisioning Resources at this composition boundary;
// the foundation contains no production example resource.
// A third concrete worker loop purges acknowledged, expired resources in both
// modes through the dedicated maintenance connection, never owner credentials.
// A purge still waiting for the applications to receive its suspension is
// logged as deferred, not as a failure.
// One scope per transaction bounds failure; cancellation stops all loops.
// historyWorker picks who applies the audit and publication retention: the webhook
// worker when a control plane owns webhooks, and retentionWorker otherwise, through the
// same database function and identity, at startup and hourly.
// An integration test runs the application sync worker against a controlled
// App Covenant server across a stop and a restart; another runs it against two
// draft.3 servers and carries a language chosen in one to the console and the
// other, and one chosen in the console to both.
// When CONSOLE_PLUGINS_DIR is set, serve builds, through startPlugins, the
// plugin settings and activation stores on the public pool, the plugins core
// service and the plugin manager, starts the plugins before the HTTP handler
// is built, and hands the manager to it through pluginUI, which maps the
// manager errors onto the adapter's, and the service as its activations. The
// service reaches the manager through pluginRuntime, set once the manager is
// built, which needs the service for its Host checks. Its Shutdown is
// deferred after the public pool, so plugins stop once requests have drained
// and before that pool closes. The purge worker starts its own plugins the
// same way, on an application pool of its own, only to notify tenant purges
// through the noticing lifecycle store; no other worker starts a plugin.
// plugins uninstall starts the plugin alone through pluginhost.Uninstall and
// runs the service's Uninstall as the database owner. plugins offer, for
// either mode, starts the plugin alone with pluginhost.StartAlone, replaces
// its offer from the current revision on the application pool, and waits for
// the withdrawal notices it sends through lonePluginRuntime. serve waits for
// the withdrawal notices still running before the plugins stop.
package cli

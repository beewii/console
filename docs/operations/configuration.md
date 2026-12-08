# Configuration

The process reads only `CONSOLE_*` environment variables and never reads `.env`. Inject them with the shell, orchestrator or secret manager. [`.env.dist`](../../.env.dist) lists every variable with a comment; every field has a default and a validation rule, enforced at startup.

## Main variables

| Variable | Default |
|---|---|
| `CONSOLE_HTTP_ADDRESS` | `:8080` |
| `CONSOLE_DATABASE_URL` | local `console_app` URL |
| `CONSOLE_DATABASE_MIGRATION_URL` | local `console` owner URL |
| `CONSOLE_PROVISIONING_DATABASE_URL` | local `console_provisioner` URL |
| `CONSOLE_DATABASE_MAX_CONNS` | `0` (pgx default) |
| `CONSOLE_DATABASE_AUTO_MIGRATE` | `true` |
| `CONSOLE_DELETION_RETENTION` | `720h`; one second through 3650 days, fixed at deletion |
| `CONSOLE_PURGE_POLL_INTERVAL` | `1m`; one second through one hour |
| `CONSOLE_DEPLOYMENT_MODE` | `standalone` (`standalone` or `managed`) |
| `CONSOLE_RESOURCE_OWNERSHIP` | empty; comma-separated `resource:local` or `resource:control_plane` overrides |
| `CONSOLE_BASE_URL` | `http://localhost:8080` |
| `CONSOLE_SOURCE_URL` | empty; development only, otherwise an absolute https URL of at most 2048 characters |
| `CONSOLE_SESSION_TTL` | `336h` |
| `CONSOLE_TENANT_CACHE_TTL` | `5s` (`0` disables, maximum `1m`) |
| `CONSOLE_DEFAULT_LOCALE` | `en`; must name a catalog in `internal/i18n/locales` |
| `CONSOLE_PLUGINS_DIR` | empty (plugins disabled) |
| `CONSOLE_PLUGINS_START_TIMEOUT` | `10s`; one second through two minutes |
| `CONSOLE_PLUGINS_RESTART_COOLDOWN` | `30s`; one second through one hour |
| `CONSOLE_PLUGINS_MEM_LIMIT` | empty, or a `GOMEMLIMIT` size such as `512MiB` |
| `CONSOLE_PLUGINS_SECRET_KEY` | empty (plugin secrets refused), or standard base64 of 32 bytes |
| `CONSOLE_PLUGINS_EVENT_TIMEOUT` | `10s`; one second through two minutes, the deadline of one event delivery |
| `CONSOLE_PLUGINS_EVENT_MAX_ATTEMPTS` | `10`; 1 through 100 deliveries of one event before its failure is recorded |
| `CONSOLE_PLUGINS_SLOT_TIMEOUT` | `500ms`; 50 milliseconds through five seconds, the deadline of the plugin slots of one page |
| `CONSOLE_PLUGIN_<NAME>__<VAR>` | none; passed to plugin `<name>` only, as `<VAR>` (see [Plugins](../development/plugins.md)); a `DATABASE_URL` is a `postgres://` URL with the user `console_plugin_<name>` |
| `CONSOLE_AUTH_OIDC_PLATFORM_PERMISSIONS_CLAIM` | `permissions` |
| `CONSOLE_PLATFORM_ADMIN_EMAILS` | empty; comma-separated lowercase bare addresses without spaces or quotes, at most 320 bytes each, no duplicates, at most 50; the same list on every replica (see [Authentication](../reference/authentication.md#platform-roles)). The removed `CONSOLE_DEV_PLATFORM_ADMIN_EMAIL` fails validation when it carries a value |
| `CONSOLE_AUTH_REQUEST_TTL` | `10m` |
| `CONSOLE_AUTH_HANDOFF_TTL` | `1m` (maximum one minute) |
| `CONSOLE_AUTH_DISCOVERY_TIMEOUT` | `10s` |
| `CONSOLE_AUTH_PROVIDER_TIMEOUT` | `15s` |
| `CONSOLE_AUTH_RATE_LIMIT_PER_CLIENT` | `30` per tenant, client, and minute |
| `CONSOLE_AUTH_RATE_LIMIT_GLOBAL` | `6000` per tenant and minute |
| `CONSOLE_TRUSTED_PROXIES` | empty (direct exposure, forwarding headers ignored) |
| `CONSOLE_PROVISIONING_HTTP_ADDRESS` | empty (listener disabled) |
| `CONSOLE_SMTP_ADDRESS` | `localhost:1025` |
| `CONSOLE_WORKER_MAX_ATTEMPTS` | `5` |
| `CONSOLE_ACCESS_EMAIL_RETENTION` | `720h` |
| `CONSOLE_PRIVACY_NOTICE_URL` | empty; an `https` URL shown at sign-in and in every email |
| `CONSOLE_ORPHAN_PRINCIPAL_RETENTION` | `720h` |
| `CONSOLE_APPS` | empty; declared application IDs, see `.env.dist` |
| `CONSOLE_APPSYNC_TIMEOUT` | `10s`; one second through one minute |
| `CONSOLE_APPSYNC_POLL_INTERVAL` | `2s`; 100ms through one minute |
| `CONSOLE_APPSYNC_FULL_INTERVAL` | `5m`; one minute through 24 hours, above the poll interval |

## Production rules

Provider variables are listed in `.env.dist`. Empty complete credential sets
disable providers; partial sets fail startup. Production requires HTTPS for
the base URL and OIDC issuer, permits only generic OIDC, requires four distinct
PostgreSQL usernames, requires `sslmode=verify-full` on all database URLs, and
requires `CONSOLE_SMTP_STARTTLS=true` when SMTP credentials are set.

## Other variables

- Declared applications (`CONSOLE_APPS`, `CONSOLE_APP_<ID>_*`, `CONSOLE_APPSYNC_*`): [Applications](applications.md#registry).
- Provisioning listener (`CONSOLE_PROVISIONING_*`): [Provisioning API](../reference/provisioning-api.md#listener-and-mtls).
- Webhook delivery and retention (`CONSOLE_WEBHOOK_*`, `CONSOLE_CHANGE_*`): [Managed webhooks](../reference/webhooks.md#retries-and-limits).
- Identity providers (`CONSOLE_AUTH_*`): [Authentication](../reference/authentication.md).

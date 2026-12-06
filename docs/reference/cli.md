# Command line

`console` is one binary with Cobra subcommands. Every command reads its configuration from `CONSOLE_*` variables only; see [Configuration](../operations/configuration.md).

## Commands

```sh
go run ./cmd/console serve
go run ./cmd/console worker
go run ./cmd/console migrate up
go run ./cmd/console migrate down
go run ./cmd/console migrate down --all
go run ./cmd/console migrate version

go run ./cmd/console provision ensure \
  --tenant-id 00000000-0000-0000-0000-000000000101 \
  --tenant-slug demo --tenant-name "Demo tenant" \
  --domain demo.localhost \
  --organization-id 00000000-0000-0000-0000-000000000102 \
  --organization-slug main --organization-name "Main organization"

go run ./cmd/console version
```

The optional member group requires `--member-id`, `--member-email`, and
`--member-display-name` together. `--member-tenant-role` and
`--member-organization-role` both default to `owner`: nothing else can appoint
the first tenant owner, and without one the tenant console has no reachable
route. The command uses `CONSOLE_PROVISIONING_DATABASE_URL`, composes the same
ensure use cases as the JSON API, and never prints email or display name.

## Provisioning maintenance

| Command | Purpose |
|---|---|
| `provision export --output <new-file>` | export provisioning state to a new private NDJSON file; see [Adopting and detaching an instance](../operations/provisioning-adoption.md) |
| `provision export --tenant <id> --output <new-file>` | export one tenant at the end of a contract; see [Resource lifecycle](../operations/resource-lifecycle.md#offboarding-a-local-tenant) |
| `provision confirm-export --tenant <id> --export <file>` | attest a tenant's export, which lets its purge run once its deletion is due |
| `provision purges` | print the purge receipts still retained, as NDJSON |
| `provision detach` | discard webhook secrets and delivery state after stopping all writers |

## Plugin maintenance

| Command | Purpose |
|---|---|
| `plugins offer <name> (--none \| --all \| --tenant <id>...)` | replace the offer of a tenant plugin from its current revision, in either mode; tenants it no longer covers lose the plugin, which the command starts alone to tell them with `OnDisable`. Uses `CONSOLE_DATABASE_URL` |
| `plugins uninstall <name>` | start the plugin of `CONSOLE_PLUGINS_DIR` alone and call its `OnUninstall`; once it succeeds, delete its offer, activations and their audit, role grants, configurations and secrets as the database owner (`CONSOLE_DATABASE_MIGRATION_URL`). Its schema and role stay. Stop every server and worker first, and remove the binary before restarting them; see [Plugins](../development/plugins.md#lifecycle-hooks) |

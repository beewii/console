# Deployment

Check every item of the [release gates](security-maintenance.md#release-gates) against the real environment before a production deployment.

## Container image

Each release publishes a public image, `ghcr.io/beewii/console`, with provenance and SBOM attestations; [Releasing](../development/releasing.md) lists its tags and how to verify it:

```sh
docker pull ghcr.io/beewii/console:1.4.2
gh attestation verify oci://ghcr.io/beewii/console:1.4.2 -R beewii/console
```

The image runs as `nonroot`, exposes `8080` (public HTTP) and `8443` (provisioning listener), and starts `serve` by default. Run `worker` as a second process from the same image, and `migrate up` with the owner URL before starting a new version. In production set `CONSOLE_DATABASE_AUTO_MIGRATE=false` and keep owner credentials out of runtime processes. Set `CONSOLE_SOURCE_URL` to the source of the deployed build, such as `https://github.com/beewii/console/tree/v1.4.2`; see [Upgrading](upgrading.md#source-url-requirement).

## Database version

The console supports PostgreSQL 17 and later. CI runs the integration suite on
PostgreSQL 17 and 18, and local development uses 18.

## Database roles

The database role names are fixed:

- `console` owns and runs migrations, and should be `NOSUPERUSER NOBYPASSRLS`, so
  that forced row security also binds what it runs. Migration
  `000025_principal_accounts` gives it one exception: reading and attaching accounts
  across tenants, which the functions behind sign-in and orphan maintenance need;
- `console_app` runs the public data plane and is `NOBYPASSRLS`;
- `console_provisioner` runs the control plane and CLI and is `NOBYPASSRLS`;
- `console_webhook` runs managed delivery and is `NOBYPASSRLS`, without access
  to accounts, sessions or public application data.

Roles are a deployment prerequisite, not a migration step. Migrations abort
when a role is missing, so create all four roles and their credentials before
running migrations, in every environment including a fresh install; give
`console_webhook` CONNECT on the database and USAGE on public. Migrations grant
minimum table/function privileges; they do not create credentials. Migration
000037 also needs the two [plugin groups](#plugin-roles).
Production configuration requires four distinct PostgreSQL usernames and
`sslmode=verify-full` on all four URLs. Principal account resolution uses hardened,
fixed-search-path functions that are not executable by `PUBLIC`.

`scripts/postgres/ensure-roles.dev.sql` covers local development only: it sets
well-known passwords published in this repository and resets them on every run.
`make dev` applies it through Compose. Production creates the roles with real
credentials by another means.

## Plugin roles

Migration `000037_plugin_api_v1` also needs two groups, without login or
password, which grant the [read views](../development/plugins.md#data) of
plugins: `console_plugin` for tenant plugins and `console_plugin_platform` for
platform plugins. Create them once, before migrating:

```sql
CREATE ROLE console_plugin NOLOGIN NOSUPERUSER NOBYPASSRLS;
CREATE ROLE console_plugin_platform NOLOGIN NOSUPERUSER NOBYPASSRLS;
```

A plugin that keeps data gets its own login role, a member of exactly one
group, and its own schema, as a role that can create roles (the migration
owner cannot). For the tenant plugin `my-plugin`:

```sql
CREATE ROLE "console_plugin_my-plugin" LOGIN PASSWORD '...' NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE;
GRANT console_plugin TO "console_plugin_my-plugin";
GRANT CONNECT ON DATABASE console TO "console_plugin_my-plugin";
CREATE SCHEMA plugin_my_plugin AUTHORIZATION "console_plugin_my-plugin";
```

The role keeps the plugin name as is, so the name has at most 48 bytes, and
the schema has `-` as `_`; `platform` and `api-v<n>` get no role. Pass its URL
as `CONSOLE_PLUGIN_MY_PLUGIN__DATABASE_URL`, with `sslmode=verify-full` in
production. Never grant a plugin role a core table, another group or a host
role. After `console plugins uninstall`, which lets the plugin drop its
schema, drop what a plugin without `OnUninstall` left, revoke its CONNECT and
drop the role:

```sql
DROP SCHEMA IF EXISTS plugin_my_plugin CASCADE;
REVOKE CONNECT ON DATABASE console FROM "console_plugin_my-plugin";
DROP ROLE "console_plugin_my-plugin";
```

In development, `make roles` creates the groups and a
tenant role for every bundled plugin; `make roles PLATFORM_PLUGINS="name ..."`
makes those platform roles (`scripts/postgres/ensure-plugin-role.dev.sql`).

## Personal data

A global principal intentionally correlates one identity across tenants. The
outbox identifiers are transient personal data. The required purpose,
transparency, rights-search, purge, and retention decisions are documented in
[the security and GDPR checklist](../development/security-privacy-checklist.md), with
current EDPB and CNIL sources. Validate the 30-day operational defaults against
the deployed product's actual legal and backup requirements before production.

## Certificate rotation

Certificates load at startup. Rotate a server certificate with a rolling
restart. Rotate a client CA by deploying an old+new bundle, rotating clients,
then deploying the new-only bundle. One replica may briefly lose provisioning
availability; retrying idempotent PUTs is safe.

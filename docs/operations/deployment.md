# Deployment

Check every item of the [release gates](security-maintenance.md#release-gates) against the real environment before a production deployment.

## Container image

Each release publishes a public image, `ghcr.io/beewii/console`, with provenance and SBOM attestations; [Releasing](../development/releasing.md) lists its tags and how to verify it:

```sh
docker pull ghcr.io/beewii/console:1.4.2
gh attestation verify oci://ghcr.io/beewii/console:1.4.2 -R beewii/console
```

The image runs as `nonroot`, exposes `8080` (public HTTP) and `8443` (provisioning listener), and starts `serve` by default. Run `worker` as a second process from the same image, and `migrate up` with the owner URL before starting a new version. In production set `CONSOLE_DATABASE_AUTO_MIGRATE=false` and keep owner credentials out of runtime processes. Set `CONSOLE_SOURCE_URL` to the source of the deployed build, such as `https://github.com/beewii/console/tree/v1.4.2`; see [Upgrading](upgrading.md#source-url-requirement).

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

The migration history starts with this repository. Migrations `000004` to
`000017` name the `console*` roles directly; no database was ever migrated
with the template's earlier role names, so no upgrade migration exists for
them. A database created from the template must be recreated.

Roles are a deployment prerequisite, not a migration step. Migration `000004`
aborts when any of the three roles is missing, so create them and their
credentials before running migrations, in every environment including a fresh
install. The migration grants minimum table/function privileges; it does not
create credentials. Migration `000011` additionally requires the fourth role;
create it with CONNECT on the database and USAGE on public before upgrading.
Production configuration requires four distinct PostgreSQL usernames and
`sslmode=verify-full` on all four URLs. Principal account resolution uses hardened,
fixed-search-path functions that are not executable by `PUBLIC`.

`scripts/postgres/ensure-roles.dev.sql` covers local development only: it sets
well-known passwords published in this repository and resets them on every run.
`make dev` applies it through Compose. Production creates the roles with real
credentials by another means.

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

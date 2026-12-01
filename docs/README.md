# Documentation

Start with [Vision](vision.md): it states the intent, invariants and non-goals
every change respects. [Roadmap](roadmap.md) lists the implemented and planned
slices.

## Concepts

- [Architecture](concepts/architecture.md): source layout, tenants,
  organizations, identities, row-level security and deployment ownership.
- [Public host routing](concepts/host-routing.md): how a hostname selects the
  shared origin or a tenant, and the tenant routes.
- [Console shells](concepts/console-shells.md): the user and administrator
  interfaces, theme and languages.

## Operations

For people who deploy and run the console.

- [Deployment](operations/deployment.md): container image, database roles,
  personal data and certificates.
- [Configuration](operations/configuration.md): the `CONSOLE_*` variables and
  production rules.
- [Applications](operations/applications.md): declaring applications,
  launcher, outbound provisioning and observation.
- [Upgrading](operations/upgrading.md): rollout requirements of each migration.
- [Security maintenance](operations/security-maintenance.md): release gates,
  incident response, journal and webhook maintenance.
- [Resource lifecycle](operations/resource-lifecycle.md): scheduled deletion,
  export receipts, purge and tenant offboarding.
- [Adopting and detaching an instance](operations/provisioning-adoption.md):
  moving between standalone and managed ownership.

## Reference

- [Command line](reference/cli.md)
- [Provisioning API](reference/provisioning-api.md): the mTLS control plane,
  resources, lists, ETags and change feed.
- [Managed webhooks](reference/webhooks.md): subscriptions, signed delivery and
  status.
- [Authentication](reference/authentication.md): providers, sessions,
  provisioned identities and back-channel logout.

## Development

For contributors and people extending the console. See also
[CONTRIBUTING.md](../CONTRIBUTING.md).

- [Getting started](development/getting-started.md): local stack and Make
  targets.
- [Testing and continuous integration](development/testing.md)
- [Releasing](development/releasing.md)
- [Add a vertical slice](development/adding-a-vertical-slice.md)
- [Provisioning discovery and resource extensions](development/provisioning-resources.md)
- [Compose background jobs](development/background-jobs.md)
- [Plugins](development/plugins.md) and the
  [plugin SDK](../pkg/pluginsdk/README.md)
- [Extension recipes](development/recipes.md)
- [Security and GDPR checklist](development/security-privacy-checklist.md)

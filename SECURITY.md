# Security policy

## Supported versions

The console is developed before 1.0. Security fixes land on `main` and ship in
the next release; only the latest release receives them.

## Reporting a vulnerability

Do not open a public issue, pull request or discussion for a vulnerability.

Report it privately through GitHub:
<https://github.com/beewii/console/security/advisories/new>.

Please include:

- the affected version or commit, and the deployment mode (`standalone` or
  `managed`);
- the component involved, such as tenant isolation, authentication, the
  provisioning API, webhooks or plugins;
- steps to reproduce, or a proof of concept that uses only data you own;
- the impact you expect.

## What to expect

- An acknowledgement within 5 working days.
- An assessment and, when the report is confirmed, a planned fix and release.
- Credit in the published advisory, unless you prefer to stay anonymous.

Please keep the report confidential until a fix is released and an advisory is
published.

## Scope

In scope: this repository, its container image `ghcr.io/beewii/console` and
the plugin SDK in `pkg/pluginsdk`. The App Covenant contract and other Beewii
applications have their own repositories.

Operators will find the deployment controls and incident procedures in
[Security maintenance](docs/operations/security-maintenance.md).

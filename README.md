# Beewii Console

[![CI](https://github.com/beewii/console/actions/workflows/ci.yaml/badge.svg?branch=main)](https://github.com/beewii/console/actions/workflows/ci.yaml)
[![License: AGPL-3.0-only](https://img.shields.io/badge/license-AGPL--3.0--only-blue.svg)](LICENSE.md)
[![Image](https://img.shields.io/badge/image-ghcr.io%2Fbeewii%2Fconsole-informational)](https://github.com/beewii/console/pkgs/container/console)

The Beewii console is the out-of-band control plane of the Beewii
applications. People administer tenants, organizations, teams, members and
rights in one place. The console then configures every application that
implements [App Covenant](https://github.com/beewii/app-covenant) through
idempotent PUTs over mTLS and observes it through its event feed. It is never
on an application's data path: when the console is down, applications keep
serving their users. See [Vision](docs/vision.md) for the intent and its
invariants.

## Features

- Tenants, organizations, flat teams and members, with two independent role
  axes: tenant (`owner`, `member`) and organization (`owner`, `admin`,
  `member`).
- Isolation by PostgreSQL row-level security, and an append-only audit trail
  of every tenancy change.
- Sign-in through OAuth and OpenID Connect providers, with hostname-bound
  sessions and OIDC back-channel logout.
- Outbound provisioning and observation of every declared application, with
  drift detection and a launcher for its users.
- An mTLS provisioning API with ETags, conditional writes, paginated lists, a
  change feed and signed webhooks, for a managed control plane.
- Scheduled deletion with export receipts, and tenant offboarding without SQL.
- Out-of-process plugins built on an Apache-2.0 SDK.
- Server-rendered interface in English, French and Spanish.

## Status

The console is in active development, before 1.0. It targets the App Covenant
`0.1.0-draft.3` contract, which is still a draft. Implemented and planned
slices are in the [Roadmap](docs/roadmap.md).

## Quick start

From source, with Go 1.27, Node.js 24, Docker with Compose, Bash and Make:

```sh
git clone https://github.com/beewii/console.git
cd console
make setup
make dev
```

`make dev` starts PostgreSQL and Mailpit, applies migrations and serves the
console on <http://localhost:8080>, with mail on <http://localhost:8025>. Set
`CONSOLE_DEV_PLATFORM_ADMIN_EMAIL` in `.env` to the verified email of a local
identity provider, sign in, then create the first tenant. See
[Getting started](docs/development/getting-started.md).

To run a release, pull the image and follow [Deployment](docs/operations/deployment.md):

```sh
docker pull ghcr.io/beewii/console:latest
```

## Documentation

| Section | For |
|---|---|
| [Concepts](docs/README.md#concepts) | architecture, host routing and the console shells |
| [Operations](docs/README.md#operations) | deployment, configuration, applications, upgrades and maintenance |
| [Reference](docs/README.md#reference) | command line, provisioning API, webhooks and authentication |
| [Development](docs/README.md#development) | local stack, tests, releases and extension guides |

The [documentation index](docs/README.md) lists every page.

## Built with

Go, PostgreSQL 18, Cobra, templ, HTMX, Tailwind CSS and
[shadcn-templ](https://github.com/axadrn/shadcn-templ).

## Contributing

Contributions are welcome. Read [CONTRIBUTING.md](CONTRIBUTING.md) before
opening a pull request, and follow the [Code of conduct](CODE_OF_CONDUCT.md).

## Security

Do not open a public issue for a vulnerability. Report it privately as
described in [SECURITY.md](SECURITY.md).

## License

The Console core is distributed under the [AGPL-3.0-only](LICENSE.md) license,
with the additional permission granted by [LICENSE-EXCEPTION](LICENSE-EXCEPTION):
a plugin may be distributed under any license when it

1. runs as its own executable, outside the console;
2. communicates with it only through the plugin SDK gRPC services and, for a
   plugin that serves a user interface, the HTTP requests the host forwards
   under the SDK contract;
3. incorporates no source code of the core other than the SDK.

The permission does not cover changes to the core, dynamic loading, direct
database access, undocumented internal interfaces, or forks; see the LIMITS
section of the exception.

- The plugin SDK (`pkg/pluginsdk`) is distributed under the Apache License 2.0.
- Bundled plugins under `plugins/` are part of the core and are AGPL-3.0-only.
- Section 13 of the AGPLv3 requires offering the corresponding source code to
  every user who interacts with the console over a network:
  `CONSOLE_SOURCE_URL` is that offer, linked from every page.
- The container image carries `LICENSE.md`, `LICENSE-EXCEPTION` and the SDK
  license (`pkg/pluginsdk/LICENSE`) in `/usr/share/doc/console/`.
- Revisions committed before this change remain available under the MIT
  license they were committed with.

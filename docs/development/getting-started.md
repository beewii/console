# Getting started

This page sets up a local development stack. [Testing](testing.md) covers the verification gates and [Releasing](releasing.md) the tags and images.

## Local stack

Requirements are Go 1.27.3, Node.js 24, Docker with Compose, Bash, and Make.

```sh
make setup
make dev
```

`make dev` recreates generated assets, starts PostgreSQL and Mailpit, ensures
the four development database roles, applies migrations, and starts the HTTP
server, Tailwind watcher, and access-email worker. It deliberately provisions
no tenant: the first standalone journey uses the platform console. Set
`CONSOLE_DEV_PLATFORM_ADMIN_EMAIL` to the verified email returned by a local
provider, sign in at the base URL, then create the first tenant and owner. Each
new standalone tenant starts with one active `home` organization named `Home`;
the first owner receives `tenant:owner` and an active `org:owner` membership.
When the platform administrator uses their own verified email as that owner,
the account is linked to the current principal immediately and the tenant is
available from the existing selector without another authentication. This
does not derive tenant permissions from `admin:platform`; the roles remain
independent. The access email is queued in both the self-owned and invited-owner
flows.
`.localhost` and all its descendants resolve to the loopback address in modern
browsers and operating systems.

| Service | URL |
|---|---|
| Shared application and OIDC callbacks | <http://localhost:8080> |
| Mailpit | <http://localhost:8025> |

For GitHub development, register exactly
`http://localhost:8080/oauth/github/callback`. Google uses
`/oidc/google/callback`; generic OIDC uses `/oidc/callback`. Direct GitHub and
Google providers are rejected in production. See
[Authentication](../reference/authentication.md).

`make setup` and `make dev` create `.env` from `.env.dist` only when it is
missing. The Go process never reads `.env`; outside Make, inject `CONSOLE_*`
variables with the shell, orchestrator, or secret manager.

## Make targets

```sh
make tools
make up
make roles
make down
make generate
make proto
make proto-check
make plugins
make plugin-example
make assets
make fmt
make vet
make lint
make architecture
make test
make test-integration
make test-contract COVENANT_DIR=../app-covenant
make build
make docker-build
make verify
make release RELEASE=patch
```

## Plugin SDK and bundled plugins

`make proto` regenerates the plugin SDK gRPC code in `pkg/pluginsdk/pluginv1`
with buf and the pinned protoc plugins; no system `protoc` is needed.
`make proto-check`, part of `make verify`, fails when the committed code is
stale. The SDK is a nested module, so `fmt`, `vet`, `lint`, `vuln` and `test`
run in it too, and `make architecture` also runs `scripts/check-pluginsdk.sh`:
the SDK depends on no root package, shares the root Go version and plugin
stack, carries the Apache-2.0 SPDX header on every hand-written source, its
proto declares no option such as `go_package`, and its generated code names
no module path.

`make plugins` builds every bundled plugin under `plugins/` into
`bin/plugins/`; `make build` and `make verify` run it, and `make dev` rebuilds
the plugins and restarts `serve` after any Go, module or `pkg/pluginsdk/`
change, since bundled plugins may import `internal/`. `make plugins` also
removes every other file from `bin/plugins`, which holds bundled plugins only.
`.env.dist` points `CONSOLE_PLUGINS_DIR` at `bin/plugins`; an existing `.env`
needs `CONSOLE_PLUGINS_DIR=./bin/plugins` added by hand. A Dependabot update of
the protobuf generators needs `make proto` committed on its branch. The image
builds the same plugins into `/plugins`, owned by root and read-only (`0555`),
and sets `CONSOLE_PLUGINS_DIR=/plugins`: the `nonroot` user runs them but
cannot change them. Set `CONSOLE_PLUGINS_DIR` to an empty value to disable
them. Plugins extend the console only and never receive application data. The
tenant console lists the loaded plugins at `/admin/plugins`, and a plugin with
pages opens at `/plugins/<name>/` for the tenant owner (`manage_plugins`); the
bundled `example` shows a greeting setting and a write-only token, which needs
`CONSOLE_PLUGINS_SECRET_KEY`. See [Plugins](plugins.md).

## Templates and assets

The shared layout mounts `@components.Scripts()` exactly once and serves the
matching shadcn-templ bundle from `/assets/js/`, built by `make assets`. Edit `.templ` and
`assets/css/globals.css`, then use repository generation targets; do not edit
generated templ or compiled CSS.

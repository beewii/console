# Repository guidance

## Project and source routing

This repository is the Beewii console, the server-first, out-of-band control plane for the Beewii applications that implement App Covenant. It uses Go 1.27.3, PostgreSQL, Cobra, templ, HTMX, and Tailwind CSS.

- Read `docs/vision.md` before any feature work: it states the intent, invariants, and non-goals every change must respect. `docs/roadmap.md` holds the planned slices.
- Read `README.md` for the overview and `docs/README.md` to find the page on setup, architecture, operations, and reference.
- Before changing a package, read its `doc.go`; package documentation is normative.
- Use `docs/development/adding-a-vertical-slice.md` for product slices, `docs/reference/authentication.md` before touching authentication or an identity provider, `docs/development/security-privacy-checklist.md` before introducing personal data, and `docs/development/background-jobs.md` before adding deferred work. `docs/development/recipes.md` records other extension decisions.

## Change rules

- Read a file before modifying it; never edit blind. Do not add documentation comments to code that is outside the task.
- Make the simplest cohesive change that satisfies the task. Do not create single-use abstractions or speculative error handling for impossible cases. Do not add placeholder users, tenants, roles, generic repositories, job abstractions, or production dependencies not justified by the task.
- Keep core packages dependent on the standard library and packages from the same bounded context only. Move code to an adapter instead of weakening this boundary to make a change compile.
- Never put the console on an application's data path. Send applications identifiers, names, slugs, roles, and statuses only, through App Covenant; keep application-specific behavior in configuration and adapters, never in core.
- Keep CLI dependencies injected through `cli.Options`; do not introduce hidden globals.
- Read configuration only from `CONSOLE_*` variables. Give each field a default and an explicit validation rule.
- Change the database only through numbered up/down migration pairs embedded from `internal/adapter/driven/persistence/migrations`.
- Keep HTTP server-rendered and keep every existing middleware protection active for every route.
- Write idiomatic Go: define narrow interfaces at the consumer, propagate `context.Context`, wrap errors with `%w`, add focused tests, and comment only non-obvious logic.
- Keep code, comments, documentation, logs, and validation messages in English. Use plain ASCII punctuation.
- Never write UI copy in templates or handlers: add a key to `internal/i18n/locales/en.json`, translate it in every other catalog, and render it with `t(ctx, key)`. Translated catalogs may use the accented letters their language requires.
- After a structural change, update the affected `docs/` pages and package `doc.go` files in the same change, and `README.md` only when the overview changes.
- Preserve unrelated user changes. After generators or formatters run, inspect the diff and revert none of the user's work.

## Generated files

Do not manually edit templ-generated `*_templ.go` files, the plugin SDK `pkg/pluginsdk/pluginv1/*.pb.go` files (`make proto`), built plugins in `bin/plugins` (`make plugins`), compiled `assets/css/output.css`, vendored `assets/vendor/htmx.min.js`, or vendored `assets/css/templui/`. Edit the source and regenerate with repository commands.

## Plugin SDK

`pkg/pluginsdk` is a nested Go module under Apache-2.0 and the only public surface of a plugin. It imports no package of the root module. Every hand-written `.go` and `.proto` file in it starts with `// SPDX-License-Identifier: Apache-2.0`; no file outside it carries an SPDX header. Keep product identity out of `plugin.proto` (no file option such as `go_package`): `buf.gen.yaml` maps the import path. `make architecture` enforces these rules.

Bundled plugins live in `plugins/<name>/` as AGPL `package main` programs of the root module and may import `internal/`. `internal/adapter/driven/pluginhost` runs them: never pass the host environment to a plugin, and never give a plugin direct database access; it reaches its settings through the Host service only. Plugins extend the console only: never hand a plugin application data, and never start one from the worker. See `docs/development/plugins.md`.

- A plugin's UI copy lives in the host catalogs under `plugin.<name>.*`, translated in every catalog, and each bundled plugin defines `plugin.<name>.title` and `plugin.<name>.description`. The only UI text not taken from a catalog is the console fallback to the display name and description a plugin without those keys describes itself with.
- Plugin pages answer a full document, or the fragment of an `HX-Request`, with the host assets and no inline script or style: the host Content Security Policy applies unchanged. Bundled plugins render the host's `@components.Scripts()` bundle; third-party plugins ship their own JS.
- The plugin proxy never forwards the client's `Cookie` or `Authorization`, never relays a plugin's `Set-Cookie` or security headers, and keeps redirects under `/plugins/<name>/`.

## shadcn-templ components

- Prefer a shadcn-templ primitive from `github.com/axadrn/shadcn-templ/v2/components/...` before creating an equivalent application component.
- shadcn-templ v2 is published as `github.com/axadrn/shadcn-templ/v2` (the legacy `github.com/templui/templui/v2` path no longer resolves). Always `go get github.com/axadrn/shadcn-templ/v2@<version>` and import from that path.
- Keep theme changes in the Tailwind sources (`assets/css/globals.css`). The `<body>` carries the active style class (`style-nova`).
- Primitives render `cn-*` classes, not plain utilities: `make assets` runs `scripts/vendor-templui-assets.sh` to copy the module stylesheets and component templates into `assets/css/templui/` (build-time only), which `globals.css` imports and scans. Re-run it after a module bump.
- The module does not ship its component JS bundle: the same script builds it with `go tool shadcn-templ bundle` into `assets/js/` under the name `bundleSrc` renders, and the binary embeds and serves it from `/assets/js/`.
- Put application-owned components in a dedicated subpackage of the driving adapter and compose shadcn-templ primitives rather than copying them.
- Render `@components.Scripts()` exactly once from the shared layout to mount the generated JS bundle; the matching route is mounted by `NewHandler`.

## Development and verification

- Run `make setup` once to install pinned Go and Node dependencies. Use `make dev` for the local stack: it starts PostgreSQL and Mailpit, applies pending migrations on server startup, regenerates templ output, builds and watches Tailwind CSS, and rebuilds/restarts the server on Go or CSS changes.
- During development, run focused tests such as `go test ./internal/adapter/driving/http -run TestName`.
- Add tests for changed behavior, including error paths and boundaries. For web behavior, cover the full HTML document and HTMX fragment where applicable.
- Run `make verify` before completion.
- Also run `make docker-build` for Docker, dependency, asset-pipeline, or release changes. If Docker is unavailable, report that explicitly.

Keep detailed formatting policy in the repository tooling and CI rather than duplicating it here.

## Review checklist

Review changes for bypassed HTTP protections, drift from the `CONSOLE_*` prefix, unsafe or incomplete migrations, manual generated-file edits, unjustified dependencies, data-path or application-content leakage into the console, and application-specific code in core. For plugins, also review that no credential, host environment, database access or application data reaches a plugin, that plugin pages stay behind `manage_plugins`, and that the SDK boundary holds. Confirm tests cover the behavior and relevant failure boundaries.

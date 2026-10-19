# Repository guidance

## Project and source routing

This repository is the Beewii console, the server-first, out-of-band control plane for the Beewii applications that implement App Covenant. It uses Go 1.27.1, PostgreSQL, Cobra, templ, HTMX, and Tailwind CSS.

- Read `docs/vision.md` before any feature work: it states the intent, invariants, and non-goals every change must respect. `docs/roadmap.md` holds the planned slices.
- Read `README.md` for setup, commands, structure, and runtime behavior.
- Before changing a package, read its `doc.go`; package documentation is normative.
- Use `docs/adding-a-vertical-slice.md` for product slices, `docs/authentication.md` before touching authentication or an identity provider, `docs/security-privacy-checklist.md` before introducing personal data, and `docs/background-jobs.md` before adding deferred work. `docs/recipes.md` records other extension decisions.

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
- Keep code, comments, documentation, logs, validation messages, and UI copy in English. Use plain ASCII punctuation.
- After a structural change, update `README.md` and the affected package `doc.go` files in the same change.
- Preserve unrelated user changes. After generators or formatters run, inspect the diff and revert none of the user's work.

## Generated files

Do not manually edit templ-generated `*_templ.go` files, compiled `assets/css/output.css`, vendored `assets/vendor/htmx.min.js`, or vendored `assets/css/templui/`. Edit the source and regenerate with repository commands.

## shadcn-templ components

- Prefer a shadcn-templ primitive from `github.com/templui/templui/v2/components/...` before creating an equivalent application component.
- shadcn-templ v2 is currently in beta: the upstream module is published under the legacy path `github.com/templui/templui/v2` (not `github.com/axadrn/shadcn-templ/v2` as the docs say). Always `go get github.com/templui/templui/v2@<version>` and import from that path.
- Keep theme changes in the Tailwind sources (`assets/css/globals.css`). The `<body>` carries the active style class (`style-nova`).
- Primitives render `cn-*` classes, not plain utilities: `make assets` runs `scripts/vendor-templui-assets.sh` to copy the module stylesheets and component templates into `assets/css/templui/` (build-time only), which `globals.css` imports and scans. Re-run it after a module bump.
- Keep `GO_ENV=production` in every environment (`.env.dist`, Dockerfile): templui reads `GO_ENV` itself, and any other value makes it expect a local `components/` directory and serve an empty JS bundle under the import workflow.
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

Review changes for bypassed HTTP protections, drift from the `CONSOLE_*` prefix, unsafe or incomplete migrations, manual generated-file edits, unjustified dependencies, data-path or application-content leakage into the console, and application-specific code in core. Confirm tests cover the behavior and relevant failure boundaries.

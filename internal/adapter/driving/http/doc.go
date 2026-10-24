// Package httpadapter is the driving adapter for HTTP routes, middleware and
// templ views.
//
// The base-origin OIDC continuation is an intentionally bodyless, non-cacheable
// redirect that consumes the start token in one request. The shared layout
// boosts every internal navigation and form submission with HTMX (hx-boost).
// Handlers bound their input, run with the request context and render templ
// components. The middleware chain (security
// headers, request ID, panic recovery, logging, body limit, cross-origin
// protection) applies to all routes and must not be bypassed for new ones.
//
// Sign-in routes share an in-process rate limiter keyed by tenant and client.
// The client is the socket peer, or, when that peer is a configured trusted
// proxy, the rightmost X-Forwarded-For entry outside the trusted prefixes.
// Forwarding headers from any other peer are ignored.
//
// Host dispatch runs before authentication. The configured base URL is the
// shared application and provider-callback origin; provisioned active domains
// are tenant hosts. Every origin consumes a browser-bound handoff and creates a
// session bound to its exact hostname. Production cookies use the __Host-
// prefix. Hostname resolution is memoized for a short
// configured window, unknown hostnames included, so dispatch does not cost one
// query per request.
// Use cases are orchestrated by the auth core context through the narrow
// authenticator contract.
//
// Authorization runs after authentication and asks for a permission, never for
// a role name. requirePermission gates tenant-scoped console routes from the
// role carried by the session identity; requireOrganizationPermission resolves
// the organization through the same membership-scoped lookup every
// organization route uses, so a tenant owner without a membership gets the
// ordinary 404 rather than an exception. requireConsoleWrites sits between
// authentication and the permission check and refuses writes for the specific
// resource owned by an external control plane; console reads and the audit
// trail are never gated. The tenancy service re-checks each permission before
// it touches the store, so these wrappers are the route's contract, not the
// only barrier.
//
// The audit view renders an account or provisioning URI actor in full documents
// and HTMX fragments. Local mutation actors carry the middleware request ID.
//
// Local administration additionally mounts /platform for the current global
// admin:platform permission. Tenant/domain mutations check their own resource;
// bootstrap requires all five resource families to be local. Views hide forms
// using the same policy as the corresponding route, including HTMX fragments.
// /platform/tenants/{tenantID} is the read-only support view of one tenant:
// per application, its reachability, sync status, the tenant as the
// application holds it, member counts and the declared support reads, read
// within the same 20-second budget. It renders only the values the directory
// returns, which never include content, and has no form.
// /platform/applications lists the declared applications (Options.Applications)
// as the directory reads them on each request, within a 20-second budget below
// the server write timeout; nothing is stored, and a nil directory renders the
// page without applications. With declared applications, /platform also shows
// each tenant's last sync outcome per application from the console's own
// records (Ready, Synced not observed yet, Drift, Pending or Error <code>, with
// the last event read back); it never calls the
// applications, and a failed read hides the column behind a status notice
// instead of failing the page. On a tenant host, in every mode, the
// organization page becomes the application launcher, built from the same
// records within a 5-second budget; settings links need the tenant owner role.
// A failed read shows a status notice instead of the launcher and keeps the
// rest of the page. The shared base origin, which resolves no tenant slug,
// keeps the setup steps.
//
// When Options.Teams is set, /o/{organizationSlug}/teams routes require the
// manage_teams organization permission. Team and team-membership writes follow
// their own ownership keys, so one may stay writable while the other is managed.
//
// Application-owned components belong in a dedicated subpackage of this
// adapter. shadcn-templ primitives are imported directly from
// github.com/axadrn/shadcn-templ/v2/components and composed in views; the
// generated JS bundle is mounted once from the shared layout
// (@components.Scripts) and served from /assets/js/shadcn-templ-<hash>.js,
// which make assets builds.
// Theme changes belong in assets/css/globals.css.
//
// Presentation-only validation stays in this adapter. Product rules and use
// case orchestration belong to their core context and are reached through
// narrow driving contracts only when a shared contract is useful.
// POST /oidc/backchannel-logout is base-origin only, without cookie auth but
// behind all common middleware and the authentication limiter. Its bounded form
// carries exactly one logout_token. Unknown fields are ignored; token data is
// never logged. Development Google has its own corresponding route.
// Deleted resources remain visible in administrative lists but cannot be
// reactivated. Documents and fragments hide existing mutation forms for them;
// persistence independently rejects stale submissions against frozen scopes.
package httpadapter

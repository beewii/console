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
// query per request. The base origin resolves no tenant from its hostname:
// once a session is authenticated there, the tenant the person selected is
// named from their own tenant list, so the launcher and the workspace name
// work on the base origin as they do on a tenant host. That costs one read
// per authenticated base-origin request, which is not memoized.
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
// Pages render inside one of two shells from the ui subpackage. The user
// shell, on tenant hosts, is a full-screen home (the application launcher and
// the role's queue) plus a collapsible sidebar layout whose groups follow the
// viewer's permissions: Workspace (the tenant console under /admin), the
// Organization the viewer manages (/o/{organizationSlug}/...), and You
// (/account, /account/access). On the base host without a selected tenant
// it reads no organization and links no /account/access, which needs one,
// nor does the administrator shell. The administrator shell, on the base host
// under /platform, adds a permanent context bar and an incident banner while
// an application does not answer. A shell renders the whole body, so an HTMX
// fragment is the shell and the page with its title, and a boosted navigation
// swaps the body. The shell state is computed once per request from the role
// permissions (canFor, shellOrg); templates never compare role names, and an
// action the viewer may not take is not rendered at all. The route guards stay
// the barrier.
//
// Activity is rendered as sentences with resolved names; a provisioning actor
// keeps its URI under the sentence. Local mutation actors carry the middleware
// request ID. Writes answer with a redirect; a role change returns with the
// previous role so the members page can offer Undo through the same route.
// Bulk actions and Add people call the existing services once per person and
// report each outcome; they are not atomic.
//
// An organization manager adds a member by looking up one exact address
// (FindOrganizationCandidate); accounts are never listed outside the tenant
// console. Any member may read the owners of its organizations by name.
//
// Local administration additionally mounts /platform. Each route is behind
// requirePlatformPermission with one platform permission, which the
// Options.PlatformAccess resolver derives from the session's platform roles and
// the permissions of its custom ones;
// without a resolver nobody holds any. GET /platform renders Operations to a
// viewer who may read tenants and redirects anyone else to the first platform
// page they may open, or refuses. The sidebar, the Ctrl K commands and the
// tenant page offer only what ui.PlatformCan allows, and a refusal names the
// missing permission. Tenant/domain mutations check their own resource;
// bootstrap requires all five resource families to be local, and tenant
// creation and its address check are offered only then. POST /platform/tenants/new
// validates one creation step and shows the next, carrying what was typed as hidden
// fields and never in a URL; nothing is stored until POST /platform/tenants.
// Suspending or deleting a tenant requires the form to repeat its slug, and suspending
// a domain its hostname. POST /platform/tenants/{tenantID}/deletion schedules the
// deletion and .../deletion/cancel stops it, under the tenant resource's ownership. Every
// tab of a deleted tenant shows when it will be purged and what holds that back, with
// the operator's two commands, since no administrator can confirm an export from here.
// Views hide forms using the same policy
// as the corresponding route, including HTMX fragments. The platform pages
// read only the console's records of a tenant (its record, contacts, domains,
// lifecycle, sync and observation per application, the owners' access email state,
// and whether owners can reach the tenant) and the applications' own state; they
// never show other members, organizations, or declared support reads.
// /platform/tenants/{tenantID}/edit changes the record while the console owns the
// tenant. /platform/tenants/{tenantID}/contacts is the one platform page that names
// people: owners and designated contacts, each opening recorded with the read. Its
// forms follow the member resource, and an act on any other account answers 404.
// The Follow-up tab and the tenant list show adoption in counts and name nobody.
// /platform/team names the platform staff, never tenant members, to holders of
// team.read: each grant with its source, the pending state, and the access journal.
// With team.manage it adds a person by email, changes a console grant's role and
// revokes it when the form repeats the member's address; the role controls offer
// only the roles platformManager.AssignableRoles returns, and grants declared in
// configuration or by the identity provider show no control. A refused act renders
// the page again with its reason: 409 for the last admin:platform, a read-only
// source or another console role. An act beyond the actor's permissions, or by an
// actor demoted meanwhile, gets the plain 403 without the roster. An act on one's
// own grant redirects to /tenants. The team is the console's own, so these routes
// need no console-writes ownership.
// /platform/roles shows every role against every permission to holders of
// team.read, filtered by the resource and role query parameters. With
// roles.manage it creates a role, and on a custom role the service lets the
// viewer change it renames it (with the version the form showed), deletes it and
// sets one permission to the state the form asks for. A cell the viewer may not
// set has no form, and each cell is drawn as a checkbox; a cell posted through
// HTMX (HX-Target role-matrix) gets the matrix, whose column headers carry the
// edit forms, with 200, any refusal named inside, since HTMX swaps a successful
// answer only, and a viewer who may no longer read the roles gets HX-Refresh.
// The create and edit forms sit in dialogs, opened again after a refusal. Otherwise a refusal renders the page
// again with its reason: 409 for a taken name, a role in use, a built-in role or
// a role changed meanwhile, 400 for invalid input. Each act redirects to the
// matrix with its filters.
// /platform/audit reads the platform journal to holders of audit.read, newest
// first, 50 records a page with previous and next links, filtered by actor,
// action and a period of whole UTC days kept in the URL; a filter it cannot read
// answers 400 with the page. Each record is a sentence with its actor's current
// address and its subject's current name, a tenant linked only for tenants.read
// and a member's address shown only for team.read. /platform/audit.csv exports
// every record of the same filters with the same four columns, cells that could
// read as a formula quoted, and refuses past platformdomain.MaxAuditExport by
// redirecting to the page with a notice rather than cutting the export short.
// A query that does not decode answers 400 rather than losing a filter. Offset
// paging may repeat a row after a record is written meanwhile, and skip one
// after a tenant purge or the audit retention removes records. The page sets
// hx-history="false", so Back asks the server again. Neither route writes.
// An owner's own page offers to remove their role only while another active owner
// exists, and doing so redirects to / because the admin pages close to them. The store's
// last-owner guard still decides. /admin/organizations/{slug}/members appoints an owner
// through the same membership route as any other membership.
// /admin/settings lets a tenant owner read the record, without the operator's
// external reference, and change it, read the address and domains, and manage
// contacts. /admin/accounts/{userID}/identity changes another person's name and
// address, never one's own.
// A conflict page means a value is taken; a refusal page means the record's state
// does not allow the act. /platform/applications and each
// /platform/applications/{appID} read every application within a 20-second
// budget below the server write timeout; the other platform pages reuse that
// overview for up to 30 seconds. A failed sync status read shows a notice
// instead of failing a page. A new tenant's provisioning section polls itself
// every 3 seconds until every application has observed it or failed.
//
// On a tenant host, the home page is the application launcher, built from the
// console's records within a 5-second budget; settings links appear on the
// tenant owner's Applications page only. A failed read shows a notice and
// keeps the page.
//
// GET /admin/plugins lists the loaded tenant plugins Options.PluginActivation
// offers to the tenant, for manage_plugins, held by the tenant owner alone,
// also when Options.Plugins is nil, so the Workspace link never fails; a
// platform plugin is invisible there and is 404 under /plugins/. Each row
// carries an enable or disable form, and the link to its console once it is
// on. POST /admin/plugins, behind the same permission and registered with both
// options, turns one on or off: 303 back with a notice, 404 for a plugin that
// is not loaded, not tenant-scoped or not offered, 409 for a tenant pending
// deletion, and the page with a 502 when OnEnable refuses, never showing the
// plugin's error. Each title and description is the descriptor's display
// name (or the plugin name) and description, escaped: the one UI text not
// from a catalog, since a plugin ships its own catalogs.
//
// A tenant plugin serves only the tenants that enabled it: every tenant mount,
// console, member and public, checks Options.PluginActivation once the body is
// read and before the plugin target is resolved, and answers a plugin that is
// off with the 404 of an unknown plugin, a failed read with a no-store 500.
// Without Options.PluginActivation every tenant plugin is off. The shells link
// the tenant entries of enabled plugins only.
//
// When Options.Plugins is set, /plugins/{plugin}/ forwards any method to the
// admin routes of a tenant plugin, after requireAuth and the tenant
// manage_plugins permission (requirePluginPermission) and inside every global
// middleware; plugin settings are not a resource an external control plane
// owns, so requireConsoleWrites does not apply.
// /o/{organizationSlug}/plugins/{plugin}/ forwards to its member routes once
// the organization resolves through the user's membership, so a non-member
// gets 404; and, on the base host, /me/plugins/{plugin}/ forwards to the
// principal routes of a platform plugin for any signed-in principal. A
// signed-in mount serves the routes of its access level only: the most
// specific live route covering the path decides, else 404, and a path a
// plugin could split finer than the host matched, or whose escaped slash
// leads a router splitting the escaped path to another route, is refused.
// The route's permission must count for a role the visitor holds there
// (tenant:<role>, organization:<role> on a member page, admin:platform where
// the platform plugin console is mounted): stored by Options.PluginGrants,
// read on every request, and declared by the serving process with that role
// among its defaults, else 403; a failed read is 500. An unknown stored role
// counts as none, and without Options.PluginGrants nothing is granted. The
// consoles link a plugin at the shortest admin route the visitor is granted,
// if any. The body is read first so the 1 MiB limit answers 413 before the
// plugin sees anything. The proxy replaces every X-Plugin-* header with the
// host's own (tenant, user, organization, principal, granted permissions,
// locale, base path, request ID, source URL, theme, UI token), never forwards
// Cookie or Authorization, drops Set-Cookie, the security and cache headers
// of the response (plugin pages are no-store), skips 1xx responses, and
// confines Location and the HTMX navigation headers under the base path,
// except a Location or HX-Redirect to an https origin of the target's
// RedirectOrigins; the accepted framed pages of such a plugin, not its
// FullDocument ones, carry the shared policy with those origins added to
// form-action, and are full navigations: a boosted GET gets an HX-Redirect
// to itself, links to them turn boosting off, and so does their document, which
// their content must not turn back on. Unknown or headless plugins, and
// plugins of another scope, are 404, unavailable ones 503, failures 502; the
// scope is checked on the process that serves the target. These refusals and
// failures are no-store notice pages or fragments; a boosted GET also gets
// HX-Redirect to the same URL, so the notice loads as a full page even in a
// plugin document, which has no console.js. In console documents,
// assets/app/console.js swaps an HTML notice that answers a boosted
// navigation with a 4xx or 5xx status, which htmx would otherwise leave
// unswapped.
//
// Unless its route is FullDocument, an inline UTF-8 HTML answer of a status
// carrying a whole body (not 204, 205, 206, 304 or 3xx) is the content of the
// page: the host reads it, up to maxPluginPage, and renders it in the console
// shell of the mount (UserShell for the tenant console, an organization and
// the principal pages, PlatformLayout for the platform console, a bare main
// for a public page, which states no identity), a document or the fragment of
// an HX-Request, keeping the plugin status and dropping the length,
// validators, digests and Accept-Ranges of the content, also for a HEAD. A
// request on such a route reaches the plugin without Range or If-Range, a
// read without If-None-Match or If-Modified-Since, offering gzip when the
// client accepts it, else identity; the host decodes a gzip page and refuses
// a partial page or another encoding. The transport never decodes, so every
// streamed answer keeps its own encoding and validators, and a FullDocument
// route relays every request and answer as is. Everything else streams.
//
// The user shell lists, in its own sidebar groups, the navigation entries of
// the listed plugins whose route, of the shell's access level, and entry
// permission the visitor is granted: the tenant console entries for
// manage_plugins and the member entries of each organization of the viewer for
// the tenant of the request, on a tenant host or on the base host once a
// tenant is selected, and the principal entries on the base host. The
// platform shell lists the platform console entries. A link is a
// convenience: the proxy checks every request again on the live process.
//
// When Options.Standalone and Options.PlatformPlugins are both set (the
// composition root sets PlatformPlugins in standalone mode only), the base
// host serves GET /platform/plugins, every plugin with its manifest, and
// /platform/plugins/{plugin}/, the same proxy for the admin routes of a
// platform plugin, both behind the plugins.use platform permission. Plugins
// know one platform role, admin:platform, which whoever holds plugins.use
// carries there. The principal pages under /me/plugins/ stay open to any
// signed-in principal; holding plugins.use adds that role to the routes a
// grant opens to it. A platform page
// carries the principal ID and that role instead of the tenant and user
// headers. With Options.PluginActivation and Options.Platform, a viewer who
// also holds plugins.offer sees on that page an offer form per tenant plugin,
// with the tenants ListTenants returns and the revision it shows, and POST
// /platform/plugins, behind plugins.offer, saves it: 303 with a notice, 409
// with the current offer when the revision is stale, 422 for a listed offer
// without an existing tenant, 404 for a plugin that is not a loaded tenant
// plugin. With Options.PluginEvents, every viewer of that page sees, under
// each plugin that subscribes to events, its position in the change feed, the
// retry it waits for and its latest failures, with reasons from the catalog
// and never a plugin's message; a status that cannot be read is logged and
// left out.
//
// The tenant console overview (/admin) and the home of a tenant host (/)
// render the slots tenant.console.overview and tenant.home: every tenant
// plugin the tenant enabled that declares the slot and whose permission the
// visitor's roles are granted renders concurrently under
// Options.PluginSlotTimeout, in plugin name order. The home counts the
// organization role, and names the organization, of a visitor who belongs to
// a single one. A failure, a timeout or an empty answer leaves the block out
// and the page renders; the HTML is inserted as is under the host Content
// Security Policy.
//
// Public plugin routes are mounted at NewHandler time from the manifests the
// plugin host lists, after every host route and before the not-found
// fallbacks. Only anonymous routes of plugins with a UI are public. A
// platform plugin claims the base root (exact) and first-level base paths
// directly; every other route is /p/<plugin><prefix>, on tenant hosts for a
// tenant plugin and on the base host for a platform one, which never serves a
// tenant host. A direct claim whose first segment is reserved
// (reservedPluginPaths) or that the base mux already routes is refused, and
// two plugins claiming one path on one host are both refused; each refusal is
// a warning. A plugin owning the base root replaces the home page there. A
// public route goes through a rate limiter of the sign-in kind with buckets
// of its own, refuses a service worker script on a direct mount and a path
// still escaped once decoded (a literal unclean path gets the mux's 307 to
// its canonical path first, without no-store or Vary, which a 307 needs
// none of), answers its own refusals no-store, a boosted GET among them also
// with HX-Redirect like the consoles, states no user (the
// tenant ID only, on a tenant host), keeps the plugin Cache-Control (no-store
// by default) and varies with HX-Request; it is served only while the
// process behind the target still declares the path anonymous, the most
// specific declared prefix deciding. Route changes take effect at the next
// start. Console pages stay no-store.
//
// When Options.Teams is set, /o/{organizationSlug}/teams routes require the
// manage_teams organization permission. Team and team-membership writes follow
// their own ownership keys, so one may stay writable while the other is managed.
//
// Application-owned components live in the ui subpackage, which composes
// shadcn-templ primitives imported from
// github.com/axadrn/shadcn-templ/v2/components and depends on nothing in this
// package. The generated JS bundle is mounted once from the shared layout
// (@components.Scripts) and served from /assets/js/shadcn-templ-<hash>.js,
// which make assets builds; console-owned behavior (Ctrl K and following a
// search result) is in assets/app/console.js. Theme changes belong in
// assets/css/globals.css and assets/css/beewii.css. The color theme follows
// the operating system unless the browser chose one: POST /theme, open on
// every host without a session, stores light or dark in the console_theme
// cookie and returns to the local page it came from; withTheme passes it to
// the layout, which renders data-theme on the html element. The content security
// policy refuses inline style attributes, so views use classes only.
//
// render places Options.SourceURL, the AGPLv3 section 13 source offer, in the
// context of every template through ui.WithSourceURL, and ui.SourceLink renders
// it in each shell header (shellHeader, HomeLayout), in entryCard and in
// noticeCard rather than in layout: an HTMX fragment carries no layout, so a
// link held there would disappear after a boosted navigation. Each document
// and fragment therefore carries exactly one link; an empty URL renders none.
//
// The localize middleware sits in the common chain and resolves each request
// language once: the console_locale cookie written by POST /locale, then
// Accept-Language, then the configured default. It sets Content-Language and
// Vary on every page. requireAuth then renders the request in the closest
// supported language to the signed-in account's locale (i18n.Bundle.Closest),
// or in the configured default when none is close, such as pt-BR; only an
// account without a stored locale keeps the language localize resolved. POST /locale, open on every host without a session like POST
// /theme, accepts only a supported canonical tag and returns to a local path;
// while signed in it also calls SetOwnLocale, which is never gated by
// requireConsoleWrites because a person's own language is not a member write
// of the control plane. Templates and handlers render copy only through t(ctx, key) with keys
// from internal/i18n; state words, roles and date parts are translated through
// the status., role., role_label., role_help. and date. key prefixes, and the
// notice and sign-in failure templates take keys rather than text. Logs, the
// provisioning API and the IdP-facing back-channel logout responses stay in
// English.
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

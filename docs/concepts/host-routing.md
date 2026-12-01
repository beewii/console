# Public host routing

Host dispatch happens before session authentication:

- the hostname in `CONSOLE_BASE_URL` is the shared application and callback origin;
- an active `tenant_domains` row identifies a tenant host;
- malformed, unknown, suspended-tenant, and suspended-domain hosts receive the
  same 404 response;
- health, assets, and the shadcn-templ script remain globally reachable.

Resolutions are memoized for `CONSOLE_TENANT_CACHE_TTL`, unknown hostnames
included, so a request flood cannot turn into one query per request. A
provisioning change becomes visible after at most that window.

Tenant routes:

| Route | Purpose |
|---|---|
| `GET /` | redirect to sign-in or the zero/one/many organization outcome |
| `GET /sign-in` | list configured instance-wide providers |
| `POST /sign-in/{provider}` | create a hostname-bound sign-in start |
| `GET /auth/complete` | consume a one-minute browser-bound handoff |
| `POST /sign-out` | delete the tenant session and optionally end the provider session |
| `GET /organizations` | choose from active accessible organizations |
| `GET /o/{organizationSlug}/` | authenticated organization landing page |
| `GET` and `POST /o/{organizationSlug}/members` | organization member list and changes, for `org:owner` and `org:admin` |
| `GET` and `POST /o/{organizationSlug}/teams`, `/teams/{teamSlug}`, plus `POST .../status`, `.../delete`, `.../members` and `.../members/{userID}/delete` | flat teams of organization members, for `org:owner` and `org:admin` |
| `GET /admin` | tenant console: organizations, for `tenant:owner` |
| `GET` and `POST /admin/organizations` and `/admin/organizations/{organizationSlug}/status` | create and suspend organizations |
| `GET` and `POST /admin/organizations/{organizationSlug}/members` | supervise one organization's memberships |
| `GET` and `POST /admin/accounts`, plus `POST /admin/accounts/{userID}/status` and `/role` | pre-provision accounts, lifecycle, and tenant role |
| `GET /admin/audit` | append-only tenancy audit trail |

The tenant console never reads an organization's contents. `GET /o/{slug}/`
requires an active membership, so a `tenant:owner` without one gets the same
404 as anybody else; granting itself a membership is how it gains access, and
that grant appears in the audit trail. The standalone bootstrap grants only the
first owner access to `Home`; because it is then the account's sole accessible
organization, `GET /` redirects directly to `/o/home/`. Standalone enables
console writes by default; managed defaults to control-plane writes and never
creates an implicit organization or membership. `CONSOLE_RESOURCE_OWNERSHIP`
overrides ownership by resource type; reads and the audit trail remain available.

Teams group members of one organization. They are flat, carry no roles and
grant no access by themselves; `manage_teams` (held by `org:owner` and
`org:admin`) manages them. A team membership requires the account's
organization membership in the same organization, whatever its status, and
removing that membership removes the account from its teams with one
`team_membership.deleted` fact per team. Suspension never cascades. A team can
be deleted only once it has no members. The `team` and `team_membership`
ownership keys are independent; neither enables platform administration.

An `admin:platform` may supply their own verified principal email as the first
owner during standalone tenant creation. That exact account is linked at
creation and appears immediately in `GET /tenants`; a different owner email
stays unlinked until a provider returns that verified email. Platform authority
alone still grants no tenant or organization access.

The base origin also serves `GET /tenants`, tenant selection, the invisible
`GET /oidc/continue` bridge, generic `GET /oidc/callback`, and the
development-only Google and GitHub callbacks. The bridge atomically consumes
the sign-in start, sets the base-origin browser binding, and immediately
redirects to the configured provider. When local administration is enabled, the base origin serves
the administrator shell under `/platform` (see [Console shells](console-shells.md)). Every
initiating host, including the base origin, consumes its own handoff and
creates its own hostname-bound session. Redirect origins use configuration,
never raw `Host`.

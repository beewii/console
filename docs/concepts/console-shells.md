# Console shells

The interface follows the design "BeeWii Console - UX des deux shells" on the
BeeWii design system (`assets/css/beewii.css`, self-hosted fonts in
`assets/fonts/`). The theme follows the operating system's light or dark
setting until the viewer chooses Light or Dark in the account menu or under
the sign-in card. `POST /theme` stores the choice in the per-browser
`console_theme` cookie (not account data, no session needed), and the layout
renders it as `data-theme` on the html element, so the first paint already has
the chosen colors. The content security policy refuses inline style attributes, so the
pages use classes only.

The interface and the access email are available in English, French, and
Spanish. Each request resolves its language once, in this order: on a page
that requires a session, the signed-in account's locale (`users.locale`); then
the `console_locale` cookie set by the language switch next to the theme
switch (`POST /locale`), the `Accept-Language` header, then
`CONSOLE_DEFAULT_LOCALE`. A stored account tag the console does not offer,
such as `pt-BR`, is kept and served in the closest supported language (`en-GB`
renders English, `es-419` Spanish), or in `CONSOLE_DEFAULT_LOCALE` when none
is close; the cookie and `Accept-Language` apply only to an account without a
stored locale. `POST /locale` always sets the cookie;
while signed in it also stores the choice on the account
(`SetOwnLocale`: an `account.updated` audit record and a `member.updated.v1`
event in the same transaction, nothing on the same value), whatever the
ownership of the member family, so every App Covenant `0.1.0-draft.3`
application follows it. Signed out, it stays cookie only.
Responses carry `Content-Language` and `Vary: Accept-Language, Cookie`. The
access email uses `CONSOLE_DEFAULT_LOCALE`. Logs, the CLI, and the
provisioning API stay in English. Templates and handlers reference stable
message keys, never literal copy. English (`internal/i18n/locales/en.json`)
is the source catalog; to add a language, copy it to
`internal/i18n/locales/<tag>.json`, named after the canonical BCP 47 tag, and
translate every value. It is discovered, offered in the switch, and
negotiated without code changes; tests fail on a missing or unused key or a
changed formatting verb.

The user shell runs on tenant hosts and calls the tenant a workspace:

| Route | Who | Page |
|---|---|---|
| `/` | everyone | home: launcher, what the role should handle, the viewer's access |
| `/admin` | tenant owner | overview: figures, queue, owners, recent activity |
| `/admin/accounts`, `/admin/accounts/{userID}` | tenant owner | people (filters, bulk actions), person (access, sign-in, resend access email, suspension with impact) |
| `/admin/accounts/new` | tenant owner | Add people: addresses, access, review, per-person result |
| `/admin/organizations`, `/admin/organizations/{slug}/members` | tenant owner | organizations with composition; one organization, join as owner |
| `/admin/access` | tenant owner | people by organizations matrix |
| `/admin/audit` | tenant owner | activity in sentences, filtered by kind and person |
| `/admin/applications` | tenant owner | applications and their settings links per organization |
| `/admin/settings` | tenant owner | the tenant's record: edit its name, legal name, country and registration number; read its reference, address and domains; manage contacts |
| `/o/{slug}/overview`, `/members`, `/members/{userID}`, `/members/new`, `/teams`, `/activity` | organization owner or admin | organization pages; add member by exact address |
| `/account/access`, `/account` | everyone; the access page with a tenant only, unlinked without one | why each organization and application is open; profile |
| `/search?q=` | everyone | people the viewer manages, for the Ctrl K dialog |

The administrator shell runs on the base host under `/platform` in standalone
mode. Every page and act asks for one platform permission, resolved from the
viewer's platform roles (see below): Operations (`/platform`),
Tenants (`/platform/tenants`, with views and search), a tenant page with tabs,
the record form (`/platform/tenants/{id}/edit`), Create tenant
(`/platform/tenants/new`), and Applications. Creation goes through server-rendered
steps: identity, with a live address check and a slug suggested from the name; first
owner and up to three contacts; address; review. Values travel between steps in POST
bodies and nothing is stored before the last one, which writes everything in one
transaction. Suspending a tenant requires typing its slug, and suspending a domain its
hostname. Both shells are sidebar layouts collapsible with Ctrl B; Ctrl K opens search.

| Permission | Opens |
| --- | --- |
| `tenants.read` | Operations, Tenants, a tenant page with its follow-up, provisioning, domains and activity tabs, tenant search, and the tenants of an application |
| `tenants.create` | Create tenant and its address check |
| `tenants.edit` | the record form |
| `tenants.suspend` | suspend and reactivate a tenant |
| `tenants.delete` | schedule and cancel a tenant deletion |
| `domains.manage` | suspend and reactivate a domain |
| `contacts.read` | the Contacts tab, each read recorded |
| `contacts.manage` | designate, correct, suspend contacts and resend their access email |
| `owners.add` | add an owner to a tenant, and correct the address of an owner who never signed in |
| `applications.read` | Applications and an application page |
| `plugins.use` | the platform plugin console and platform plugin pages; on the principal pages of platform plugins, which stay open to any signed-in principal, the `admin:platform` plugin role |
| `plugins.offer` | offer each tenant plugin to no tenant, every tenant or listed tenants on the plugin console; implies `plugins.use` and `tenants.read` |
| `team.read` | Team: the staff, their pending state, the source, role, grantor and last sign-in of each grant, and the access journal of the last 100 `platform_member.*` events; Roles, read-only |
| `team.manage` | add a person by email, change the role of a console grant, and revoke it by typing the address again |
| `roles.manage` | create, rename and delete custom roles on Roles, and set their permissions, within the permissions the viewer holds |
| `audit.read` | Audit: the whole platform journal, filtered, paged and exported as CSV |

`admin:platform` holds every permission. `operator:platform` holds all of them
except `team.read`, `team.manage` and `roles.manage`. Acting implies reading:
each tenant act implies `tenants.read`, and the contact acts imply
`contacts.read`. `/platform` lands on the first page the viewer may open:
Operations, then Applications, then the plugin console, then Team, then Audit; a
viewer with none is refused. The sidebar, Ctrl K and the tenant
page hide what the viewer may not open, and a refusal names the permission the
page needs.

The Team page holds one console grant per principal. Grants declared in
configuration or managed by the identity provider are listed as such and offer no
control. A manager assigns, changes and revokes only the roles whose permissions,
implications included, they hold themselves (`access.Assignable`); anything else is
refused with 403, and the store checks again under the team lock both the stored role
and that the actor still holds the roles its permissions came from. Adding a person who
already holds a console grant is refused with 409: changing its role is its own act. An
act that would leave the instance without an `admin:platform` of any source is
refused with 409, checked under a transaction-scoped advisory lock that every team act
takes. A grant to an address nobody has signed in with creates a pending principal,
shown with a Pending badge until someone signs in with that verified address. The
first console grant queues the platform access notice in the same transaction as the
grant and its audit; a role change queues nothing, a revocation withdraws a notice not
yet sent, and a grant made after a revocation queues a new one. The team is the console's own, so its acts need no console-writes
ownership.

The Roles page (`/platform/roles`) shows every permission, grouped by resource,
against every role, with filters by resource and by role kept in the URL. The
built-in roles are read-only, marked with a lock. Each cell is a checkbox: filled
for a permission the role grants itself, dashed for one it holds only through
another, whose title names the permissions it comes through. A custom role grants
exactly the permissions ticked for it, and each brings the ones it implies. A
custom role's column header shows its member count and opens its edit and delete
dialogs; the New role button opens the create dialog, and a refused form opens
again with its reason. A new role grants nothing until its
permissions are set, and the Team page offers it like a built-in role, its name
marked as custom so that it cannot pass for a built-in role. A grant
names a custom role by its ID, as `custom:<id>`, so a rename changes no grant;
a role a grant holds cannot be deleted (409). A viewer changes, renames or
deletes a role only when they hold every permission it grants, before and after
the change, implications included; anything else is refused with 403, and a cell
they may not set is locked. Each cell is a submit button posted through HTMX,
which gets the matrix back, a refusal named inside, or a plain form without
HTMX. A cell
form asks for a state, granted or not, so sending it twice changes nothing more,
and a cell decided while another act changed the role is decided again once;
the edit form carries the role's version, and a role changed since the page was
loaded is refused with 409 rather than overwritten. Every role act takes the team
lock, records `platform_role.*` in the platform audit, outside the team journal,
and reaches the sessions of the role's holders at their next request.

The Audit page (`/platform/audit`) reads `platform_events`, every subject together,
newest first, 50 records a page with previous and next links. Pages are counted
from the newest record: a record written meanwhile pushes the others down, so the
next page may repeat a row, and records removed meanwhile, by a tenant purge or the
audit retention, pull them up, so it may skip one. Each record is a
sentence: the date, the actor's current address (or "Console configuration" for a
record the configuration wrote, "A former member" for an actor since deleted), what
happened, and its subject's current name. A tenant links to its page for a viewer
holding `tenants.read`, a role shows its current name or "A deleted role", and a
member's address shows only to a viewer holding `team.read`. A recorded contacts
read (`tenant.contacts_read`) is one act among the others. The actor, action and
period filters, the period in whole UTC days with its last day included, and the
page number stay in the URL; a filter the page cannot read, an actor the list does
not offer included, answers 400 with no result and no export. Export CSV
(`/platform/audit.csv`) carries every record of the same filters with the page's four
columns (the date in RFC 3339 UTC) and nothing more: no identifier, no action code.
Cells that a spreadsheet could read as a formula are quoted. An export holds at most
10,000 records: past that it is refused, never cut short, and the page asks to narrow
the filters. Reading the page or exporting writes nothing; the journal stays
append-only. The page keeps no htmx history snapshot (`hx-history="false"`), so
Back asks the server again, which checks `audit.read`.

An owner hands a tenant over in two steps. They appoint another owner from that person's
page, then remove their own role from their own page, which offers this only while
another active owner exists and returns them to `/`. The last-owner guard in the store
still decides. A tenant owner appoints an organization's owner from
`/admin/organizations/{slug}/members`.

The access email of an account that never signed in can be sent again from the person
page or, for a contact, from the tenant's Contacts tab. A resend is not written to the
tenant audit, whose account events are published to the applications as member
changes.

A tenant's contacts are every owner and each account designated under a closed list of
functions (`administrative`, `technical`, `security`, `privacy`). The Contacts tab,
`/platform/tenants/{id}/contacts`, is the one platform page that names people; each
opening is recorded with the read, and an act on any other account answers 404. From it
the administrator adds a contact or an owner, which recovers a tenant with none, changes
functions, suspends a contact except the last active owner, and resends the access
email. They correct an address only until that person signs in. Replacing someone who
has signed in takes adding an owner and suspending the old one. Their own address is
refused. These forms follow the `member` resource. Each act enters the tenant journal
under `urn:console:actor:platform`, and owners who have signed in receive a notice with
no detail. A tenant owner manages contacts in `/admin/settings`, and changes another
person's name and address on their page, never their own; a new address removes that
person's access until they sign in with it.

Each tenant has a record, whichever path created it: a generated, immutable
reference such as `BW-2026-00042`, the name, and optional legal name, country,
registration number and external reference. Both shells edit it, except that the
external reference belongs to the operator and the tenant owner never sees it. Only
a new name reaches applications; the rest stays in the console, so editing it moves
neither the ETag nor the change feed. Lists and search find a tenant by its
reference. The tenant owner reads the platform's acts in `/admin/audit` under
`urn:console:actor:platform`, including the tenant's creation. The tenant page shows
whether owners can reach the tenant as a state (`active`, `never_signed_in`,
`no_active_owner`), which migration `000023_tenant_record` reads one tenant at a
time, never who they are. A tenant whose owners never came and have no access
email on its way needs attention, even once that email's record has reached its
retention.

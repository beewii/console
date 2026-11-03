# Tenant feature: product inventory, GDPR and slicing

Status: proposal, 2026-11-02. [Tenant record, contacts and owners](tenants.md)
replaces slice 9 below and reverses decision C: the record of its step 1 is
implemented on branch `feat/tenant-corrections`, and the blind correction this page
describes was removed. Nothing else here is implemented. The decisions below are
recommendations until they are settled.
Approved slices move to [Roadmap](roadmap.md), and a settled decision that changes
an invariant amends [Vision](vision.md).

## Context

A tenant is created through one form (slug, name, domain, owner email), and then
almost nothing can be changed. This page lists what is missing, filtered by the
console's role and by GDPR, and proposes an order.

The findings come from reading the console's code and the contracts: this
repository, `app-covenant`, and the Xolo and chat documentation. The GDPR
analysis is guidance to validate with a DPO or a lawyer. It is not a statement
of compliance.

Path prefixes used below:

- `persistence/`: `internal/adapter/driven/persistence/`
- `smtp/`: `internal/adapter/driven/smtp/`
- `http/`: `internal/adapter/driving/http/`
- `provisioning/`: `internal/adapter/driving/provisioning/`
- `appsync/`: `internal/core/appsync/`
- `cli/`: `internal/cli/`

Line numbers are as of the date above.

## The three findings that matter

1. **A standalone tenant cannot be deleted.** The engine exists (scheduled
   deletion, purge), but it is exposed over mTLS only, and that path answers
   `409 resource_owned_locally` for a local resource. There is no browser form.
   Only SQL remains.
2. **Erasure stops at the console.** An application only ever receives a
   suspension. After the console's purge it keeps emails, names and content,
   with no signal. Xolo and chat already serve `DELETE` and
   `purge-confirmation`; the console never calls them.
3. **A wrong owner email has no way out.** The platform administrator does not
   see the address and can only send the email again to the same recipient. If
   that address belongs to someone else who signs in with a verified email, that
   person becomes `tenant:owner`.

## What exists today (standalone)

| Capability | State | Evidence |
|---|---|---|
| Atomic creation | Yes | `persistence/platform_store.go:70` |
| Rename, change slug | No. The mTLS PUT exists, refused when the resource is local | `persistence/tenancy_store.go:21`, `provisioning/ownership.go:8` |
| Correct or replace the owner | Platform: resend the email only. Tenant: role change by an existing owner | `http/platform.go:33-34`, `http/handler.go:262` |
| See the owner from the platform | No, on purpose | `docs/vision.md:50-53` |
| Domains | Suspend or reactivate. Added at creation only | `http/handler.go:168` |
| Suspension | Typed confirmation, no reason, no notification. The host answers 404 like an unknown host | `http/platform.go:397`, `persistence/platform_store.go:205` |
| Deletion | No path in standalone | `docs/resource-lifecycle.md:9` and `:29` |
| Export | CLI only, whole instance, no tenant filter | `cli/provision_export.go:35`, `persistence/provisioning_export.go:41` |
| Settings for the owner | No page | `http/handler.go:246-263` |
| Contacts, privacy notice | Nothing in the database, the configuration or the pages | migration `000004`, search with no result |
| Application scope | Every tenant goes to every declared application | `appsync/service/syncer.go:269` |
| Audit retention in standalone | A job the operator schedules by hand | `docs/security-maintenance.md:104` |

## Decision framework

### Four filters for every feature

1. **Off the data path.** The console neither reads nor relays an application's
   content, including for an export.
2. **Closed contract.** An App Covenant tenant is `slug`, `name`, `status`
   (`protocol.md:47`). Adding a field needs a new negotiated version
   (`evolution.md:17-20`). Every new attribute therefore stays local to the
   console.
3. **Resource ownership.** Every write goes through `requireConsoleWrites`. In
   `managed` mode, the higher control plane writes.
4. **Shell separation.** The administrator shell shows no member, count or
   organization.

### GDPR qualification (assumption to validate, see decision A)

| Data | Console operator | Consequence |
|---|---|---|
| Member accounts and roles of a tenant | Processor (Art. 28), the customer is the controller | Assistance with rights (Art. 28.3.e), deletion or return (Art. 28.3.g), record (Art. 30.2) |
| Customer contacts, platform accounts, security | Controller | Own legal basis, information and retention |
| Global principal and cross-tenant correlation | Controller, possibly joint controller (Art. 26) | Already flagged in `docs/security-privacy-checklist.md:18-24` |
| Declared applications | Sub-processors when a third party operates them (Art. 28.2 and 28.4) | Customer authorization, transparency |

A tenant is not a data subject: its export falls under Art. 28.3.g, not
portability (Art. 20). A company name can still identify a person (sole
proprietorship, CJEU C-92/09), and the name and slug go to every application,
with the slug visible in hostnames.

## Existing defects, to fix whatever is decided

- **Misleading owner signal.** `platformTenantSelect` reads the tenant's oldest
  outbox row, whoever its recipient is (`persistence/platform_store.go:32-36`),
  and `sent` or `failed` rows are deleted after 30 days
  (`persistence/access_email_store.go:28`). A failed email therefore stops
  flagging the tenant, which can reach `ready` while no owner has ever signed in.
  The "invited" step also goes back to not done. `initialEmailSelect` uses
  another definition, based on the first account.
- **Address wrongly reported as available.** `AddressTaken` ignores former slugs
  (`persistence/platform_directory_store.go:61`), while the applications keep them
  reserved. The new tenant ends in `Error conflict` (a known limit,
  `roadmap.md:170-174`). Slice 9 covers tenants that still exist; a purged tenant
  takes its sync rows with it, so its slug still reads as available.

## Inventory

P0: blocks an obligation or leaves a tenant with no way out. P1: expected from a
production control plane. P2: useful, not urgent. P3: wait for a proven need.

### Identity and lifecycle

| Id | Priority | Feature | Key points |
|---|---|---|---|
| T1 | P0 | Rename the tenant | Platform and owner, through a new `/admin/settings` page. The event feeds the change feed, so applications follow on their own. Art. 5.1.d |
| T4 | P0 | Standalone offboarding | Schedule with a typed confirmation, show the deadline and why a purge is held back. Cancellation during the grace period (not supported today) is P1. Art. 28.3.g and 17 |
| T3 | P1 | Explained suspension | Closed list of reasons (`contract_end`, `security`, `customer_request`, `non_compliance`), never free text. Owners notified. The host stays 404 for anonymous visitors |
| T2 | P2 | Change the slug | Platform only, with a preview of hostnames before and after. Expensive: broken links, host-bound sessions, former hosts suspended and reserved. Former slugs are quarantined (phishing, conflicts). Discourage a person's name: the slug is visible in DNS and certificates |

### Owner

| Id | Priority | Feature | Key points |
|---|---|---|---|
| O1 | P0 | Correct the address of an owner who never signed in | Blind entry, without reading the old address. Same session revocation as `TestMemberEmailChangeRevokesOnlyReassignedAccount`. Art. 5.1.d and 16 |
| O2 | P0 | Owner recovery (owner left, access lost) | See below |
| O3 | P0 | Owner state signal | `never_signed_in`, `active`, `no_active_owner`, derived from `first_login_at`. A state, no identity and no count. Fixes the first defect. `users` is under RLS, so it reads through a narrow function |
| O4 | P3 | Transfer assistant on the tenant side | The role change and the last-owner guard already exist. Suggest a second owner in the action queue |

**O2, blind recovery.** The platform administrator enters an address, a closed
reason and the confirming slug. The console creates or promotes the account,
records the act, sends the access email and warns the active owners. The
response is identical whether the account existed or not, so the administrator
learns nothing about members.

This act is a takeover power, to be stated openly:

- it appears in the tenant's journal (R5);
- the administrator's own address is refused;
- it is covered by the data processing agreement.

### Domains

| Id | Priority | Feature | Key points |
|---|---|---|---|
| D1 | P2 | Add, remove, choose the primary domain | Platform. The "primary" domain is the oldest row today. Removing the last domain already suspends the application host |
| D3 | P2 | Domains visible to the owner | Read-only in `/admin/settings` |
| D2 | P3 | DNS proof of ownership (TXT) | Required before opening domain creation to owners |

### Compliance

| Id | Priority | Feature | Key points |
|---|---|---|---|
| R2 | P0 | Per-tenant export | First `provision export --tenant <id>` for the operator. Then, as P1, self-service download for the owner through a job (`docs/background-jobs.md`): the platform administrator must not see members. Art. 28.3.g |
| R3 | P0 | Erasure propagated to applications | See decision B. Art. 17, 19 and 28.3.g |
| R7 | P0 | Automatic retention in standalone | The worker runs `prune_change_history`, as in managed mode. Art. 5.1.e |
| R1 | P1 | Minimal customer record | Legal name, country, privacy contact, security contact, opaque contract reference. Role addresses recommended. Never sent to applications, events or logs. Purged with the tenant. Art. 30.2.a and 33.2. See decision D |
| R4 | P1 | Link to the privacy notice | `CONSOLE_PRIVACY_NOTICE_URL` for the operator, a URL per tenant for the customer. Shown at sign-in and in the access email, the first communication to pre-provisioned people. Art. 13 and 14.3.b |
| R5 | P1 | Platform acts visible to the customer | Copied into `tenancy_events` with a URI actor (`urn:console:actor:platform`), without the administrator's identity. Today `/admin/audit` reads the tenant journal only. Art. 28.3.h |
| R8 | P1 | Per-tenant application activation | No activation, no write. Deactivation suspends, with the existing machinery. Opt-in for new tenants, everything stays active for existing ones. This is not billing. Art. 5.1.c, 25.2 and 28.2 |
| R6 | P2 | Individual rights | Correct a member's email (no console path today), export and delete a member, operator-side cross-tenant lookup (`docs/security-privacy-checklist.md:152-154`). Belongs to a future "Members" review, but depends on the same unblocking as T4. Art. 15, 16, 17 and 28.3.e |

### Operations

| Id | Priority | Feature | Key points |
|---|---|---|---|
| E1 | P1 | Owner notifications | Suspension, new owner, scheduled deletion, slug, domain. Typed outbox, only when the resource is local. Delivered with the features that need it |
| E3 | P2 | Tenant default language | The access email goes out in the deployment's language (`smtp/sender.go:27`) even though `users.locale` exists |
| E2 | P3 | Server-side search and pagination | Everything is loaded, then filtered in the handler (`http/platform.go:198-225`). No effect below a few hundred tenants |

### Rejected

- **Billing, plans, seats, spend**: non-goal (`vision.md:100`, D4). Activation
  (R8) does not touch them.
- **Impersonation, application business settings**: non-goals
  (`vision.md:101-104`).
- **Per-tenant SSO or identity provider**: non-goal (`vision.md:95`). If the need
  arises, it needs its own vision review.
- **Member list for the platform administrator**: contrary to the administrator
  shell.
- **Free-text notes on a tenant**: a free field ends up holding personal data
  (Art. 5.1.c). A closed list and an opaque reference are enough.
- **Per-tenant retention, per-tenant residency, branding, tags, clone, merge**:
  no proven need.
- **Support mode, explicit legal hold**: to pick up on request. A purge gated on
  export confirmation already acts as a de facto hold (Art. 17.3.e).

## Decisions

**A. Operator's role and target mode.** Recommendation: the operator is a
processor for member data, and standalone ships first. If a higher control plane
arrives soon, R1, E1 and part of T4 belong to it.

**B. Erasure in applications: amend D1 and the "nothing is deleted remotely"
invariant.** Recommendation: yes.

- Revocation stays a suspension. Erasure becomes a distinct act, triggered by
  deleting a tenant or a member.
- It is enabled per application (`CONSOLE_APP_<ID>_LIFECYCLE`) and relies on the
  extension Xolo (`XOLO_LIFECYCLE_ENABLED`, `false` by default) and chat already
  serve.
- The console's purge waits for the remote purge, as it already waits for the
  suspension (`P7520`). An application without the extension is flagged on the
  tenant page.
- **Open point:** the remote purge requires an `export_sha256`, and the console
  cannot read that content without leaving its role. The customer would export
  directly from the application and transmit the digest or a waiver. To design
  with `app-covenant` before estimating slice 12.

**C. Owner visibility in the administrator shell.** Recommendation: keep the
invariant. O1 and O2 write blind, O3 exposes a state, R1 provides a contact that
is not an account. A small amendment to `vision.md` allows the state.

**D. Where the customer record lives.** Recommendation: in the console in
standalone, never in managed. If a CRM is already authoritative, keep only the
opaque reference: Art. 30.2 requires the record, not its location. In every case,
keep a copy of the contacts outside the console, usable when the console itself
is affected by an incident.

**E. Retention periods.** Deletion delay (30 days), audit (90 days), publication
(7 days) and orphan principals (30 days) are engineering choices
(`docs/security-privacy-checklist.md:57-60`). They remain to be validated, along
with the period for the future customer record.

## Proposed slices

Effort is an order of magnitude, to confirm when each slice is scoped. Numbering
continues [Roadmap](roadmap.md).

| Slice | Content | Outcome | Days |
|---|---|---|---|
| 9 Correct a tenant | T1, O1, O3, address defect | Removes the reported blocker, with no new personal data | 3-4 |
| 10 Owner recovery | O2, start of R5 and E1 | No more orphan tenants | 2-3 |
| 11 Standalone offboarding | T4, R2 in the CLI, R7 | A tenant is deleted without SQL, with proof | 4-5 |
| 12 Application erasure | R3, per decision B | End of contract reaches the applications | to estimate |
| 13 Customer record and information | R1, R4, end of R5, self-service R2 | Contacts, notice, visible journal | 4-5 |
| 14 Per-application activation | R8 | Data only goes to the applications in use | 3-4 |
| 15 Explained suspension | T3, T4 cancellation, end of E1 | Customer informed, reversible grace period | 2 |
| 16 Addresses | D1, D3, T2 | Domains and slug can be changed | 4-5 |
| Later | E3, R6, O4, D2, E2 | As needed | - |

### Slice 9 in detail

- **Domain:** `UpdateTenant` and owner correction in `internal/core/platform`,
  reusing `NormalizeCreate` for the name and email rules.
- **Write:** `LockLifecycleWrites` and `RequireLiveResource` as in
  `SetTenantStatus` (`persistence/platform_store.go:178`), with no effect when
  nothing changes.
- **Publication:** the publication trigger already covers `tenant.updated` for
  `platform_events`. Migration `000022` keeps `tenant.owner_corrected` out of it.
  For owner correction, reuse the behavior of `EnsureUser`
  (`persistence/user_store.go:171`), which unlinks the principal when the email
  changes.
- **HTTP:**
  - `GET /platform/tenants/{id}/edit`, `POST /platform/tenants/{id}/name` and
    `POST /platform/tenants/{id}/owner`;
  - on the tenant side, `GET`/`POST /admin/settings` with a new `manage_tenant`
    permission;
  - all these writes go through `requireConsoleWrites`. Check that the catalogue
    addition stays compatible with the `console-v1` profile.
- **Owner signal:** replace the outbox join in `platformTenantSelect` with a
  narrow function that returns a state only, and revisit `Readiness` and
  `lifecycle` in `http/platform.go`.
- **Address:** `AddressTaken` also reads the hostnames of `app_tenant_sync`.
  `tenant_domain_history` holds tenant IDs only, so it cannot help here.
- **i18n and documentation:** keys in `en.json` and every catalogue, then
  `README.md`, `internal/core/platform/doc.go`, `docs/vision.md` (decision C) and
  `docs/roadmap.md`.

### To check before slice 11

- `docs/resource-lifecycle.md:110`: the public role cannot schedule, confirm or
  purge. Keeping that boundary means going through an intent consumed by the
  worker, rather than granting `EXECUTE` to `console_app`.
- `schedule_resource_deletion` requires a URI actor: plan for
  `urn:console:actor:platform`.
- A purged tenant disappears with its contacts. The purge attestation must go out
  before, or rely on `resource_purge_events` (identifiers and digest) and the
  contract reference.

## Verification

For every slice:

- `make verify`, and `make docker-build` when the pipeline or dependencies change;
- HTTP tests on the full document and the HTMX fragment, including error paths:
  403, conflict, deleted tenant, resource in `managed` mode;
- PostgreSQL integration tests: RLS, migration up and down, rollback on a journal
  failure;
- end-to-end proof with a test application: after a rename, the App Covenant `GET`
  returns the new name;
- after an owner change, logs contain no email and the tenant's journal shows the
  act without the administrator's identity;
- when personal data is introduced (R1 and later), update
  `docs/security-privacy-checklist.md`: purpose, retention, purge, export, logs.

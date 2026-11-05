# Tenant record, contacts and owners

Status: proposal, 2026-11-03. Steps 0 to 4 and the fix of step 0 are implemented, and
the end-to-end check in a browser remains to be done. This page replaces the approach of
slice 9 in [Tenant feature](upgrade.md), and once approved it amends
[Vision](vision.md) and [Roadmap](roadmap.md).

Git rule for every step: no commit, no push and no pull request update by the
implementing agent. All changes stay uncommitted in the working tree for human
review. Each step ends by proposing a commit title only.

Path prefixes used below:

- `persistence/`: `internal/adapter/driven/persistence/`
- `http/`: `internal/adapter/driving/http/`
- `000006:6` means line 6 of the up migration numbered 000006.

Line numbers are as of commit `cea6f91`, so step 1 moved some of them.

## Context

Pull request #20 (`feat/tenant-corrections`, `cea6f91`, open, not merged) corrects
a tenant without changing the model. The administrator renames a tenant and writes
the address of the "first owner" blind, and sees no person at all. That choice,
decision C of [Tenant feature](upgrade.md), contradicts the need.

The need: a tenant is an entity with a record, to which contacts are attached, at
least one of them an owner. Contacts are users of the tenant. The platform manager
can access what follow-up and service quality require, under legitimate interest,
and can correct things after creation.

Settled decisions:

- Contacts are a designated subset of the tenant's users. Owners are always
  contacts. Other users appear only as counts.
- Follow-up shows volumes, adoption and per-contact sign-ins. It does not show the
  tenant journal.
- The record is minimal: name, legal name, reference, country, and an optional
  registration number.
- The reference is generated and immutable (for example `BW-2026-00042`), with an
  optional editable external reference.

App Covenant (`c2296d7`, draft.3) needs no change: `Tenant` stays `slug`, `name`,
`status`, and `Member` already carries what a contact needs.

## Audit of the current state

Model:

- A tenant is only `id`, `slug`, `name` and dates. There is no contact, reference
  or legal name.
- "Owner" is only `users.tenant_role`. The "first owner" is a heuristic: the oldest
  `users` row (`persistence/platform_directory_store.go:76-81`).
- "At least one owner" is a guard on transitions, not an invariant. A tenant created
  over mTLS can have none, as the contract allows, and an owner who never signed in
  counts as active.
- `display_name` has no write path in standalone. A person's email cannot be changed
  on the tenant side, nor by the administrator beyond the first owner.

Administrator dead ends:

- `no_active_owner` reports a problem and offers no action. Owner recovery does not
  exist.
- "Owners: active" can appear next to "Resend" and "Correct", because `CanRequeue`
  and `CanCorrect` look only at the oldest account.
- Every conflict reads "That value is already taken" (`platformFailure`), even a
  race with a delivery.
- Suspending a domain takes one click, with no confirmation.
- Contacts, volumes and last activity are not visible. `last_login_at` is written
  and never read.

Tenant owner dead ends:

- There is no transfer. The owner's own page hides the actions, and the last-owner
  guard leads to a page whose only link is "Return home".
- A suspended person reads as "Accepted" in People.
- "Appoint a second owner" leads to a read-only page.

Reliability of data and journal:

- A sign-in stamps `first_login_at` on all of the person's accounts
  (`persistence/user_store.go:128-139`). "Never signed in" and any adoption measure
  are therefore wrong.
- A rename by the administrator does not reach the tenant journal.
- At creation, the journal shows the new owner as the author of their own creation
  (`persistence/platform_store.go:114-119`).

**Fixed defect: a restricted database owner broke tenant sign-in and deleted identity
links.** `000006:6` says the production owner is `NOBYPASSRLS`, `users` is
under forced row security, and its policy has no exception (`000004:186-188`).
`list_active_principal_tenants`, `resolve_active_principal_account`,
`attach_principal_accounts` and `delete_orphan_principals` run without a tenant scope,
so with that owner they saw zero rows. The existing tests could not show it, because
`POSTGRES_USER: console` is a superuser (`compose.yaml:28`), and a superuser ignores
row security whatever `ALTER ROLE console NOBYPASSRLS` says
(`scripts/postgres/ensure-roles.dev.sql`). See step 0 for the evidence and the fix.

## Target

### Rights

| Data or act | Platform manager | Tenant owner |
|---|---|---|
| Name, legal name, country, registration number | Read, edit | Read, edit |
| Generated reference | Read | Read |
| External reference | Read, edit | Not visible |
| Slug, domains | As today | Read-only (domains are new here) |
| Contacts: name, email, role, function, state | Read, access recorded | Read |
| Other users | Counts only | Everything, as today |
| Add or designate a contact, add an owner | Yes, except their own address | Yes |
| Correct the address of a contact who never signed in | Yes | Yes |
| Edit the name and address of a person who has signed in | No: add an owner, then suspend the old one | Yes, except on themselves |
| Suspend a contact | Yes, under the last-owner guard | Yes, under the last-owner guard |

The manager never rewrites the address of a person who has signed in, which would be
a silent takeover. Replacement takes two visible acts, and the previous owner keeps
access until suspended.

Proposed defaults:

- Functions are a closed list: `administrative`, `technical`, `security`, `privacy`.
- No phone number, for minimization. It can be added later.
- The name is optional at creation and when adding a contact. Without it contacts
  would have no name, since provider names are not stored.

### GDPR

This is guidance to validate with a DPO or a lawyer, not legal advice.

| People | Operator's role | Basis and consequence |
|---|---|---|
| Contacts | Controller | Art. 6.1.f with a written balancing test. Purposes: customer relationship, service quality, security |
| Other users | Processor (Art. 28) | No named reuse. Counts must be authorized in the processing agreement, since the CNIL frames reuse by a processor |

Included measures:

- Each opening of the Contacts tab is recorded, in the same transaction as the read.
- The manager's acts enter the tenant journal under `urn:console:actor:platform`.
- Information under Art. 13 and 14: `CONSOLE_PRIVACY_NOTICE_URL`, shown at sign-in
  and in the access email. Legitimate interest does not hold without information, so
  this is in scope.
- Objection (Art. 21): the designation is withdrawn. The customer must first replace
  an owner.
- Retention: while the designation and the tenant live, then purge by cascade.

## Steps

Order of magnitude: 14 to 16 days in total, plus step 0. Each step ships on its own.

### Step 0: settle the row security question

Status: defect confirmed on 2026-11-03 and fixed on 2026-11-05 by migration
`000025_principal_accounts`. Checking the real owner of each deployment stays open.

Method: a throwaway PostgreSQL cluster with the image of `postgres-test`, bootstrapped
by a role other than `console`, because the bootstrap superuser cannot lose
`SUPERUSER`. All migrations up to `000022` were applied by a `NOSUPERUSER NOBYPASSRLS`
`console` role, without error. A real `console_app` connection, with no `app.tenant_id`,
then made the calls of `persistence/user_store.go`, `persistence/session_store.go` and
`persistence/access_email_store.go`. Each pass reloaded the same data and changed one
thing: the owner's attributes, or a candidate policy in the last pass.

Data: tenants A and B; principal P with an account in each; principal Q with no account
(a true orphan); principal R with a recent `updated_at` and one unattached account.
P and Q are older than the retention cutoff.

| Owner `console` | `list` P (healthy: 2) | `resolve` P in A (1) | `attach` R (1) | `delete` orphans (1) | Afterwards |
|---|---|---|---|---|---|
| `NOSUPERUSER NOBYPASSRLS` | 0 | 0 | 0 | 2 | P deleted, its 2 accounts detached, its identity gone, R unattached |
| `SUPERUSER` (control, as in current tests) | 2 | 1 | 1 | 1 | Only Q deleted |
| `NOSUPERUSER BYPASSRLS` | 2 | 1 | 1 | 1 | Only Q deleted |
| `NOSUPERUSER NOBYPASSRLS`, plus a policy on `users` `TO console` | 2 | 1 | 1 | 1 | Only Q deleted |

In all four passes `console_app` saw zero `users` rows without a scope and none of
tenant B's rows when scoped to tenant A.

Consequences with a restricted owner:

- Tenant accounts cannot sign in: `ResolvePrincipal` finds no access. A standalone
  platform administrator still can (`internal/core/auth/service/service.go:205`), so
  an administrator signing in does not show that the owner is healthy.
- `delete_orphan_principals` runs at each maintenance cycle. It takes every principal
  without a platform role and older than the retention as an orphan. Through
  `ON DELETE SET NULL` (`000006:45`) the accounts are detached without an error, and
  identities and sessions go by cascade. If an account declares one of those
  identities through provisioning, `users_declared_identity_fk` has no delete action,
  so the whole delete should fail and abort that maintenance run instead. This last
  case comes from reading `000012:15`; it was not executed.

Limits of the proof:

- Only these four functions were executed. The other `SECURITY DEFINER` functions were
  classified by reading: those that touch a forced table set their own scope.
- The store code itself did not run, only the same SQL calls.
- Migrations ran on an empty database, so this says nothing about upgrading existing
  data under a restricted owner. By reading, no migration after `000006` rewrites a
  forced table outside a function.

The fix: two policies on `users`, for `console` only, cover reading and updating. They
are narrower than the candidate of the last pass, so inserting and deleting stay under
the tenant's scope. No Go code changed, and a superuser owner sees no difference.

It lands on this branch as `000025` and not on `main` first. `golang-migrate` applies
only versions above the current one, so a `000025` on `main` would stop `000022` to
`000024` from ever applying there, and a `000022` would collide with the one
`demo-live` already applied.

`postgres-test-restricted` now runs the `TestRestrictedOwner` tests in
`make test-integration`, so CI covers this owner. Those tests fail without the
migration, with the real symptom: `sign-in refused: record not found`.

Looking for other defects, the whole integration suite ran once under this owner, with
a fresh database per test and only the tests' own observing connection left as a
superuser: 100 of 103 tests passed, concurrency cases included. The other three stop
for a reason of their own: two read through the migration connection at versions before
`000025`, and one creates its fixture table as that superuser. No production path failed.

Separate finding, not handled here: `protect_deleted_resource` reads `OLD.tenant_id` on
`tenants`, which has no such column, so a `DELETE FROM tenants` by any role other than
`console` fails with `42703`. No application role holds that grant, and purges run as
`console`, so only a superuser's manual delete reaches it.

For a deployment that ran with a restricted owner:

- Check the owner, read only:
  `SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname LIKE 'console%';`
- The migration takes effect at once, with no restart, on binaries already running.
- Before it can be applied, `ALTER ROLE console BYPASSRLS;` as a superuser stops the
  defect. Revert it with `NOBYPASSRLS` afterwards.
- An account the defect detached is found again at the person's next verified sign-in,
  which a test covers. Deleted sessions and identities are recreated by signing in.
  Actors set to `NULL` in `platform_events` stay lost.

### Step 1: the tenant record (2-3 days, migration `000023`)

Status: implemented on 2026-11-03.

Outcome: each tenant has a reference and an editable record, and conflict messages
tell the truth.

Choices made while implementing, open to challenge:

- Only the name is required. Existing tenants and mTLS tenants have nothing else, and
  the creation form collects the rest only in step 4.
- Country is a two-letter code checked for its format, not against the ISO list,
  because core packages take no dependency.
- A rename from the platform is published by its tenant journal row, the same path
  as a rename by the owner, and the platform audit row publishes nothing. The
  positive list on `platform_events` leaves `tenant.updated` out.
- A change to the external reference alone stays out of the tenant journal: the
  customer cannot see that field, so the entry would report nothing they could find.
- `record_platform_tenancy_event` runs in the caller's scope and refuses any other,
  rather than setting a scope itself.
- Settings show the domains read-only, as the rights table requires.
- Until step 2, the resend on the tenant page still follows the oldest account, and
  no path corrects an owner's address: this removes the blind correction before its
  replacement exists, which is no regression from `main`.
- Until the fix of step 0, `tenant_follow_up` and the new functions work under a
  restricted owner, while sign-in does not.

- Add `000023_tenant_record`, which drops the functions of `000022_tenant_corrections`.
  Rewriting `000022` in place, as first planned, broke `demo-live` on 2026-11-03: its
  database had already applied the old file, so `migrate up` reported nothing to do and
  `/platform` failed with `function tenant_follow_up(uuid) does not exist`. Migrations
  stay append-only, even before they reach `main`.
- `tenant_profiles` is separate from `tenants`, so a local edit does not move
  `updated_at`, the source of the ETag sent to applications. It uses forced row
  security and per-column write grants, which make the reference immutable.
- A trigger `AFTER INSERT ON tenants` and a backfill give every tenant a reference,
  including mTLS tenants.
- `tenant_follow_up(scope)` replaces `tenant_owner_signal`: reference, owner state,
  and the best email state among active owners.
- `record_platform_tenancy_event` has an action allowlist. Rename and creation use
  it under the platform URI. `tenant.record_updated` stays out of publication, and
  the `platform_events` trigger moves to a positive list.
- Core: `Record`, `NormalizeRecord`, `UpdateRecord` and `ErrRefused` in
  `internal/core/platform`; `Record` without the external reference in
  `internal/core/tenancy`.
- HTTP: `POST /platform/tenants/{id}/name` becomes `/record`. Update `tenantEditMain`
  and `settingsMain`, and search and list by reference.

### Step 2: contacts and the manager's acts (6-7 days, migration `000024`)

Status: implemented on 2026-11-05.

Outcome: the manager sees and corrects contacts and recovers a tenant with no owner,
and the customer is told.

Choices made while implementing, open to challenge:

- A designation needs at least one function, and no function withdraws it. An owner is
  a contact with or without one.
- Adding an existing person designates them as they stand: their name stays and no
  email goes out. Only a new account gets the typed name and the access email.
- Correcting a contact also corrects their name, and the creation form gains an
  optional owner name. A lone owner cannot edit their own name, so a first owner would
  otherwise stay unnamed.
- On a suspended tenant, a designation can still be withdrawn and a contact suspended,
  so an objection stays possible. Acts that may send an access email are refused.
- A read and a resend stay in the platform audit only. The read tells the customer
  nothing beyond the sentence in settings that the operator can read this list.
- Designation facts are journaled on subject `account` and left out of publication, so
  a member purge erases them with the person's other facts.
- A new address on a suspended account queues no email, since nobody could use it.
- `home.no_organization` is reworded for everyone, rather than adding a read to detect
  a contact. Nothing grants an organization implicitly.

The first commit fixes sign-in stamping, because `first_login_at` becomes an
authorization boundary for every contact here:

- Stamp in `persistence/handoff_store.go:Complete` (when `TenantID` is set) and in
  `persistence/session_store.go:SelectTenant`, only for active accounts of a live
  tenant. Remove the loop at `persistence/user_store.go:128-139`.
- Old dates cannot be repaired. They over-report sign-ins, which fails safe: a
  correction is refused and replacement applies.

Then:

- `tenant_contacts(tenant_id, user_id, function, created_at)`: composite foreign key
  to `users` with cascade, forced row security, no publication, and a protection
  trigger modelled on `000017`. The cascade covers purges, so
  `purge_product_resources` and its `P7520` guard stay untouched.
- Shared helper `persistence/account_address.go`: changing an address detaches the
  principal, resets the sign-in dates and requeues the access email. Sessions are not
  deleted: they are global to the person, and detaching is enough.
- Notification: a new generic `message_type` with no detail in `access_email_outbox`,
  and `Message.Type` in `internal/core/accessmail`. Recipients are active owners who
  have signed in, so a tenant with no owner only gets the journal.
- Manager routes: `GET /platform/tenants/{id}/contacts`, and `POST` for add, owner,
  `{userID}/functions`, `/address`, `/status` and `/access-email`. They replace
  `InitialEmail`, `CanRequeue`, `RequeueInitialEmail` and `POST .../access-email`.
- Tenant side: a Contacts section in `/admin/settings`, and name and address editing
  on the person page, under the existing `manage_tenant` and `manage_accounts`.
- Fixes: suspended status in People (`http/view_helpers.go:46`), and new
  `home.no_organization` copy for a contact with no organization. Home is not granted
  implicitly.
- `CONSOLE_PRIVACY_NOTICE_URL`: empty by default, validated as `https`, shown at
  sign-in and in the email.

### Step 3: follow-up (2 days, migration `000026`)

Status: implemented on 2026-11-05.

Outcome: the manager can judge a tenant's adoption without seeing its members.

Choices made while implementing, open to challenge:

- Sign-in dates per contact stay on the Contacts tab, whose every opening is recorded,
  and not on the Follow-up tab, which names nobody and is not recorded.
- A suspended account counts only as suspended, even if it never signed in. Accounts
  and organizations pending deletion count nowhere. A suspended organization counts.
- `settings.contacts_lead` now tells the tenant owner that the operator reads when each
  contact signed in.

Limits: dates written before the sign-in fix of step 2 over-report sign-ins and cannot be
repaired, so on old rows "never signed in" can read low and the last sign-in can read
late. A role address that never signs in lowers the share of active users signed in.

- `tenant_follow_up` adds active, suspended and never-signed-in users, the
  organization count and the last sign-in.
- `FollowUp` in the domain, a Follow-up tab, list columns, and sign-in dates per
  contact.

### Step 4: journeys (3 days, no migration)

Status: implemented on 2026-11-05.

Outcome: no more dead ends at creation or when changing an owner.

- Server-rendered creation steps: identity (slug suggested from the name, live
  check), first owner and contacts, address, review. The final
  `POST /platform/tenants` stays atomic.
- Guided two-step owner transfer: "Remove owner role" appears on one's own page when
  another active owner exists, the last-owner page links to People, and self-demotion
  redirects to `/`. The syncer already sends active owners first.
- The "second owner" signal links to an actionable page, and suspending a domain asks
  for confirmation.

Choices made while implementing, open to challenge:

- Nothing is stored before the last step. Values travel between steps as hidden fields
  in POST bodies, never in a URL, so abandoning leaves no trace and JavaScript is not
  needed. Each step validates with the same function the final creation runs.
- Creation offers three fixed contact rows, and blank rows are ignored. Others are added
  afterwards from the Contacts tab. A row with anything in it is checked, so a missing
  address is refused rather than silently lost.
- A contact may repeat the first owner's address, which gives the owner those functions
  and takes nothing away. A contact may not hold the administrator's own address, while
  the first owner still may, as before. Either refusal undoes the whole creation.
- A contact designated during creation queues no notice, since no owner has signed in.
  Each one is audited as `tenant.contact_added` and journaled under the platform.
- The slug suggestion reserves nothing. Two simultaneous creations can aim at the same
  one, and the second is refused at the end and returned to the first step.
- The form to appoint an owner of an organization lists active accounts that are not
  yet active owners of it, members or not. It reuses the existing membership route.
- Own-role removal is anticipated by the page and still decided by the last-owner guard,
  under the owner lock. A suspended second owner does not count.
- The suspension dialogs need JavaScript to open, like the existing ones. The server
  checks the hostname again.
- The record and contacts are not collected for tenants created over mTLS, whose path
  does not go through this form.

## What happens to cea6f91

- **Keep:** the rename, `PermissionManageTenant`, `/admin/settings`, `AddressTaken`,
  `requireLivePlatformTenant`, `recordPlatformTenantEvent`, `OwnerState`, and the
  address and refusal tests.
- **Change:** `InitialEmailStatus` becomes `OwnerEmailStatus`, `RenameTenant` becomes
  `UpdateRecord`, and update `tenantSignals`, `lifecycle` and `platformFailure`.
- **Remove in step 1:** `CorrectInitialOwner`, `POST .../owner`, `tenant_owner_signal`,
  `record_platform_account_update`, `tenant.owner_corrected` and their i18n keys. Move
  the revocation and no-address-in-logs assertions to step 2. This is no regression
  from `main`, which does not have this correction.

## Managed mode

- Record and name: `requireConsoleWrites("tenant")`. Contacts and related acts:
  `"member"`. Creation: `requireLocalBootstrap`.
- Reading contacts and `GET /admin/settings`: no ownership guard, and the contact read
  is recorded.
- An mTLS tenant with no owner stays `no_active_owner`. The message offers to add an
  owner or to wait for the control plane, according to `localResource("member")`.
- `/platform` exists only with `LocalAdministration()`.
- Every step of creation stays under `requireLocalBootstrap`, own-role removal under
  `"member"`, appointing an organization owner under `"organization_membership"`, and
  domain suspension under `"tenant_domain"`. Each form is hidden when its route would
  refuse.

## Documentation to update with each step

- `docs/vision.md:41-43,53-63`: rewrite the administrator shell invariant.
- `docs/upgrade.md`: reverse decision C, filter 4, R1 and the rejected member list,
  and renumber the slices.
- `docs/security-privacy-checklist.md:106-111`: purposes, balancing test, retention.
- `docs/roadmap.md:338-359`, `docs/architecture-tenant-orgs.md:21,28`,
  `docs/authentication.md:130`, `README.md`.
- `doc.go` of `http`, `persistence`, `platform`, `tenancy` and `accessmail`.
- `en.json`, `fr.json` and `es.json` for any new copy.

## Accepted risks, open to challenge

1. **Every contact goes to every application**, third parties included, since a
   contact is a member. A role address such as `dpo@` goes too, and skews the
   activation rate.
2. **Adding by address is not fully blind.** Adding an address, reading the tab and
   withdrawing the designation reveals the name, role and sign-ins of any account.
   Only the journal and the notification deter it.
3. **Adding a suspended account as owner reactivates it**, including someone the
   customer had removed. The act is recorded and notified.
4. **Recovering a tenant with no owner cannot notify anyone.** Only the journal
   remains.

## Out of scope

Offboarding and deletion, erasure in applications, per-tenant export, slug change,
and domain management. These stay priorities in [Tenant feature](upgrade.md).

Hard dependency: offboarding must export records and functions before attestation.
Automatic journal retention in standalone (R7) matters more once reads are recorded.

Separate finding, since fixed: the CI pin `13dd930` predated draft.3, which
`internal/adapter/driving/provisioning/manifest.go:14` declares, so the contract step
failed. `.github/workflows/ci.yaml` now pins `c2296d7`.

## Verification

Every step:

- `make verify` and `make docker-build`, and focused HTTP tests on the full document
  and the HTMX fragment.
- Error paths: 403, conflict, deleted tenant, family owned by the control plane.
- PostgreSQL integration: row security, migration up and down, purge of a tenant and
  of a member with contacts.
- `SECURITY DEFINER` functions tested with a non-superuser owner, with no scope and
  with another tenant's scope, plus a negative control.
- `make test-contract COVENANT_DIR=../app-covenant`: no contract divergence.

Targeted proofs:

- Step 1: editing the legal name changes neither the ETag nor the publication feed,
  and a rename updates the App Covenant `GET` exactly once.
- Step 2: a sign-in on tenant A does not stamp tenant B; no email in logs or
  publication; the manager never sees a non-contact; the manager's own address and the
  last owner are refused; opening the tab writes the audit, and an audit failure blocks
  the read.
- Step 3: exact counts and no names.
- End to end with `make dev`: create a tenant, correct an address, recover a tenant
  with no owner, and transfer the owner.

# Security and GDPR checklist

This checklist helps design a feature. It does not make a future product
automatically compliant, and it replaces neither legal analysis nor security
and accessibility testing appropriate to the context.

Official sources checked on September 10, 2026:

- [EDPB - Guidelines 4/2019 on Article 25, data protection by design and by default](https://www.edpb.europa.eu/documents/guideline/guidelines-42019-on-article-25-data-protection-by-design-and-by-default_en);
- [CNIL - Guidance on respecting individual rights](https://www.cnil.fr/fr/respecter-les-droits-des-personnes);
- [CNIL - Guidance on data retention periods](https://www.cnil.fr/fr/passer-laction/les-durees-de-conservation-des-donnees).

The global-principal and access-email design was rechecked against those
official sources on September 10, 2026.

## Global identity and access-email decision

The global principal intentionally creates an inter-tenant correlation: the
same `(issuer, subject)` and normalized verified email connect a person to all
matching tenant accounts. This is necessary for one authentication and tenant
selection, but it is broader than isolated per-tenant identities. Before
production, the controller must record this purpose and legal basis, describe
the correlation in the privacy notice, include it in rights-request searches,
and confirm that tenant administrators never receive the cross-tenant view.

Explicit identity provisioning adds a second correlation authority: the mTLS
control plane may assert the exact `(issuer, subject)` for a tenant account.
It is trusted to associate the intended person with that account. Contact email
does not prove identity or merge global principals; a newly provisioned principal
has no verified email until its provider supplies one. One principal may have
only one account per tenant. Include this control-plane purpose, authorization
and correction procedure in the deployment's existing correlation decision.
Declared identities are visible through authorized provisioning reads, not in
public responses, audit publication, webhooks or logs. Ordinary audit keeps
the actor and account identifiers, without copying issuer/subject values.

Back-channel logout retains issuer/jti SHA-256 digests and token expiry only
in its replay table, without a subject, principal reference or raw token. Both
workers delete expired entries at startup and hourly. The principal retains
its latest logout timestamp to reject authentication already in flight; that
single value is overwritten by subsequent logout and deleted with the principal.
Include this security purpose and worker availability in the data inventory.
Logout tokens, provider subjects and raw jti values must not enter logs.

The `access_email_outbox` is transient personal data even though it contains
only `tenant_id` and `user_id`, or `principal_id` for the platform access notice:
those identifiers resolve to a recipient. The platform notice reads
`principals.email` at claim time, outside tenant row security, and only while the
principal still holds a console grant, which a revocation withdraws; its text names no
tenant. The email address and body are loaded only during delivery, never copied into
the outbox or logs, and the email carries no token. Delivery is retried at most
`CONSOLE_WORKER_MAX_ATTEMPTS` times. Sent and permanently failed rows are
deleted after `CONSOLE_ACCESS_EMAIL_RETENTION` (30 days by default).

Principals are retained while they are linked to a tenant account or hold a
platform role from any source. A pending principal, created at startup for an
address of `CONSOLE_PLATFORM_ADMIN_EMAILS` or by a console grant on the Team page
before anyone has signed in with that address, stores that address only; once its
last grant is gone, nothing else keeps it. The Team page names platform staff by
address, to holders of `team.read` only: staff are the operator's own people, never
tenant members. Its journal shows the current addresses of actor and subject, read
from `principals` when the page opens; the audit rows themselves keep IDs.
The Audit page and its CSV export name the actor of every platform record by
current address, to holders of `audit.read` only, and a member subject by address
to holders of `team.read` only. The export carries no identifier and at most
10,000 records, and the console keeps no copy of it.
`platform_role_assignments` stores the principal, the source, the role, the
granting principal and the grant time, never an email, and the
`platform_member.*` audit rows carry principal IDs only. Once no condition
remains, the worker deletes them after
`CONSOLE_ORPHAN_PRINCIPAL_RETENTION` (30 days by default), cascading identity,
session, and handoff data. Platform audit rows keep no email and make their
actor nullable when that deletion occurs. The worker's history maintenance runs the
same `delete_orphan_principals` function at startup and hourly in every mode. The product owner must validate or
override both defaults against the actual purposes, disputes, statutory duties,
backup schedule, and privacy notice; the defaults are engineering choices, not
legal safe harbors.

This implements the minimization and lifecycle controls recommended by the
[EDPB Guidelines 4/2019 on Article 25](https://www.edpb.europa.eu/documents/guideline/guidelines-42019-on-article-25-data-protection-by-design-and-by-default_en).
The [CNIL retention guidance](https://www.cnil.fr/fr/passer-laction/les-durees-de-conservation-des-donnees)
requires the controller to select and document periods according to each
purpose rather than retaining personal data indefinitely.

The points below are engineering recommendations to evaluate against the actual
purposes, data, people, and jurisdictions.

## Tenant contacts

This is guidance for the controller and its DPO to validate, not legal advice.

The operator acts as controller for contacts, and as processor for every other member
of a tenant (Art. 28), whose data it does not reuse. The candidate basis for contacts
is legitimate interest (Art. 6.1.f), which needs a written balancing test before
production:

- **Purposes:** customer relationship, service quality, security.
- **Necessity:** only owners and designated people, with a name, an address, a role, a
  closed-list function, a state and their sign-in dates. There is no phone number and no
  free text.
- **Safeguards:** every read is recorded in the same transaction, and a read that
  cannot be recorded returns nothing; acts enter the tenant journal under
  `urn:console:actor:platform`, and owners who have signed in receive a notice with no
  detail; no act can target an account that is not a contact.
- **Information (Art. 13 and 14):** set `CONSOLE_PRIVACY_NOTICE_URL`, shown at sign-in
  and in every email. It is empty by default, and the interest does not hold without
  that information. Include the contact purposes in the notice.
- **Objection (Art. 21):** withdraw the designation, which stops the operator reading
  the person. An owner stays a contact, so the customer must first replace them.
- **Retention:** a designation lasts while it and the tenant live, then goes by cascade
  with the account. A notice follows `CONSOLE_ACCESS_EMAIL_RETENTION`. Audit rows hold
  identifiers only, under the existing retention. Export functions before an
  offboarding attestation once that exists.

For every other member, the operator reads counts only: active, suspended and
never-signed-in accounts, organizations, and the tenant's last sign-in. Producing them is
still a reuse of data it holds as a processor, which the CNIL frames: authorize these
counts in the processing agreement. They name nobody, so they are not recorded per read.
A very small tenant makes a count and a last sign-in easier to tie to one person, so keep
that in mind for the balancing test.

A contact is a member, so an account created for one reaches every declared application
(Art. 28.2 and 28.4 for third parties). A role address such as `dpo@` goes too,
and skews the activation rate.

Other accepted risks:

- **Adding by address is not fully blind.** Adding an address, reading the tab and
  withdrawing the designation reveals the name, role and sign-ins of any account.
  Only the journal and the notification deter it.
- **Adding a suspended account as owner reactivates it**, including someone the
  customer had removed. The act is recorded and notified.
- **Recovering a tenant with no owner cannot notify anyone.** Only the journal
  remains.

## Plugin settings

Plugin configuration and secrets (`plugin_configs`, `plugin_secrets`) are not
part of the provisioning export or of any data subject request tooling. They
must never hold personal data: a plugin stores only its own technical
settings, such as a greeting text or an API token. A secret is write-only in
the plugin pages: they show whether one is stored, never its value, and leave
the input blank. Secrets are sealed with
`CONSOLE_PLUGINS_SECRET_KEY`; keep that key out of Git and images, and plan
for its loss, since rotation is not supported and a new key makes every
stored secret unreadable.

## Plugin data

A plugin reads the core through the views of `plugin_api_v1` only: member,
membership and team IDs, roles and statuses, and the slugs and names of
tenants, organizations and teams, never an email, display name, locale,
principal or contact. A tenant view serves one tenant at a time, and only
while it has the plugin enabled; a platform plugin reads tenants and domains
only. A new view or column that would expose personal data does not belong in
`plugin_api_v1` or any later version.

A plugin's own schema (`plugin_<name>`) is outside the provisioning export, the
data subject request tooling and the tenant purge. A plugin that stores
personal data there is a processing of its own: it documents its purpose and
retention, answers data subject requests, and deletes a tenant's data in
`OnTenantPurge` and the whole schema in `OnUninstall`. Give each plugin its own
role and schema; never a host role, another plugin's role, or a grant on a
core table.

## Provisioning export data

`provision export --output <new-file>` is an explicit operator export of account
email, optional display name and declared issuer/subject, plus resource keys
and roles. It writes only to a new private file (0600), never personal data on
stdout. It excludes principal IDs, browser sessions, tokens and webhook secrets.
Include these files and any control-plane copies in the deployment's existing
data inventory and deletion procedure. Store them in an access-controlled
directory, transfer through an authenticated encrypted channel, and remove them
when reconciliation is complete. The checksum detects incomplete/corrupt output;
it is not an authenticity signature. See [adoption](../operations/provisioning-adoption.md).

`provision export --tenant <id>` is the end-of-contract export of one tenant. It adds the
record, the designated contacts and the tenant's journal, with actor member IDs and
request IDs, and the same rules apply. The customer's export is the operator's to hand
over, and its copy is the operator's to delete: list that delay in the same inventory.

## Before building

- [ ] The user purpose and every secondary purpose are written down.
- [ ] Every collected data item is necessary for an identified purpose.
- [ ] Derived data, exports, attachments, and logs are included in the inventory.
- [ ] The controller, processors, and their roles are identified.
- [ ] The legal basis, information provided to individuals, and required evidence
      are validated with appropriate legal expertise.
- [ ] Default settings are the least intrusive ones compatible with the service.

## Access and security

- [ ] Every access is limited by need, role, and scope; denial is the default.
- [ ] Tenant context comes from a normalized provisioned hostname, organization
      access is checked separately, and every tenant-scoped database operation
      runs with transaction-local RLS context.
- [ ] Operator, support, and administrative access is logged and reviewed. The
      tenant console writes every change to the append-only `tenancy_events`
      table, readable at `/admin/audit`; decide who reviews it and how often.
- [ ] A `tenant:owner` supervises its tenant without reading any organization's
      contents. Reaching contents requires granting itself a membership, which
      is recorded. Treat that record as the control, and give the table a
      retention period below.
- [ ] A platform administrator and a tenant owner can edit a tenant's record. A
      legal name or registration number can identify a person, such as a sole
      trader: include the record in the data inventory. It is purged with the tenant
      and never sent to an application. An external reference stays out of the
      tenant journal, because the tenant owner cannot see it. Keep customer data out
      of that field.
- [ ] A platform administrator reads a tenant's contacts, under the conditions of the
      section below. Review `tenant.contacts_read` in the platform audit: designating
      an address and reading the tab reveals the name, role and state of any account
      at that address, and only that record and the notice deter it.
- [ ] Secrets never enter Git, images, or logs.
- [ ] Inputs, sizes, formats, and uploads are bounded on the server.
- [ ] State-changing requests have cross-origin protection and explicit
      authorization.
- [ ] Encryption in transit, backups, restoration, rotation, and incident
      response are defined according to the actual risk.
- [ ] Dependencies and images are locked, scanned, and updated through a known
      process.
- [ ] Production uses an HTTPS public URL, an HTTPS OIDC issuer, PostgreSQL
      `sslmode=verify-full`, and HSTS at the reverse proxy.
- [ ] Authentication rate limits identify real clients at the trusted edge;
      forwarding headers are accepted only from explicitly trusted proxies.
- [ ] Identity provider tokens stay out of the database. The console stores
      only the derived `external_identities` row; anything that persists an access
      or ID token adds a new category of secret to protect and to delete.
- [ ] The identity provider appears in the processor inventory: it holds the
      credentials and usually more profile data than the application does.
- [ ] Provisioning mTLS identities, certificate authorities, control-plane
      operators, and privileged database roles have documented owners and
      auditable access paths.

## Retention and deletion

- [ ] A retention period or criterion is defined for each category and purpose;
      no arbitrary period is copied from another product.
- [ ] Expiration, deletion, or anonymization can be automated and tested.
- [ ] Backups, caches, indexes, exports, and logs follow a consistent rule.
- [ ] Separate retention obligations are documented with restricted access.

The change journal records URI actors and validated request IDs in tenant audit.
`change_publication` contains resource identifiers (including hostnames), ETags,
event IDs/types, timestamps and request IDs, without actor identity, email or
names. Record separate audit and publication retention periods. The worker's history
maintenance applies them in every mode, and defaults to 90 days of audit and 7 days of
publication; validate these engineering defaults against the deployment before first
startup, since that first run deletes what is older.
Historical audit has no replayable publication record. Retention deletes audit
under tenant RLS and publication only through a settled prefix. Webhook delivery
rows copy identifier-only CloudEvents and retain terminal attempts for 7 days
by default. Signing secrets are recoverable HMAC keys, distinct from identity
provider tokens: only the control plane, dedicated worker and owner can read
them in PostgreSQL, and HTTP responses never expose them. Protect backups and
document rotation, destination ownership and operational access.

## Individual rights

- [ ] Teams know how to locate an individual's data.
- [ ] Discovery covers separate accounts for the same person in multiple
      tenants without granting the data plane a global person search.
- [ ] Access, rectification, erasure, objection, restriction, and portability are
      evaluated for the relevant processing activities.
- [ ] Requester identity, deadlines, exceptions, and responses are handled
      without collecting more data than necessary.
- [ ] Deletions and corrections propagate to the relevant systems and processors.

## Logs, metrics, and support

- [ ] Logs exclude passwords, tokens, sensitive bodies, and unnecessary personal
      data.
- [ ] Technical identifiers do not enable unintended secondary tracking.
- [ ] Cardinality, access, and retention for logs and traces are bounded.
- [ ] Analytics, error reporting, support, and observability tools appear in the
      processor inventory.
- [ ] Hosting and transfers outside the EEA are identified before activation.

## Pre-release review

- [ ] Notices, the record of processing activities, processor contracts, and the
      retention schedule are updated when necessary.
- [ ] A DPIA is assessed when processing may present a high risk.
- [ ] Abuse, cross-tenant access, log leakage, and incomplete deletion scenarios
      have explicit tests or controls.
- [ ] Tenant suspension, organization suspension,
      account suspension, and the non-reversible provisioning boundary have
      release and incident procedures.
- [ ] Open legal questions have an owner and block release when they materially
      change the risk.

## Scheduled resource lifecycle inventory

The lifecycle queue stores resource keys, deletion/deadline timestamps and an
authenticated export receipt digest. Pending records remain until acknowledged
and purged. Global terminal audit stores resource keys, that digest and a tenant's
generated reference under the existing audit retention policy, as the operator's proof
of a purge; publication contains identifier-only facts and never the reference.
Deleted accounts retain contact and declared identity data during the configured
retention interval. Purged audit actors become `urn:console:actor:erased`; shared
principals follow existing orphan retention. Exports, logs and backups remain
separate copies with separately configured expiry. These are implementation
behaviors, not a claim of compliance. See [Resource lifecycle](../operations/resource-lifecycle.md).

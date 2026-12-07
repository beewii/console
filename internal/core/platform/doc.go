// Package platform owns standalone tenant lifecycle and its global audit trail.
// Every service method asks Authorize for one named Permission of the
// catalog in domain: the actor carries the permissions its platform roles
// resolve to, and no method compares a role name. admin:platform holds the
// whole catalog; operator:platform holds an explicit list without the team
// and role permissions, the platform journal included, so a new permission reaches the operator only when it
// is added to that list. Platform authorization never grants tenant or
// organization access. Creating
// a tenant creates an owner account for the supplied email, an active Home
// organization, and an owner membership for that account. When the supplied
// email is the platform actor's verified email, that account is linked to the
// actor's principal immediately; its tenant and organization roles remain
// separate from the platform role. A tenant created without a domain gets
// <slug>.<shared application hostname>, so it always has a tenant host for
// sign-in and the application launcher. Bootstrap records the tenant, its domain,
// record, first account, contacts, organization and membership in the same
// transaction, so a refused contact undoes it all; request IDs connect their facts
// without exposing the actor in the publication data. NormalizeCreate is made of
// NormalizeCreateIdentity, NormalizeCreateOwner and NormalizeCreateDomain, which a
// form with several steps can run one at a time. A contact designated during creation
// queues no notice, since no owner has signed in yet.
// Deleted tenants remain visible without mutation actions until scheduled purge.
// ScheduleTenantDeletion starts an offboarding and CancelTenantDeletion stops it until
// the purge, leaving the tenant suspended; each enters the tenant journal under
// urn:console:actor:platform and the platform audit under the administrator. Nothing
// here can confirm an export or purge: Deletion.HeldBack only says what still holds a
// purge back.
// Tenant, TenantDomains and TenantEvents read one tenant's identity, creation
// time, domains and platform audit for the administrator shell, never its
// contents. AddressAvailable checks a slug and its default hostname before
// creation, and with CreateTenant refuses a slug an application still reserves
// through a hostname it received.
// Contacts are the only people this context can name: every owner, and every account
// designated under a closed list of functions. Contacts records each read in the same
// transaction. AddContact, AddOwner, SetContactFunctions, CorrectContact and
// SetContactStatus each enter the tenant journal under urn:console:actor:platform and
// queue a notice with no detail for owners who have signed in; an act on any other
// account returns ErrNotFound. CorrectContact applies only until the person signs in:
// replacing someone who has takes adding an owner and suspending the old one. An
// administrator's own address returns ErrOwnAddress, and the last active owner
// ErrLastOwner. RequeueContactEmail changes no account, so only the platform audit
// keeps it. AddOwner recovers a tenant with no owner, and reactivates a suspended
// account at that address.
// Tenant.FollowUp says how a tenant is adopted, in counts and never by person, since
// the operator is a processor for members who are not contacts. Sign-in dates per person
// exist only on Contact, whose every read is recorded.
// Each tenant has a record, whichever path created it: a generated, immutable
// reference, the name, and optional legal name, country, registration number and
// external reference. UpdateRecord changes it and TenantRecord reads it. Only the
// name reaches applications, through the change feed; the external reference is
// the operator's own and the tenant owner never sees it. Each act is audited under
// the administrator in the platform audit and, when the tenant owner can see the
// result, in the tenant journal under urn:console:actor:platform; tenant creation
// is journaled the same way, so the new owner does not appear as its author.
// Tenant.OwnerState reports whether owners can reach the tenant as a state, never
// an identity or a count, and rests on sign-ins because an access email's record
// does not outlive its retention. ErrConflict means a value is taken, and only
// that; ErrRefused means the tenant's current state does not allow the act.
// The provisioning lifecycle owns deletion and export acknowledgement; platform
// status changes never reactivate a resource pending deletion.
// A platform plugin acts through PluginCreateTenant, PluginSetTenantStatus,
// PluginScheduleTenantDeletion, PluginCancelTenantDeletion and
// PluginSetTenantLimits, which AuthorizePlugin guards: an Actor with a plugin
// name and no principal, recorded as urn:console:actor:plugin:<name> in both
// journals. It holds no permission, so every administrator method refuses it,
// and the plugin methods share the administrator's checks and store calls.
// The host checks the declaration and the local ownership before. A plugin
// tenant's owner is never linked to a principal and has no other contact.
// PluginSetTenantLimits sets the tenant's active member limit, 0 for none,
// which reaches no application; a limit below the current count blocks growth
// only.
// Team and TeamEvents read the platform staff and their access journal under
// team.read. AddMember, ChangeMemberRole and RevokeMember act on a member's console
// grant under team.manage, and only for a role driven.Roles reports assignable: a
// role whose every permission the actor holds. The service refuses any other role
// before the store, and passes the assignable roles down so the store checks the
// stored role again. Grants declared in configuration or by the identity provider
// are read-only (ErrRefused), and the instance keeps one admin:platform of any
// source (ErrLastAdmin). A revocation needs the member's address typed again.
// Custom roles are stored roles a console grant may hold, referenced as
// custom:<id>. RoleMatrix reads every role against the catalog under team.read.
// CreateRole, UpdateRole, DeleteRole and SetRolePermission need roles.manage and,
// for an existing role, every permission it grants before and after the act,
// implications included, so an editor never grants or takes away more than they
// hold; built-in roles are code and refused (ErrRefused). Each act passes down the
// version it checked: the store refuses another one (ErrStale) under the team
// lock, which every writer of a role definition holds, as it refuses to delete a
// role a grant holds (ErrRoleInUse). SetRolePermission, which acts on a wanted
// state rather than a version, decides once more on ErrStale. RoleMatrix marks
// the cells an editor may set. Actor.RoleGrants carries the explicit
// permissions of each custom role the request resolved, which the store checks
// again under that lock. Only admin:platform counts for ErrLastAdmin.
// AuditEvents, AuditExport and AuditActors read the platform journal across every
// subject under audit.read, which operator:platform holds. A page is
// AuditPageSize records read with one more to know whether another follows. An
// export returns every record of the filter or ErrExportTooLarge past
// MaxAuditExport, never a truncated list. A member's address is withheld from a
// viewer without team.read; the actor's address is not. Reading writes nothing.
package platform

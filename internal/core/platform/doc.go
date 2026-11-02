// Package platform owns standalone tenant lifecycle and its global audit trail.
// Platform authorization never grants tenant or organization access. Creating
// a tenant creates an owner account for the supplied email, an active Home
// organization, and an owner membership for that account. When the supplied
// email is the platform actor's verified email, that account is linked to the
// actor's principal immediately; its tenant and organization roles remain
// separate from the platform role. A tenant created without a domain gets
// <slug>.<shared application hostname>, so it always has a tenant host for
// sign-in and the application launcher. Bootstrap records the tenant, its domain,
// first account, organization and membership in the same transaction; request
// IDs connect their facts without exposing the actor in the publication data.
// Deleted tenants remain visible without mutation actions until scheduled purge.
// Tenant, TenantDomains and TenantEvents read one tenant's identity, creation
// time, domains and platform audit for the administrator shell, never its
// contents. AddressAvailable checks a slug and its default hostname before
// creation, and with CreateTenant refuses a slug an application still reserves
// through a hostname it received; RequeueInitialEmail sends the first owner's
// access email again while they have never signed in, and is not audited.
// RenameTenant changes the name, which the change feed carries to every
// application. CorrectInitialOwner replaces the address of a first owner who has
// never signed in and detaches the account from whoever it was linked to: the
// administrator writes an address and never reads one, the refusal does not say
// why, and the administrator's own address is refused. It is audited twice: in
// the platform audit under the administrator, and in the tenant journal under
// urn:console:actor:platform, which the tenant owner can read. Tenant.OwnerState
// reports whether owners can reach the tenant as a state, never an identity or a
// count, and rests on sign-ins because an access email's record does not outlive
// its retention.
// The provisioning lifecycle owns deletion and export acknowledgement; platform
// status changes never reactivate a resource pending deletion.
package platform

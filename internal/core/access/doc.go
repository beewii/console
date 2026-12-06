// Package access resolves roles into permissions for one scope at a time.
// A Catalog names a scope, its permission keys, the keys each key implies,
// and the roles defined in code with the keys they grant. Catalogs and their
// built-in roles are code, never rows. Resolve unions the grants of the named
// roles and closes them over the implications. It fails closed: an unknown
// role grants nothing, and a key the catalog does not declare is dropped,
// together with everything it would imply.
//
// Assignable is the escalation guard: an actor may assign, change or revoke
// a role only when every permission the role resolves to, implications
// included, is one the actor holds. A role outside the catalog is never
// assignable, so nobody grants more than they hold.
//
// No other core context imports this package. Each context owns its
// vocabulary, and an adapter converts it into a Catalog, so the platform
// scope today, and a tenant scope later, share one resolution without
// sharing a domain.
package access

package access

import "sort"

// Catalog is the vocabulary of one scope: its permission keys, the keys each
// one implies, and the roles defined in code with the keys they grant.
type Catalog struct {
	Scope        string
	Permissions  []string
	Implications map[string][]string
	Roles        []Role
}

// Role is a role defined in code: a name and the keys it grants directly.
type Role struct {
	Name        string
	Permissions []string
}

// PermissionSet is a set of permission keys closed over the implications of
// the catalog it was resolved from.
type PermissionSet struct{ keys map[string]struct{} }

// Has reports whether key is in the set.
func (s PermissionSet) Has(key string) bool {
	_, ok := s.keys[key]
	return ok
}

// Keys returns the keys of the set in lexical order.
func (s PermissionSet) Keys() []string {
	keys := make([]string, 0, len(s.keys))
	for key := range s.keys {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Assignable returns the roles of the catalog, in its order, that an actor
// holding the keys held may assign, change or revoke: every key a role
// resolves to, implications included, is in held. held is taken as given, so
// a caller passes an actor's permissions already closed over the catalog. A
// role outside the catalog is never assignable.
func Assignable(catalog Catalog, held []string) []string {
	holds := make(map[string]struct{}, len(held))
	for _, key := range held {
		holds[key] = struct{}{}
	}
	var roles []string
	for _, role := range catalog.Roles {
		within := true
		for _, key := range Resolve(catalog, []string{role.Name}).Keys() {
			if _, ok := holds[key]; !ok {
				within = false
				break
			}
		}
		if within {
			roles = append(roles, role.Name)
		}
	}
	return roles
}

// Resolve returns the permissions granted by the named roles, closed over the
// catalog's implications. An unknown role grants nothing, and a key the
// catalog does not declare is dropped before its implications are followed,
// so it confers nothing either. A role stored outside the code is resolved
// the same way once the caller adds it to Roles under its reference.
func Resolve(catalog Catalog, roles []string) PermissionSet {
	var keys []string
	for _, name := range roles {
		for _, role := range catalog.Roles {
			if role.Name == name {
				keys = append(keys, role.Permissions...)
			}
		}
	}
	return Close(catalog, keys)
}

// Close returns keys closed over the catalog's implications. A key the
// catalog does not declare is dropped, with everything it would imply.
func Close(catalog Catalog, keys []string) PermissionSet {
	known := make(map[string]struct{}, len(catalog.Permissions))
	for _, key := range catalog.Permissions {
		known[key] = struct{}{}
	}
	set := PermissionSet{keys: map[string]struct{}{}}
	var pending []string
	add := func(key string) {
		if _, ok := known[key]; !ok {
			return
		}
		if _, seen := set.keys[key]; seen {
			return
		}
		set.keys[key] = struct{}{}
		pending = append(pending, key)
	}
	for _, key := range keys {
		add(key)
	}
	for len(pending) > 0 {
		key := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, implied := range catalog.Implications[key] {
			add(implied)
		}
	}
	return set
}

// ImpliedBy returns the keys of explicit, in their order, that imply key
// through the catalog's implications, key itself excluded.
func ImpliedBy(catalog Catalog, explicit []string, key string) []string {
	var sources []string
	for _, grant := range explicit {
		if grant == key {
			continue
		}
		if Close(catalog, []string{grant}).Has(key) {
			sources = append(sources, grant)
		}
	}
	return sources
}

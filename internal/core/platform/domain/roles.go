package domain

import (
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	// ErrRoleInUse refuses to delete a custom role a grant still holds.
	ErrRoleInUse = errors.New("platform role is assigned")
	// ErrStale refuses an act decided on a role definition that changed before
	// the act could take the team lock.
	ErrStale = errors.New("platform role changed meanwhile")
)

// The platform audit actions of the custom role acts. Their subject is the
// role ID, or the role ID and the permission key joined by a colon.
const (
	ActionRoleCreated           = "platform_role.created"
	ActionRoleUpdated           = "platform_role.updated"
	ActionRoleDeleted           = "platform_role.deleted"
	ActionRolePermissionGranted = "platform_role.permission_granted"
	ActionRolePermissionRevoked = "platform_role.permission_revoked"
)

// The bounds of a custom role's name and description, in characters.
const (
	MaxRoleNameLength        = 64
	MaxRoleDescriptionLength = 200
)

// customRolePrefix starts the reference of a custom role. A grant names a
// custom role by its ID, never by its name, so a rename changes no grant.
const customRolePrefix = "custom:"

// CustomRole is a platform role the team defined: a name and the
// permissions it grants explicitly, in catalog order. Version changes with
// every change of its name, description or permissions, so an act decided on
// one definition is refused once another took its place. Members counts the
// grants holding it.
type CustomRole struct {
	ID, Name, Description string
	Permissions           []Permission
	Version               int64
	Members               int
	CreatedAt, UpdatedAt  time.Time
}

// Ref is the reference a grant and a session name the role by.
func (r CustomRole) Ref() string { return customRolePrefix + r.ID }

// AssignableRole is a role an actor may assign, change or revoke. Name is
// empty for a built-in role. Version is the custom role's definition the
// guard checked, which the store requires again under the team lock.
type AssignableRole struct {
	Ref, Name string
	Version   int64
}

// FindAssignable returns the role of roles referenced as ref.
func FindAssignable(roles []AssignableRole, ref string) (AssignableRole, bool) {
	for _, role := range roles {
		if role.Ref == ref {
			return role, true
		}
	}
	return AssignableRole{}, false
}

// CustomRoleID returns the ID of the custom role ref names, or false for a
// built-in role or a malformed reference.
func CustomRoleID(ref string) (string, bool) {
	id, ok := strings.CutPrefix(ref, customRolePrefix)
	if !ok || !canonicalUUID(id) {
		return "", false
	}
	return id, true
}

// IsBuiltinRole reports whether ref names a role defined in code.
func IsBuiltinRole(ref string) bool {
	for _, role := range BuiltinRoles() {
		if role.Name == ref {
			return true
		}
	}
	return false
}

// PermissionResource is the resource a permission acts on, the part of its
// key before the dot: the matrix groups its rows by it.
func PermissionResource(permission Permission) string {
	resource, _, _ := strings.Cut(string(permission), ".")
	return resource
}

// KnownPermission reports whether permission is in the platform catalog.
func KnownPermission(permission Permission) bool {
	for _, known := range Permissions() {
		if known == permission {
			return true
		}
	}
	return false
}

// NormalizeRoleName trims a custom role's name and checks its length and
// characters. A name may not be the reference of a built-in role, which a
// grant would read as that role.
func NormalizeRoleName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", &ValidationError{Field: "name", Message: "is required"}
	case !utf8.ValidString(name):
		return "", &ValidationError{Field: "name", Message: "must be valid UTF-8"}
	case utf8.RuneCountInString(name) > MaxRoleNameLength:
		return "", &ValidationError{Field: "name", Message: "is too long"}
	case strings.ContainsFunc(name, unicode.IsControl):
		return "", &ValidationError{Field: "name", Message: "must not contain control characters"}
	case IsBuiltinRole(strings.ToLower(name)):
		return "", &ValidationError{Field: "name", Message: "is a built-in role"}
	}
	return name, nil
}

// NormalizeRoleDescription trims a custom role's description and checks its
// length. Line breaks are allowed; other control characters are not.
func NormalizeRoleDescription(description string) (string, error) {
	description = strings.TrimSpace(description)
	switch {
	case !utf8.ValidString(description):
		return "", &ValidationError{Field: "description", Message: "must be valid UTF-8"}
	case utf8.RuneCountInString(description) > MaxRoleDescriptionLength:
		return "", &ValidationError{Field: "description", Message: "is too long"}
	case strings.ContainsFunc(description, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\r' }):
		return "", &ValidationError{Field: "description", Message: "must not contain control characters"}
	}
	return description, nil
}

// RoleColumn is one role of the permission matrix. Name is empty for a
// built-in role, and Role is the definition of a custom one. Explicit holds
// the permissions the role grants itself; Through maps every permission the
// role holds to the explicit ones that imply it, so a permission may be both
// explicit and implied. Editable says whether the actor may change the role:
// a custom role whose every permission the actor holds, to an actor holding
// roles.manage. Settable holds, on such a role, the permissions the actor may
// set: every explicit one, which they may revoke, and every other one whose
// implications they hold.
type RoleColumn struct {
	Ref, Name string
	Builtin   bool
	Role      CustomRole
	Explicit  map[Permission]bool
	Through   map[Permission][]Permission
	Editable  bool
	Settable  map[Permission]bool
}

// Holds reports whether the role grants permission, explicitly or not.
func (c RoleColumn) Holds(permission Permission) bool {
	_, ok := c.Through[permission]
	return ok
}

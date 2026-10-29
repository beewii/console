package domain

import "errors"

// ErrLocaleRefused means the console cannot adopt a member's locale, such as
// for a member it no longer has, a deleted one, or a tag it does not accept.
// The difference is then reconciled like any other.
var ErrLocaleRefused = errors.New("member locale cannot be adopted")

// RemoteMember is an application's representation of a member, reduced to
// the contract's string fields, and the ETag it returned with it.
type RemoteMember struct {
	Representation map[string]string
	ETag           string
}

// MemberDifference is how an application's member differs from the console's
// desired representation.
type MemberDifference int

const (
	MemberEqual MemberDifference = iota
	// MemberLocaleOnly is a language the person chose in the application:
	// the console adopts it.
	MemberLocaleOnly
	// MemberDiffers is any other difference, reconciled as drift.
	MemberDiffers
)

// memberFields are the representation fields of the contract's member that
// the console compares. An absent optional field equals an empty one; any
// other field, such as an extension, is never compared.
var memberFields = []string{"email", "display_name", "tenant_role", "status"}

// CompareMember compares a held member with the desired PUT body.
func CompareMember(held, desired map[string]string) MemberDifference {
	for _, field := range memberFields {
		if held[field] != desired[field] {
			return MemberDiffers
		}
	}
	if held["locale"] != desired["locale"] {
		return MemberLocaleOnly
	}
	return MemberEqual
}

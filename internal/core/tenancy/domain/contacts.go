package domain

import "slices"

// Contact functions, a closed list. An owner is a contact without holding one.
const (
	ContactAdministrative = "administrative"
	ContactTechnical      = "technical"
	ContactSecurity       = "security"
	ContactPrivacy        = "privacy"
)

// ContactFunctions lists every function, in display order.
var ContactFunctions = []string{ContactAdministrative, ContactTechnical, ContactSecurity, ContactPrivacy}

// Contact is a person who can be reached about the tenant, and whom the platform
// operator may read: every owner, and every account designated. The designation
// reaches no application.
type Contact struct {
	UserID, Email, DisplayName string
	TenantRole                 TenantRole
	Functions                  []string
	Status                     Status
}

// NewContact is an address to designate, with the name to give a new account and
// the functions to hold.
type NewContact struct {
	Email, DisplayName string
	Functions          []string
}

// AccountIdentity is what a tenant owner can change about another person.
type AccountIdentity struct {
	DisplayName, Email string
}

// NormalizeContactFunctions returns the known functions once each, in display
// order, or refuses an unknown one.
func NormalizeContactFunctions(values []string) ([]string, error) {
	for _, value := range values {
		if !slices.Contains(ContactFunctions, value) {
			return nil, &ValidationError{Field: "functions", Message: "must name known contact functions"}
		}
	}
	result := make([]string, 0, len(values))
	for _, function := range ContactFunctions {
		if slices.Contains(values, function) {
			result = append(result, function)
		}
	}
	return result, nil
}

// NormalizeAccountIdentity returns a person's name and address as stored.
func NormalizeAccountIdentity(identity AccountIdentity) (AccountIdentity, error) {
	var err error
	if identity.Email, err = NormalizeEmail(identity.Email); err != nil {
		return AccountIdentity{}, err
	}
	if identity.DisplayName, err = normalizeOptional("display_name", identity.DisplayName, 200); err != nil {
		return AccountIdentity{}, err
	}
	return identity, nil
}

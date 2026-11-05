package domain

import (
	"slices"
	"strings"
	"time"
)

// Contact functions, a closed list. An owner is a contact without holding one.
const (
	ContactAdministrative = "administrative"
	ContactTechnical      = "technical"
	ContactSecurity       = "security"
	ContactPrivacy        = "privacy"
)

// ContactFunctions lists every function, in display order.
var ContactFunctions = []string{ContactAdministrative, ContactTechnical, ContactSecurity, ContactPrivacy}

// Contact is a person the operator may read: every owner, and every account the
// customer or the operator designated. No other account is ever one.
type Contact struct {
	UserID, Email, DisplayName string
	Owner                      bool
	Functions                  []string
	Status                     Status
	SignedIn                   bool
	// FirstSignInAt and LastSignInAt are zero until the person signs in.
	FirstSignInAt, LastSignInAt time.Time
	AccessEmail                 string
}

// CanCorrect allows replacing the address of an active contact who has never
// signed in. A delivery under way refuses it, since it may still reach the old
// address; a pending message simply goes to the new one.
func (c Contact) CanCorrect() bool {
	return c.Status == StatusActive && !c.SignedIn && c.AccessEmail != "processing"
}

// CanResend allows sending the access email again to an active contact who has
// never signed in, unless one is already on its way.
func (c Contact) CanResend() bool {
	return c.Status == StatusActive && !c.SignedIn && c.AccessEmail != "pending" && c.AccessEmail != "processing"
}

// NewContact is an address to designate or make an owner, with the name to give a
// new account and the functions to hold.
type NewContact struct {
	Email, DisplayName string
	Functions          []string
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

// NormalizeContactAddress returns a contact's address and name as stored.
func NormalizeContactAddress(email, displayName string) (string, string, error) {
	email, err := normalizeEmail("email", email)
	if err != nil {
		return "", "", err
	}
	if displayName, err = normalizeOptional("display_name", displayName, 200); err != nil {
		return "", "", err
	}
	return email, displayName, nil
}

func normalizeEmail(field, value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 320 || !strings.Contains(value, "@") || hasControl(value) {
		return "", &ValidationError{Field: field, Message: "must be a normalized email address"}
	}
	return value, nil
}

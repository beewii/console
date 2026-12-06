// Package domain holds global principals, tenant accounts, and authentication
// flow invariants.
package domain

import (
	"errors"
	"strings"
	"time"
)

var (
	ErrNotFound          = errors.New("record not found")
	ErrAlreadyExists     = errors.New("record already exists")
	ErrIdentityConflict  = errors.New("account is bound to another principal")
	ErrPrincipalConflict = errors.New("principal already has an account in this tenant")
	ErrInvalidLogout     = errors.New("invalid or replayed logout token")
	ErrLogoutUnsupported = errors.New("provider does not support back-channel logout")
)

type AccountStatus string

const (
	AccountDeleted   AccountStatus = "deleted"
	AccountActive    AccountStatus = "active"
	AccountSuspended AccountStatus = "suspended"
)

// TenantRole is carried verbatim and never interpreted here. The account is the
// tenant membership, so the role lives on the account, but the tenancy context
// owns its vocabulary and the permissions it grants. Auth must not import
// tenancy, and a database check constraint guards the stored value.
type User struct {
	ProvisionedIdentity *ExternalIdentity
	UpdatedAt           time.Time
	ID                  string
	TenantID            string
	Email               string
	DisplayName         string
	Locale              string
	TenantRole          string
	Disabled            bool
}

// Principal is one provider-backed person across every tenant account.
// PlatformRoles are the distinct platform roles of every source, sorted;
// auth interprets none of them beyond the claim values it synchronizes.
type Principal struct {
	ID            string
	Email         string
	PlatformRoles []string
}

// The platform roles an identity provider claim may assert. The platform
// context owns their meaning; auth only synchronizes them.
const (
	PlatformAdmin    = "admin:platform"
	PlatformOperator = "operator:platform"
)

// PlatformSources are what a sign-in knows about a principal's platform
// roles: whether its verified address is in CONSOLE_PLATFORM_ADMIN_EMAILS,
// which grants admin:platform, and the role the provider claim asserts, or
// none. A sign-in rewrites these two sources and never a console grant;
// without a verified address it leaves the config grant alone.
type PlatformSources struct {
	Config bool
	IdP    string
}

type TenantAccess struct {
	TenantID   string
	TenantSlug string
	TenantName string
	UserID     string
	TenantRole string
}

type Identity struct {
	PrincipalID string
	ID          string
	TenantID    string
	Email       string
	DisplayName string
	// Locale is the account's interface language, a canonical tag or empty.
	Locale     string
	TenantRole string
	// PlatformRoles are the references of the principal's platform roles, and
	// PlatformRoleGrants the explicit permissions of each custom one among
	// them, both read from its assignments and the role definitions on every
	// request.
	PlatformRoles      []string
	PlatformRoleGrants map[string][]string
}

type Provider struct {
	ID   string
	Name string
}

type Claims struct {
	Issuer              string
	Subject             string
	Email               string
	EmailVerified       bool
	DisplayName         string
	PlatformPermissions []string
}

type AuthRequest struct {
	CreatedAt         time.Time
	TenantID          string
	TenantHostname    string
	ProviderID        string
	Nonce             string
	CodeVerifier      string
	TenantBindingHash []byte
}

// LogoutClaims contains only verified identity and replay metadata.
type LogoutClaims struct {
	Issuer    string
	Subject   string
	ID        string
	ExpiresAt time.Time
}

// HandoffCompletion consumes a handoff and rotates its host session atomically.
type HandoffCompletion struct {
	TenantID                                            string
	Hostname                                            string
	CodeHash, BindingHash, TokenHash, PreviousTokenHash []byte
	Now, ExpiresAt                                      time.Time
}

type ProviderRedirect struct {
	URL            string
	BrowserBinding string
}

type SessionHandoff struct {
	TenantID string
	Hostname string
	Code     string
}

// ProviderCallback carries what the shared application origin receives from an identity
// provider. The values are interchangeable opaque strings, so they are named
// rather than positional.
type ProviderCallback struct {
	ProviderID     string
	State          string
	BrowserBinding string
	Code           string
}

// SessionHandoffRequest carries what a tenant host needs to turn a handoff code
// into a local session.
type SessionHandoffRequest struct {
	TenantID        string
	Hostname        string
	Code            string
	TenantBinding   string
	PreviousSession string
}

// AccountProvisioning is the control-plane representation of a tenant account.
type AccountProvisioning struct {
	Identity    *ExternalIdentity
	TenantID    string
	UserID      string
	Email       string
	DisplayName string
	// Locale is carried verbatim once the driving adapter has checked its
	// canonical syntax; a database check constraint guards the stored value.
	Locale     string
	TenantRole string
	Status     AccountStatus
}

// ExternalIdentity is an exact provider key asserted by the control plane.
type ExternalIdentity struct {
	Issuer  string
	Subject string
}

func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

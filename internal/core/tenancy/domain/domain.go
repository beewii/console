// Package domain holds tenancy entities and their invariants.
package domain

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrDeleted   = errors.New("resource is pending deletion")
	ErrNotFound  = errors.New("record not found")
	ErrConflict  = errors.New("record conflicts with existing data")
	ErrForbidden = errors.New("actor does not hold the required permission")
	// ErrLastOwner protects the only remaining owner of a tenant or an
	// organization, whose removal would leave nobody able to restore access.
	ErrLastOwner = errors.New("record is the last remaining owner")
	// ErrRefused means the record's current state does not allow the act, such
	// as an address change while its email is being delivered.
	ErrRefused = errors.New("record does not allow this in its current state")
	// ErrMemberLimit refuses an account that would take the tenant beyond the
	// active members its limit allows.
	ErrMemberLimit = errors.New("tenant reached its active member limit")
)

type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }

type Status string

const (
	StatusDeleted   Status = "deleted"
	StatusActive    Status = "active"
	StatusSuspended Status = "suspended"
)

func ParseStatus(value string) (Status, error) {
	status := Status(strings.TrimSpace(value))
	if status != StatusActive && status != StatusSuspended {
		return "", &ValidationError{Field: "status", Message: "must be active or suspended"}
	}
	return status, nil
}

// TenantRole is the role an account holds in its own tenant. Its context is the
// tenant, never an organization: an owner supervises organizations, accounts,
// and the audit trail, and still needs a membership to reach the contents of
// any organization.
type TenantRole string

const (
	TenantRoleOwner  TenantRole = "owner"
	TenantRoleMember TenantRole = "member"
)

func ParseTenantRole(value string) (TenantRole, error) {
	role := TenantRole(strings.TrimSpace(value))
	if role != TenantRoleOwner && role != TenantRoleMember {
		return "", &ValidationError{Field: "tenant_role", Message: "must be owner or member"}
	}
	return role, nil
}

// OrganizationRole is the role a membership carries inside one organization.
type OrganizationRole string

const (
	OrganizationRoleOwner  OrganizationRole = "owner"
	OrganizationRoleAdmin  OrganizationRole = "admin"
	OrganizationRoleMember OrganizationRole = "member"
)

func ParseOrganizationRole(value string) (OrganizationRole, error) {
	role := OrganizationRole(strings.TrimSpace(value))
	if role != OrganizationRoleOwner && role != OrganizationRoleAdmin && role != OrganizationRoleMember {
		return "", &ValidationError{Field: "role", Message: "must be owner, admin, or member"}
	}
	return role, nil
}

// Permission is what callers ask for. Comparing role names anywhere other than
// the two Permits methods below would spread the role vocabulary across the
// code and make a new role a cross-cutting change.
type Permission string

const (
	PermissionManageOrganizations       Permission = "manage_organizations"
	PermissionManageAccounts            Permission = "manage_accounts"
	PermissionViewAuditLog              Permission = "view_audit_log"
	PermissionManageOrganizationMembers Permission = "manage_organization_members"
	// PermissionManageOrganizationOwners separates an organization admin from an
	// organization owner: an admin manages ordinary members, only an owner
	// grants or revokes ownership.
	PermissionManageOrganizationOwners Permission = "manage_organization_owners"
	// PermissionManageTenant changes the tenant's own identity, not its people
	// or organizations.
	PermissionManageTenant Permission = "manage_tenant"
	// PermissionManagePlugins opens the pages plugins serve through the host.
	// Plugins act on the whole tenant, so only the tenant owner holds it.
	PermissionManagePlugins Permission = "manage_plugins"
)

// Permits reports whether a tenant role grants a permission. A tenant role
// never grants an organization-scoped permission, which is what keeps a tenant
// owner out of organization content.
func (r TenantRole) Permits(permission Permission) bool {
	for _, role := range TenantRoles() {
		if role.Name == r {
			return slices.Contains(role.Permissions, permission)
		}
	}
	return false
}

// Permits reports whether an organization role grants a permission.
func (r OrganizationRole) Permits(permission Permission) bool {
	for _, role := range OrganizationRoles() {
		if role.Name == r {
			return slices.Contains(role.Permissions, permission)
		}
	}
	return false
}

// RoleDefinition is a closed role and its exact grants. Catalogues return fresh
// values so discovery callers cannot modify authorization policy.
type RoleDefinition[R ~string] struct {
	Name        R
	Permissions []Permission
}

func TenantRoles() []RoleDefinition[TenantRole] {
	return []RoleDefinition[TenantRole]{
		{TenantRoleOwner, []Permission{PermissionManageOrganizations, PermissionManageAccounts, PermissionViewAuditLog, PermissionManageTenant, PermissionManagePlugins}},
		{TenantRoleMember, []Permission{}},
	}
}

func OrganizationRoles() []RoleDefinition[OrganizationRole] {
	return []RoleDefinition[OrganizationRole]{
		{OrganizationRoleOwner, []Permission{PermissionManageOrganizationMembers, PermissionManageOrganizationOwners, PermissionManageTeams}},
		{OrganizationRoleAdmin, []Permission{PermissionManageOrganizationMembers, PermissionManageTeams}},
		{OrganizationRoleMember, []Permission{}},
	}
}

type Tenant struct {
	UpdatedAt time.Time
	ID        string
	Slug      string
	Name      string
	Status    Status
}

// Record is the customer identity a tenant owner reads and changes. Reference is
// generated and never written from here. Only Name reaches applications. The
// operator's external reference is not part of it.
type Record struct {
	Reference, Name, LegalName, Country, RegistrationNumber string
}

// Settings is the tenant owner's view of the tenant: its record, and the
// address and domains only the platform changes.
type Settings struct {
	Tenant   Tenant
	Record   Record
	Domains  []TenantDomain
	Contacts []Contact
}

type TenantDomain struct {
	UpdatedAt time.Time
	TenantID  string
	Hostname  string
	Status    Status
}

type Organization struct {
	UpdatedAt time.Time
	ID        string
	TenantID  string
	Slug      string
	Name      string
	Status    Status
}

type OrganizationMembership struct {
	UpdatedAt      time.Time
	TenantID       string
	OrganizationID string
	UserID         string
	Role           OrganizationRole
	Status         Status
}

// Actor is the authenticated account performing a tenancy use case. Every
// mutation records it in the audit trail, so it is never optional.
type Actor struct {
	RequestID  string
	TenantID   string
	UserID     string
	TenantRole TenantRole
}

// MembershipChange is a requested membership state together with whether the
// actor may touch ownership. Persistence re-reads the stored role under the
// same lock as the write, so an organization admin cannot promote or demote an
// owner by racing a concurrent request.
type MembershipChange struct {
	Membership   OrganizationMembership
	ManageOwners bool
}

// OrganizationAccess pairs an organization with the role the requesting account
// holds in it. Resolving it fails with ErrNotFound when no active membership
// exists, so tenant scope never grants organization access.
type OrganizationAccess struct {
	Organization Organization
	Role         OrganizationRole
}

// Account is the tenant-scoped view of a person the tenant console supervises.
// It carries identity metadata only; organization contents are never part of
// it.
type Account struct {
	IdentityIssuer  string
	IdentitySubject string
	UpdatedAt       time.Time
	TenantID        string
	UserID          string
	Email           string
	DisplayName     string
	// Locale is the person's interface language, a canonical tag or empty.
	Locale              string
	TenantRole          TenantRole
	Status              Status
	FirstLoginCompleted bool
	// AccessEmail is the state of the account's access email: not_queued,
	// pending, processing, sent, or failed. Only console reads fill it in.
	AccessEmail string
}

// LocaleChange writes one account's locale. Exactly one actor is set: the
// person choosing it (ActorUserID) or the application it was adopted from
// (ActorURI, with its RequestID).
type LocaleChange struct {
	TenantID, UserID, Locale string
	ActorUserID, ActorURI    string
	RequestID                string
}

type AccountCreation struct {
	TenantID   string
	Email      string
	TenantRole TenantRole
}

// OrganizationMember is a membership joined with the account it names, for the
// member lists the console and the organization pages render.
type OrganizationMember struct {
	TenantID       string
	OrganizationID string
	UserID         string
	Email          string
	DisplayName    string
	Role           OrganizationRole
	Status         Status
}

type EventAction string

const (
	// EventTenantUpdated is published as tenant.updated.v1, which carries a new
	// name to every application.
	EventTenantUpdated EventAction = "tenant.updated"
	// EventTenantRecordUpdated stays in the tenant journal and is never
	// published: the rest of the record reaches no application.
	EventTenantRecordUpdated       EventAction = "tenant.record_updated"
	EventOrganizationCreated       EventAction = "organization.created"
	EventOrganizationStatusChanged EventAction = "organization.status_changed"
	EventMembershipGranted         EventAction = "organization_membership.granted"
	EventMembershipRoleChanged     EventAction = "organization_membership.role_changed"
	EventMembershipStatusChanged   EventAction = "organization_membership.status_changed"
	EventAccountStatusChanged      EventAction = "account.status_changed"
	EventAccountTenantRoleChanged  EventAction = "account.tenant_role_changed"
	EventAccountCreated            EventAction = "account.created"
	// A designation stays in the tenant journal and is never published: it reaches
	// no application.
	EventContactDesignated EventAction = "account.contact_designated"
	EventContactUpdated    EventAction = "account.contact_updated"
	EventContactWithdrawn  EventAction = "account.contact_withdrawn"
	// EventAccountUpdated is published as member.updated.v1. The console
	// records it for a language choice, its own or adopted from an
	// application, and for a name or address changed by a tenant owner or the
	// platform.
	EventAccountUpdated EventAction = "account.updated"
)

type EventSubject string

const (
	SubjectTenant                 EventSubject = "tenant"
	SubjectTenantDomain           EventSubject = "tenant_domain"
	SubjectOrganization           EventSubject = "organization"
	SubjectOrganizationMembership EventSubject = "organization_membership"
	SubjectAccount                EventSubject = "account"
)

// Event is one append-only audit record. A tenant owner who joins an
// organization to reach its contents produces an EventMembershipGranted record,
// which is what makes the escalation visible instead of silent.
type Event struct {
	TenantID    string
	ActorUserID string
	ActorURI    string
	RequestID   string
	Action      EventAction
	SubjectType EventSubject
	SubjectID   string
	OccurredAt  time.Time
}

// NormalizeID accepts only the canonical lowercase UUID form. The control plane
// generates every identifier, so a value that merely parses as a UUID is still
// rejected when it is uppercase or braced.
func NormalizeID(field, value string) (string, error) {
	invalid := &ValidationError{Field: field, Message: "must be a canonical lowercase UUID"}
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return "", invalid
	}
	decoded, err := hex.DecodeString(strings.ReplaceAll(value, "-", ""))
	if err != nil || len(decoded) != 16 || strings.ToLower(value) != value {
		return "", invalid
	}
	return value, nil
}

func NormalizeSlug(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if len(value) == 0 || len(value) > 63 {
		return "", &ValidationError{Field: "slug", Message: "must contain 1 to 63 characters"}
	}
	for i, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || (r == '-' && i > 0 && i < len(value)-1) {
			continue
		}
		return "", &ValidationError{Field: "slug", Message: "must be a lowercase DNS label"}
	}
	return value, nil
}

func NormalizeName(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 200 || !utf8.ValidString(value) {
		return "", &ValidationError{Field: field, Message: "must contain 1 to 200 UTF-8 bytes"}
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", &ValidationError{Field: field, Message: "must not contain control characters"}
		}
	}
	return value, nil
}

// NormalizeRecord returns a record's editable fields as stored, under the same
// rules as the platform shell. Only the name is required, since a tenant created
// over mTLS or before records existed has nothing else.
func NormalizeRecord(input Record) (Record, error) {
	var err error
	if input.Name, err = NormalizeName("name", input.Name); err != nil {
		return Record{}, err
	}
	if input.LegalName, err = normalizeOptional("legal_name", input.LegalName, 200); err != nil {
		return Record{}, err
	}
	if input.RegistrationNumber, err = normalizeOptional("registration_number", input.RegistrationNumber, 64); err != nil {
		return Record{}, err
	}
	input.Country = strings.ToUpper(strings.TrimSpace(input.Country))
	if input.Country != "" && (len(input.Country) != 2 || input.Country[0] < 'A' || input.Country[0] > 'Z' || input.Country[1] < 'A' || input.Country[1] > 'Z') {
		return Record{}, &ValidationError{Field: "country", Message: "must be a two-letter country code"}
	}
	return input, nil
}

func normalizeOptional(field, value string, limit int) (string, error) {
	value = strings.TrimSpace(value)
	if len(value) > limit || !utf8.ValidString(value) {
		return "", &ValidationError{Field: field, Message: fmt.Sprintf("must contain at most %d UTF-8 bytes", limit)}
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return "", &ValidationError{Field: field, Message: "must not contain control characters"}
		}
	}
	return value, nil
}

func NormalizeHostname(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 253 || !isASCII(value) || strings.HasSuffix(value, ".") || strings.ContainsAny(value, "/:@?#[]") || net.ParseIP(value) != nil {
		return "", &ValidationError{Field: "hostname", Message: "must be a lowercase ASCII DNS hostname without a scheme, port, path, or trailing dot"}
	}
	labels := strings.Split(value, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", &ValidationError{Field: "hostname", Message: "must be a valid DNS hostname"}
		}
		for _, r := range label {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
				continue
			}
			return "", &ValidationError{Field: "hostname", Message: "must be a valid DNS hostname"}
		}
	}
	return value, nil
}

// localePattern is the App Covenant draft.3 canonical language tag: 2-3
// lowercase letters, an optional script with only its first letter uppercase,
// and an optional 2-letter uppercase or 3-digit region.
var localePattern = regexp.MustCompile(`^[a-z]{2,3}(-[A-Z][a-z]{3})?(-([A-Z]{2}|[0-9]{3}))?$`)

// NormalizeLocale trims a language tag and checks its canonical syntax. Case
// is significant and never rewritten. Empty means no choice. A valid tag is
// kept whether or not the console offers that language.
func NormalizeLocale(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value != "" && (len(value) > 12 || !localePattern.MatchString(value)) {
		return "", &ValidationError{Field: "locale", Message: "must be empty or a canonical language tag"}
	}
	return value, nil
}

func isASCII(value string) bool {
	for _, r := range value {
		if r > 127 {
			return false
		}
	}
	return true
}

// Package domain defines standalone platform administration invariants.
package domain

import (
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrForbidden = errors.New("platform permission required")
	ErrNotFound  = errors.New("platform record not found")
	// ErrConflict means a value is already taken, and only that.
	ErrConflict = errors.New("platform record conflicts with existing data")
	// ErrRefused means the record's current state does not allow the act, such
	// as a tenant pending deletion.
	ErrRefused = errors.New("platform record does not allow this in its current state")
	// ErrOwnAddress refuses an administrator naming their own address.
	ErrOwnAddress = errors.New("platform administrator named their own address")
	// ErrLastOwner protects a tenant's only active owner.
	ErrLastOwner = errors.New("platform record is the tenant's last active owner")
	// ErrMemberLimit refuses an account beyond the tenant's active member limit.
	ErrMemberLimit = errors.New("platform tenant reached its active member limit")
)

type ValidationError struct{ Field, Message string }

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }

// Actor is the platform administrator asking, with the platform permissions
// their roles grant, already closed over the catalog's implications. Roles are
// the references of the platform roles those permissions were resolved from,
// and RoleGrants the explicit permissions of each custom one among them, as
// the request read them: a team act checks, under its lock, that the actor
// still holds every one of those roles with at least those permissions.
//
// Plugin is set instead of PrincipalID for a platform plugin running a
// tenancy command it declares: no principal stands behind it and it holds no
// permission, so Authorize refuses it, and only the plugin methods of the
// service, which AuthorizePlugin guards, act for it.
type Actor struct {
	PrincipalID, RequestID string
	Plugin                 string
	Roles                  []string
	RoleGrants             map[string][]Permission
	Permissions            []Permission
}

// pluginName is the grammar of a plugin name, its executable file name.
var pluginName = regexp.MustCompile(`^[a-z](-?[a-z0-9])*$`)

// PluginActor returns the actor of a platform plugin running a tenancy
// command, for one request.
func PluginActor(plugin, requestID string) Actor {
	return Actor{Plugin: plugin, RequestID: requestID}
}

// URI returns the journal URI of a plugin actor, urn:console:actor:plugin:
// and its name, or "" for a principal.
func (a Actor) URI() string {
	if a.Plugin == "" {
		return ""
	}
	return "urn:console:actor:plugin:" + a.Plugin
}

// AuthorizePlugin admits a plugin actor with a valid name and no principal.
// The host has already checked that the plugin declares the command and that
// the console owns the resources locally.
func AuthorizePlugin(actor Actor) error {
	if actor.PrincipalID != "" || len(actor.Plugin) > 63 || !pluginName.MatchString(actor.Plugin) {
		return ErrForbidden
	}
	return nil
}

// Can reports whether the actor holds permission.
func (a Actor) Can(permission Permission) bool {
	for _, held := range a.Permissions {
		if held == permission {
			return true
		}
	}
	return false
}

type Status string

const (
	StatusDeleted   Status = "deleted"
	StatusActive    Status = "active"
	StatusSuspended Status = "suspended"
)

// OwnerState says whether a tenant's owners can reach it. It is a state, never
// an identity or a count: the administrator shell shows no member.
type OwnerState string

const (
	OwnerActive        OwnerState = "active"
	OwnerNeverSignedIn OwnerState = "never_signed_in"
	OwnerMissing       OwnerState = "no_active_owner"
)

type Tenant struct {
	ID, Slug, Name, Domain, Reference string
	Status                            Status
	// OwnerEmailStatus is the best access email state among active owners.
	OwnerEmailStatus string
	OwnerState       OwnerState
	FollowUp         FollowUp
	CreatedAt        time.Time
}

// PurgeHold is one reason a scheduled deletion has not been purged yet.
type PurgeHold string

const (
	// HoldExport waits for the operator to confirm a complete export.
	HoldExport PurgeHold = "export"
	// HoldGrace waits for the grace period to end.
	HoldGrace PurgeHold = "grace"
	// HoldApplications waits until every application has received the suspension.
	HoldApplications PurgeHold = "applications"
)

// Deletion is a tenant's scheduled deletion. ConfirmedAt is zero until an export is
// confirmed.
type Deletion struct {
	DeletedAt, PurgeAfter, ConfirmedAt time.Time
	ExportSHA256                       string
	AwaitsApplications                 bool
}

// HeldBack lists what still holds the purge back at a given time. None means the next
// worker pass purges the tenant.
func (d Deletion) HeldBack(now time.Time) []PurgeHold {
	var holds []PurgeHold
	if d.ConfirmedAt.IsZero() {
		holds = append(holds, HoldExport)
	}
	if now.Before(d.PurgeAfter) {
		holds = append(holds, HoldGrace)
	}
	if d.AwaitsApplications {
		holds = append(holds, HoldApplications)
	}
	return holds
}

// FollowUp says how a tenant is adopted, in counts and never by person: for members
// who are not contacts, the operator is a processor. Counts leave out accounts and
// organizations pending deletion. A suspended account counts only as suspended.
type FollowUp struct {
	ActiveUsers, SuspendedUsers, NeverSignedInUsers, Organizations int
	// LastSignInAt is zero when nobody has signed in.
	LastSignInAt time.Time
}

// SignedInUsers counts the active accounts someone has signed in with.
func (f FollowUp) SignedInUsers() int { return f.ActiveUsers - f.NeverSignedInUsers }

// Record is what the console keeps about a tenant as a customer. Reference is
// generated and never written from here. Only Name reaches applications, and
// ExternalReference is the operator's own: the tenant owner never sees it.
type Record struct {
	Reference, Name, LegalName, Country, RegistrationNumber, ExternalReference string
}

// OwnerNeedsAttention reports a tenant nobody can administer and nothing is
// about to fix: no active owner, or an owner who never signed in with no access
// email on its way. A sent email leaves the owner time to come.
func (t Tenant) OwnerNeedsAttention() bool {
	switch t.OwnerState {
	case OwnerMissing:
		return true
	case OwnerNeverSignedIn:
		return t.OwnerEmailStatus == "failed" || t.OwnerEmailStatus == "not_queued"
	}
	return false
}

// Domain is one console hostname of a tenant.
type Domain struct {
	Hostname string
	Status   Status
}

// Event is one platform audit record about a tenant or one of its domains.
// It names the change only; the actor stays in the store.
type Event struct {
	Action, SubjectID string
	OccurredAt        time.Time
}

const (
	InitialOrganizationSlug = "home"
	InitialOrganizationName = "Home"
)

// CreateTenant holds what one creation writes atomically. Record's Name and Reference
// are ignored: the name is Name, and the reference is generated.
type CreateTenant struct {
	Slug, Name, Domain, OwnerEmail, OwnerName string
	Record                                    Record
	Contacts                                  []NewContact
}

// Authorize refuses an actor without a canonical principal or without
// permission.
func Authorize(actor Actor, permission Permission) error {
	if !canonicalUUID(actor.PrincipalID) || !actor.Can(permission) {
		return ErrForbidden
	}
	return nil
}

func NormalizeID(value string) (string, error) {
	if !canonicalUUID(value) {
		return "", &ValidationError{Field: "tenant_id", Message: "must be a canonical lowercase UUID"}
	}
	if _, err := hex.DecodeString(strings.ReplaceAll(value, "-", "")); err != nil {
		return "", &ValidationError{Field: "tenant_id", Message: "must be a canonical lowercase UUID"}
	}
	return value, nil
}

// NormalizeUserID accepts only the canonical lowercase UUID form.
func NormalizeUserID(value string) (string, error) {
	if !canonicalUUID(value) {
		return "", &ValidationError{Field: "user_id", Message: "must be a canonical lowercase UUID"}
	}
	return value, nil
}

func NormalizeHostname(value string) (string, error) {
	input, err := NormalizeCreateDomain(CreateTenant{Domain: value})
	if err != nil {
		return "", err
	}
	if input.Domain == "" {
		return "", &ValidationError{Field: "domain", Message: "must be a valid DNS hostname"}
	}
	return input.Domain, nil
}

func ParseStatus(value string) (Status, error) {
	status := Status(strings.TrimSpace(value))
	if status != StatusActive && status != StatusSuspended {
		return "", &ValidationError{Field: "status", Message: "must be active or suspended"}
	}
	return status, nil
}

// NormalizeSlug returns a tenant slug as stored: a lowercase DNS label.
func NormalizeSlug(value string) (string, error) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" || len(value) > 63 || value[0] == '-' || value[len(value)-1] == '-' {
		return "", &ValidationError{Field: "slug", Message: "must be a lowercase DNS label"}
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return "", &ValidationError{Field: "slug", Message: "must be a lowercase DNS label"}
		}
	}
	return value, nil
}

// NormalizeName returns a tenant name as stored.
func NormalizeName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 200 || !utf8.ValidString(value) || hasControl(value) {
		return "", &ValidationError{Field: "name", Message: "must contain 1 to 200 printable UTF-8 bytes"}
	}
	return value, nil
}

// NormalizeRecord returns a record's editable fields as stored. Only the name is
// required, since a tenant created over mTLS or before records existed has
// nothing else.
func NormalizeRecord(input Record) (Record, error) {
	var err error
	if input.Name, err = NormalizeName(input.Name); err != nil {
		return Record{}, err
	}
	if input.LegalName, err = normalizeOptional("legal_name", input.LegalName, 200); err != nil {
		return Record{}, err
	}
	if input.RegistrationNumber, err = normalizeOptional("registration_number", input.RegistrationNumber, 64); err != nil {
		return Record{}, err
	}
	if input.ExternalReference, err = normalizeOptional("external_reference", input.ExternalReference, 64); err != nil {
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
	if len(value) > limit || !utf8.ValidString(value) || hasControl(value) {
		return "", &ValidationError{Field: field, Message: fmt.Sprintf("must contain at most %d printable UTF-8 bytes", limit)}
	}
	return value, nil
}

// NormalizeOwnerEmail returns an owner's address as stored.
func NormalizeOwnerEmail(value string) (string, error) {
	return normalizeEmail("owner_email", value)
}

// NormalizeCreate checks everything a creation writes. Its three parts are what each
// step of the creation form validates.
func NormalizeCreate(input CreateTenant) (CreateTenant, error) {
	input, err := NormalizeCreateIdentity(input)
	if err != nil {
		return CreateTenant{}, err
	}
	if input, err = NormalizeCreateOwner(input); err != nil {
		return CreateTenant{}, err
	}
	return NormalizeCreateDomain(input)
}

// NormalizeCreateIdentity checks the slug, the name and the rest of the record.
func NormalizeCreateIdentity(input CreateTenant) (CreateTenant, error) {
	var err error
	if input.Slug, err = NormalizeSlug(input.Slug); err != nil {
		return CreateTenant{}, err
	}
	if input.Name, err = NormalizeName(input.Name); err != nil {
		return CreateTenant{}, err
	}
	input.Record.Name = input.Name
	if input.Record, err = NormalizeRecord(input.Record); err != nil {
		return CreateTenant{}, err
	}
	return input, nil
}

// NormalizeCreateOwner checks the first owner and the contacts. Each contact needs at
// least one function, and an address only once: the first owner's may be repeated, which
// gives the owner those functions.
func NormalizeCreateOwner(input CreateTenant) (CreateTenant, error) {
	var err error
	if input.OwnerEmail, err = NormalizeOwnerEmail(input.OwnerEmail); err != nil {
		return CreateTenant{}, err
	}
	if input.OwnerName, err = normalizeOptional("owner_name", input.OwnerName, 200); err != nil {
		return CreateTenant{}, err
	}
	var contacts []NewContact
	for _, contact := range input.Contacts {
		if contact.Email, contact.DisplayName, err = NormalizeContactAddress(contact.Email, contact.DisplayName); err != nil {
			return CreateTenant{}, err
		}
		if contact.Functions, err = NormalizeContactFunctions(contact.Functions); err != nil {
			return CreateTenant{}, err
		}
		if len(contact.Functions) == 0 {
			return CreateTenant{}, &ValidationError{Field: "functions", Message: "must name at least one contact function"}
		}
		for _, previous := range contacts {
			if previous.Email == contact.Email {
				return CreateTenant{}, &ValidationError{Field: "contacts", Message: "must not repeat an address"}
			}
		}
		contacts = append(contacts, contact)
	}
	input.Contacts = contacts
	return input, nil
}

// NormalizeCreateDomain checks the optional console hostname.
func NormalizeCreateDomain(input CreateTenant) (CreateTenant, error) {
	input.Domain = strings.ToLower(strings.TrimSpace(input.Domain))
	if input.Domain != "" {
		if len(input.Domain) > 253 || net.ParseIP(input.Domain) != nil || strings.ContainsAny(input.Domain, "/:@?#[]") || strings.HasSuffix(input.Domain, ".") {
			return CreateTenant{}, &ValidationError{Field: "domain", Message: "must be a valid DNS hostname"}
		}
		for _, label := range strings.Split(input.Domain, ".") {
			if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return CreateTenant{}, &ValidationError{Field: "domain", Message: "must be a valid DNS hostname"}
			}
			for _, r := range label {
				if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
					return CreateTenant{}, &ValidationError{Field: "domain", Message: "must be a valid DNS hostname"}
				}
			}
		}
	}
	return input, nil
}

func canonicalUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' || strings.ToLower(value) != value {
		return false
	}
	for i, r := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func hasControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

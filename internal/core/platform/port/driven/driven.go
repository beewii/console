// Package driven declares persistence required by standalone platform use cases.
package driven

import (
	"context"
	"time"

	"github.com/beewii/console/internal/core/platform/domain"
)

type Store interface {
	ListTenants(context.Context) ([]domain.Tenant, error)
	// Tenant returns domain.ErrNotFound for an unknown tenant.
	Tenant(ctx context.Context, tenantID string) (domain.Tenant, error)
	CreateTenant(context.Context, domain.Actor, domain.CreateTenant) (domain.Tenant, error)
	SetTenantStatus(context.Context, domain.Actor, string, domain.Status) error
	// ScheduleTenantDeletion freezes a tenant and fixes the date of its purge, with its
	// audit records in one transaction. A deletion already scheduled changes nothing and
	// keeps its date. It returns domain.ErrNotFound for an unknown tenant.
	ScheduleTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string, retention time.Duration) error
	// CancelTenantDeletion gives a tenant back suspended until the purge happens, with
	// its audit records in one transaction. Without a scheduled deletion it changes
	// nothing.
	CancelTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string) error
	// SetTenantLimits stores a tenant's active member limit, 0 for none, and
	// records tenant.limits_changed in the platform journal in one transaction
	// when it changes. It returns domain.ErrNotFound for an unknown tenant and
	// domain.ErrRefused for one pending deletion.
	SetTenantLimits(ctx context.Context, actor domain.Actor, tenantID string, maxActiveMembers uint32) error
	// TenantDeletion reads a tenant's scheduled deletion, or returns domain.ErrNotFound.
	TenantDeletion(ctx context.Context, tenantID string) (domain.Deletion, error)
	// TenantRecord reads one tenant's record, or returns domain.ErrNotFound.
	TenantRecord(ctx context.Context, tenantID string) (domain.Record, error)
	// UpdateRecord writes the record's editable fields and their audit records
	// in one transaction. Unchanged fields write nothing. A deleted tenant
	// returns ErrRefused.
	UpdateRecord(ctx context.Context, actor domain.Actor, tenantID string, record domain.Record) error
	SetDomainStatus(context.Context, domain.Actor, string, string, domain.Status) error
	TenantDomains(ctx context.Context, tenantID string) ([]domain.Domain, error)
	// TenantEvents returns the platform audit records of one tenant and its
	// domains, newest first.
	TenantEvents(ctx context.Context, tenantID string, limit int) ([]domain.Event, error)
	// AddressTaken reports whether a tenant already uses the slug or a tenant
	// domain the hostname, or an application still reserves the slug through a
	// hostname it received.
	AddressTaken(ctx context.Context, slug, hostname string) (bool, error)
	// Contacts reads a tenant's contacts and records the read under the actor in
	// one transaction, or returns domain.ErrNotFound. A read that cannot be
	// recorded returns nothing.
	Contacts(ctx context.Context, actor domain.Actor, tenantID string) ([]domain.Contact, error)
	// Each act below locks the tenant's owners, writes its audit records in one
	// transaction, and queues a notice to the owners unless nothing changed. It
	// returns ErrNotFound for an account that is not a contact, ErrConflict when
	// another account holds an address, ErrOwnAddress for the actor's own address,
	// ErrLastOwner for the last active owner, and ErrRefused when the state of the
	// tenant or the contact does not allow it.
	AddContact(ctx context.Context, actor domain.Actor, tenantID string, contact domain.NewContact) error
	AddOwner(ctx context.Context, actor domain.Actor, tenantID string, contact domain.NewContact) error
	SetContactFunctions(ctx context.Context, actor domain.Actor, tenantID, userID string, functions []string) error
	CorrectContact(ctx context.Context, actor domain.Actor, tenantID, userID, email, displayName string) error
	SetContactStatus(ctx context.Context, actor domain.Actor, tenantID, userID string, status domain.Status) error
	// RequeueContactEmail queues the access email again when domain.Contact.CanResend
	// allows it. It tells no owner and writes no tenant journal record.
	RequeueContactEmail(ctx context.Context, actor domain.Actor, tenantID, userID string) error
	// Team reads every principal holding a platform grant, with all its
	// grants, by address.
	Team(ctx context.Context) ([]domain.Member, error)
	// TeamEvents returns the newest platform_member audit records.
	TeamEvents(ctx context.Context, limit int) ([]domain.TeamEvent, error)
	// The three team acts below each run in one transaction under one lock
	// shared by every team act. They write the console grant, the
	// platform_member audit record and, for the first console grant, the
	// platform access notice together. assignable lists the roles the actor
	// may touch: a stored or requested console role outside it returns
	// ErrForbidden, and a custom one whose version changed since returns
	// ErrStale. They
	// return ErrNotFound for a principal without a console grant, and
	// ErrRefused for one whose only grants come from configuration or the
	// identity provider, which stay read-only. Removing the last admin:platform
	// of the instance, counted over every source, returns ErrLastAdmin.
	//
	// Every act returns ErrForbidden when the actor no longer holds every
	// role in domain.Actor.Roles, or a custom one among them no longer grants
	// every permission in domain.Actor.RoleGrants.
	//
	// AddMember gives the principal of email, created pending when nobody
	// holds the address, a console grant of role. A principal that already
	// holds a console grant returns ErrConflict.
	AddMember(ctx context.Context, actor domain.Actor, email, role string, assignable []domain.AssignableRole) error
	ChangeMemberRole(ctx context.Context, actor domain.Actor, principalID, role string, assignable []domain.AssignableRole) error
	// RevokeMember removes the console grant only when email is the member's
	// current address, and otherwise returns a ValidationError on confirm.
	RevokeMember(ctx context.Context, actor domain.Actor, principalID, email string, assignable []domain.AssignableRole) error
	// AuditEvents returns at most limit records of the platform journal that
	// match filter, newest first, after skipping offset of them, with the
	// current address of their actor and the current name of their subject.
	// It writes nothing.
	AuditEvents(ctx context.Context, filter domain.AuditFilter, offset, limit int) ([]domain.AuditEvent, error)
	// AuditActors returns every principal the platform journal names as an
	// actor, by address.
	AuditActors(ctx context.Context) ([]domain.AuditActor, error)
	// CustomRoles reads every custom platform role with its explicit
	// permissions and the number of grants holding it, by name.
	CustomRoles(ctx context.Context) ([]domain.CustomRole, error)
	// CustomRole reads one custom role, or returns domain.ErrNotFound.
	CustomRole(ctx context.Context, roleID string) (domain.CustomRole, error)
	// The role acts below run under the team lock, like the team acts, and
	// write their platform_role audit record in the same transaction. They
	// return ErrForbidden as the team acts do when the actor lost a role.
	// version is the definition the caller checked: another one returns
	// ErrStale, and a role since deleted ErrNotFound. A name another role of
	// the scope holds, whatever its case, returns ErrConflict.
	CreateRole(ctx context.Context, actor domain.Actor, name, description string) (domain.CustomRole, error)
	UpdateRole(ctx context.Context, actor domain.Actor, roleID string, version int64, name, description string) error
	// DeleteRole returns ErrRoleInUse while a grant holds the role.
	DeleteRole(ctx context.Context, actor domain.Actor, roleID string, version int64) error
	// SetRolePermission makes the role grant permission explicitly or not.
	// A role already in that state changes nothing and records nothing.
	SetRolePermission(ctx context.Context, actor domain.Actor, roleID string, version int64, permission domain.Permission, granted bool) error
}

// Roles resolves platform roles, so the platform context never closes a
// permission set itself.
type Roles interface {
	// AssignableRoles returns the references of the built-in roles, then of
	// the custom ones, whose every permission, implications included, is in
	// held.
	AssignableRoles(held []domain.Permission, custom []domain.CustomRole) []string
	// Closure returns permissions closed over the catalog's implications, in
	// catalog order; a key the catalog does not declare is dropped.
	Closure(permissions []domain.Permission) []domain.Permission
	// ImpliedBy returns the permissions of explicit, in their order, through
	// which permission is implied, permission itself excluded.
	ImpliedBy(explicit []domain.Permission, permission domain.Permission) []domain.Permission
}

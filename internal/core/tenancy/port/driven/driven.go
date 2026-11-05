// Package driven declares persistence required by tenancy use cases.
package driven

import (
	"context"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

type Store interface {
	EnsureTenant(context.Context, domain.ProvisioningActor, domain.Tenant, *domain.WriteCondition) (domain.Tenant, error)
	EnsureTenantDomain(context.Context, domain.ProvisioningActor, domain.TenantDomain, *domain.WriteCondition) (domain.TenantDomain, error)
	EnsureOrganization(context.Context, domain.ProvisioningActor, domain.Organization, *domain.WriteCondition) (domain.Organization, error)
	EnsureOrganizationMembership(context.Context, domain.ProvisioningActor, domain.OrganizationMembership, *domain.WriteCondition) (domain.OrganizationMembership, error)
	ResolveActiveTenantByHostname(context.Context, string) (domain.Tenant, error)
	ListAccessibleOrganizations(context.Context, string, string) ([]domain.OrganizationAccess, error)
	ResolveAccessibleOrganization(context.Context, string, string, string) (domain.OrganizationAccess, error)

	// Tenant-scoped reads for the console. They return metadata only: no
	// implementation may reach organization contents from tenant scope.
	ResolveTenantOrganization(context.Context, string, string) (domain.Organization, error)
	ListTenantOrganizations(context.Context, string) ([]domain.Organization, error)
	ListTenantAccounts(context.Context, string) ([]domain.Account, error)
	ListOrganizationMembers(context.Context, string, string) ([]domain.OrganizationMember, error)
	ListEvents(context.Context, string, int) ([]domain.Event, error)
	// Tenant reads the tenant's own identity, including while it is suspended.
	Tenant(ctx context.Context, tenantID string) (domain.Tenant, error)
	// TenantRecord reads the tenant's record, without the operator's external
	// reference, or returns domain.ErrNotFound.
	TenantRecord(ctx context.Context, tenantID string) (domain.Record, error)
	// ListTenantDomains reads the tenant's own console hostnames.
	ListTenantDomains(ctx context.Context, tenantID string) ([]domain.TenantDomain, error)
	// ListContacts reads every owner and every account designated as a contact.
	ListContacts(ctx context.Context, tenantID string) ([]domain.Contact, error)
	// ListTenantMemberships returns every organization membership of the
	// tenant: who holds which role where, for the access review.
	ListTenantMemberships(context.Context, string) ([]domain.OrganizationMembership, error)
	// ListAccountTeams returns the team memberships of one account.
	ListAccountTeams(context.Context, string, string) ([]domain.AccountTeam, error)
	// ListOrganizationOwners names the active owners of one organization.
	ListOrganizationOwners(context.Context, string, string) ([]domain.Person, error)
	// ListOrganizationEvents returns the audit records about one organization,
	// its memberships, its teams, and their memberships, newest first.
	ListOrganizationEvents(context.Context, string, string, int) ([]domain.Event, error)
	// FindAccountByEmail matches one normalized address exactly.
	FindAccountByEmail(context.Context, string, string) (domain.Account, error)

	// Mutations. Each writes its audit records in the same transaction as the
	// change, so an applied change can never lack its record, and each enforces
	// the last-owner invariant under the same lock as the write.
	// UpdateTenantRecord publishes a new name as tenant.updated and records the
	// other fields as tenant.record_updated, unpublished. Unchanged fields write
	// nothing.
	UpdateTenantRecord(ctx context.Context, actor domain.Actor, record domain.Record) error
	// DesignateContact finds or creates the account holding an address and
	// replaces its functions. SetContactFunctions replaces the functions of a
	// contact, returning ErrNotFound for any other account. Neither is published.
	DesignateContact(ctx context.Context, actor domain.Actor, contact domain.NewContact) error
	SetContactFunctions(ctx context.Context, actor domain.Actor, userID string, functions []string) error
	// UpdateAccountIdentity publishes a changed name or address as member.updated.
	// A new address detaches the account from whoever signed in with it and queues
	// the access email. It returns ErrConflict when another account holds the
	// address, and ErrRefused while an access email is being delivered.
	UpdateAccountIdentity(ctx context.Context, actor domain.Actor, userID string, identity domain.AccountIdentity) error
	CreateOrganization(context.Context, domain.Actor, domain.Organization) (domain.Organization, error)
	SetOrganizationStatus(context.Context, domain.Actor, string, domain.Status) (domain.Organization, error)
	SetOrganizationMembership(context.Context, domain.Actor, domain.MembershipChange) (domain.OrganizationMembership, error)
	SetAccountStatus(context.Context, domain.Actor, string, domain.Status) (domain.Account, error)
	SetAccountTenantRole(context.Context, domain.Actor, string, domain.TenantRole) (domain.Account, error)
	// SetAccountLocale writes the locale and its account.updated record in one
	// transaction, which publishes member.updated. An unchanged value writes
	// and records nothing; changed reports which happened.
	SetAccountLocale(context.Context, domain.LocaleChange) (changed bool, err error)
	// RequeueAccessEmail queues the account's access email again when
	// domain.CanRequeueAccessEmail allows it, else returns ErrConflict. It is
	// not audited, unlike the mutations above.
	RequeueAccessEmail(context.Context, domain.Actor, string) error
}

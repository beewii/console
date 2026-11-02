// Package driven declares persistence required by standalone platform use cases.
package driven

import (
	"context"

	"github.com/beewii/console/internal/core/platform/domain"
)

type Store interface {
	ListTenants(context.Context) ([]domain.Tenant, error)
	// Tenant returns domain.ErrNotFound for an unknown tenant.
	Tenant(ctx context.Context, tenantID string) (domain.Tenant, error)
	CreateTenant(context.Context, domain.Actor, domain.CreateTenant) (domain.Tenant, error)
	SetTenantStatus(context.Context, domain.Actor, string, domain.Status) error
	// RenameTenant writes the name and its audit record in one transaction. An
	// unchanged name writes nothing. A deleted tenant returns ErrConflict.
	RenameTenant(ctx context.Context, actor domain.Actor, tenantID, name string) error
	SetDomainStatus(context.Context, domain.Actor, string, string, domain.Status) error
	TenantDomains(ctx context.Context, tenantID string) ([]domain.Domain, error)
	// TenantEvents returns the platform audit records of one tenant and its
	// domains, newest first.
	TenantEvents(ctx context.Context, tenantID string, limit int) ([]domain.Event, error)
	// AddressTaken reports whether a tenant already uses the slug or a tenant
	// domain the hostname, or an application still reserves the slug through a
	// hostname it received.
	AddressTaken(ctx context.Context, slug, hostname string) (bool, error)
	// InitialEmail reads the first owner's account and access email state.
	InitialEmail(ctx context.Context, tenantID string) (domain.InitialEmail, error)
	// RequeueInitialEmail queues the first owner's access email again when
	// domain.InitialEmail.CanRequeue allows it, else returns ErrConflict.
	RequeueInitialEmail(ctx context.Context, actor domain.Actor, tenantID string) error
	// CorrectInitialOwner replaces the first owner's address when
	// domain.InitialEmail.CanCorrect allows it, detaches the account from
	// whoever it was linked to, and queues the access email. It returns
	// ErrConflict when it does not apply, when another account holds the
	// address, or when the address is the actor's own, without saying which.
	CorrectInitialOwner(ctx context.Context, actor domain.Actor, tenantID, email string) error
}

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
	SetDomainStatus(context.Context, domain.Actor, string, string, domain.Status) error
	TenantDomains(ctx context.Context, tenantID string) ([]domain.Domain, error)
	// TenantEvents returns the platform audit records of one tenant and its
	// domains, newest first.
	TenantEvents(ctx context.Context, tenantID string, limit int) ([]domain.Event, error)
	// AddressTaken reports whether a tenant already uses the slug or a tenant
	// domain the hostname.
	AddressTaken(ctx context.Context, slug, hostname string) (bool, error)
	// InitialEmail reads the first owner's account and access email state.
	InitialEmail(ctx context.Context, tenantID string) (domain.InitialEmail, error)
	// RequeueInitialEmail queues the first owner's access email again when
	// domain.InitialEmail.CanRequeue allows it, else returns ErrConflict.
	RequeueInitialEmail(ctx context.Context, actor domain.Actor, tenantID string) error
}

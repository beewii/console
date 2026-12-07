package service

import (
	"context"
	"fmt"
	"time"

	"github.com/beewii/console/internal/core/platform/domain"
)

// PluginCreateTenant opens a tenant for a platform plugin, as CreateTenant does
// for an administrator: the same checks, the same owner account, Home
// organization, access email and default hostname. The owner is never linked
// to a principal, since no principal acts, and the tenant has no contact but
// its owner.
func (s *Service) PluginCreateTenant(ctx context.Context, actor domain.Actor, slug, name, hostname, ownerEmail string) (domain.Tenant, error) {
	if err := domain.AuthorizePlugin(actor); err != nil {
		return domain.Tenant{}, err
	}
	return s.createTenant(ctx, actor, domain.CreateTenant{Slug: slug, Name: name, Domain: hostname, OwnerEmail: ownerEmail})
}

// PluginSetTenantStatus suspends or reactivates a tenant for a platform plugin.
func (s *Service) PluginSetTenantStatus(ctx context.Context, actor domain.Actor, tenantID string, status domain.Status) error {
	if err := domain.AuthorizePlugin(actor); err != nil {
		return err
	}
	return s.setTenantStatus(ctx, actor, tenantID, status)
}

// PluginScheduleTenantDeletion starts a tenant's offboarding for a platform
// plugin, with the retention the deployment configures. A plugin can no more
// confirm an export than an administrator can.
func (s *Service) PluginScheduleTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string, retention time.Duration) error {
	if err := domain.AuthorizePlugin(actor); err != nil {
		return err
	}
	return s.scheduleTenantDeletion(ctx, actor, tenantID, retention)
}

// PluginCancelTenantDeletion stops an offboarding for a platform plugin before
// the purge. The tenant stays suspended.
func (s *Service) PluginCancelTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string) error {
	if err := domain.AuthorizePlugin(actor); err != nil {
		return err
	}
	return s.cancelTenantDeletion(ctx, actor, tenantID)
}

// PluginSetTenantLimits sets how many active members a tenant may have, 0 for
// no limit, for a platform plugin. A limit below the current count blocks new
// and reactivated accounts only: no account is suspended. The limit reaches no
// application.
func (s *Service) PluginSetTenantLimits(ctx context.Context, actor domain.Actor, tenantID string, maxActiveMembers uint32) error {
	if err := domain.AuthorizePlugin(actor); err != nil {
		return err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return err
	}
	if err := s.store.SetTenantLimits(ctx, actor, tenantID, maxActiveMembers); err != nil {
		return fmt.Errorf("set tenant limits: %w", err)
	}
	return nil
}

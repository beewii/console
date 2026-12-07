// Package service authorizes and orchestrates standalone platform operations.
package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/beewii/console/internal/core/platform/domain"
	"github.com/beewii/console/internal/core/platform/port/driven"
)

type Service struct {
	store            driven.Store
	roles            driven.Roles
	reservedHostname string
}

// New builds the platform service. Without roles, no team act is allowed.
func New(store driven.Store, roles driven.Roles, reservedHostname ...string) *Service {
	reserved := ""
	if len(reservedHostname) > 0 {
		reserved = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(reservedHostname[0])), ".")
	}
	return &Service{store: store, roles: roles, reservedHostname: reserved}
}

func (s *Service) ListTenants(ctx context.Context, actor domain.Actor) ([]domain.Tenant, error) {
	if err := domain.Authorize(actor, domain.PermissionTenantsRead); err != nil {
		return nil, err
	}
	items, err := s.store.ListTenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("list platform tenants: %w", err)
	}
	return items, nil
}

// Tenant reads one tenant's identity for the administrator shell.
func (s *Service) Tenant(ctx context.Context, actor domain.Actor, tenantID string) (domain.Tenant, error) {
	if err := domain.Authorize(actor, domain.PermissionTenantsRead); err != nil {
		return domain.Tenant{}, err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return domain.Tenant{}, err
	}
	item, err := s.store.Tenant(ctx, tenantID)
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("read platform tenant: %w", err)
	}
	return item, nil
}

func (s *Service) CreateTenant(ctx context.Context, actor domain.Actor, input domain.CreateTenant) (domain.Tenant, error) {
	if err := domain.Authorize(actor, domain.PermissionTenantsCreate); err != nil {
		return domain.Tenant{}, err
	}
	return s.createTenant(ctx, actor, input)
}

func (s *Service) createTenant(ctx context.Context, actor domain.Actor, input domain.CreateTenant) (domain.Tenant, error) {
	input, err := domain.NormalizeCreate(input)
	if err != nil {
		return domain.Tenant{}, err
	}
	// A tenant without an explicit console domain gets <slug>.<shared host>,
	// so it always has a tenant host for sign-in and the application launcher.
	if input.Domain == "" && s.reservedHostname != "" {
		if input.Domain, err = domain.NormalizeHostname(input.Slug + "." + s.reservedHostname); err != nil {
			return domain.Tenant{}, err
		}
	}
	if input.Domain != "" && input.Domain == s.reservedHostname {
		return domain.Tenant{}, &domain.ValidationError{Field: "domain", Message: "is reserved by the shared application origin"}
	}
	taken, err := s.store.AddressTaken(ctx, input.Slug, input.Domain)
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("check tenant address: %w", err)
	}
	if taken {
		return domain.Tenant{}, domain.ErrConflict
	}
	item, err := s.store.CreateTenant(ctx, actor, input)
	if err != nil {
		return domain.Tenant{}, fmt.Errorf("create platform tenant: %w", err)
	}
	return item, nil
}
func (s *Service) SetTenantStatus(ctx context.Context, actor domain.Actor, tenantID string, status domain.Status) error {
	if err := domain.Authorize(actor, domain.PermissionTenantsSuspend); err != nil {
		return err
	}
	return s.setTenantStatus(ctx, actor, tenantID, status)
}

func (s *Service) setTenantStatus(ctx context.Context, actor domain.Actor, tenantID string, status domain.Status) error {
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if status, err = domain.ParseStatus(string(status)); err != nil {
		return err
	}
	if err := s.store.SetTenantStatus(ctx, actor, tenantID, status); err != nil {
		return fmt.Errorf("set platform tenant status: %w", err)
	}
	return nil
}

// maxDeletionRetention bounds a grace period, as the database does.
const maxDeletionRetention = 3650 * 24 * time.Hour

// ScheduleTenantDeletion starts a tenant's offboarding. Access stops at once and every
// application receives the suspension. Nothing is purged before the operator confirms an
// export, which no platform actor can do.
func (s *Service) ScheduleTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string, retention time.Duration) error {
	if err := domain.Authorize(actor, domain.PermissionTenantsDelete); err != nil {
		return err
	}
	return s.scheduleTenantDeletion(ctx, actor, tenantID, retention)
}

func (s *Service) scheduleTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string, retention time.Duration) error {
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return err
	}
	if retention < time.Second || retention > maxDeletionRetention {
		return errors.New("invalid deletion retention")
	}
	if err := s.store.ScheduleTenantDeletion(ctx, actor, tenantID, retention); err != nil {
		return fmt.Errorf("schedule tenant deletion: %w", err)
	}
	return nil
}

// CancelTenantDeletion stops an offboarding before the purge. The tenant stays
// suspended, and reactivating it is a separate act.
func (s *Service) CancelTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string) error {
	if err := domain.Authorize(actor, domain.PermissionTenantsDelete); err != nil {
		return err
	}
	return s.cancelTenantDeletion(ctx, actor, tenantID)
}

func (s *Service) cancelTenantDeletion(ctx context.Context, actor domain.Actor, tenantID string) error {
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return err
	}
	if err := s.store.CancelTenantDeletion(ctx, actor, tenantID); err != nil {
		return fmt.Errorf("cancel tenant deletion: %w", err)
	}
	return nil
}

// TenantDeletion reads a tenant's scheduled deletion.
func (s *Service) TenantDeletion(ctx context.Context, actor domain.Actor, tenantID string) (domain.Deletion, error) {
	if err := domain.Authorize(actor, domain.PermissionTenantsRead); err != nil {
		return domain.Deletion{}, err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return domain.Deletion{}, err
	}
	deletion, err := s.store.TenantDeletion(ctx, tenantID)
	if err != nil {
		return domain.Deletion{}, fmt.Errorf("read tenant deletion: %w", err)
	}
	return deletion, nil
}

// TenantRecord reads what the console keeps about one tenant as a customer.
func (s *Service) TenantRecord(ctx context.Context, actor domain.Actor, tenantID string) (domain.Record, error) {
	if err := domain.Authorize(actor, domain.PermissionTenantsRead); err != nil {
		return domain.Record{}, err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return domain.Record{}, err
	}
	record, err := s.store.TenantRecord(ctx, tenantID)
	if err != nil {
		return domain.Record{}, fmt.Errorf("read platform tenant record: %w", err)
	}
	return record, nil
}

// UpdateRecord changes a tenant's record. The change feed carries a new name to
// every application; the other fields stay in the console.
func (s *Service) UpdateRecord(ctx context.Context, actor domain.Actor, tenantID string, record domain.Record) error {
	if err := domain.Authorize(actor, domain.PermissionTenantsEdit); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if record, err = domain.NormalizeRecord(record); err != nil {
		return err
	}
	if err := s.store.UpdateRecord(ctx, actor, tenantID, record); err != nil {
		return fmt.Errorf("update platform tenant record: %w", err)
	}
	return nil
}

func (s *Service) SetDomainStatus(ctx context.Context, actor domain.Actor, tenantID, hostname string, status domain.Status) error {
	if err := domain.Authorize(actor, domain.PermissionDomainsManage); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if hostname, err = domain.NormalizeHostname(hostname); err != nil {
		return err
	}
	if status, err = domain.ParseStatus(string(status)); err != nil {
		return err
	}
	if err := s.store.SetDomainStatus(ctx, actor, tenantID, hostname, status); err != nil {
		return fmt.Errorf("set platform domain status: %w", err)
	}
	return nil
}

func (s *Service) TenantDomains(ctx context.Context, actor domain.Actor, tenantID string) ([]domain.Domain, error) {
	if err := domain.Authorize(actor, domain.PermissionTenantsRead); err != nil {
		return nil, err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return nil, err
	}
	items, err := s.store.TenantDomains(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list tenant domains: %w", err)
	}
	return items, nil
}

// maxTenantEvents bounds one page of a tenant's platform activity.
const maxTenantEvents = 100

func (s *Service) TenantEvents(ctx context.Context, actor domain.Actor, tenantID string) ([]domain.Event, error) {
	if err := domain.Authorize(actor, domain.PermissionTenantsRead); err != nil {
		return nil, err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return nil, err
	}
	items, err := s.store.TenantEvents(ctx, tenantID, maxTenantEvents)
	if err != nil {
		return nil, fmt.Errorf("list tenant events: %w", err)
	}
	return items, nil
}

// AddressAvailable reports whether a new tenant may use the slug, and with it
// the default console hostname CreateTenant would give it, before the form is
// submitted. CreateTenant still enforces uniqueness on its own.
func (s *Service) AddressAvailable(ctx context.Context, actor domain.Actor, slug string) (bool, error) {
	if err := domain.Authorize(actor, domain.PermissionTenantsCreate); err != nil {
		return false, err
	}
	slug, err := domain.NormalizeSlug(slug)
	if err != nil {
		return false, err
	}
	var hostname string
	if s.reservedHostname != "" {
		hostname = slug + "." + s.reservedHostname
	}
	taken, err := s.store.AddressTaken(ctx, slug, hostname)
	if err != nil {
		return false, fmt.Errorf("check tenant address: %w", err)
	}
	return !taken, nil
}

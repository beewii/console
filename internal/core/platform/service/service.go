// Package service authorizes and orchestrates standalone platform operations.
package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/beewii/console/internal/core/platform/domain"
	"github.com/beewii/console/internal/core/platform/port/driven"
)

type Service struct {
	store            driven.Store
	reservedHostname string
}

func New(store driven.Store, reservedHostname ...string) *Service {
	reserved := ""
	if len(reservedHostname) > 0 {
		reserved = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(reservedHostname[0])), ".")
	}
	return &Service{store: store, reservedHostname: reserved}
}

func (s *Service) ListTenants(ctx context.Context, actor domain.Actor) ([]domain.Tenant, error) {
	if err := domain.Authorize(actor); err != nil {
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
	if err := domain.Authorize(actor); err != nil {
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
	if err := domain.Authorize(actor); err != nil {
		return domain.Tenant{}, err
	}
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
	if err := domain.Authorize(actor); err != nil {
		return err
	}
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

// RenameTenant changes a tenant's name. The change feed then carries it to
// every application.
func (s *Service) RenameTenant(ctx context.Context, actor domain.Actor, tenantID, name string) error {
	if err := domain.Authorize(actor); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if name, err = domain.NormalizeName(name); err != nil {
		return err
	}
	if err := s.store.RenameTenant(ctx, actor, tenantID, name); err != nil {
		return fmt.Errorf("rename platform tenant: %w", err)
	}
	return nil
}

// CorrectInitialOwner replaces the address of a first owner who never signed
// in. The administrator writes it without ever reading the previous one.
func (s *Service) CorrectInitialOwner(ctx context.Context, actor domain.Actor, tenantID, email string) error {
	if err := domain.Authorize(actor); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID(tenantID); err != nil {
		return err
	}
	if email, err = domain.NormalizeOwnerEmail(email); err != nil {
		return err
	}
	if err := s.store.CorrectInitialOwner(ctx, actor, tenantID, email); err != nil {
		return fmt.Errorf("correct initial owner: %w", err)
	}
	return nil
}

func (s *Service) SetDomainStatus(ctx context.Context, actor domain.Actor, tenantID, hostname string, status domain.Status) error {
	if err := domain.Authorize(actor); err != nil {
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
	if err := domain.Authorize(actor); err != nil {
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
	if err := domain.Authorize(actor); err != nil {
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
	if err := domain.Authorize(actor); err != nil {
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

func (s *Service) RequeueInitialEmail(ctx context.Context, actor domain.Actor, tenantID string) error {
	if err := domain.Authorize(actor); err != nil {
		return err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return err
	}
	if err := s.store.RequeueInitialEmail(ctx, actor, tenantID); err != nil {
		return fmt.Errorf("requeue initial access email: %w", err)
	}
	return nil
}

// InitialEmail reports where the first owner's access email stands, with what
// decides whether it may be sent again.
func (s *Service) InitialEmail(ctx context.Context, actor domain.Actor, tenantID string) (domain.InitialEmail, error) {
	if err := domain.Authorize(actor); err != nil {
		return domain.InitialEmail{}, err
	}
	tenantID, err := domain.NormalizeID(tenantID)
	if err != nil {
		return domain.InitialEmail{}, err
	}
	email, err := s.store.InitialEmail(ctx, tenantID)
	if err != nil {
		return domain.InitialEmail{}, fmt.Errorf("read initial access email: %w", err)
	}
	return email, nil
}

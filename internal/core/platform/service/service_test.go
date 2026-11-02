package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/beewii/console/internal/core/platform/domain"
)

const platformPrincipal = "00000000-0000-0000-0000-000000000001"

type platformStore struct {
	creates  int
	read     string
	input    domain.CreateTenant
	slug     string
	hostname string
	taken    bool
	limit    int
	name     string
	email    string
	err      error
}

func (s *platformStore) ListTenants(context.Context) ([]domain.Tenant, error) { return nil, s.err }
func (s *platformStore) Tenant(_ context.Context, tenantID string) (domain.Tenant, error) {
	s.read = tenantID
	return domain.Tenant{ID: tenantID}, s.err
}
func (s *platformStore) CreateTenant(_ context.Context, _ domain.Actor, input domain.CreateTenant) (domain.Tenant, error) {
	s.creates++
	s.input = input
	return domain.Tenant{ID: "tenant"}, s.err
}
func (s *platformStore) SetTenantStatus(context.Context, domain.Actor, string, domain.Status) error {
	return s.err
}
func (s *platformStore) RenameTenant(_ context.Context, _ domain.Actor, tenantID, name string) error {
	s.read, s.name = tenantID, name
	return s.err
}
func (s *platformStore) CorrectInitialOwner(_ context.Context, _ domain.Actor, tenantID, email string) error {
	s.read, s.email = tenantID, email
	return s.err
}
func (s *platformStore) SetDomainStatus(context.Context, domain.Actor, string, string, domain.Status) error {
	return s.err
}
func (s *platformStore) TenantDomains(_ context.Context, tenantID string) ([]domain.Domain, error) {
	s.read = tenantID
	return nil, s.err
}
func (s *platformStore) TenantEvents(_ context.Context, tenantID string, limit int) ([]domain.Event, error) {
	s.read, s.limit = tenantID, limit
	return nil, s.err
}
func (s *platformStore) AddressTaken(_ context.Context, slug, hostname string) (bool, error) {
	s.slug, s.hostname = slug, hostname
	return s.taken, s.err
}
func (s *platformStore) InitialEmail(_ context.Context, tenantID string) (domain.InitialEmail, error) {
	s.read = tenantID
	return domain.InitialEmail{}, s.err
}
func (s *platformStore) RequeueInitialEmail(_ context.Context, _ domain.Actor, tenantID string) error {
	s.read = tenantID
	return s.err
}

func TestPlatformRequiresCurrentOpaquePermission(t *testing.T) {
	service := New(&platformStore{})
	for _, actor := range []domain.Actor{{PrincipalID: platformPrincipal}, {PrincipalID: platformPrincipal, PlatformRole: "owner"}} {
		if _, err := service.ListTenants(context.Background(), actor); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("actor=%+v error=%v", actor, err)
		}
	}
}

func TestCreateTenantNormalizesInput(t *testing.T) {
	store := &platformStore{}
	service := New(store)
	actor := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	_, err := service.CreateTenant(context.Background(), actor, domain.CreateTenant{Slug: " Demo ", Name: " Demo tenant ", Domain: "DEMO.Localhost", OwnerEmail: "OWNER@EXAMPLE.COM"})
	if err != nil {
		t.Fatal(err)
	}
	if store.input.Slug != "demo" || store.input.Domain != "demo.localhost" || store.input.OwnerEmail != "owner@example.com" {
		t.Fatalf("input=%+v", store.input)
	}
}

func TestCreateTenantRejectsSharedApplicationHostname(t *testing.T) {
	store := &platformStore{}
	service := New(store, "app.example.com")
	actor := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	_, err := service.CreateTenant(context.Background(), actor, domain.CreateTenant{Slug: "demo", Name: "Demo tenant", Domain: "APP.EXAMPLE.COM", OwnerEmail: "owner@example.com"})
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != "domain" {
		t.Fatalf("error=%v", err)
	}
	if store.creates != 0 {
		t.Fatalf("store creates=%d", store.creates)
	}
}

func TestCreateTenantDerivesDomainFromSharedHostname(t *testing.T) {
	actor := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	for _, test := range []struct {
		name     string
		shared   []string
		domain   string
		expected string
	}{
		{name: "derived", shared: []string{"Console.Example.com"}, expected: "acme.console.example.com"},
		{name: "explicit kept", shared: []string{"console.example.com"}, domain: "acme.example.org", expected: "acme.example.org"},
		{name: "no shared hostname", expected: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &platformStore{}
			if _, err := New(store, test.shared...).CreateTenant(context.Background(), actor, domain.CreateTenant{Slug: "acme", Name: "Acme", Domain: test.domain, OwnerEmail: "owner@acme.test"}); err != nil {
				t.Fatal(err)
			}
			if store.input.Domain != test.expected {
				t.Fatalf("domain=%q", store.input.Domain)
			}
		})
	}
}

func TestCreateTenantRejectsDerivedDomainTooLong(t *testing.T) {
	store := &platformStore{}
	shared := strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 60)
	actor := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	_, err := New(store, shared).CreateTenant(context.Background(), actor, domain.CreateTenant{Slug: "acme", Name: "Acme", OwnerEmail: "owner@acme.test"})
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != "domain" || store.creates != 0 {
		t.Fatalf("error=%v creates=%d", err, store.creates)
	}
}

func TestTenantNeedsThePlatformRoleAndACanonicalID(t *testing.T) {
	store := &platformStore{}
	service := New(store)
	if _, err := service.Tenant(context.Background(), domain.Actor{PrincipalID: platformPrincipal}, "00000000-0000-0000-0000-000000000101"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("error without the platform role = %v", err)
	}
	actor := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	if _, err := service.Tenant(context.Background(), actor, "not-a-uuid"); err == nil || store.read != "" {
		t.Fatalf("invalid ID read %q: %v", store.read, err)
	}
	if tenant, err := service.Tenant(context.Background(), actor, "00000000-0000-0000-0000-000000000101"); err != nil || tenant.ID != store.read {
		t.Fatalf("tenant = %+v %v", tenant, err)
	}
}

package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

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
	record   domain.Record
	contact  domain.NewContact
	target   string
	err      error
	// retention is what ScheduleTenantDeletion received, and cancelled whom
	// CancelTenantDeletion was called for.
	retention time.Duration
	cancelled string
	deletion  domain.Deletion
	team      teamCall
	// customRoles are the custom roles the store holds, and role the last
	// role act it received.
	customRoles []domain.CustomRole
	role        roleCall
	// stale answers that many role permission acts with ErrStale first, and
	// permissionActs counts them.
	stale, permissionActs int
	// auditEvents is the journal the store holds, and audit the last read.
	auditEvents []domain.AuditEvent
	audit       auditCall
	// actor is the actor of the last tenant act, and limits the last limit
	// SetTenantLimits received.
	actor  domain.Actor
	limits uint32
}

func (s *platformStore) ScheduleTenantDeletion(_ context.Context, actor domain.Actor, tenantID string, retention time.Duration) error {
	s.actor, s.target, s.retention = actor, tenantID, retention
	return s.err
}
func (s *platformStore) CancelTenantDeletion(_ context.Context, actor domain.Actor, tenantID string) error {
	s.actor, s.cancelled = actor, tenantID
	return s.err
}
func (s *platformStore) SetTenantLimits(_ context.Context, actor domain.Actor, tenantID string, maxActiveMembers uint32) error {
	s.actor, s.target, s.limits = actor, tenantID, maxActiveMembers
	return s.err
}
func (s *platformStore) TenantDeletion(_ context.Context, tenantID string) (domain.Deletion, error) {
	s.read = tenantID
	return s.deletion, s.err
}

func (s *platformStore) ListTenants(context.Context) ([]domain.Tenant, error) { return nil, s.err }
func (s *platformStore) Tenant(_ context.Context, tenantID string) (domain.Tenant, error) {
	s.read = tenantID
	return domain.Tenant{ID: tenantID}, s.err
}
func (s *platformStore) CreateTenant(_ context.Context, actor domain.Actor, input domain.CreateTenant) (domain.Tenant, error) {
	s.creates++
	s.actor = actor
	s.input = input
	return domain.Tenant{ID: "tenant"}, s.err
}
func (s *platformStore) SetTenantStatus(_ context.Context, actor domain.Actor, tenantID string, _ domain.Status) error {
	s.actor, s.target = actor, tenantID
	return s.err
}
func (s *platformStore) TenantRecord(_ context.Context, tenantID string) (domain.Record, error) {
	s.read = tenantID
	return s.record, s.err
}
func (s *platformStore) UpdateRecord(_ context.Context, _ domain.Actor, tenantID string, record domain.Record) error {
	s.read, s.record = tenantID, record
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
func (s *platformStore) Contacts(_ context.Context, _ domain.Actor, tenantID string) ([]domain.Contact, error) {
	s.read = tenantID
	return nil, s.err
}
func (s *platformStore) AddContact(_ context.Context, _ domain.Actor, tenantID string, contact domain.NewContact) error {
	s.read, s.contact = tenantID, contact
	return s.err
}
func (s *platformStore) AddOwner(_ context.Context, _ domain.Actor, tenantID string, contact domain.NewContact) error {
	s.read, s.contact = tenantID, contact
	return s.err
}
func (s *platformStore) SetContactFunctions(_ context.Context, _ domain.Actor, tenantID, userID string, functions []string) error {
	s.read, s.target, s.contact.Functions = tenantID, userID, functions
	return s.err
}
func (s *platformStore) CorrectContact(_ context.Context, _ domain.Actor, tenantID, userID, email, displayName string) error {
	s.read, s.target, s.contact.Email, s.contact.DisplayName = tenantID, userID, email, displayName
	return s.err
}
func (s *platformStore) SetContactStatus(_ context.Context, _ domain.Actor, tenantID, userID string, _ domain.Status) error {
	s.read, s.target = tenantID, userID
	return s.err
}
func (s *platformStore) RequeueContactEmail(_ context.Context, _ domain.Actor, tenantID, userID string) error {
	s.read, s.target = tenantID, userID
	return s.err
}

func TestPlatformRequiresCurrentOpaquePermission(t *testing.T) {
	service := New(&platformStore{}, nil)
	for _, actor := range []domain.Actor{{PrincipalID: platformPrincipal}, {PrincipalID: platformPrincipal, Permissions: []domain.Permission{domain.PermissionApplicationsRead}}} {
		if _, err := service.ListTenants(context.Background(), actor); !errors.Is(err, domain.ErrForbidden) {
			t.Fatalf("actor=%+v error=%v", actor, err)
		}
	}
}

func TestCreateTenantNormalizesInput(t *testing.T) {
	store := &platformStore{}
	service := New(store, nil)
	actor := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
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
	service := New(store, nil, "app.example.com")
	actor := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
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
	actor := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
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
			if _, err := New(store, nil, test.shared...).CreateTenant(context.Background(), actor, domain.CreateTenant{Slug: "acme", Name: "Acme", Domain: test.domain, OwnerEmail: "owner@acme.test"}); err != nil {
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
	actor := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	_, err := New(store, nil, shared).CreateTenant(context.Background(), actor, domain.CreateTenant{Slug: "acme", Name: "Acme", OwnerEmail: "owner@acme.test"})
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || validation.Field != "domain" || store.creates != 0 {
		t.Fatalf("error=%v creates=%d", err, store.creates)
	}
}

func TestTenantNeedsThePlatformRoleAndACanonicalID(t *testing.T) {
	store := &platformStore{}
	service := New(store, nil)
	if _, err := service.Tenant(context.Background(), domain.Actor{PrincipalID: platformPrincipal}, "00000000-0000-0000-0000-000000000101"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("error without the platform role = %v", err)
	}
	actor := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	if _, err := service.Tenant(context.Background(), actor, "not-a-uuid"); err == nil || store.read != "" {
		t.Fatalf("invalid ID read %q: %v", store.read, err)
	}
	if tenant, err := service.Tenant(context.Background(), actor, "00000000-0000-0000-0000-000000000101"); err != nil || tenant.ID != store.read {
		t.Fatalf("tenant = %+v %v", tenant, err)
	}
}

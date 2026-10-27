package service

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

func directoryAccess(role domain.OrganizationRole) domain.OrganizationAccess {
	return domain.OrganizationAccess{Organization: domain.Organization{ID: testOrganization, TenantID: testTenant, Slug: "main"}, Role: role}
}

func TestDirectoryRefusesWithoutTouchingTheStore(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		call func(*Service) error
	}{
		{"memberships for a tenant member", func(s *Service) error {
			_, err := s.ListTenantMemberships(ctx, tenantMember())
			return err
		}},
		{"account for a tenant member", func(s *Service) error {
			_, err := s.Account(ctx, tenantMember(), testUser)
			return err
		}},
		{"account teams for a tenant member", func(s *Service) error {
			_, err := s.ListAccountTeams(ctx, tenantMember(), testUser)
			return err
		}},
		{"requeue for a tenant member", func(s *Service) error {
			return s.RequeueAccessEmail(ctx, tenantMember(), testUser)
		}},
		{"organization events for an organization member", func(s *Service) error {
			_, err := s.ListOrganizationEvents(ctx, tenantMember(), directoryAccess(domain.OrganizationRoleMember), 10)
			return err
		}},
		{"candidate lookup for an organization member", func(s *Service) error {
			_, err := s.FindOrganizationCandidate(ctx, tenantMember(), directoryAccess(domain.OrganizationRoleMember), "a@example.test")
			return err
		}},
		{"owners of another tenant's organization", func(s *Service) error {
			access := directoryAccess(domain.OrganizationRoleMember)
			access.Organization.TenantID = testOrganization
			_, err := s.ListOrganizationOwners(ctx, tenantMember(), access)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &recordingStore{}
			if err := tt.call(New(store)); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("error=%v, want forbidden", err)
			}
			if store.calls != 0 {
				t.Fatalf("store was called %d times", store.calls)
			}
		})
	}
}

// The lookup normalizes the address and returns no more than the name,
// address, and status, so an organization manager learns nothing else about
// an account.
func TestFindOrganizationCandidateReturnsOnlyIdentity(t *testing.T) {
	store := &recordingStore{account: domain.Account{TenantID: testTenant, UserID: testUser, Email: "ada@example.test", DisplayName: "Ada", Status: domain.StatusActive, TenantRole: domain.TenantRoleOwner, FirstLoginCompleted: true, AccessEmail: domain.AccessEmailSent}}
	got, err := New(store).FindOrganizationCandidate(context.Background(), tenantMember(), directoryAccess(domain.OrganizationRoleAdmin), "  Ada@Example.TEST ")
	if err != nil {
		t.Fatal(err)
	}
	if store.email != "ada@example.test" || store.listTenant != testTenant {
		t.Fatalf("lookup tenant=%q email=%q", store.listTenant, store.email)
	}
	want := domain.Account{TenantID: testTenant, UserID: testUser, Email: "ada@example.test", DisplayName: "Ada", Status: domain.StatusActive}
	if got != want {
		t.Fatalf("candidate=%+v, want %+v", got, want)
	}
}

func TestFindOrganizationCandidateRejectsAnInvalidAddress(t *testing.T) {
	store := &recordingStore{}
	_, err := New(store).FindOrganizationCandidate(context.Background(), tenantMember(), directoryAccess(domain.OrganizationRoleAdmin), "not an address")
	var validation *domain.ValidationError
	if !errors.As(err, &validation) || store.calls != 0 {
		t.Fatalf("error=%v calls=%d", err, store.calls)
	}
}

func TestAccountFindsOneAccountOrReportsNotFound(t *testing.T) {
	other := "00000000-0000-0000-0000-000000000104"
	store := &recordingStore{accounts: []domain.Account{{UserID: other}, {UserID: testUser, Email: "ada@example.test"}}}
	got, err := New(store).Account(context.Background(), tenantOwner(), testUser)
	if err != nil || got.Email != "ada@example.test" {
		t.Fatalf("account=%+v err=%v", got, err)
	}
	if _, err := New(store).Account(context.Background(), tenantOwner(), "00000000-0000-0000-0000-000000000105"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing account error=%v", err)
	}
	if _, err := New(&recordingStore{}).Account(context.Background(), tenantOwner(), "not-a-uuid"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("malformed identifier error=%v", err)
	}
}

func TestOrganizationEventsClampTheLimit(t *testing.T) {
	store := &recordingStore{}
	if _, err := New(store).ListOrganizationEvents(context.Background(), tenantMember(), directoryAccess(domain.OrganizationRoleAdmin), 10_000); err != nil {
		t.Fatal(err)
	}
	if store.eventLimit != maxAuditEvents || store.listOrg != testOrganization {
		t.Fatalf("limit=%d organization=%q", store.eventLimit, store.listOrg)
	}
}

func TestCanRequeueAccessEmail(t *testing.T) {
	tests := []struct {
		name    string
		account domain.Account
		want    bool
	}{
		{"failed delivery", domain.Account{Status: domain.StatusActive, AccessEmail: domain.AccessEmailFailed}, true},
		{"sent, never signed in", domain.Account{Status: domain.StatusActive, AccessEmail: domain.AccessEmailSent}, true},
		{"purged, never signed in", domain.Account{Status: domain.StatusActive, AccessEmail: domain.AccessEmailNotQueued}, true},
		{"already signed in", domain.Account{Status: domain.StatusActive, AccessEmail: domain.AccessEmailFailed, FirstLoginCompleted: true}, false},
		{"delivery under way", domain.Account{Status: domain.StatusActive, AccessEmail: domain.AccessEmailProcessing}, false},
		{"waiting in the queue", domain.Account{Status: domain.StatusActive, AccessEmail: domain.AccessEmailPending}, false},
		{"suspended account", domain.Account{Status: domain.StatusSuspended, AccessEmail: domain.AccessEmailFailed}, false},
	}
	for _, tt := range tests {
		if got := domain.CanRequeueAccessEmail(tt.account); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestListOwnTeamsReadsTheActorsOwnTeams(t *testing.T) {
	store := &recordingStore{}
	if _, err := New(store).ListOwnTeams(context.Background(), tenantMember()); err != nil {
		t.Fatal(err)
	}
	if store.listTenant != testTenant || store.listUser != testUser {
		t.Fatalf("tenant=%q user=%q", store.listTenant, store.listUser)
	}
	if _, err := New(&recordingStore{}).ListOwnTeams(context.Background(), domain.Actor{TenantID: testTenant, UserID: "bad"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("malformed actor error=%v", err)
	}
}

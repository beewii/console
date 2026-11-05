package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

func tenantOwner() domain.Actor {
	return domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleOwner}
}
func tenantMember() domain.Actor {
	return domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleMember}
}

// A refused permission must be decided before the store is reached, so a
// missing check can never be masked by a query that happens to return nothing.
func TestConsoleRefusesAMemberWithoutTouchingTheStore(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		call func(*Service, domain.Actor) error
	}{
		{name: "list organizations", call: func(s *Service, a domain.Actor) error {
			_, err := s.ListTenantOrganizations(ctx, a)
			return err
		}},
		{name: "list accounts", call: func(s *Service, a domain.Actor) error {
			_, err := s.ListTenantAccounts(ctx, a)
			return err
		}},
		{name: "list audit events", call: func(s *Service, a domain.Actor) error {
			_, err := s.ListAuditEvents(ctx, a, 10)
			return err
		}},
		{name: "create organization", call: func(s *Service, a domain.Actor) error {
			_, err := s.CreateOrganization(ctx, a, "main", "Main")
			return err
		}},
		{name: "set organization status", call: func(s *Service, a domain.Actor) error {
			_, err := s.SetOrganizationStatus(ctx, a, "main", domain.StatusSuspended)
			return err
		}},
		{name: "list organization members", call: func(s *Service, a domain.Actor) error {
			_, _, err := s.ListTenantOrganizationMembers(ctx, a, "main")
			return err
		}},
		{name: "set organization membership", call: func(s *Service, a domain.Actor) error {
			_, err := s.SetTenantOrganizationMembership(ctx, a, "main", testUser, domain.OrganizationRoleMember, domain.StatusActive)
			return err
		}},
		{name: "set account status", call: func(s *Service, a domain.Actor) error {
			_, err := s.SetAccountStatus(ctx, a, testUser, domain.StatusSuspended)
			return err
		}},
		{name: "set account tenant role", call: func(s *Service, a domain.Actor) error {
			_, err := s.SetAccountTenantRole(ctx, a, testUser, domain.TenantRoleOwner)
			return err
		}},
		{name: "read tenant settings", call: func(s *Service, a domain.Actor) error {
			_, err := s.TenantSettings(ctx, a)
			return err
		}},
		{name: "update tenant record", call: func(s *Service, a domain.Actor) error {
			return s.UpdateTenantRecord(ctx, a, domain.Record{Name: "Renamed"})
		}},
		{name: "designate contact", call: func(s *Service, a domain.Actor) error {
			return s.DesignateContact(ctx, a, domain.NewContact{Email: "a@example.test", Functions: []string{domain.ContactTechnical}})
		}},
		{name: "set contact functions", call: func(s *Service, a domain.Actor) error {
			return s.SetContactFunctions(ctx, a, testUser, nil)
		}},
		{name: "update account identity", call: func(s *Service, a domain.Actor) error {
			return s.UpdateAccountIdentity(ctx, a, testUser, domain.AccountIdentity{Email: "a@example.test"})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &recordingStore{}
			if err := tt.call(New(store), tenantMember()); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("error=%v, want forbidden", err)
			}
			if store.calls != 0 {
				t.Fatalf("store was called %d times", store.calls)
			}
		})
	}
}

// A tenant role the vocabulary does not recognize holds nothing, so a value
// that escaped the database check constraint still fails closed.
func TestUnknownTenantRoleGrantsNothing(t *testing.T) {
	store := &recordingStore{}
	actor := domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: "superuser"}
	if _, err := New(store).ListTenantOrganizations(context.Background(), actor); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("error=%v, want forbidden", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
}

func TestTenantOwnerReachesEveryConsoleRead(t *testing.T) {
	ctx := context.Background()
	store := &recordingStore{}
	service := New(store)
	if _, err := service.ListTenantOrganizations(ctx, tenantOwner()); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ListTenantAccounts(ctx, tenantOwner()); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ListAuditEvents(ctx, tenantOwner(), 0); err != nil {
		t.Fatal(err)
	}
	if store.eventLimit != maxAuditEvents {
		t.Fatalf("event limit=%d, want %d", store.eventLimit, maxAuditEvents)
	}
	if _, err := service.ListAuditEvents(ctx, tenantOwner(), maxAuditEvents*10); err != nil {
		t.Fatal(err)
	}
	if store.eventLimit != maxAuditEvents {
		t.Fatalf("unclamped event limit=%d", store.eventLimit)
	}
}

func TestCreateAccountNormalizesEmailAndRejectsHeaderInjection(t *testing.T) {
	store := &recordingStore{}
	service := New(store)
	account, err := service.CreateAccount(context.Background(), tenantOwner(), " OWNER@Example.COM ", domain.TenantRoleOwner)
	if err != nil {
		t.Fatal(err)
	}
	if account.Email != "owner@example.com" {
		t.Fatalf("email=%q", account.Email)
	}
	if _, err := service.CreateAccount(context.Background(), tenantOwner(), "owner@example.com\r\nBcc:x@example.com", domain.TenantRoleMember); err == nil {
		t.Fatal("header-injection email was accepted")
	}
}

// The tenant console owns ownership changes, so it always passes ManageOwners.
func TestTenantConsoleMembershipCarriesOwnershipAuthority(t *testing.T) {
	store := &recordingStore{}
	if _, err := New(store).SetTenantOrganizationMembership(context.Background(), tenantOwner(), "main", testUser, domain.OrganizationRoleOwner, domain.StatusActive); err != nil {
		t.Fatal(err)
	}
	if !store.change.ManageOwners || store.change.Membership.Role != domain.OrganizationRoleOwner {
		t.Fatalf("change=%+v", store.change)
	}
	if store.actor.UserID != testUser {
		t.Fatalf("actor=%+v", store.actor)
	}
}

func organizationAccess(role domain.OrganizationRole) domain.OrganizationAccess {
	return domain.OrganizationAccess{
		Organization: domain.Organization{ID: testOrganization, TenantID: testTenant, Slug: "main", Name: "Main", Status: domain.StatusActive},
		Role:         role,
	}
}

func TestOrganizationMemberCannotManageMembers(t *testing.T) {
	store := &recordingStore{}
	service := New(store)
	access := organizationAccess(domain.OrganizationRoleMember)
	if _, err := service.ListOrganizationMembers(context.Background(), tenantOwner(), access); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("list error=%v, want forbidden", err)
	}
	if _, err := service.SetOrganizationMembership(context.Background(), tenantOwner(), access, testUser, domain.OrganizationRoleMember, domain.StatusActive); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("set error=%v, want forbidden", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
}

// An organization admin manages ordinary members but never ownership, and the
// store is told so rather than being asked to trust the request.
func TestOrganizationAdminCannotGrantOwnership(t *testing.T) {
	ctx := context.Background()
	store := &recordingStore{}
	service := New(store)
	access := organizationAccess(domain.OrganizationRoleAdmin)

	if _, err := service.SetOrganizationMembership(ctx, tenantMember(), access, testUser, domain.OrganizationRoleOwner, domain.StatusActive); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("grant ownership error=%v, want forbidden", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
	if _, err := service.SetOrganizationMembership(ctx, tenantMember(), access, testUser, domain.OrganizationRoleMember, domain.StatusActive); err != nil {
		t.Fatal(err)
	}
	if store.change.ManageOwners {
		t.Fatal("an organization admin was given ownership authority")
	}
}

func TestOrganizationOwnerKeepsOwnershipAuthority(t *testing.T) {
	store := &recordingStore{}
	access := organizationAccess(domain.OrganizationRoleOwner)
	if _, err := New(store).SetOrganizationMembership(context.Background(), tenantMember(), access, testUser, domain.OrganizationRoleOwner, domain.StatusActive); err != nil {
		t.Fatal(err)
	}
	if !store.change.ManageOwners {
		t.Fatal("an organization owner lost ownership authority")
	}
}

// An access value from another tenant must never authorize anything, even when
// its role would otherwise permit the operation.
func TestOrganizationAccessFromAnotherTenantIsRefused(t *testing.T) {
	store := &recordingStore{}
	access := organizationAccess(domain.OrganizationRoleOwner)
	access.Organization.TenantID = "00000000-0000-0000-0000-000000000201"
	if _, err := New(store).ListOrganizationMembers(context.Background(), tenantOwner(), access); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("error=%v, want forbidden", err)
	}
	if store.calls != 0 {
		t.Fatalf("store was called %d times", store.calls)
	}
}

func TestLastOwnerSentinelSurvivesWrapping(t *testing.T) {
	ctx := context.Background()
	service := New(&recordingStore{err: domain.ErrLastOwner})
	if _, err := service.SetAccountTenantRole(ctx, tenantOwner(), testUser, domain.TenantRoleMember); !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("tenant role error=%v", err)
	}
	if _, err := service.SetTenantOrganizationMembership(ctx, tenantOwner(), "main", testUser, domain.OrganizationRoleMember, domain.StatusActive); !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("membership error=%v", err)
	}
}

func TestUpdateTenantRecordNormalizesAndValidates(t *testing.T) {
	ctx := context.Background()
	owner := domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleOwner}
	store := &recordingStore{}
	service := New(store)
	if err := service.UpdateTenantRecord(ctx, owner, domain.Record{Name: "  Renamed  ", LegalName: " Acme SAS ", Country: "fr", RegistrationNumber: " 123 "}); err != nil {
		t.Fatal(err)
	}
	if want := (domain.Record{Name: "Renamed", LegalName: "Acme SAS", Country: "FR", RegistrationNumber: "123"}); store.record != want || store.actor.TenantID != testTenant {
		t.Fatalf("record=%+v actor=%+v", store.record, store.actor)
	}
	calls := store.calls
	for field, record := range map[string]domain.Record{
		"name":                {Name: "bad\x00name"},
		"legal_name":          {Name: "A", LegalName: strings.Repeat("a", 201)},
		"country":             {Name: "A", Country: "FRA"},
		"registration_number": {Name: "A", RegistrationNumber: strings.Repeat("1", 65)},
	} {
		var validation *domain.ValidationError
		if err := service.UpdateTenantRecord(ctx, owner, record); !errors.As(err, &validation) || validation.Field != field {
			t.Fatalf("field=%s error=%v", field, err)
		}
	}
	for _, name := range []string{"", "   ", strings.Repeat("a", 201)} {
		var validation *domain.ValidationError
		if err := service.UpdateTenantRecord(ctx, owner, domain.Record{Name: name}); !errors.As(err, &validation) || validation.Field != "name" {
			t.Fatalf("name=%q error=%v", name, err)
		}
	}
	if store.calls != calls {
		t.Fatalf("an invalid record reached the store: %d calls", store.calls-calls)
	}
	settings, err := service.TenantSettings(ctx, owner)
	if err != nil || settings.Tenant.ID != testTenant || settings.Record.Reference != "BW-2026-00001" || len(settings.Domains) != 1 || store.listTenant != testTenant {
		t.Fatalf("settings=%+v %v", settings, err)
	}
	store.err = errors.New("store failed")
	if _, err := service.TenantSettings(ctx, owner); !errors.Is(err, store.err) {
		t.Fatalf("store failure lost: %v", err)
	}
}

func TestDesignateContactNormalizesAndNeedsAFunction(t *testing.T) {
	ctx := context.Background()
	owner := domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleOwner}
	store := &recordingStore{}
	service := New(store)
	err := service.DesignateContact(ctx, owner, domain.NewContact{Email: " DPO@Example.TEST ", DisplayName: " Ada ", Functions: []string{domain.ContactPrivacy, domain.ContactAdministrative}})
	if err != nil || store.contact.Email != "dpo@example.test" || store.contact.DisplayName != "Ada" || len(store.contact.Functions) != 2 || store.contact.Functions[0] != domain.ContactAdministrative {
		t.Fatalf("contact=%+v err=%v", store.contact, err)
	}
	calls := store.calls
	for field, contact := range map[string]domain.NewContact{
		"email":        {Email: "nope", Functions: []string{domain.ContactPrivacy}},
		"display_name": {Email: "a@example.test", DisplayName: strings.Repeat("a", 201), Functions: []string{domain.ContactPrivacy}},
		"functions":    {Email: "a@example.test"},
	} {
		var validation *domain.ValidationError
		if err := service.DesignateContact(ctx, owner, contact); !errors.As(err, &validation) || validation.Field != field {
			t.Fatalf("field=%s err=%v", field, err)
		}
	}
	var validation *domain.ValidationError
	if err := service.SetContactFunctions(ctx, owner, testUser, []string{"billing"}); !errors.As(err, &validation) || validation.Field != "functions" {
		t.Fatalf("unknown function: %v", err)
	}
	if store.calls != calls {
		t.Fatal("an invalid contact reached the store")
	}
	// No function withdraws a designation.
	if err := service.SetContactFunctions(ctx, owner, testUser, nil); err != nil || store.contactUser != testUser || len(store.contact.Functions) != 0 {
		t.Fatalf("withdraw: %+v %v", store.contact, err)
	}
}

func TestUpdateAccountIdentityRefusesOneself(t *testing.T) {
	ctx := context.Background()
	owner := domain.Actor{TenantID: testTenant, UserID: testUser, TenantRole: domain.TenantRoleOwner}
	store := &recordingStore{}
	service := New(store)
	if err := service.UpdateAccountIdentity(ctx, owner, testUser, domain.AccountIdentity{Email: "new@example.test"}); !errors.Is(err, domain.ErrForbidden) || store.calls != 0 {
		t.Fatalf("self: %v calls=%d", err, store.calls)
	}
	other := "00000000-0000-0000-0000-000000000999"
	if err := service.UpdateAccountIdentity(ctx, owner, other, domain.AccountIdentity{Email: " New@Example.TEST ", DisplayName: " Ada "}); err != nil {
		t.Fatal(err)
	}
	if store.contactUser != other || store.identity.Email != "new@example.test" || store.identity.DisplayName != "Ada" {
		t.Fatalf("user=%s identity=%+v", store.contactUser, store.identity)
	}
	var validation *domain.ValidationError
	if err := service.UpdateAccountIdentity(ctx, owner, other, domain.AccountIdentity{Email: "nope"}); !errors.As(err, &validation) || validation.Field != "email" {
		t.Fatalf("bad address: %v", err)
	}
}

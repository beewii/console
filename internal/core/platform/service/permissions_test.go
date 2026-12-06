package service

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/console/internal/core/platform/domain"
	"github.com/beewii/console/internal/core/platform/port/driven"
)

// refusingStore panics on any call: a refused act must not reach the store.
type refusingStore struct{ driven.Store }

func TestEveryActAsksForItsPermission(t *testing.T) {
	ctx := context.Background()
	acts := []struct {
		name       string
		permission domain.Permission
		call       func(*Service, domain.Actor) error
	}{
		{"ListTenants", domain.PermissionTenantsRead, func(s *Service, a domain.Actor) error { _, err := s.ListTenants(ctx, a); return err }},
		{"Tenant", domain.PermissionTenantsRead, func(s *Service, a domain.Actor) error { _, err := s.Tenant(ctx, a, recordTenant); return err }},
		{"TenantRecord", domain.PermissionTenantsRead, func(s *Service, a domain.Actor) error { _, err := s.TenantRecord(ctx, a, recordTenant); return err }},
		{"TenantDeletion", domain.PermissionTenantsRead, func(s *Service, a domain.Actor) error { _, err := s.TenantDeletion(ctx, a, recordTenant); return err }},
		{"TenantDomains", domain.PermissionTenantsRead, func(s *Service, a domain.Actor) error { _, err := s.TenantDomains(ctx, a, recordTenant); return err }},
		{"TenantEvents", domain.PermissionTenantsRead, func(s *Service, a domain.Actor) error { _, err := s.TenantEvents(ctx, a, recordTenant); return err }},
		{"AddressAvailable", domain.PermissionTenantsCreate, func(s *Service, a domain.Actor) error { _, err := s.AddressAvailable(ctx, a, "demo"); return err }},
		{"CreateTenant", domain.PermissionTenantsCreate, func(s *Service, a domain.Actor) error {
			_, err := s.CreateTenant(ctx, a, domain.CreateTenant{Slug: "demo", Name: "Demo", OwnerEmail: "owner@example.test"})
			return err
		}},
		{"UpdateRecord", domain.PermissionTenantsEdit, func(s *Service, a domain.Actor) error {
			return s.UpdateRecord(ctx, a, recordTenant, domain.Record{Name: "Demo"})
		}},
		{"SetTenantStatus", domain.PermissionTenantsSuspend, func(s *Service, a domain.Actor) error {
			return s.SetTenantStatus(ctx, a, recordTenant, domain.StatusSuspended)
		}},
		{"ScheduleTenantDeletion", domain.PermissionTenantsDelete, func(s *Service, a domain.Actor) error {
			return s.ScheduleTenantDeletion(ctx, a, recordTenant, 0)
		}},
		{"CancelTenantDeletion", domain.PermissionTenantsDelete, func(s *Service, a domain.Actor) error { return s.CancelTenantDeletion(ctx, a, recordTenant) }},
		{"SetDomainStatus", domain.PermissionDomainsManage, func(s *Service, a domain.Actor) error {
			return s.SetDomainStatus(ctx, a, recordTenant, "demo.example.test", domain.StatusSuspended)
		}},
		{"Contacts", domain.PermissionContactsRead, func(s *Service, a domain.Actor) error { _, err := s.Contacts(ctx, a, recordTenant); return err }},
		{"AddContact", domain.PermissionContactsManage, func(s *Service, a domain.Actor) error {
			return s.AddContact(ctx, a, recordTenant, domain.NewContact{Email: "a@example.test", Functions: []string{domain.ContactPrivacy}})
		}},
		{"SetContactFunctions", domain.PermissionContactsManage, func(s *Service, a domain.Actor) error {
			return s.SetContactFunctions(ctx, a, recordTenant, contactUser, nil)
		}},
		{"CorrectContact", domain.PermissionContactsManage, func(s *Service, a domain.Actor) error {
			return s.CorrectContact(ctx, a, recordTenant, contactUser, "a@example.test", "")
		}},
		{"SetContactStatus", domain.PermissionContactsManage, func(s *Service, a domain.Actor) error {
			return s.SetContactStatus(ctx, a, recordTenant, contactUser, domain.StatusSuspended)
		}},
		{"RequeueContactEmail", domain.PermissionContactsManage, func(s *Service, a domain.Actor) error {
			return s.RequeueContactEmail(ctx, a, recordTenant, contactUser)
		}},
		{"Team", domain.PermissionTeamRead, func(s *Service, a domain.Actor) error { _, err := s.Team(ctx, a); return err }},
		{"TeamEvents", domain.PermissionTeamRead, func(s *Service, a domain.Actor) error { _, err := s.TeamEvents(ctx, a); return err }},
		{"AddMember", domain.PermissionTeamManage, func(s *Service, a domain.Actor) error {
			return s.AddMember(ctx, a, "a@example.test", domain.RoleOperator)
		}},
		{"ChangeMemberRole", domain.PermissionTeamManage, func(s *Service, a domain.Actor) error {
			return s.ChangeMemberRole(ctx, a, teamMember, domain.RoleOperator)
		}},
		{"RevokeMember", domain.PermissionTeamManage, func(s *Service, a domain.Actor) error {
			return s.RevokeMember(ctx, a, teamMember, "a@example.test")
		}},
		{"AuditEvents", domain.PermissionAuditRead, func(s *Service, a domain.Actor) error {
			_, err := s.AuditEvents(ctx, a, domain.AuditFilter{}, 1)
			return err
		}},
		{"AuditExport", domain.PermissionAuditRead, func(s *Service, a domain.Actor) error {
			_, err := s.AuditExport(ctx, a, domain.AuditFilter{})
			return err
		}},
		{"AuditActors", domain.PermissionAuditRead, func(s *Service, a domain.Actor) error { _, err := s.AuditActors(ctx, a); return err }},
		{"RoleMatrix", domain.PermissionTeamRead, func(s *Service, a domain.Actor) error { _, err := s.RoleMatrix(ctx, a); return err }},
		{"CreateRole", domain.PermissionRolesManage, func(s *Service, a domain.Actor) error {
			_, err := s.CreateRole(ctx, a, "Support", "")
			return err
		}},
		{"UpdateRole", domain.PermissionRolesManage, func(s *Service, a domain.Actor) error {
			return s.UpdateRole(ctx, a, "custom:"+customRoleID, 0, "Support", "")
		}},
		{"DeleteRole", domain.PermissionRolesManage, func(s *Service, a domain.Actor) error { return s.DeleteRole(ctx, a, "custom:"+customRoleID) }},
		{"SetRolePermission", domain.PermissionRolesManage, func(s *Service, a domain.Actor) error {
			return s.SetRolePermission(ctx, a, "custom:"+customRoleID, domain.PermissionRolesManage, false)
		}},
		{"AddOwner", domain.PermissionOwnersAdd, func(s *Service, a domain.Actor) error {
			return s.AddOwner(ctx, a, recordTenant, domain.NewContact{Email: "a@example.test"})
		}},
	}
	for _, act := range acts {
		t.Run(act.name, func(t *testing.T) {
			var others []domain.Permission
			for _, permission := range domain.Permissions() {
				if permission != act.permission {
					others = append(others, permission)
				}
			}
			refused := domain.Actor{PrincipalID: platformPrincipal, Permissions: others}
			if err := act.call(New(refusingStore{}, heldRoles{}), refused); !errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("without %s: %v", act.permission, err)
			}
			allowed := domain.Actor{PrincipalID: platformPrincipal, Permissions: []domain.Permission{act.permission}}
			if err := act.call(New(&platformStore{}, heldRoles{}), allowed); errors.Is(err, domain.ErrForbidden) {
				t.Fatalf("with %s: %v", act.permission, err)
			}
		})
	}
}

func TestAuthorizeNeedsACanonicalPrincipal(t *testing.T) {
	actor := domain.Actor{PrincipalID: "NOT-CANONICAL", Permissions: domain.Permissions()}
	if err := domain.Authorize(actor, domain.PermissionTenantsRead); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("Authorize: %v", err)
	}
}

package service

import (
	"context"
	"fmt"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

// ListTenantMemberships returns who holds which role in every organization,
// for a tenant owner reviewing access.
func (s *Service) ListTenantMemberships(ctx context.Context, actor domain.Actor) ([]domain.OrganizationMembership, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageOrganizations)
	if err != nil {
		return nil, err
	}
	result, err := s.store.ListTenantMemberships(ctx, actor.TenantID)
	if err != nil {
		return nil, fmt.Errorf("list tenant memberships: %w", err)
	}
	return result, nil
}

// Account returns one account of the tenant, or ErrNotFound.
func (s *Service) Account(ctx context.Context, actor domain.Actor, userID string) (domain.Account, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageAccounts)
	if err != nil {
		return domain.Account{}, err
	}
	if userID, err = domain.NormalizeID("user_id", userID); err != nil {
		return domain.Account{}, domain.ErrNotFound
	}
	accounts, err := s.store.ListTenantAccounts(ctx, actor.TenantID)
	if err != nil {
		return domain.Account{}, fmt.Errorf("list tenant accounts: %w", err)
	}
	for _, account := range accounts {
		if account.UserID == userID {
			return account, nil
		}
	}
	return domain.Account{}, domain.ErrNotFound
}

func (s *Service) ListAccountTeams(ctx context.Context, actor domain.Actor, userID string) ([]domain.AccountTeam, error) {
	actor, err := authorizeTenant(actor, domain.PermissionManageAccounts)
	if err != nil {
		return nil, err
	}
	if userID, err = domain.NormalizeID("user_id", userID); err != nil {
		return nil, domain.ErrNotFound
	}
	result, err := s.store.ListAccountTeams(ctx, actor.TenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("list account teams: %w", err)
	}
	return result, nil
}

// ListOrganizationOwners names who manages an organization. Any member may
// read it, so a member knows whom to ask for access; addresses stay hidden.
func (s *Service) ListOrganizationOwners(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess) ([]domain.Person, error) {
	tenantID, _, err := normalizeSubject(actor.TenantID, actor.UserID)
	if err != nil || access.Organization.TenantID != tenantID {
		return nil, domain.ErrForbidden
	}
	result, err := s.store.ListOrganizationOwners(ctx, tenantID, access.Organization.ID)
	if err != nil {
		return nil, fmt.Errorf("list organization owners: %w", err)
	}
	return result, nil
}

// ListOrganizationEvents is the audit trail of one organization for the
// people who manage its members.
func (s *Service) ListOrganizationEvents(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, limit int) ([]domain.Event, error) {
	actor, err := authorizeOrganization(actor, access, domain.PermissionManageOrganizationMembers)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxAuditEvents {
		limit = maxAuditEvents
	}
	result, err := s.store.ListOrganizationEvents(ctx, actor.TenantID, access.Organization.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("list organization events: %w", err)
	}
	return result, nil
}

// FindOrganizationCandidate looks up the tenant account with exactly this
// address, so an organization manager can add a colleague without being able
// to list the tenant's accounts. Only the name, address, and status return.
func (s *Service) FindOrganizationCandidate(ctx context.Context, actor domain.Actor, access domain.OrganizationAccess, email string) (domain.Account, error) {
	actor, err := authorizeOrganization(actor, access, domain.PermissionManageOrganizationMembers)
	if err != nil {
		return domain.Account{}, err
	}
	if email, err = domain.NormalizeEmail(email); err != nil {
		return domain.Account{}, err
	}
	account, err := s.store.FindAccountByEmail(ctx, actor.TenantID, email)
	if err != nil {
		return domain.Account{}, fmt.Errorf("find account by email: %w", err)
	}
	return domain.Account{TenantID: account.TenantID, UserID: account.UserID, Email: account.Email, DisplayName: account.DisplayName, Status: account.Status}, nil
}

// RequeueAccessEmail sends an account's access email again. The store checks
// domain.CanRequeueAccessEmail under its lock. It writes no audit record: a
// tenancy event about an account is published to the applications as a member
// change, and a retried delivery changes nothing they hold.
func (s *Service) RequeueAccessEmail(ctx context.Context, actor domain.Actor, userID string) error {
	actor, err := authorizeTenant(actor, domain.PermissionManageAccounts)
	if err != nil {
		return err
	}
	if userID, err = domain.NormalizeID("user_id", userID); err != nil {
		return domain.ErrNotFound
	}
	if err := s.store.RequeueAccessEmail(ctx, actor, userID); err != nil {
		return fmt.Errorf("requeue access email: %w", err)
	}
	return nil
}

// ListOwnTeams returns the viewer's own team memberships; reading one's own
// access needs no permission.
func (s *Service) ListOwnTeams(ctx context.Context, actor domain.Actor) ([]domain.AccountTeam, error) {
	tenantID, userID, err := normalizeSubject(actor.TenantID, actor.UserID)
	if err != nil {
		return nil, domain.ErrForbidden
	}
	result, err := s.store.ListAccountTeams(ctx, tenantID, userID)
	if err != nil {
		return nil, fmt.Errorf("list own teams: %w", err)
	}
	return result, nil
}

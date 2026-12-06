package httpadapter

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/access"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	authservice "github.com/beewii/console/internal/core/auth/service"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

const (
	httpTenantID      = "00000000-0000-0000-0000-000000000101"
	otherHTTPTenantID = "00000000-0000-0000-0000-000000000201"
	httpUserID        = "00000000-0000-0000-0000-000000000103"
)

type fakeReadiness struct{ err error }

func (f fakeReadiness) Ping(context.Context) error { return f.err }

var demoFollowUp = platformdomain.FollowUp{ActiveUsers: 5, SuspendedUsers: 1, NeverSignedInUsers: 2, Organizations: 3, LastSignInAt: time.Date(2026, 3, 2, 10, 30, 0, 0, time.UTC)}

type fakePlatform struct{}

func (fakePlatform) ListTenants(context.Context, platformdomain.Actor) ([]platformdomain.Tenant, error) {
	return []platformdomain.Tenant{{ID: httpTenantID, Name: "Demo", Slug: "demo", Reference: "BW-2026-00001", Status: platformdomain.StatusActive, FollowUp: demoFollowUp}}, nil
}
func (fakePlatform) Tenant(_ context.Context, _ platformdomain.Actor, tenantID string) (platformdomain.Tenant, error) {
	if tenantID != httpTenantID {
		return platformdomain.Tenant{}, platformdomain.ErrNotFound
	}
	return platformdomain.Tenant{ID: httpTenantID, Name: "Demo", Slug: "demo", Domain: "demo.localhost", Reference: "BW-2026-00001", Status: platformdomain.StatusActive, OwnerEmailStatus: "failed", OwnerState: platformdomain.OwnerNeverSignedIn, FollowUp: demoFollowUp}, nil
}

func (fakePlatform) CreateTenant(context.Context, platformdomain.Actor, platformdomain.CreateTenant) (platformdomain.Tenant, error) {
	return platformdomain.Tenant{}, nil
}
func (fakePlatform) SetTenantStatus(context.Context, platformdomain.Actor, string, platformdomain.Status) error {
	return nil
}
func (fakePlatform) ScheduleTenantDeletion(context.Context, platformdomain.Actor, string, time.Duration) error {
	return nil
}
func (fakePlatform) CancelTenantDeletion(context.Context, platformdomain.Actor, string) error {
	return nil
}
func (fakePlatform) TenantDeletion(context.Context, platformdomain.Actor, string) (platformdomain.Deletion, error) {
	return platformdomain.Deletion{}, nil
}
func (fakePlatform) TenantRecord(context.Context, platformdomain.Actor, string) (platformdomain.Record, error) {
	return platformdomain.Record{Reference: "BW-2026-00001", Name: "Demo", LegalName: "Demo SAS", Country: "FR", ExternalReference: "CRM-42"}, nil
}
func (fakePlatform) UpdateRecord(context.Context, platformdomain.Actor, string, platformdomain.Record) error {
	return nil
}
func (fakePlatform) SetDomainStatus(context.Context, platformdomain.Actor, string, string, platformdomain.Status) error {
	return nil
}
func (fakePlatform) TenantDomains(context.Context, platformdomain.Actor, string) ([]platformdomain.Domain, error) {
	return []platformdomain.Domain{{Hostname: "demo.localhost", Status: platformdomain.StatusActive}}, nil
}
func (fakePlatform) TenantEvents(context.Context, platformdomain.Actor, string) ([]platformdomain.Event, error) {
	return []platformdomain.Event{{Action: "tenant.created", SubjectID: httpTenantID}}, nil
}
func (fakePlatform) AddressAvailable(_ context.Context, _ platformdomain.Actor, slug string) (bool, error) {
	if strings.TrimSpace(slug) == "-" {
		return false, &platformdomain.ValidationError{Field: "slug", Message: "invalid"}
	}
	return slug != "demo", nil
}
func (fakePlatform) Contacts(context.Context, platformdomain.Actor, string) ([]platformdomain.Contact, error) {
	return []platformdomain.Contact{
		{UserID: httpUserID, Email: "owner@example.test", DisplayName: "Ada Owner", Owner: true, Status: platformdomain.StatusActive, AccessEmail: "failed"},
		{UserID: "00000000-0000-0000-0000-000000000777", Email: "dpo@example.test", Functions: []string{platformdomain.ContactPrivacy}, Status: platformdomain.StatusActive, SignedIn: true, FirstSignInAt: time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC), LastSignInAt: time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC), AccessEmail: "sent"},
	}, nil
}
func (fakePlatform) AddContact(context.Context, platformdomain.Actor, string, platformdomain.NewContact) error {
	return nil
}
func (fakePlatform) AddOwner(context.Context, platformdomain.Actor, string, platformdomain.NewContact) error {
	return nil
}
func (fakePlatform) SetContactFunctions(context.Context, platformdomain.Actor, string, string, []string) error {
	return nil
}
func (fakePlatform) CorrectContact(context.Context, platformdomain.Actor, string, string, string, string) error {
	return nil
}
func (fakePlatform) SetContactStatus(context.Context, platformdomain.Actor, string, string, platformdomain.Status) error {
	return nil
}
func (fakePlatform) RequeueContactEmail(context.Context, platformdomain.Actor, string, string) error {
	return nil
}

// The fake team holds a console operator and an administrator declared by
// the identity provider, whose grant is read-only.
const (
	httpMemberID = "00000000-0000-0000-0000-000000000501"
	httpIdPAdmin = "00000000-0000-0000-0000-000000000502"
)

func (fakePlatform) Team(context.Context, platformdomain.Actor) ([]platformdomain.Member, error) {
	return []platformdomain.Member{
		{PrincipalID: httpIdPAdmin, Email: "root@example.com", Grants: []platformdomain.Grant{{Source: platformdomain.SourceIdP, Role: platformdomain.RoleAdmin}}, LastSignInAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)},
		{PrincipalID: httpMemberID, Email: "operator@example.com", Pending: true, Grants: []platformdomain.Grant{{Source: platformdomain.SourceConsole, Role: platformdomain.RoleOperator, GrantedBy: "root@example.com", GrantedAt: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)}}},
	}, nil
}
func (fakePlatform) TeamEvents(context.Context, platformdomain.Actor) ([]platformdomain.TeamEvent, error) {
	return []platformdomain.TeamEvent{{Action: platformdomain.ActionMemberGranted, Actor: "root@example.com", Subject: "operator@example.com", OccurredAt: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)}}, nil
}

// httpCustomRole is the custom role the fake platform defines.
const httpCustomRole = "00000000-0000-0000-0000-000000000601"

// AssignableRoles gives a team manager both built-in roles and the custom
// one, and an actor holding only some of the catalog the operator role.
func (fakePlatform) AssignableRoles(_ context.Context, actor platformdomain.Actor) ([]platformdomain.AssignableRole, error) {
	switch {
	case !actor.Can(platformdomain.PermissionTeamManage):
		return nil, nil
	case len(actor.Permissions) == len(platformdomain.Permissions()):
		return []platformdomain.AssignableRole{{Ref: platformdomain.RoleAdmin}, {Ref: platformdomain.RoleOperator}, {Ref: "custom:" + httpCustomRole, Name: "Support desk", Version: 2}}, nil
	}
	return []platformdomain.AssignableRole{{Ref: platformdomain.RoleOperator}}, nil
}

// RoleMatrix shows the built-in roles and a custom one that grants
// tenants.edit, and so tenants.read through it.
func (fakePlatform) RoleMatrix(_ context.Context, actor platformdomain.Actor) ([]platformdomain.RoleColumn, error) {
	if !actor.Can(platformdomain.PermissionTeamRead) {
		return nil, platformdomain.ErrForbidden
	}
	all := map[platformdomain.Permission]bool{}
	through := map[platformdomain.Permission][]platformdomain.Permission{}
	for _, permission := range platformdomain.Permissions() {
		all[permission], through[permission] = true, nil
	}
	support := platformdomain.CustomRole{ID: httpCustomRole, Name: "Support desk", Description: "Edits tenant records.", Version: 2, Members: 1, Permissions: []platformdomain.Permission{platformdomain.PermissionTenantsEdit}}
	return []platformdomain.RoleColumn{
		{Ref: platformdomain.RoleAdmin, Builtin: true, Explicit: all, Through: through},
		{Ref: platformdomain.RoleOperator, Builtin: true, Explicit: map[platformdomain.Permission]bool{platformdomain.PermissionTenantsRead: true}, Through: map[platformdomain.Permission][]platformdomain.Permission{platformdomain.PermissionTenantsRead: nil}},
		{Ref: support.Ref(), Name: support.Name, Role: support, Editable: actor.Can(platformdomain.PermissionRolesManage),
			Explicit: map[platformdomain.Permission]bool{platformdomain.PermissionTenantsEdit: true},
			Through:  map[platformdomain.Permission][]platformdomain.Permission{platformdomain.PermissionTenantsEdit: nil, platformdomain.PermissionTenantsRead: {platformdomain.PermissionTenantsEdit}},
			Settable: map[platformdomain.Permission]bool{platformdomain.PermissionTenantsEdit: true, platformdomain.PermissionTenantsRead: true, platformdomain.PermissionTeamRead: true}},
	}, nil
}
func (fakePlatform) CreateRole(context.Context, platformdomain.Actor, string, string) (platformdomain.CustomRole, error) {
	return platformdomain.CustomRole{}, nil
}
func (fakePlatform) UpdateRole(context.Context, platformdomain.Actor, string, int64, string, string) error {
	return nil
}
func (fakePlatform) DeleteRole(context.Context, platformdomain.Actor, string) error { return nil }
func (fakePlatform) SetRolePermission(context.Context, platformdomain.Actor, string, platformdomain.Permission, bool) error {
	return nil
}
func (fakePlatform) AddMember(context.Context, platformdomain.Actor, string, string) error {
	return nil
}
func (fakePlatform) ChangeMemberRole(context.Context, platformdomain.Actor, string, string) error {
	return nil
}
func (fakePlatform) RevokeMember(context.Context, platformdomain.Actor, string, string) error {
	return nil
}

type recordingPlatform struct {
	fakePlatform
	actor   platformdomain.Actor
	input   platformdomain.CreateTenant
	creates int
}

func (f *recordingPlatform) CreateTenant(
	_ context.Context,
	actor platformdomain.Actor,
	input platformdomain.CreateTenant,
) (platformdomain.Tenant, error) {
	f.actor = actor
	f.input = input
	f.creates++
	return platformdomain.Tenant{ID: httpTenantID}, nil
}

type fakeAuth struct {
	providers                                 []authdomain.Provider
	identity                                  authdomain.Identity
	resolveErr                                error
	startErr                                  error
	startTenant, startHostname, startProvider string
	continueResult                            authdomain.ProviderRedirect
	continueErr                               error
	continueStart                             string
	continueCalls                             int
	completeResult                            authdomain.SessionHandoff
	callback                                  authdomain.ProviderCallback
	handoff                                   authdomain.SessionHandoffRequest
	handoffToken                              string
	signOutURL                                string
	tenants                                   []authdomain.TenantAccess
	tenantsErr                                error
}

func (f *fakeAuth) Providers() []authdomain.Provider { return f.providers }
func (f *fakeAuth) StartTenantSignIn(_ context.Context, tenant, hostname, provider string) (string, string, error) {
	f.startTenant, f.startHostname, f.startProvider = tenant, hostname, provider
	if f.startErr != nil {
		return "", "", f.startErr
	}
	return "start-token", "tenant-binding", nil
}
func (f *fakeAuth) ContinueSignIn(_ context.Context, start string) (authdomain.ProviderRedirect, error) {
	f.continueStart = start
	f.continueCalls++
	return f.continueResult, f.continueErr
}
func (f *fakeAuth) CompleteProviderSignIn(_ context.Context, callback authdomain.ProviderCallback) (authdomain.SessionHandoff, error) {
	f.callback = callback
	return f.completeResult, nil
}
func (f *fakeAuth) CancelProviderSignIn(_ context.Context, callback authdomain.ProviderCallback) (string, error) {
	f.callback = callback
	return "demo.localhost", nil
}
func (f *fakeAuth) CompleteSessionHandoff(_ context.Context, handoff authdomain.SessionHandoffRequest) (string, error) {
	f.handoff = handoff
	if f.handoffToken == "" {
		return "", authservice.ErrInvalidHandoff
	}
	return f.handoffToken, nil
}
func (f *fakeAuth) ResolveHostSession(_ context.Context, hostname, tenant, token string) (authdomain.Identity, error) {
	if f.resolveErr != nil {
		return authdomain.Identity{}, f.resolveErr
	}
	if token != "valid" && token != f.handoffToken {
		return authdomain.Identity{}, authservice.ErrSessionNotFound
	}
	identity := f.identity
	if tenant != "" && identity.TenantID != tenant {
		return authdomain.Identity{}, authservice.ErrSessionNotFound
	}
	return identity, nil
}
func (f *fakeAuth) SignOutHost(context.Context, string, string, string) (string, error) {
	return f.signOutURL, nil
}

// fakeTenancy answers only for expectTenant and expectUser when they are set,
// so a handler that passes the wrong tenant or user gets an empty result rather
// than a silent pass.
type fakeTenancy struct {
	record              tenantdomain.Record
	recordErr           error
	contact             tenantdomain.NewContact
	contactUser         string
	identity            tenantdomain.AccountIdentity
	contactErr          error
	tenants             map[string]tenantdomain.Tenant
	organizations       []tenantdomain.Organization
	resolveOrganization tenantdomain.Organization
	membershipRole      tenantdomain.OrganizationRole
	organizationRoles   map[string]tenantdomain.OrganizationRole
	accounts            []tenantdomain.Account
	members             []tenantdomain.OrganizationMember
	events              []tenantdomain.Event
	memberships         []tenantdomain.OrganizationMembership
	accountTeams        []tenantdomain.AccountTeam
	owners              []tenantdomain.Person
	candidate           tenantdomain.Account
	candidateErr        error
	requeued            []string
	lastOwner           string
	expectTenant        string
	expectUser          string
	listErr, resolveErr error
	gotTenant, gotUser  string
	gotSlug             string
	gotActor            tenantdomain.Actor
	writes              int
	locales             []string
	localeErr           error
}

func (f *fakeTenancy) ResolveActiveTenantByHostname(_ context.Context, hostname string) (tenantdomain.Tenant, error) {
	tenant, ok := f.tenants[hostname]
	if !ok {
		return tenantdomain.Tenant{}, tenantdomain.ErrNotFound
	}
	return tenant, nil
}

// ListAccessibleOrganizations reports the role organizationRoles gives an
// organization slug, else membershipRole, member when unset.
func (f *fakeTenancy) ListAccessibleOrganizations(_ context.Context, tenantID, userID string) ([]tenantdomain.OrganizationAccess, error) {
	f.gotTenant, f.gotUser = tenantID, userID
	if f.listErr != nil {
		return nil, f.listErr
	}
	if !f.scopeMatches(tenantID, userID) {
		return nil, nil
	}
	role := f.membershipRole
	if role == "" {
		role = tenantdomain.OrganizationRoleMember
	}
	var result []tenantdomain.OrganizationAccess
	for _, organization := range f.organizations {
		access := tenantdomain.OrganizationAccess{Organization: organization, Role: role}
		if own, ok := f.organizationRoles[organization.Slug]; ok {
			access.Role = own
		}
		result = append(result, access)
	}
	return result, nil
}
func (f *fakeTenancy) ResolveAccessibleOrganization(_ context.Context, tenantID, userID, slug string) (tenantdomain.OrganizationAccess, error) {
	f.gotTenant, f.gotUser, f.gotSlug = tenantID, userID, slug
	if f.resolveErr != nil {
		return tenantdomain.OrganizationAccess{}, f.resolveErr
	}
	if !f.scopeMatches(tenantID, userID) || f.resolveOrganization.Slug != slug {
		return tenantdomain.OrganizationAccess{}, tenantdomain.ErrNotFound
	}
	return tenantdomain.OrganizationAccess{Organization: f.resolveOrganization, Role: f.membershipRole}, nil
}
func (f *fakeTenancy) scopeMatches(tenantID, userID string) bool {
	if f.expectTenant != "" && tenantID != f.expectTenant {
		return false
	}
	return f.expectUser == "" || userID == f.expectUser
}

// The console methods below stand in for the tenancy service. The handler is
// responsible for the route, the mode, and the permission it asks for; the
// service enforces the permission again, so these fakes never do.
func (f *fakeTenancy) ListTenantOrganizations(_ context.Context, actor tenantdomain.Actor) ([]tenantdomain.Organization, error) {
	f.gotActor = actor
	return f.organizations, f.listErr
}
func (f *fakeTenancy) ListTenantAccounts(_ context.Context, actor tenantdomain.Actor) ([]tenantdomain.Account, error) {
	f.gotActor = actor
	return f.accounts, f.listErr
}
func (f *fakeTenancy) ListAuditEvents(_ context.Context, actor tenantdomain.Actor, _ int) ([]tenantdomain.Event, error) {
	f.gotActor = actor
	return f.events, f.listErr
}
func (f *fakeTenancy) ListTenantOrganizationMembers(_ context.Context, actor tenantdomain.Actor, slug string) (tenantdomain.Organization, []tenantdomain.OrganizationMember, error) {
	f.gotActor, f.gotSlug = actor, slug
	if f.resolveOrganization.Slug != slug {
		return tenantdomain.Organization{}, nil, tenantdomain.ErrNotFound
	}
	return f.resolveOrganization, f.members, f.listErr
}
func (f *fakeTenancy) CreateOrganization(_ context.Context, actor tenantdomain.Actor, slug, name string) (tenantdomain.Organization, error) {
	f.gotActor, f.gotSlug, f.writes = actor, slug, f.writes+1
	return tenantdomain.Organization{TenantID: actor.TenantID, Slug: slug, Name: name, Status: tenantdomain.StatusActive}, f.resolveErr
}
func (f *fakeTenancy) SetOrganizationStatus(_ context.Context, actor tenantdomain.Actor, slug string, status tenantdomain.Status) (tenantdomain.Organization, error) {
	f.gotActor, f.gotSlug, f.writes = actor, slug, f.writes+1
	return tenantdomain.Organization{TenantID: actor.TenantID, Slug: slug, Status: status}, f.resolveErr
}
func (f *fakeTenancy) SetTenantOrganizationMembership(_ context.Context, actor tenantdomain.Actor, slug, userID string, role tenantdomain.OrganizationRole, status tenantdomain.Status) (tenantdomain.OrganizationMembership, error) {
	f.gotActor, f.gotSlug, f.writes = actor, slug, f.writes+1
	return tenantdomain.OrganizationMembership{TenantID: actor.TenantID, UserID: userID, Role: role, Status: status}, f.resolveErr
}
func (f *fakeTenancy) SetAccountStatus(_ context.Context, actor tenantdomain.Actor, userID string, status tenantdomain.Status) (tenantdomain.Account, error) {
	if userID == f.lastOwner {
		return tenantdomain.Account{}, tenantdomain.ErrLastOwner
	}
	f.gotActor, f.writes = actor, f.writes+1
	return tenantdomain.Account{TenantID: actor.TenantID, UserID: userID, Status: status}, f.resolveErr
}
func (f *fakeTenancy) SetAccountTenantRole(_ context.Context, actor tenantdomain.Actor, userID string, role tenantdomain.TenantRole) (tenantdomain.Account, error) {
	f.gotActor, f.writes = actor, f.writes+1
	return tenantdomain.Account{TenantID: actor.TenantID, UserID: userID, TenantRole: role}, f.resolveErr
}
func (f *fakeTenancy) ListOrganizationMembers(_ context.Context, actor tenantdomain.Actor, _ tenantdomain.OrganizationAccess) ([]tenantdomain.OrganizationMember, error) {
	f.gotActor = actor
	return f.members, f.listErr
}
func (f *fakeTenancy) SetOrganizationMembership(_ context.Context, actor tenantdomain.Actor, access tenantdomain.OrganizationAccess, userID string, role tenantdomain.OrganizationRole, status tenantdomain.Status) (tenantdomain.OrganizationMembership, error) {
	f.gotActor, f.writes = actor, f.writes+1
	return tenantdomain.OrganizationMembership{TenantID: actor.TenantID, OrganizationID: access.Organization.ID, UserID: userID, Role: role, Status: status}, f.resolveErr
}

func (f *fakeTenancy) ListTenantMemberships(_ context.Context, actor tenantdomain.Actor) ([]tenantdomain.OrganizationMembership, error) {
	f.gotActor = actor
	return f.memberships, f.listErr
}
func (f *fakeTenancy) Account(_ context.Context, actor tenantdomain.Actor, userID string) (tenantdomain.Account, error) {
	f.gotActor = actor
	for _, account := range f.accounts {
		if account.UserID == userID {
			return account, f.listErr
		}
	}
	return tenantdomain.Account{}, tenantdomain.ErrNotFound
}
func (f *fakeTenancy) ListAccountTeams(_ context.Context, actor tenantdomain.Actor, _ string) ([]tenantdomain.AccountTeam, error) {
	f.gotActor = actor
	return f.accountTeams, f.listErr
}
func (f *fakeTenancy) ListOwnTeams(_ context.Context, actor tenantdomain.Actor) ([]tenantdomain.AccountTeam, error) {
	f.gotActor = actor
	return f.accountTeams, f.listErr
}
func (f *fakeTenancy) ListOrganizationOwners(_ context.Context, actor tenantdomain.Actor, _ tenantdomain.OrganizationAccess) ([]tenantdomain.Person, error) {
	f.gotActor = actor
	return f.owners, f.listErr
}
func (f *fakeTenancy) ListOrganizationEvents(_ context.Context, actor tenantdomain.Actor, _ tenantdomain.OrganizationAccess, _ int) ([]tenantdomain.Event, error) {
	f.gotActor = actor
	return f.events, f.listErr
}
func (f *fakeTenancy) FindOrganizationCandidate(_ context.Context, actor tenantdomain.Actor, _ tenantdomain.OrganizationAccess, _ string) (tenantdomain.Account, error) {
	f.gotActor = actor
	return f.candidate, f.candidateErr
}
func (f *fakeTenancy) RequeueAccessEmail(_ context.Context, actor tenantdomain.Actor, userID string) error {
	f.gotActor, f.writes = actor, f.writes+1
	f.requeued = append(f.requeued, userID)
	return f.resolveErr
}

func (f *fakeTenancy) TenantSettings(_ context.Context, actor tenantdomain.Actor) (tenantdomain.Settings, error) {
	f.gotActor = actor
	return tenantdomain.Settings{
		Tenant:  tenantdomain.Tenant{ID: httpTenantID, Slug: "demo", Name: "Demo", Status: tenantdomain.StatusActive},
		Record:  tenantdomain.Record{Reference: "BW-2026-00001", Name: "Demo", LegalName: "Demo SAS", Country: "FR"},
		Domains: []tenantdomain.TenantDomain{{TenantID: httpTenantID, Hostname: "demo.localhost", Status: tenantdomain.StatusActive}},
		Contacts: []tenantdomain.Contact{
			{UserID: httpUserID, Email: "owner@example.test", DisplayName: "Ada Owner", TenantRole: tenantdomain.TenantRoleOwner, Status: tenantdomain.StatusActive},
			{UserID: "00000000-0000-0000-0000-000000000777", Email: "dpo@example.test", TenantRole: tenantdomain.TenantRoleMember, Functions: []string{tenantdomain.ContactPrivacy}, Status: tenantdomain.StatusActive},
		},
	}, nil
}
func (f *fakeTenancy) UpdateTenantRecord(_ context.Context, actor tenantdomain.Actor, record tenantdomain.Record) error {
	f.gotActor, f.record = actor, record
	return f.recordErr
}
func (f *fakeTenancy) DesignateContact(_ context.Context, actor tenantdomain.Actor, contact tenantdomain.NewContact) error {
	f.gotActor, f.contact = actor, contact
	return f.contactErr
}
func (f *fakeTenancy) SetContactFunctions(_ context.Context, actor tenantdomain.Actor, userID string, functions []string) error {
	f.gotActor, f.contactUser, f.contact.Functions = actor, userID, functions
	return f.contactErr
}
func (f *fakeTenancy) UpdateAccountIdentity(_ context.Context, actor tenantdomain.Actor, userID string, identity tenantdomain.AccountIdentity) error {
	f.gotActor, f.contactUser, f.identity = actor, userID, identity
	return f.contactErr
}
func (f *fakeTenancy) SetOwnLocale(_ context.Context, actor tenantdomain.Actor, locale string) error {
	f.gotActor, f.writes = actor, f.writes+1
	f.locales = append(f.locales, locale)
	return f.localeErr
}

// builtinPlatformAccess resolves the built-in platform roles through the
// access engine and its implications, as the composition root does.
type builtinPlatformAccess struct{}

func (builtinPlatformAccess) PlatformPermissions(roles []string, grants map[string][]string) []platformdomain.Permission {
	catalog := access.Catalog{Scope: "platform", Implications: map[string][]string{}}
	for _, permission := range platformdomain.Permissions() {
		catalog.Permissions = append(catalog.Permissions, string(permission))
	}
	for permission, implied := range platformdomain.Implications() {
		for _, key := range implied {
			catalog.Implications[string(permission)] = append(catalog.Implications[string(permission)], string(key))
		}
	}
	for _, builtin := range platformdomain.BuiltinRoles() {
		granted := access.Role{Name: builtin.Name}
		for _, permission := range builtin.Permissions {
			granted.Permissions = append(granted.Permissions, string(permission))
		}
		catalog.Roles = append(catalog.Roles, granted)
	}
	for ref, keys := range grants {
		if _, ok := platformdomain.CustomRoleID(ref); ok {
			catalog.Roles = append(catalog.Roles, access.Role{Name: ref, Permissions: keys})
		}
	}
	var permissions []platformdomain.Permission
	for _, key := range access.Resolve(catalog, roles).Keys() {
		permissions = append(permissions, platformdomain.Permission(key))
	}
	return permissions
}

func newTestHandler(auth *fakeAuth, tenancy *fakeTenancy, development bool) http.Handler {
	return newTestHandlerWithConsole(auth, tenancy, development, true)
}
func newTestHandlerWithConsole(auth *fakeAuth, tenancy *fakeTenancy, development, consoleWrites bool) http.Handler {
	return NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Readiness: fakeReadiness{}, Auth: auth, Tenancy: tenancy, BaseURL: "http://app.localhost:8080", SessionTTL: time.Hour, AuthRequestTTL: 10 * time.Minute, AuthHandoffTTL: time.Minute, AuthRateLimitPerClient: 30, AuthRateLimitGlobal: 100, TenantConsoleWrites: consoleWrites, Development: development})
}

func newStandaloneTestHandler(auth *fakeAuth, tenancy *fakeTenancy, platform platformManager) http.Handler {
	return NewHandler(Options{
		PlatformAccess:         builtinPlatformAccess{},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		Readiness:              fakeReadiness{},
		Auth:                   auth,
		Tenancy:                tenancy,
		Platform:               platform,
		BaseURL:                "http://app.localhost:8080",
		SessionTTL:             time.Hour,
		AuthRequestTTL:         10 * time.Minute,
		AuthHandoffTTL:         time.Minute,
		AuthRateLimitPerClient: 30,
		AuthRateLimitGlobal:    100,
		TenantConsoleWrites:    true,
		Standalone:             true,
		Development:            true,
		DeletionRetention:      720 * time.Hour,
	})
}
func defaultFakes() (*fakeAuth, *fakeTenancy) {
	auth := &fakeAuth{providers: []authdomain.Provider{{ID: "oidc", Name: "Example"}}, identity: authdomain.Identity{ID: httpUserID, TenantID: httpTenantID, Email: "ada@example.com"}, continueResult: authdomain.ProviderRedirect{URL: "https://idp.example/authorize", BrowserBinding: "browser-binding"}, completeResult: authdomain.SessionHandoff{TenantID: httpTenantID, Hostname: "demo.localhost", Code: "handoff-code"}, handoffToken: "new-session"}
	tenancy := &fakeTenancy{tenants: map[string]tenantdomain.Tenant{"demo.localhost": {ID: httpTenantID, Slug: "demo", Name: "Demo", Status: tenantdomain.StatusActive}}, resolveOrganization: tenantdomain.Organization{ID: "00000000-0000-0000-0000-000000000102", TenantID: httpTenantID, Slug: "main", Name: "Main", Status: tenantdomain.StatusActive}, membershipRole: tenantdomain.OrganizationRoleMember, expectTenant: httpTenantID, expectUser: httpUserID}
	return auth, tenancy
}

func request(t *testing.T, handler http.Handler, method, rawURL string, body io.Reader, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, rawURL, body)
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHostDispatchHidesUnknownAndSuspendedTenants(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, false)
	unknown := request(t, handler, http.MethodGet, "http://unknown.localhost/sign-in", nil)
	malformedReq := httptest.NewRequest(http.MethodGet, "http://demo.localhost/sign-in", nil)
	malformedReq.Host = "bad:host:value"
	malformed := httptest.NewRecorder()
	handler.ServeHTTP(malformed, malformedReq)
	if unknown.Code != http.StatusNotFound || malformed.Code != http.StatusNotFound || unknown.Body.String() != malformed.Body.String() {
		t.Fatalf("unknown=%d malformed=%d", unknown.Code, malformed.Code)
	}
	rec := request(t, handler, http.MethodGet, "http://DEMO.localhost.:8080/sign-in", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("normalized host status=%d", rec.Code)
	}
}

func TestGlobalHealthAndAssetsIgnoreHostRouting(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, false)
	for _, path := range []string{"/health/live", "/health/ready", "/assets/vendor/htmx.min.js"} {
		rec := request(t, handler, http.MethodGet, "http://unknown.localhost"+path, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("%s status=%d", path, rec.Code)
		}
	}
}

func TestEmbeddedComponentScriptMatchesLayout(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, false)
	page := request(t, handler, http.MethodGet, "http://app.localhost:8080/sign-in", nil)
	_, rest, found := strings.Cut(page.Body.String(), `src="/assets/js/`)
	if !found {
		t.Fatalf("component script missing from layout: %s", page.Body)
	}
	name, _, _ := strings.Cut(rest, `"`)
	rec := request(t, handler, http.MethodGet, "http://app.localhost:8080/assets/js/"+name, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("%s status=%d content-type=%q", name, rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestBaseOriginSharesApplicationRoutesAndPlatformIsModeBound(t *testing.T) {
	auth, tenancy := defaultFakes()
	managed := newTestHandler(auth, tenancy, true)
	if rec := request(t, managed, http.MethodGet, "http://app.localhost:8080/sign-in", nil); rec.Code != http.StatusOK {
		t.Fatalf("base sign-in status=%d", rec.Code)
	}
	if rec := request(t, managed, http.MethodGet, "http://app.localhost:8080/platform", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("managed platform status=%d", rec.Code)
	}
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000301", PlatformRoles: []string{"admin:platform"}}
	standalone := newStandaloneTestHandler(auth, tenancy, fakePlatform{})
	if rec := request(t, standalone, http.MethodGet, "http://app.localhost:8080/platform", nil, &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}); rec.Code != http.StatusOK {
		t.Fatalf("standalone platform status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestPlatformFormDocumentsAndNoJavaScriptFallback(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity = authdomain.Identity{
		PrincipalID:   "00000000-0000-0000-0000-000000000301",
		PlatformRoles: []string{"admin:platform"},
	}
	platform := &recordingPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}

	full := request(t, handler, http.MethodGet, "http://app.localhost:8080/platform/tenants/new", nil, session)
	if full.Code != http.StatusOK || !strings.Contains(full.Body.String(), "<!doctype html>") {
		t.Fatalf("full document status=%d body=%s", full.Code, full.Body)
	}
	contents := []string{
		`<form method="post" action="/platform/tenants/new" hx-boost="false"`,
		`A tenant starts with a console domain, a Home organization, and a first owner who receives an access email.`,
		`aria-describedby="slug-status slug-help"`,
		`.app.localhost</span>`,
		`hx-get="/platform/tenants/address"`,
	}
	for _, content := range contents {
		if !strings.Contains(full.Body.String(), content) {
			t.Fatalf("full document missing %q", content)
		}
	}

	fragmentRequest := httptest.NewRequest(http.MethodGet, "http://app.localhost:8080/platform/tenants/new", nil)
	fragmentRequest.Header.Set("HX-Request", "true")
	fragmentRequest.AddCookie(session)
	fragment := httptest.NewRecorder()
	handler.ServeHTTP(fragment, fragmentRequest)
	if fragment.Code != http.StatusOK || strings.Contains(fragment.Body.String(), "<!doctype html>") {
		t.Fatalf("fragment status=%d body=%s", fragment.Code, fragment.Body)
	}
	for _, content := range contents {
		if !strings.Contains(fragment.Body.String(), content) {
			t.Fatalf("fragment missing %q", content)
		}
	}

	// The slug field asks the server while the administrator types.
	for slug, want := range map[string]string{"demo": "already used", "fresh": "is available", "-": "lowercase letters"} {
		check := request(t, handler, http.MethodGet, "http://app.localhost:8080/platform/tenants/address?slug="+url.QueryEscape(slug), nil, session)
		if check.Code != http.StatusOK || !strings.Contains(check.Body.String(), want) || strings.Contains(check.Body.String(), "<!doctype html>") {
			t.Fatalf("address %q status=%d body=%s", slug, check.Code, check.Body)
		}
	}

	form := url.Values{
		"name":        {"Example tenant"},
		"slug":        {"example"},
		"domain":      {"example.localhost"},
		"owner_email": {"owner@example.com"},
	}
	post := httptest.NewRequest(http.MethodPost, "http://app.localhost:8080/platform/tenants", strings.NewReader(form.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.AddCookie(session)
	redirect := httptest.NewRecorder()
	handler.ServeHTTP(redirect, post)
	if redirect.Code != http.StatusSeeOther || redirect.Header().Get("Location") != "/platform/tenants/"+httpTenantID+"?created=1&tab=provisioning" {
		t.Fatalf("fallback status=%d location=%q", redirect.Code, redirect.Header().Get("Location"))
	}
	if platform.creates != 1 || !reflect.DeepEqual(platform.input, platformdomain.CreateTenant{
		Name:       "Example tenant",
		Slug:       "example",
		Domain:     "example.localhost",
		OwnerEmail: "owner@example.com",
	}) {
		t.Fatalf("creates=%d input=%+v", platform.creates, platform.input)
	}
	if platform.actor.PrincipalID != auth.identity.PrincipalID || len(platform.actor.Permissions) != len(platformdomain.Permissions()) {
		t.Fatalf("actor=%+v", platform.actor)
	}
}

func TestTenantSignInUsesSharedTrustedOriginAndHostOnlyBinding(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	rec := request(t, handler, http.MethodPost, "http://demo.localhost:9999/sign-in/oidc", strings.NewReader(""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	location := rec.Header().Get("Location")
	if !strings.HasPrefix(location, "http://app.localhost:8080/oidc/continue?") {
		t.Fatalf("location=%q", location)
	}
	if auth.startTenant != httpTenantID || auth.startHostname != "demo.localhost" {
		t.Fatalf("start tenant=%q host=%q", auth.startTenant, auth.startHostname)
	}
	cookie := rec.Result().Cookies()[0]
	if cookie.Name != developmentAuthHandoffCookieName || cookie.Domain != "" || !cookie.HttpOnly {
		t.Fatalf("cookie=%+v", cookie)
	}
}

func TestSharedOriginContinuationAndProviderCallback(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	started := request(
		t,
		handler,
		http.MethodPost,
		"http://demo.localhost:8080/sign-in/oidc",
		strings.NewReader(""),
	)
	if started.Code != http.StatusSeeOther {
		t.Fatalf("start status=%d", started.Code)
	}
	tenantBinding := started.Result().Cookies()[0]
	rec := request(t, handler, http.MethodGet, started.Header().Get("Location"), nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "https://idp.example/authorize" {
		t.Fatalf("continue status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("continue body=%q", rec.Body.String())
	}
	if auth.continueStart != "start-token" || auth.continueCalls != 1 {
		t.Fatalf("continue start=%q calls=%d", auth.continueStart, auth.continueCalls)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache control=%q", rec.Header().Get("Cache-Control"))
	}
	for _, header := range []string{
		"Content-Security-Policy",
		"Cross-Origin-Opener-Policy",
		"Cross-Origin-Resource-Policy",
		"Permissions-Policy",
		"Referrer-Policy",
		"X-Content-Type-Options",
		"X-Frame-Options",
	} {
		if rec.Header().Get(header) == "" {
			t.Errorf("continuation missing %s", header)
		}
	}
	oidcCookie := rec.Result().Cookies()[0]
	if oidcCookie.Name != developmentAuthRequestCookieName || oidcCookie.Value != "browser-binding" ||
		oidcCookie.Domain != "" || !oidcCookie.HttpOnly || oidcCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("OIDC cookie=%+v", oidcCookie)
	}
	rec = request(t, handler, http.MethodGet, "http://app.localhost:8080/oidc/callback?state=state&code=code", nil, oidcCookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "http://demo.localhost:8080/auth/complete?code=handoff-code&tenant="+httpTenantID {
		t.Fatalf("callback status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	rec = request(
		t,
		handler,
		http.MethodGet,
		rec.Header().Get("Location"),
		nil,
		tenantBinding,
	)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("handoff status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	foundSession := false
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == developmentSessionCookieName && cookie.Value == "new-session" {
			foundSession = true
		}
	}
	if !foundSession {
		t.Fatal("session cookie missing")
	}
}

func TestSharedOriginContinuationRejectsInvalidStartsWithoutCookie(t *testing.T) {
	tests := []struct {
		name  string
		query string
		err   error
	}{
		{name: "missing", query: ""},
		{name: "too long", query: "?start=" + strings.Repeat("a", callbackParamMaxLength+1)},
		{name: "invalid", query: "?start=invalid", err: authservice.ErrInvalidState},
		{name: "expired", query: "?start=expired", err: authservice.ErrInvalidState},
		{name: "consumed", query: "?start=consumed", err: authservice.ErrInvalidState},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth, tenancy := defaultFakes()
			auth.continueErr = tt.err
			handler := newTestHandler(auth, tenancy, true)
			rec := request(
				t,
				handler,
				http.MethodGet,
				"http://app.localhost:8080/oidc/continue"+tt.query,
				nil,
			)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
			}
			if strings.Contains(strings.ToLower(rec.Body.String()), "<html") {
				t.Fatalf("HTML body=%q", rec.Body.String())
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Fatalf("cookies=%v", rec.Result().Cookies())
			}
			if rec.Header().Get("Location") != "" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("headers=%v", rec.Header())
			}
			if (tt.name == "missing" || tt.name == "too long") && auth.continueCalls != 0 {
				t.Fatalf("continue calls=%d", auth.continueCalls)
			}
		})
	}
}

func TestSharedOriginContinuationHandlesInternalFailureWithoutCookie(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.continueErr = errors.New("database unavailable")
	handler := newTestHandler(auth, tenancy, true)
	rec := request(
		t,
		handler,
		http.MethodGet,
		"http://app.localhost:8080/oidc/continue?start=start-token",
		nil,
	)
	if rec.Code != http.StatusInternalServerError || len(rec.Result().Cookies()) != 0 {
		t.Fatalf("status=%d cookies=%v", rec.Code, rec.Result().Cookies())
	}
}

func TestSharedOriginContinuationIsRateLimitedAndOldPOSTIsRejected(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := NewHandler(Options{
		PlatformAccess:         builtinPlatformAccess{},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		Readiness:              fakeReadiness{},
		Auth:                   auth,
		Tenancy:                tenancy,
		BaseURL:                "http://app.localhost:8080",
		SessionTTL:             time.Hour,
		AuthRequestTTL:         10 * time.Minute,
		AuthHandoffTTL:         time.Minute,
		AuthRateLimitPerClient: 1,
		AuthRateLimitGlobal:    1,
		Development:            true,
	})
	first := request(
		t,
		handler,
		http.MethodGet,
		"http://app.localhost:8080/oidc/continue?start=first",
		nil,
	)
	if first.Code != http.StatusSeeOther {
		t.Fatalf("first status=%d", first.Code)
	}
	limited := request(
		t,
		handler,
		http.MethodGet,
		"http://app.localhost:8080/oidc/continue?start=second",
		nil,
	)
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" {
		t.Fatalf("limited status=%d headers=%v", limited.Code, limited.Header())
	}
	if limited.Header().Get("Cache-Control") != "no-store" || len(limited.Result().Cookies()) != 0 {
		t.Fatalf("limited headers=%v cookies=%v", limited.Header(), limited.Result().Cookies())
	}
	post := request(
		t,
		handler,
		http.MethodPost,
		"http://app.localhost:8080/oidc/continue",
		nil,
	)
	if post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d", post.Code)
	}
}

func TestTenantHandoffCreatesLocalSessionAndRejectsInvalidAttempts(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	binding := &http.Cookie{Name: developmentAuthHandoffCookieName, Value: "tenant-binding"}
	rec := request(t, handler, http.MethodGet, "http://demo.localhost/auth/complete?code=handoff-code", nil, binding)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	found := false
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == developmentSessionCookieName && cookie.Value == "new-session" {
			found = true
		}
	}
	if !found {
		t.Fatal("session cookie missing")
	}
	auth.handoffToken = ""
	rec = request(t, handler, http.MethodGet, "http://demo.localhost/auth/complete?code=replayed", nil, binding)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid or expired") {
		t.Fatalf("invalid status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestOrganizationLandingBehaviorAndIndistinguishableNotFound(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
	rec := request(t, handler, http.MethodGet, "http://demo.localhost/", nil, session)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("zero org status=%d", rec.Code)
	}
	home := tenancy.resolveOrganization
	home.Slug = platformdomain.InitialOrganizationSlug
	home.Name = platformdomain.InitialOrganizationName
	tenancy.organizations = []tenantdomain.Organization{home}
	rec = request(t, handler, http.MethodGet, "http://demo.localhost/", nil, session)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "You are a member of 1 organization.") {
		t.Fatalf("one org=%d", rec.Code)
	}
	// The organization URL leads a plain member to the home, after the same
	// membership check.
	rec = request(t, handler, http.MethodGet, "http://demo.localhost/o/main/", nil, session)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("organization landing=%d %q", rec.Code, rec.Header().Get("Location"))
	}
	tenancy.membershipRole = tenantdomain.OrganizationRoleAdmin
	rec = request(t, handler, http.MethodGet, "http://demo.localhost/o/main/", nil, session)
	if rec.Header().Get("Location") != "/o/main/overview" {
		t.Fatalf("manager landing=%q", rec.Header().Get("Location"))
	}
	tenancy.membershipRole = ""
	missing := request(t, handler, http.MethodGet, "http://demo.localhost/o/missing/", nil, session)
	tenancy.resolveErr = tenantdomain.ErrNotFound
	inaccessible := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/", nil, session)
	if missing.Code != http.StatusNotFound || missing.Body.String() != inaccessible.Body.String() {
		t.Fatal("missing and inaccessible responses differ")
	}
}

// The handler must pass the dispatched tenant and the resolved session user to
// the tenancy use cases, not any other pair it happens to have at hand.
func TestOrganizationRoutesForwardTheDispatchedTenantAndSessionUser(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	handler := newTestHandler(auth, tenancy, true)
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}

	if rec := request(t, handler, http.MethodGet, "http://demo.localhost/account/access", nil, session); rec.Code != http.StatusOK {
		t.Fatalf("your access status=%d", rec.Code)
	}
	if tenancy.gotTenant != httpTenantID || tenancy.gotUser != httpUserID {
		t.Fatalf("list scope tenant=%q user=%q", tenancy.gotTenant, tenancy.gotUser)
	}

	tenancy.gotTenant, tenancy.gotUser, tenancy.gotSlug = "", "", ""
	if rec := request(t, handler, http.MethodGet, "http://demo.localhost/o/main/", nil, session); rec.Code != http.StatusSeeOther {
		t.Fatalf("organization status=%d", rec.Code)
	}
	if tenancy.gotTenant != httpTenantID || tenancy.gotUser != httpUserID || tenancy.gotSlug != "main" {
		t.Fatalf("resolve scope tenant=%q user=%q slug=%q", tenancy.gotTenant, tenancy.gotUser, tenancy.gotSlug)
	}
}

// An operator suspending a tenant must not make it distinguishable from a
// hostname that was never provisioned.
func TestSuspendedTenantIsIndistinguishableFromAnUnknownHost(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, false)
	unknown := request(t, handler, http.MethodGet, "http://never-provisioned.localhost/sign-in", nil)

	// Suspension removes the hostname from the resolver, exactly like the
	// SECURITY DEFINER function filtering on disabled_at.
	delete(tenancy.tenants, "demo.localhost")
	suspended := request(t, handler, http.MethodGet, "http://demo.localhost/sign-in", nil)

	if unknown.Code != http.StatusNotFound || suspended.Code != unknown.Code {
		t.Fatalf("unknown=%d suspended=%d", unknown.Code, suspended.Code)
	}
	if suspended.Body.String() != unknown.Body.String() {
		t.Fatal("suspended and unknown tenants return different bodies")
	}
	for _, header := range []string{"Content-Type", "Content-Security-Policy", "Location"} {
		if suspended.Header().Get(header) != unknown.Header().Get(header) {
			t.Fatalf("%s differs: %q vs %q", header, suspended.Header().Get(header), unknown.Header().Get(header))
		}
	}
	if len(suspended.Result().Cookies()) != 0 {
		t.Fatal("a suspended tenant response set a cookie")
	}
}

func TestFullDocumentsHTMXFragmentsAndProductionCookies(t *testing.T) {
	auth, tenancy := defaultFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	handler := newTestHandler(auth, tenancy, true)
	session := &http.Cookie{Name: developmentSessionCookieName, Value: "valid"}
	full := request(t, handler, http.MethodGet, "http://demo.localhost/", nil, session)
	if !strings.Contains(full.Body.String(), "<!doctype html>") || !strings.Contains(full.Body.String(), "Skip to content") {
		t.Fatal("full document missing layout")
	}
	req := httptest.NewRequest(http.MethodGet, "http://demo.localhost/", nil)
	req.Header.Set("HX-Request", "true")
	req.AddCookie(session)
	fragment := httptest.NewRecorder()
	handler.ServeHTTP(fragment, req)
	if strings.Contains(fragment.Body.String(), "<!doctype html>") || !strings.Contains(fragment.Body.String(), "main-content") {
		t.Fatal("invalid HTMX fragment")
	}
	production := newTestHandler(auth, tenancy, false)
	rec := request(t, production, http.MethodPost, "https://demo.localhost/sign-in/oidc", strings.NewReader(""))
	cookie := rec.Result().Cookies()[0]
	if cookie.Name != productionAuthHandoffCookieName || !cookie.Secure || cookie.Domain != "" {
		t.Fatalf("production cookie=%+v", cookie)
	}
	central := request(
		t,
		production,
		http.MethodGet,
		"https://app.localhost:8080/oidc/continue?start=start-token",
		nil,
	)
	oidcCookie := central.Result().Cookies()[0]
	if oidcCookie.Name != productionAuthRequestCookieName || !oidcCookie.Secure || oidcCookie.Domain != "" {
		t.Fatalf("production OIDC cookie=%+v", oidcCookie)
	}
}

func TestCrossOriginPOSTIsRejected(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := newTestHandler(auth, tenancy, true)
	req := httptest.NewRequest(http.MethodPost, "http://demo.localhost/sign-in/oidc", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d", rec.Code)
	}
}

func TestContentSecurityPolicyAllowsAuthenticationRedirectOrigins(t *testing.T) {
	auth, tenancy := defaultFakes()
	handler := NewHandler(Options{
		PlatformAccess:         builtinPlatformAccess{},
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		Readiness:              fakeReadiness{},
		Auth:                   auth,
		Tenancy:                tenancy,
		BaseURL:                "http://app.localhost:8080/",
		FormActionOrigins:      []string{"https://idp.example"},
		SessionTTL:             time.Hour,
		AuthRequestTTL:         10 * time.Minute,
		AuthHandoffTTL:         time.Minute,
		AuthRateLimitPerClient: 30,
		AuthRateLimitGlobal:    100,
		Development:            true,
	})
	rec := request(t, handler, http.MethodGet, "http://demo.localhost/sign-in", nil)
	policy := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(policy, "form-action 'self' http://app.localhost:8080 https://idp.example") {
		t.Fatalf("policy=%q", policy)
	}
	rec = request(t, handler, http.MethodGet, "http://app.localhost:8080/oidc/continue?start=start-token", nil)
	policy = rec.Header().Get("Content-Security-Policy")
	hasTrustedOrigins := strings.Contains(
		policy,
		"form-action 'self' http://app.localhost:8080 https://idp.example;",
	)
	if !hasTrustedOrigins || strings.Contains(policy, "demo.localhost") {
		t.Fatalf("continuation policy=%q", policy)
	}
}

func TestUnexpectedSessionFailureReturnsInternalError(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.resolveErr = errors.New("database unavailable")
	handler := newTestHandler(auth, tenancy, true)
	rec := request(t, handler, http.MethodGet, "http://demo.localhost/", nil, &http.Cookie{Name: developmentSessionCookieName, Value: "valid"})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d", rec.Code)
	}
}

func (f *fakeAuth) ListPrincipalTenants(context.Context, string) ([]authdomain.TenantAccess, error) {
	return f.tenants, f.tenantsErr
}
func (f *fakeAuth) SelectTenant(context.Context, string, string, string) (authdomain.Identity, error) {
	return f.identity, nil
}
func (f *fakeAuth) BackChannelLogout(context.Context, string, string) error { return nil }

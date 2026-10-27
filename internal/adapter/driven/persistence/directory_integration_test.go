//go:build integration

package persistence

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// The directory reads and the access email retry run as console_app under
// row security, on a tenant created the way the platform creates one.
func TestDirectoryReadsAndAccessEmailRequeue(t *testing.T) {
	fixture := newPlatformStoreFixture(t)
	ctx := t.Context()
	platformActor := platformdomain.Actor{PrincipalID: fixture.actor.ID, PlatformRole: fixture.actor.PlatformRole}
	created, err := fixture.store.CreateTenant(ctx, platformActor, platformdomain.CreateTenant{Slug: "directory", Name: "Directory", Domain: "directory.localhost", OwnerEmail: "owner@directory.test"})
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	var ownerID, organizationID string
	if err := fixture.owner.QueryRow(`SELECT id FROM users WHERE tenant_id = $1`, created.ID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.owner.QueryRow(`SELECT id FROM organizations WHERE tenant_id = $1`, created.ID).Scan(&organizationID); err != nil {
		t.Fatal(err)
	}
	// The team and its membership go through the team store so their audit
	// records carry the keys the change journal requires.
	ownerActor := tenantdomain.Actor{TenantID: created.ID, UserID: ownerID, TenantRole: tenantdomain.TenantRoleOwner}
	teamStore := NewTeamStore(fixture.store.pool)
	team, err := teamStore.CreateTeam(ctx, ownerActor, tenantdomain.Team{TenantID: created.ID, OrganizationID: organizationID, Slug: "core", Name: "Core", Status: tenantdomain.StatusActive})
	if err != nil {
		t.Fatalf("create team: %v", err)
	}
	if _, err := teamStore.SetTeamMembership(ctx, ownerActor, tenantdomain.TeamMembership{TenantID: created.ID, OrganizationID: organizationID, TeamID: team.ID, UserID: ownerID, Status: tenantdomain.StatusActive}); err != nil {
		t.Fatalf("add team member: %v", err)
	}
	tenancy := NewTenancyStore(fixture.store.pool)

	accounts, err := tenancy.ListTenantAccounts(ctx, created.ID)
	if err != nil || len(accounts) != 1 || accounts[0].AccessEmail != tenantdomain.AccessEmailPending {
		t.Fatalf("accounts=%+v err=%v", accounts, err)
	}
	memberships, err := tenancy.ListTenantMemberships(ctx, created.ID)
	if err != nil || len(memberships) != 1 || memberships[0].UserID != ownerID || memberships[0].Role != tenantdomain.OrganizationRoleOwner {
		t.Fatalf("memberships=%+v err=%v", memberships, err)
	}
	teams, err := tenancy.ListAccountTeams(ctx, created.ID, ownerID)
	if err != nil || len(teams) != 1 || teams[0].TeamName != "Core" || teams[0].OrganizationSlug != platformdomain.InitialOrganizationSlug || teams[0].Status != tenantdomain.StatusActive {
		t.Fatalf("teams=%+v err=%v", teams, err)
	}
	owners, err := tenancy.ListOrganizationOwners(ctx, created.ID, organizationID)
	if err != nil || len(owners) != 1 || owners[0].UserID != ownerID {
		t.Fatalf("owners=%+v err=%v", owners, err)
	}
	events, err := tenancy.ListOrganizationEvents(ctx, created.ID, organizationID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawTeam, sawAccount bool
	for _, event := range events {
		sawTeam = sawTeam || event.SubjectType == tenantdomain.SubjectTeamMembership
		sawAccount = sawAccount || event.SubjectType == tenantdomain.SubjectAccount
	}
	if !sawTeam || sawAccount {
		t.Fatalf("organization events=%+v", events)
	}
	found, err := tenancy.FindAccountByEmail(ctx, created.ID, "owner@directory.test")
	if err != nil || found.UserID != ownerID {
		t.Fatalf("lookup=%+v err=%v", found, err)
	}
	if _, err := tenancy.FindAccountByEmail(ctx, created.ID, "owner@directory"); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("prefix lookup err=%v", err)
	}

	actor := ownerActor
	if err := tenancy.RequeueAccessEmail(ctx, actor, ownerID); !errors.Is(err, tenantdomain.ErrConflict) {
		t.Fatalf("requeue while pending err=%v", err)
	}
	// The reset itself checks the current row, so a caller that read a stale
	// status cannot reset a message the worker has claimed.
	if _, err := fixture.owner.Exec(`UPDATE access_email_outbox SET status = 'processing', lease_expires_at = now() + interval '1 minute' WHERE tenant_id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := withTenant(ctx, fixture.store.pool, created.ID, func(tx pgx.Tx) error {
		requeued, err := requeueAccessEmail(ctx, tx, created.ID, ownerID)
		if err == nil && requeued {
			t.Fatal("a claimed message was reset")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.owner.Exec(`UPDATE access_email_outbox SET status = 'failed', attempts = 5, last_error_code = 'smtp_550' WHERE tenant_id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := tenancy.RequeueAccessEmail(ctx, actor, ownerID); err != nil {
		t.Fatalf("requeue failed email: %v", err)
	}
	var status string
	var attempts int
	if err := fixture.owner.QueryRow(`SELECT status, attempts FROM access_email_outbox WHERE tenant_id = $1`, created.ID).Scan(&status, &attempts); err != nil || status != "pending" || attempts != 0 {
		t.Fatalf("outbox status=%q attempts=%d err=%v", status, attempts, err)
	}

	// The platform side reads the same tenant without its contents.
	tenant, err := fixture.store.Tenant(ctx, created.ID)
	if err != nil || tenant.CreatedAt.IsZero() {
		t.Fatalf("tenant=%+v err=%v", tenant, err)
	}
	domains, err := fixture.store.TenantDomains(ctx, created.ID)
	if err != nil || len(domains) != 1 || domains[0].Hostname != "directory.localhost" || domains[0].Status != platformdomain.StatusActive {
		t.Fatalf("domains=%+v err=%v", domains, err)
	}
	// Bootstrap writes its facts in one transaction, so they share a time and
	// their order is not part of the contract.
	platformEvents, err := fixture.store.TenantEvents(ctx, created.ID, 10)
	actions := map[string]bool{}
	for _, event := range platformEvents {
		actions[event.Action] = true
	}
	if err != nil || len(platformEvents) != 2 || !actions["tenant.created"] || !actions["tenant_domain.created"] {
		t.Fatalf("platform events=%+v err=%v", platformEvents, err)
	}
	for slug, want := range map[string]bool{"directory": true, "fresh": false} {
		if taken, err := fixture.store.AddressTaken(ctx, slug, slug+".app.localhost"); err != nil || taken != want {
			t.Fatalf("address %q taken=%v err=%v", slug, taken, err)
		}
	}
	if taken, _ := fixture.store.AddressTaken(ctx, "other", "directory.localhost"); !taken {
		t.Fatal("hostname collision not detected")
	}
	if email, err := fixture.store.InitialEmail(ctx, created.ID); err != nil || email.UserID != ownerID || !email.AccountActive || email.SignedIn || email.Status != "pending" {
		t.Fatalf("initial email=%+v err=%v", email, err)
	}
	if err := fixture.store.RequeueInitialEmail(ctx, platformActor, created.ID); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("platform requeue while pending err=%v", err)
	}
	if _, err := fixture.owner.Exec(`UPDATE access_email_outbox SET status = 'failed' WHERE tenant_id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.RequeueInitialEmail(ctx, platformActor, created.ID); err != nil {
		t.Fatalf("platform requeue: %v", err)
	}
	if _, err := fixture.owner.Exec(`UPDATE users SET first_login_at = now() WHERE tenant_id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.owner.Exec(`UPDATE access_email_outbox SET status = 'failed' WHERE tenant_id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.RequeueInitialEmail(ctx, platformActor, created.ID); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("requeue after sign-in err=%v", err)
	}
}

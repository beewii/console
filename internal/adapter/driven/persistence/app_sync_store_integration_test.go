//go:build integration

package persistence

import (
	"errors"
	"testing"
	"time"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	"github.com/beewii/console/internal/core/tenancy/domain"
)

func TestAppSyncStoreReadsTenantsAndRecordsOutcomes(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provisioner := journalPool(t, f, "console_provisioner")
	store := NewAppSyncStore(provisioner)
	appStore := NewAppSyncStore(journalPool(t, f, "console_app"))

	start, err := store.Position(ctx)
	if err != nil {
		t.Fatal(err)
	}
	created, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, PlatformRole: f.actor.PlatformRole},
		platformdomain.CreateTenant{Slug: "acme", Name: "Acme", Domain: "acme.console.test", OwnerEmail: "owner@acme.test"})
	if err != nil {
		t.Fatal(err)
	}

	ids, err := store.TenantIDs(ctx)
	if err != nil || len(ids) != 1 || ids[0] != created.ID {
		t.Fatalf("tenant IDs = %v, %v", ids, err)
	}
	snapshot, err := store.Snapshot(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Slug != "acme" || snapshot.Name != "Acme" || snapshot.Status != "active" || len(snapshot.DomainStatuses) != 1 || snapshot.DomainStatuses[0] != "active" {
		t.Fatalf("tenant snapshot = %+v", snapshot)
	}
	if len(snapshot.Organizations) != 1 || snapshot.Organizations[0].Slug != "home" || snapshot.Organizations[0].Status != "active" {
		t.Fatalf("organizations = %+v", snapshot.Organizations)
	}
	if len(snapshot.Members) != 1 || snapshot.Members[0].Email != "owner@acme.test" || snapshot.Members[0].TenantRole != "owner" || snapshot.Members[0].Status != "active" {
		t.Fatalf("members = %+v", snapshot.Members)
	}
	owner, home := snapshot.Members[0].ID, snapshot.Organizations[0].ID
	if len(snapshot.Memberships) != 1 || snapshot.Memberships[0].Role != "owner" || snapshot.Memberships[0].MemberID != owner || snapshot.Memberships[0].OrganizationID != home {
		t.Fatalf("memberships = %+v", snapshot.Memberships)
	}
	if len(snapshot.Teams) != 0 || len(snapshot.TeamMemberships) != 0 {
		t.Fatalf("teams = %+v %+v", snapshot.Teams, snapshot.TeamMemberships)
	}

	const teamID = "92000000-0000-0000-0000-000000000001"
	teams := NewTeamStore(provisioner)
	if _, err := teams.EnsureTeam(ctx, journalActor, domain.Team{TenantID: created.ID, OrganizationID: home, ID: teamID, Slug: "platform", Name: "Platform", Status: domain.StatusSuspended}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := teams.EnsureTeamMembership(ctx, journalActor, domain.TeamMembership{TenantID: created.ID, OrganizationID: home, TeamID: teamID, UserID: owner, Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if snapshot, err = store.Snapshot(ctx, created.ID); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Teams) != 1 || snapshot.Teams[0] != (appsyncdomain.Team{OrganizationID: home, ID: teamID, Slug: "platform", Name: "Platform", Status: "suspended"}) {
		t.Fatalf("teams = %+v", snapshot.Teams)
	}
	if len(snapshot.TeamMemberships) != 1 || snapshot.TeamMemberships[0] != (appsyncdomain.TeamMembership{OrganizationID: home, TeamID: teamID, MemberID: owner, Status: "active"}) {
		t.Fatalf("team memberships = %+v", snapshot.TeamMemberships)
	}
	if _, err := store.Snapshot(ctx, "99999999-0000-0000-0000-000000000000"); !errors.Is(err, appsyncdomain.ErrTenantNotFound) {
		t.Fatalf("missing tenant error = %v", err)
	}

	touched, err := store.TouchedTenants(ctx, start, 100)
	if err != nil || len(touched.TenantIDs) != 1 || touched.TenantIDs[0] != created.ID || touched.Next <= start || touched.HasMore {
		t.Fatalf("touched = %+v, %v", touched, err)
	}
	if _, err := f.owner.Exec(`SELECT prune_change_history(now(), now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.TouchedTenants(ctx, start, 100); !errors.Is(err, appsyncdomain.ErrHistoryExpired) {
		t.Fatalf("pruned history error = %v", err)
	}

	if _, found, err := store.Cursor(ctx, "chat"); err != nil || found {
		t.Fatalf("initial cursor found=%v err=%v", found, err)
	}
	for _, position := range []int64{3, 9} {
		if err := store.SaveCursor(ctx, "chat", position); err != nil {
			t.Fatal(err)
		}
	}
	if position, found, err := store.Cursor(ctx, "chat"); err != nil || !found || position != 9 {
		t.Fatalf("cursor = %d %v %v", position, found, err)
	}

	synced := time.Date(2026, 10, 19, 20, 0, 0, 0, time.UTC)
	if err := store.RecordTenant(ctx, "chat", created.ID, synced, ""); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordTenant(ctx, "chat", created.ID, synced.Add(time.Minute), "last_owner"); err != nil {
		t.Fatal(err)
	}
	records, err := appStore.TenantSyncs(ctx)
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v, %v", records, err)
	}
	if got := records[0]; got.AppID != "chat" || got.ErrorCode != "last_owner" || !got.SyncedAt.Equal(synced) || !got.AttemptedAt.Equal(synced.Add(time.Minute)) {
		t.Fatalf("record = %+v", got)
	}
	if err := store.RecordTenant(ctx, "chat", "99999999-0000-0000-0000-000000000000", synced, ""); err != nil {
		t.Fatalf("outcome of a purged tenant: %v", err)
	}
	if records, err := appStore.TenantSyncs(ctx); err != nil || len(records) != 1 {
		t.Fatalf("records after purged outcome = %+v, %v", records, err)
	}
	if err := appStore.RecordTenant(ctx, "chat", created.ID, synced, ""); err == nil {
		t.Fatal("application role wrote sync status")
	}
	if err := appStore.SaveCursor(ctx, "chat", 1); err == nil {
		t.Fatal("application role wrote a sync cursor")
	}
	if _, _, err := appStore.Cursor(ctx, "chat"); err == nil {
		t.Fatal("application role read a sync cursor")
	}
	if err := store.RecordTenant(ctx, "chat", created.ID, synced, "Not A Code"); err == nil {
		t.Fatal("free-form error code accepted")
	}
	if err := store.SaveCursor(ctx, "Chat", 1); err == nil {
		t.Fatal("invalid application ID accepted")
	}

	cleanupTenantData(f.owner)
	if records, err := appStore.TenantSyncs(ctx); err != nil || len(records) != 0 {
		t.Fatalf("sync records outlived their tenant: %+v, %v", records, err)
	}
}

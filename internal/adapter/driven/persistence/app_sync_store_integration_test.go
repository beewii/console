//go:build integration

package persistence

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/beewii/console/internal/adapter/driven/persistence/migrations"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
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
	created, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()},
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
	if !snapshot.HadConsoleDomain {
		t.Fatal("a tenant created with a console domain has no domain history")
	}
	if _, err := provisioner.Exec(ctx, `UPDATE tenant_domains SET disabled_at = now() WHERE tenant_id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if err := NewTenancyStore(provisioner).DeleteDomain(ctx, journalActor, created.ID, "acme.console.test", nil); err != nil {
		t.Fatal(err)
	}
	if snapshot, err = store.Snapshot(ctx, created.ID); err != nil || len(snapshot.DomainStatuses) != 0 || !snapshot.HadConsoleDomain {
		t.Fatalf("snapshot after the last domain was deleted = %+v %v", snapshot, err)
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
	outcome := func(tenantID string, attempted, synced time.Time, code string) appsyncdomain.TenantSync {
		return appsyncdomain.TenantSync{AppID: "chat", TenantID: tenantID, AttemptedAt: attempted, SyncedAt: synced, ErrorCode: code}
	}
	if err := store.RecordTenant(ctx, outcome(created.ID, synced, synced, "")); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordTenant(ctx, outcome(created.ID, synced.Add(time.Minute), time.Time{}, "last_owner")); err != nil {
		t.Fatal(err)
	}
	records, err := appStore.TenantSyncs(ctx, []string{created.ID})
	if err != nil || len(records) != 1 {
		t.Fatalf("records = %+v, %v", records, err)
	}
	if other, err := appStore.TenantSyncs(ctx, []string{"99999999-0000-0000-0000-000000000001"}); err != nil || len(other) != 0 {
		t.Fatalf("records of another tenant = %+v, %v", other, err)
	}
	if got := records[0]; got.AppID != "chat" || got.ErrorCode != "last_owner" || !got.SyncedAt.Equal(synced) || !got.AttemptedAt.Equal(synced.Add(time.Minute)) || got.CompletedAt.IsZero() {
		t.Fatalf("record = %+v, want the completion of the earlier success kept", got)
	}
	if err := store.RecordTenant(ctx, outcome("99999999-0000-0000-0000-000000000000", synced, synced, "")); err != nil {
		t.Fatalf("outcome of a purged tenant: %v", err)
	}
	if records, err := appStore.TenantSyncs(ctx, []string{created.ID}); err != nil || len(records) != 1 {
		t.Fatalf("records after purged outcome = %+v, %v", records, err)
	}
	if err := appStore.RecordTenant(ctx, outcome(created.ID, synced, synced, "")); err == nil {
		t.Fatal("application role wrote sync status")
	}
	if err := appStore.SaveCursor(ctx, "chat", 1); err == nil {
		t.Fatal("application role wrote a sync cursor")
	}
	if _, _, err := appStore.Cursor(ctx, "chat"); err == nil {
		t.Fatal("application role read a sync cursor")
	}
	if err := store.RecordTenant(ctx, outcome(created.ID, synced, time.Time{}, "Not A Code")); err == nil {
		t.Fatal("free-form error code accepted")
	}
	if err := store.SaveCursor(ctx, "Chat", 1); err == nil {
		t.Fatal("invalid application ID accepted")
	}

	bare, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()},
		platformdomain.CreateTenant{Slug: "bare", Name: "Bare", OwnerEmail: "owner@bare.test"})
	if err != nil {
		t.Fatal(err)
	}
	if bareSnapshot, err := store.Snapshot(ctx, bare.ID); err != nil || bareSnapshot.HadConsoleDomain {
		t.Fatalf("tenant without a console domain = %+v %v", bareSnapshot, err)
	}

	cleanupTenantData(f.owner)
	if records, err := appStore.TenantSyncs(ctx, []string{created.ID}); err != nil || len(records) != 0 {
		t.Fatalf("sync records outlived their tenant: %+v, %v", records, err)
	}
}

func TestPurgeWaitsUntilApplicationsReceiveTheSuspension(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provisioner := journalPool(t, f, "console_provisioner")
	owner := journalPool(t, f, "console")
	worker := NewLifecycleStore(journalPool(t, f, "console_webhook"))
	store, life := NewAppSyncStore(provisioner), NewLifecycleStore(provisioner)
	tenant, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()},
		platformdomain.CreateTenant{Slug: "revoked", Name: "Revoked", Domain: "revoked.console.test", OwnerEmail: "owner@revoked.test"})
	if err != nil {
		t.Fatal(err)
	}
	const member = "93000000-0000-0000-0000-000000000001"
	if _, err := NewUserStore(provisioner).EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenant.ID, UserID: member, Email: "leaving@revoked.test", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	recordSynced := func() {
		t.Helper()
		snapshot, err := store.Snapshot(ctx, tenant.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RecordTenant(ctx, appsyncdomain.TenantSync{AppID: "chat", TenantID: tenant.ID, AttemptedAt: time.Now(), SyncedAt: snapshot.ReadAt}); err != nil {
			t.Fatal(err)
		}
	}
	recordSynced()

	deletion, err := life.ScheduleDeletion(ctx, journalActor, "member", tenant.ID, member, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "member", tenant.ID, member, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET purge_after=deleted_at WHERE resource_id=$1`, member); err != nil {
		t.Fatal(err)
	}
	if purged, deferred, err := worker.PurgeDue(ctx); err != nil || purged != 0 || deferred != 1 {
		t.Fatalf("purge before the suspension was sent: purged=%d deferred=%d %v", purged, deferred, err)
	}
	if err := store.RecordTenant(ctx, appsyncdomain.TenantSync{AppID: "chat", TenantID: tenant.ID, AttemptedAt: time.Now(), ErrorCode: "connection_failed"}); err != nil {
		t.Fatal(err)
	}
	if purged, deferred, err := worker.PurgeDue(ctx); err != nil || purged != 0 || deferred != 1 {
		t.Fatalf("purge after a failed attempt: purged=%d deferred=%d %v", purged, deferred, err)
	}

	snapshot, err := store.Snapshot(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	deleted := false
	for _, item := range snapshot.Members {
		deleted = deleted || (item.ID == member && item.Status == "deleted")
	}
	if !deleted || !snapshot.ReadAt.After(deletion.DeletedAt) {
		t.Fatalf("snapshot after deletion = %+v", snapshot)
	}
	recordSynced()
	if purged, deferred, err := worker.PurgeDue(ctx); err != nil || purged != 1 || deferred != 0 {
		t.Fatalf("purge after the suspension was sent: purged=%d deferred=%d %v", purged, deferred, err)
	}
}

func TestBeginTenantHoldsPurgeAndTracksHostnames(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provisioner := journalPool(t, f, "console_provisioner")
	owner := journalPool(t, f, "console")
	worker := NewLifecycleStore(journalPool(t, f, "console_webhook"))
	store, life := NewAppSyncStore(provisioner), NewLifecycleStore(provisioner)
	tenant, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()},
		platformdomain.CreateTenant{Slug: "begun", Name: "Begun", Domain: "begun.console.test", OwnerEmail: "owner@begun.test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		host string
		want []string
	}{
		{"begun.chat.example.com", nil},
		{"begun.chat.example.com", []string{"begun.chat.example.com"}},
		{"renamed.chat.example.com", []string{"begun.chat.example.com"}},
		{"renamed.chat.example.com", []string{"begun.chat.example.com", "renamed.chat.example.com"}},
	} {
		previous, found, err := store.BeginTenant(ctx, "chat", tenant.ID, time.Now())
		if err != nil || !found || strings.Join(previous, ",") != strings.Join(step.want, ",") {
			t.Fatalf("begin before %s = %v %v %v, want %v", step.host, previous, found, err, step.want)
		}
		if found, err := store.AddHostname(ctx, "chat", tenant.ID, step.host); err != nil || !found {
			t.Fatalf("add %s found=%v err=%v", step.host, found, err)
		}
	}
	const missing = "99999999-0000-0000-0000-000000000000"
	if _, found, err := store.BeginTenant(ctx, "chat", missing, time.Now()); err != nil || found {
		t.Fatalf("purged tenant found=%v err=%v", found, err)
	}
	if found, err := store.AddHostname(ctx, "chat", missing, "x.chat.example.com"); err != nil || found {
		t.Fatalf("hostname of a purged tenant found=%v err=%v", found, err)
	}

	deletion, err := life.ScheduleDeletion(ctx, journalActor, "tenant", tenant.ID, tenant.ID, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenant.ID, tenant.ID, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET purge_after=deleted_at WHERE resource_id=$1`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if purged, deferred, err := worker.PurgeDue(ctx); err != nil || purged != 0 || deferred != 1 {
		t.Fatalf("purge with a sync begun but never completed: purged=%d deferred=%d %v", purged, deferred, err)
	}
	snapshot, err := store.Snapshot(ctx, tenant.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordTenant(ctx, appsyncdomain.TenantSync{AppID: "chat", TenantID: tenant.ID, AttemptedAt: time.Now(), SyncedAt: snapshot.ReadAt}); err != nil {
		t.Fatal(err)
	}
	if purged, deferred, err := worker.PurgeDue(ctx); err != nil || purged != 1 || deferred != 0 {
		t.Fatalf("purge after a completed sync: purged=%d deferred=%d %v", purged, deferred, err)
	}
}

func TestAppLeaseIsExclusivePerApplication(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	store := NewAppSyncStore(journalPool(t, f, "console_provisioner"))
	first, err := store.AcquireApp(ctx, "chat")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.AcquireApp(ctx, "xolo")
	if err != nil {
		t.Fatalf("another application was blocked: %v", err)
	}
	other.Release()
	waiting, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancel()
	if _, err := store.AcquireApp(waiting, "chat"); err == nil {
		t.Fatal("a second worker acquired a held lease")
	}
	if err := first.Check(ctx); err != nil {
		t.Fatalf("held lease check: %v", err)
	}
	first.Release()
	second, err := store.AcquireApp(ctx, "chat")
	if err != nil {
		t.Fatalf("lease not released: %v", err)
	}
	second.Release()
}

func TestPurgeGuardCoversOrganizationsAndNeverStarvesReadyPurges(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provisioner := journalPool(t, f, "console_provisioner")
	owner := journalPool(t, f, "console")
	workerPool := journalPool(t, f, "console_webhook")
	worker := NewLifecycleStore(workerPool)
	store, life := NewAppSyncStore(provisioner), NewLifecycleStore(provisioner)
	actor := platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()}
	synced, err := f.store.CreateTenant(ctx, actor, platformdomain.CreateTenant{Slug: "synced", Name: "Synced", Domain: "synced.console.test", OwnerEmail: "owner@synced.test"})
	if err != nil {
		t.Fatal(err)
	}
	unsynced, err := f.store.CreateTenant(ctx, actor, platformdomain.CreateTenant{Slug: "unsynced", Name: "Unsynced", Domain: "unsynced.console.test", OwnerEmail: "owner@unsynced.test"})
	if err != nil {
		t.Fatal(err)
	}
	const organization = "94000000-0000-0000-0000-000000000001"
	const member = "94000000-0000-0000-0000-000000000002"
	if _, err := NewTenancyStore(provisioner).EnsureOrganization(ctx, journalActor, domain.Organization{TenantID: synced.ID, ID: organization, Slug: "retired", Name: "Retired", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := NewUserStore(provisioner).EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: unsynced.ID, UserID: member, Email: "leaving@unsynced.test", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.BeginTenant(ctx, "chat", synced.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.Snapshot(ctx, synced.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RecordTenant(ctx, appsyncdomain.TenantSync{AppID: "chat", TenantID: synced.ID, AttemptedAt: time.Now(), SyncedAt: snapshot.ReadAt}); err != nil {
		t.Fatal(err)
	}
	for _, deletion := range []struct{ kind, tenant, id string }{{"organization", synced.ID, organization}, {"member", unsynced.ID, member}} {
		d, err := life.ScheduleDeletion(ctx, journalActor, deletion.kind, deletion.tenant, deletion.id, nil, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := life.ConfirmExport(ctx, journalActor, deletion.kind, deletion.tenant, deletion.id, &domain.WriteCondition{UpdatedAtMicros: []int64{d.DeletedAt.UnixMicro()}}, strings.Repeat("a", 64)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET purge_after=deleted_at`); err != nil {
		t.Fatal(err)
	}
	var selected int
	if err := workerPool.QueryRow(ctx, `SELECT count(*) FROM pending_resource_purges()`).Scan(&selected); err != nil || selected != 1 {
		t.Fatalf("selected purges = %d %v, want only the ready one", selected, err)
	}
	if purged, deferred, err := worker.PurgeDue(ctx); err != nil || purged != 1 || deferred != 1 {
		t.Fatalf("purged=%d deferred=%d %v, want the ready member purged and the organization deferred", purged, deferred, err)
	}
	if ids, err := store.RecordedAppIDs(ctx); err != nil || strings.Join(ids, ",") != "chat" {
		t.Fatalf("recorded applications = %v %v", ids, err)
	}

	down, err := migrations.Files.ReadFile("000018_app_sync.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.ExecContext(ctx, string(down))
	_ = tx.Rollback()
	if err == nil || !strings.Contains(err.Error(), "sync them before rolling back") {
		t.Fatalf("rollback with a pending suspension: %v", err)
	}

	if snapshot, err = store.Snapshot(ctx, synced.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordTenant(ctx, appsyncdomain.TenantSync{AppID: "chat", TenantID: synced.ID, AttemptedAt: time.Now(), SyncedAt: snapshot.ReadAt}); err != nil {
		t.Fatal(err)
	}
	if purged, deferred, err := worker.PurgeDue(ctx); err != nil || purged != 1 || deferred != 0 {
		t.Fatalf("organization purge after sync: purged=%d deferred=%d %v", purged, deferred, err)
	}
}

func TestAppSyncStoreAppliesEventPagesAtomically(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	store := NewAppSyncStore(journalPool(t, f, "console_provisioner"))
	appStore := NewAppSyncStore(journalPool(t, f, "console_app"))
	tenant, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()},
		platformdomain.CreateTenant{Slug: "observed", Name: "Observed", Domain: "observed.console.test", OwnerEmail: "owner@observed.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.EventCursor(ctx, "chat"); err != nil || found {
		t.Fatalf("initial event cursor found=%v err=%v", found, err)
	}
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	const unknown = "99999999-0000-0000-0000-000000000000"
	if err := store.ApplyEvents(ctx, "chat", []appsyncdomain.Observation{
		{TenantID: tenant.ID, Type: "member.updated.v1", Time: at, External: true},
		{TenantID: unknown, Type: "tenant.created.v1", Time: at},
	}, "c1", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if cursor, found, err := store.EventCursor(ctx, "chat"); err != nil || !found || cursor != "c1" {
		t.Fatalf("event cursor = %q %v %v", cursor, found, err)
	}
	if progress, err := appStore.ObservationProgress(ctx); err != nil || !progress["chat"].Until.IsZero() || progress["chat"].RestartedAt.IsZero() {
		t.Fatalf("a page that did not catch up set the horizon: %+v %v", progress, err)
	}
	horizon, err := store.ObservationClock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyEvents(ctx, "chat", nil, "c1", horizon); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyEvents(ctx, "chat", nil, "c1", horizon.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	before, err := appStore.ObservationProgress(ctx)
	if err != nil || !before["chat"].Until.Equal(horizon) {
		t.Fatalf("observed until = %+v %v, want %v kept", before, err, horizon)
	}
	if err := store.RestartEvents(ctx, "chat", "c1"); err != nil {
		t.Fatal(err)
	}
	if after, err := appStore.ObservationProgress(ctx); err != nil || !after["chat"].RestartedAt.After(before["chat"].RestartedAt) || !after["chat"].Until.Equal(horizon) {
		t.Fatalf("restart progress = %+v %v", after, err)
	}
	if _, _, err := appStore.EventCursor(ctx, "chat"); err == nil {
		t.Fatal("application role read the opaque event cursor")
	}
	observations, err := appStore.TenantObservations(ctx, []string{tenant.ID, unknown})
	if err != nil || len(observations) != 1 {
		t.Fatalf("observations = %+v, %v", observations, err)
	}
	first := observations[0]
	if first.AppID != "chat" || first.LastEventType != "member.updated.v1" || !first.LastEventAt.Equal(at) || first.ObservedAt.IsZero() || first.ExternalAt.IsZero() {
		t.Fatalf("observation = %+v", first)
	}
	if err := store.ApplyEvents(ctx, "chat", []appsyncdomain.Observation{{TenantID: tenant.ID, Type: "member.created.v1", Time: at.Add(time.Minute)}}, "c2", time.Time{}); err != nil {
		t.Fatal(err)
	}
	observations, err = appStore.TenantObservations(ctx, []string{tenant.ID})
	if err != nil || observations[0].LastEventType != "member.created.v1" || !observations[0].ExternalAt.Equal(first.ExternalAt) {
		t.Fatalf("an own change must keep the last external time: %+v %v", observations, err)
	}
	if err := store.ApplyEvents(ctx, "chat", []appsyncdomain.Observation{{TenantID: tenant.ID, Type: "Not A Type", Time: at}}, "c3", time.Time{}); err == nil {
		t.Fatal("an invalid event type was stored")
	}
	if cursor, _, _ := store.EventCursor(ctx, "chat"); cursor != "c2" {
		t.Fatalf("a failed page moved the cursor to %q", cursor)
	}
	if err := store.ApplyEvents(ctx, "chat", nil, "has space", time.Time{}); err == nil {
		t.Fatal("an invalid cursor was stored")
	}
	if err := appStore.ApplyEvents(ctx, "chat", nil, "c9", time.Time{}); err == nil {
		t.Fatal("application role wrote an event cursor")
	}
	cleanupTenantData(f.owner)
	if observations, err := appStore.TenantObservations(ctx, []string{tenant.ID}); err != nil || len(observations) != 0 {
		t.Fatalf("observations outlived their tenant: %+v %v", observations, err)
	}
}

//go:build integration

package persistence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

const unknownTenant = "00000000-0000-4000-8000-000000000999"

func deletedVersion(deletedAt time.Time) *tenantdomain.WriteCondition {
	return &tenantdomain.WriteCondition{UpdatedAtMicros: []int64{deletedAt.UnixMicro()}}
}

func TestPlatformSchedulesATenantDeletion(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "leaving", "owner@leaving.test")
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, time.Hour+500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	deletion, err := f.store.TenantDeletion(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if deletion.PurgeAfter.Sub(deletion.DeletedAt) < time.Hour+500*time.Millisecond {
		t.Fatal("the grace period was rounded down")
	}
	if !deletion.ConfirmedAt.IsZero() || deletion.ExportSHA256 != "" || deletion.AwaitsApplications {
		t.Fatalf("deletion=%+v", deletion)
	}
	if holds := deletion.HeldBack(time.Now()); !slices.Equal(holds, []platformdomain.PurgeHold{platformdomain.HoldExport, platformdomain.HoldGrace}) {
		t.Fatalf("holds=%v", holds)
	}
	tenant, err := f.store.Tenant(ctx, tenantID)
	if err != nil || tenant.Status != platformdomain.StatusDeleted {
		t.Fatalf("tenant=%+v %v", tenant, err)
	}
	// The journal holds the fixed URI, the platform audit the administrator, and only
	// the journal's fact reaches applications.
	if got := f.journal(t, tenantID, "tenant.deleted", tenantID); got != 1 {
		t.Fatalf("journal=%d", got)
	}
	if got := f.audit(t, tenantID, "tenant.deletion_scheduled"); got != 1 {
		t.Fatalf("audit=%d", got)
	}
	for event, want := range map[string]int{"tenant.deleted.v1": 1, "tenant.deletion_scheduled.v1": 0} {
		if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND event_type = $2`, tenantID, event); got != want {
			t.Fatalf("%s published %d times", event, got)
		}
	}
	// A second request changes nothing and keeps the date.
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	again, err := f.store.TenantDeletion(ctx, tenantID)
	if err != nil || !again.PurgeAfter.Equal(deletion.PurgeAfter) {
		t.Fatalf("again=%+v %v", again, err)
	}
	if got := f.audit(t, tenantID, "tenant.deletion_scheduled"); got != 1 {
		t.Fatalf("audit after a second request=%d", got)
	}
	// The tenant is frozen.
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, platformdomain.Record{Name: "Renamed"}); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("update on a deleted tenant: %v", err)
	}
	if err := f.store.SetTenantStatus(ctx, f.admin, tenantID, platformdomain.StatusActive); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("reactivating a deleted tenant: %v", err)
	}
}

func TestDeletionOfAnUnknownTenant(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, unknownTenant, time.Hour); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("schedule: %v", err)
	}
	if err := f.store.CancelTenantDeletion(ctx, f.admin, unknownTenant); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id = $1`, unknownTenant); got != 0 {
		t.Fatalf("audit=%d", got)
	}
	if _, err := f.store.TenantDeletion(ctx, unknownTenant); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("read: %v", err)
	}
	tenantID, _ := f.tenant(t, "staying", "owner@staying.test")
	if _, err := f.store.TenantDeletion(ctx, tenantID); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("read without a deletion: %v", err)
	}
	if err := f.store.CancelTenantDeletion(ctx, f.admin, tenantID); err != nil {
		t.Fatalf("cancel without a deletion: %v", err)
	}
	if got := f.audit(t, tenantID, "tenant.deletion_cancelled"); got != 0 {
		t.Fatalf("a cancellation that changed nothing was audited %d times", got)
	}
	tenant, err := f.store.Tenant(ctx, tenantID)
	if err != nil || tenant.Status != platformdomain.StatusActive {
		t.Fatalf("tenant=%+v %v", tenant, err)
	}
}

// console_app schedules and cancels through its two functions, and reaches nothing else:
// confirming and purging are what make a deletion irreversible.
func TestConsoleAppCannotConfirmOrPurge(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "guarded", "owner@guarded.test")
	const request = "0123456789abcdef0123456789abcdef"
	digest := strings.Repeat("c", 64)
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`SELECT schedule_resource_deletion('tenant', $1, $1, 'urn:forged', $2, 1)`, []any{tenantID, request}},
		{`SELECT confirm_resource_export('tenant', $1, $1, $2, 'urn:forged', $3)`, []any{tenantID, digest, request}},
		{`SELECT purge_resource('tenant', $1, $1)`, []any{tenantID}},
		{`SELECT * FROM pending_resource_purges()`, nil},
		{`SELECT * FROM resource_deletions`, nil},
		{`SELECT * FROM resource_purge_events`, nil},
		{`DELETE FROM resource_deletions`, nil},
	} {
		if _, err := f.store.pool.Exec(ctx, statement.query, statement.args...); !pgCode(err, "42501") {
			t.Errorf("%s: %v", statement.query, err)
		}
	}
}

func TestCancellingADeletionGivesTheTenantBackSuspended(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "regret", "owner@regret.test")
	life := NewLifecycleStore(journalPool(t, f.platformStoreFixture, "console_provisioner"))
	worker := NewLifecycleStore(journalPool(t, f.platformStoreFixture, "console_webhook"))
	digest := strings.Repeat("c", 64)
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	first, err := f.store.TenantDeletion(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	// Even a confirmed export can be cancelled until the purge.
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantID, tenantID, deletedVersion(first.DeletedAt), digest); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CancelTenantDeletion(ctx, f.admin, tenantID); err != nil {
		t.Fatal(err)
	}
	tenant, err := f.store.Tenant(ctx, tenantID)
	if err != nil || tenant.Status != platformdomain.StatusSuspended {
		t.Fatalf("tenant=%+v %v", tenant, err)
	}
	if _, err := f.store.TenantDeletion(ctx, tenantID); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("deletion after cancelling: %v", err)
	}
	if got := f.journal(t, tenantID, "tenant.updated", tenantID); got != 1 {
		t.Fatalf("journal=%d", got)
	}
	if got := f.audit(t, tenantID, "tenant.deletion_cancelled"); got != 1 {
		t.Fatalf("audit=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND event_type = 'tenant.updated.v1'`, tenantID); got != 1 {
		t.Fatalf("published updates=%d", got)
	}
	// Nothing is left to cancel the second time.
	if err := f.store.CancelTenantDeletion(ctx, f.admin, tenantID); err != nil {
		t.Fatal(err)
	}
	if got := f.audit(t, tenantID, "tenant.deletion_cancelled"); got != 1 {
		t.Fatalf("audit after a second request=%d", got)
	}
	// The tenant is no longer frozen, and reactivating it is a separate act.
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, platformdomain.Record{Name: "Kept"}); err != nil {
		t.Fatalf("update after cancelling: %v", err)
	}
	if err := f.store.SetTenantStatus(ctx, f.admin, tenantID, platformdomain.StatusActive); err != nil {
		t.Fatalf("reactivate after cancelling: %v", err)
	}
	if err := f.store.SetTenantStatus(ctx, f.admin, tenantID, platformdomain.StatusSuspended); err != nil {
		t.Fatal(err)
	}

	// An export taken before a cancelled deletion cannot confirm the next one.
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	second, err := f.store.TenantDeletion(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if !second.ConfirmedAt.IsZero() || second.ExportSHA256 != "" {
		t.Fatalf("the confirmation survived the cancellation: %+v", second)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantID, tenantID, deletedVersion(first.DeletedAt), digest); !errors.Is(err, tenantdomain.ErrPreconditionFailed) {
		t.Fatalf("an older export: %v", err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantID, tenantID, deletedVersion(second.DeletedAt), digest); err != nil {
		t.Fatal(err)
	}

	// Cancelling first leaves the worker nothing to purge.
	f.exec(t, `UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour' WHERE tenant_id = $1`, tenantID)
	if err := f.store.CancelTenantDeletion(ctx, f.admin, tenantID); err != nil {
		t.Fatal(err)
	}
	if purged, _, err := worker.PurgeDue(ctx); err != nil || purged != 0 {
		t.Fatalf("purged=%d %v", purged, err)
	}
	if _, err := f.store.Tenant(ctx, tenantID); err != nil {
		t.Fatalf("the cancelled tenant is gone: %v", err)
	}

	// Purging first leaves nothing to cancel, and cancelling writes nothing.
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	third, err := f.store.TenantDeletion(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantID, tenantID, deletedVersion(third.DeletedAt), digest); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour' WHERE tenant_id = $1`, tenantID)
	if purged, _, err := worker.PurgeDue(ctx); err != nil || purged != 1 {
		t.Fatalf("purged=%d %v", purged, err)
	}
	if err := f.store.CancelTenantDeletion(ctx, f.admin, tenantID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Tenant(ctx, tenantID); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("the purged tenant came back: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id = $1`, tenantID); got != 0 {
		t.Fatalf("a cancellation after the purge was audited: %d", got)
	}
}

func TestDeletionStateShowsApplicationsThatHoldThePurgeBack(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "waiting", "owner@waiting.test")
	f.exec(t, `INSERT INTO app_tenant_sync (app_id, tenant_id, attempted_at) VALUES ('covered', $1, now())`, tenantID)
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	if deletion, err := f.store.TenantDeletion(ctx, tenantID); err != nil || !deletion.AwaitsApplications {
		t.Fatalf("unsynced: %+v %v", deletion, err)
	}
	f.exec(t, `UPDATE app_tenant_sync SET synced_at = clock_timestamp() WHERE tenant_id = $1`, tenantID)
	if deletion, err := f.store.TenantDeletion(ctx, tenantID); err != nil || deletion.AwaitsApplications {
		t.Fatalf("synced: %+v %v", deletion, err)
	}
}

// exportLine is what these tests read of a line of a tenant export.
type exportLine struct {
	Type           string          `json:"type"`
	ResourceType   string          `json:"resource_type"`
	Key            map[string]any  `json:"key"`
	Representation json.RawMessage `json:"representation"`
	ETag           string          `json:"etag"`
}

// The whole offboarding under a restricted database owner: scheduled by console_app,
// exported and confirmed by console_provisioner, purged by console_webhook. Afterwards no
// table holds anything of the tenant but its receipt.
func TestRestrictedOwnerOffboardsATenant(t *testing.T) {
	f := newRestrictedFixture(t)
	ctx := t.Context()
	provisioner := restrictedPool(t, f.databaseURL, "console_provisioner")
	reads, life := NewProvisioningReadStore(provisioner), NewLifecycleStore(provisioner)
	worker := NewLifecycleStore(restrictedPool(t, f.databaseURL, "console_webhook"))
	created, err := f.store.CreateTenant(ctx, f.admin, platformdomain.CreateTenant{
		Slug: "offboarded", Name: "Offboarded", Domain: "offboarded.console.test", OwnerEmail: "owner@offboarded.test",
		Record:   platformdomain.Record{LegalName: "Offboarded SAS", Country: "FR", RegistrationNumber: "123", ExternalReference: "CRM-1"},
		Contacts: []platformdomain.NewContact{{Email: "dpo@offboarded.test", DisplayName: "Dana", Functions: []string{"privacy"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tenantID := created.ID
	kept := f.tenant(t, "kept", "owner@kept.test")

	// Rows the tenant holds outside its own tables, written while it can still change.
	var organizationID, memberID string
	if err := f.super.QueryRow(`SELECT id FROM organizations WHERE tenant_id = $1`, tenantID).Scan(&organizationID); err != nil {
		t.Fatal(err)
	}
	if err := f.super.QueryRow(`SELECT id FROM users WHERE tenant_id = $1 AND email = 'dpo@offboarded.test'`, tenantID).Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO teams (tenant_id, organization_id, slug, name) VALUES ($1, $2, 'core', 'Core')`, tenantID, organizationID)
	f.exec(t, `INSERT INTO app_tenant_sync (app_id, tenant_id, attempted_at) VALUES ('covered', $1, now())`, tenantID)
	f.exec(t, `INSERT INTO app_member_sync (app_id, tenant_id, member_id, etag) VALUES ('covered', $1, $2, 'etag')`, tenantID, memberID)
	f.exec(t, `INSERT INTO app_tenant_observation (app_id, tenant_id, last_event_type, last_event_at, observed_at) VALUES ('covered', $1, 'tenant.updated', now(), now())`, tenantID)

	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, time.Hour); err != nil {
		t.Fatalf("schedule as console_app: %v", err)
	}
	deletion, err := f.store.TenantDeletion(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}

	var export bytes.Buffer
	count, err := reads.ExportTenant(ctx, tenantID, &export)
	if err != nil {
		t.Fatalf("export as console_provisioner: %v", err)
	}
	lines := bytes.Split(bytes.TrimSpace(export.Bytes()), []byte("\n"))
	if int64(len(lines)) != count {
		t.Fatalf("count=%d lines=%d", count, len(lines))
	}
	families := map[string]int{}
	for index, raw := range lines {
		var line exportLine
		if err := json.Unmarshal(raw, &line); err != nil {
			t.Fatal(err)
		}
		families[line.ResourceType]++
		if line.Key["tenant_id"] != tenantID {
			t.Fatalf("line %d belongs to %v", index, line.Key)
		}
		if index == 0 && (line.ResourceType != "tenant" || !strings.Contains(string(line.Representation), `"deleted"`)) {
			t.Fatalf("first line: %s", raw)
		}
	}
	for _, family := range []string{"tenant", "tenant_domain", "organization", "member", "organization_membership", "team", "tenant_record", "tenant_contact", "tenant_event"} {
		if families[family] == 0 {
			t.Errorf("the export has no %s: %v", family, families)
		}
	}
	for _, want := range []string{"Offboarded SAS", "CRM-1", "dpo@offboarded.test", `"privacy"`, "tenant.deleted", "urn:console:actor:platform"} {
		if !bytes.Contains(export.Bytes(), []byte(want)) {
			t.Errorf("the export lacks %q", want)
		}
	}
	if bytes.Contains(export.Bytes(), []byte("kept")) {
		t.Fatal("the export holds another tenant")
	}

	// An instance export keeps its seven families, and only those.
	var instance bytes.Buffer
	if _, err := reads.Export(ctx, &instance); err != nil {
		t.Fatal(err)
	}
	for _, offboarding := range []string{"tenant_record", "tenant_contact", "tenant_event"} {
		if bytes.Contains(instance.Bytes(), []byte(offboarding)) {
			t.Fatalf("the instance export gained %s", offboarding)
		}
	}
	if !bytes.Contains(instance.Bytes(), []byte(kept)) {
		t.Fatal("the instance export lost a tenant")
	}

	sum := sha256.Sum256(export.Bytes())
	digest := hex.EncodeToString(sum[:])
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantID, tenantID, deletedVersion(deletion.DeletedAt), digest); err != nil {
		t.Fatalf("confirm as console_provisioner: %v", err)
	}
	f.exec(t, `UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour' WHERE tenant_id = $1`, tenantID)

	// The application has not received the suspension yet.
	if purged, deferred, err := worker.PurgeDue(ctx); err != nil || purged != 0 || deferred != 1 {
		t.Fatalf("purged=%d deferred=%d %v", purged, deferred, err)
	}
	state, err := f.store.TenantDeletion(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	if holds := state.HeldBack(time.Now()); !slices.Equal(holds, []platformdomain.PurgeHold{platformdomain.HoldApplications}) || state.ExportSHA256 != digest {
		t.Fatalf("holds=%v state=%+v", holds, state)
	}
	var reference string
	if err := f.super.QueryRow(`SELECT reference FROM tenant_profiles WHERE tenant_id = $1`, tenantID).Scan(&reference); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE app_tenant_sync SET synced_at = clock_timestamp() WHERE tenant_id = $1`, tenantID)
	if purged, _, err := worker.PurgeDue(ctx); err != nil || purged != 1 {
		t.Fatalf("purged=%d %v", purged, err)
	}

	// Every column naming a tenant, in every table, today and in any future migration.
	columns, err := f.super.Query(`SELECT c.table_name, c.column_name FROM information_schema.columns c
		JOIN information_schema.tables s ON s.table_schema = c.table_schema AND s.table_name = c.table_name AND s.table_type = 'BASE TABLE'
		WHERE c.table_schema = 'public' AND c.column_name IN ('tenant_id', 'active_tenant_id', 'target_tenant_id') ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	type column struct{ table, name string }
	var scoped []column
	for columns.Next() {
		var item column
		if err := columns.Scan(&item.table, &item.name); err != nil {
			t.Fatal(err)
		}
		scoped = append(scoped, item)
	}
	if err := columns.Close(); err != nil {
		t.Fatal(err)
	}
	if len(scoped) < 15 {
		t.Fatalf("the residue check found only %d columns", len(scoped))
	}
	for _, item := range scoped {
		query := `SELECT count(*) FROM ` + item.table + ` WHERE ` + item.name + ` = $1`
		want := 0
		switch item.table {
		case "resource_purge_events":
			want = 1
		case "change_publication":
			// The terminal notification tells consumers to forget the tenant.
			query += ` AND event_type <> 'tenant.purged.v1'`
		}
		if got := f.count(t, query, tenantID); got != want {
			t.Errorf("%s.%s holds %d rows of the purged tenant", item.table, item.name, got)
		}
	}
	if got := f.count(t, `SELECT count(*) FROM tenants WHERE id = $1`, tenantID); got != 0 {
		t.Fatal("the tenant survived")
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id LIKE $1`, tenantID+"%"); got != 0 {
		t.Fatalf("platform audit rows left=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1`, kept); got != 1 {
		t.Fatalf("the other tenant lost its accounts: %d", got)
	}

	// The receipt names the contract and the export, no person, and never leaves the
	// console through the feed.
	receipts, err := life.PurgeReceipts(ctx)
	if err != nil {
		t.Fatalf("receipts as console_provisioner: %v", err)
	}
	if len(receipts) != 1 || receipts[0].Reference != reference || receipts[0].ExportSHA256 != digest || receipts[0].ResourceType != "tenant" || receipts[0].PurgedAt.IsZero() || !strings.Contains(string(receipts[0].Key), tenantID) {
		t.Fatalf("receipts=%+v", receipts)
	}
	encoded, err := json.Marshal(receipts[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "@") || strings.Contains(string(encoded), "Offboarded") {
		t.Fatalf("the receipt names a person: %s", encoded)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE to_jsonb(change_publication)::text LIKE '%' || $1 || '%'`, reference); got != 0 {
		t.Fatalf("the reference reached the feed %d times", got)
	}
}

func TestExportOfAnUnknownTenantFails(t *testing.T) {
	f := newRecordFixture(t)
	var out bytes.Buffer
	reads := NewProvisioningReadStore(journalPool(t, f.platformStoreFixture, "console_provisioner"))
	if _, err := reads.ExportTenant(t.Context(), unknownTenant, &out); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("err=%v", err)
	}
	if out.Len() != 0 {
		t.Fatalf("wrote %q", out.String())
	}
}

func TestTenantOffboardingMigrationRollsBack(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "rollback", "owner@rollback.test")
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	deletion, err := f.store.TenantDeletion(ctx, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	engine, db, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	migrateToVersion(t, engine, 26)
	for _, statement := range []string{`SELECT platform_cancel_tenant_deletion(gen_random_uuid(), '')`, `SELECT * FROM tenant_deletion_state(gen_random_uuid())`} {
		if _, err := f.owner.Exec(statement); !pgCode(err, "42883") {
			t.Errorf("%s survived the rollback: %v", statement, err)
		}
	}
	if _, err := f.owner.Exec(`SELECT reference FROM resource_purge_events`); !pgCode(err, "42703") {
		t.Fatalf("the reference survived the rollback: %v", err)
	}
	provisioner := journalPool(t, f.platformStoreFixture, "console_provisioner")
	if _, err := provisioner.Exec(ctx, `SELECT * FROM resource_purge_events`); !pgCode(err, "42501") {
		t.Fatalf("the receipts grant survived the rollback: %v", err)
	}
	// The pending deletion survives, and the restored function purges it.
	life := NewLifecycleStore(provisioner)
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantID, tenantID, deletedVersion(deletion.DeletedAt), strings.Repeat("c", 64)); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour' WHERE tenant_id = $1`, tenantID)
	if purged, _, err := NewLifecycleStore(journalPool(t, f.platformStoreFixture, "console_webhook")).PurgeDue(ctx); err != nil || purged != 1 {
		t.Fatalf("purged=%d %v", purged, err)
	}
	if err := engine.Up(); err != nil {
		t.Fatalf("apply 000027 and later: %v", err)
	}
	// A purge from before the column has a receipt without a reference.
	receipts, err := NewLifecycleStore(journalPool(t, f.platformStoreFixture, "console_provisioner")).PurgeReceipts(ctx)
	if err != nil || len(receipts) != 1 || receipts[0].Reference != "" {
		t.Fatalf("receipts=%+v %v", receipts, err)
	}
	second, _ := f.tenant(t, "again", "owner@again.test")
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, second, time.Hour); err != nil {
		t.Fatalf("schedule after re-applying: %v", err)
	}
}

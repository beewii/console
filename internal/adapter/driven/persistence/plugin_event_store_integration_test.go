//go:build integration

package persistence

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

const eventTenant = "94000000-0000-0000-0000-000000000001"

// eventFixture is a feed with one tenant created and renamed twice, read by
// the application role.
func eventFixture(t *testing.T) (platformStoreFixture, *PluginEventStore, func(name string)) {
	t.Helper()
	f := newPlatformStoreFixture(t)
	tenants := NewTenancyStore(journalPool(t, f, "console_provisioner"))
	rename := func(name string) {
		t.Helper()
		if _, err := tenants.EnsureTenant(t.Context(), journalActor, domain.Tenant{ID: eventTenant, Slug: "events", Name: name, Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	rename("Created")
	return f, NewPluginEventStore(journalPool(t, f, "console_app")), rename
}

func TestPluginEventCursorStartsAtTheHorizonAndReadsIdentifiers(t *testing.T) {
	f, store, rename := eventFixture(t)
	ctx := t.Context()
	lease, err := store.Acquire(ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	cursor, err := lease.Cursor(ctx)
	if err != nil || cursor != (PluginEventCursor{Sequence: 1}) {
		t.Fatalf("first cursor = %+v, %v", cursor, err)
	}
	rename("Second")
	rename("Third")
	page, err := lease.Read(ctx, cursor.Sequence, []string{"tenant.updated.v1"}, 10)
	if err != nil || len(page.Events) != 2 || page.Through != 3 || page.Expired {
		t.Fatalf("page = %+v, %v", page, err)
	}
	event := page.Events[0]
	if event.Sequence != 2 || event.Type != "tenant.updated.v1" || event.TenantID != eventTenant || event.ResourceType != "tenant" || string(event.ResourceKey) != `{"tenant_id": "`+eventTenant+`"}` || event.ID == "" || event.ETag == "" || event.OccurredAt.IsZero() {
		t.Fatalf("event = %+v", event)
	}
	// A full page stops at its last event, and another type reads through the
	// horizon with nothing.
	if full, err := lease.Read(ctx, 1, []string{"tenant.updated.v1"}, 1); err != nil || len(full.Events) != 1 || full.Through != 2 {
		t.Fatalf("full page = %+v, %v", full, err)
	}
	// A limit outside what plugin_event_page serves is clamped, so a page
	// never reads through rows it did not return.
	if clamped, err := lease.Read(ctx, 1, []string{"tenant.updated.v1"}, 0); err != nil || len(clamped.Events) != 1 || clamped.Through != 2 {
		t.Fatalf("page of limit 0 = %+v, %v", clamped, err)
	}
	if none, err := lease.Read(ctx, 1, []string{"member.updated.v1"}, 10); err != nil || len(none.Events) != 0 || none.Through != 3 {
		t.Fatalf("other type = %+v, %v", none, err)
	}
	// The application role still reads no publication table.
	app := journalPool(t, f, "console_app")
	for _, query := range []string{`SELECT count(*) FROM change_publication`, `SELECT count(*) FROM change_publication_state`} {
		var count int
		if err := app.QueryRow(ctx, query).Scan(&count); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("%s as console_app: %v", query, err)
		}
	}
}

func TestPluginEventCursorMovesForwardOnly(t *testing.T) {
	_, store, rename := eventFixture(t)
	ctx := t.Context()
	rename("Second")
	lease, err := store.Acquire(ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	at := time.Now().Add(time.Minute).Truncate(time.Microsecond)
	// The attempts belong to the event retried: the cursor stops just
	// before it.
	if err := lease.Retry(ctx, 5, 2, at); err != nil {
		t.Fatal(err)
	}
	if cursor, err := lease.Cursor(ctx); err != nil || cursor.Sequence != 4 || cursor.Attempts != 2 || !cursor.NextAttemptAt.Equal(at) {
		t.Fatalf("retrying cursor = %+v, %v", cursor, err)
	}
	if err := lease.Retry(ctx, 4, 1, at); err == nil {
		t.Fatal("a retry moved the cursor back")
	}
	if err := lease.Advance(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if cursor, err := lease.Cursor(ctx); err != nil || cursor != (PluginEventCursor{Sequence: 5}) {
		t.Fatalf("advanced cursor = %+v, %v", cursor, err)
	}
	if err := lease.Advance(ctx, 1); err == nil {
		t.Fatal("the cursor moved back")
	}
}

func TestPluginEventLeaseExcludesAnotherProcess(t *testing.T) {
	f, store, _ := eventFixture(t)
	ctx := t.Context()
	first, err := store.Acquire(ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	// Another plugin is not held up.
	other, err := store.Acquire(ctx, "other")
	if err != nil {
		t.Fatal(err)
	}
	other.Release()
	waiting, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if second, err := store.Acquire(waiting, "example"); err == nil {
		second.Release()
		t.Fatal("two leases of one plugin")
	}
	acquired := make(chan error, 1)
	go func() {
		second, err := store.Acquire(ctx, "example")
		if err == nil {
			second.Release()
		}
		acquired <- err
	}()
	time.Sleep(100 * time.Millisecond)
	first.Release()
	if err := <-acquired; err != nil {
		t.Fatalf("lease after release: %v", err)
	}

	// A lease whose session is gone writes nothing more.
	lost, err := store.Acquire(ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	defer lost.Release()
	if _, err := f.owner.Exec(`SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND granted AND pid <> pg_backend_pid() AND objid = (hashtextextended('plugin-events:example', 0) & 4294967295)::oid`); err != nil {
		t.Fatal(err)
	}
	if err := lost.Advance(ctx, 1); err == nil {
		t.Fatal("a lost lease advanced the cursor")
	}
}

func TestPluginEventFailureAdvancesTogetherAndIsBounded(t *testing.T) {
	f, store, rename := eventFixture(t)
	ctx := t.Context()
	rename("Second")
	lease, err := store.Acquire(ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	failure := PluginEventFailure{Sequence: 2, EventID: "94000000-0000-0000-0000-0000000000ee", EventType: "tenant.updated.v1", Attempts: 10, Reason: "timeout"}
	// A failure behind the cursor is refused whole.
	if err := lease.Advance(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if err := lease.Fail(ctx, failure, 1); err == nil {
		t.Fatal("a failure moved the cursor back")
	}
	var count int
	if err := f.owner.QueryRow(`SELECT count(*) FROM plugin_event_failures`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failures after a refused one = %d, %v", count, err)
	}
	for range keptEventFailures + 5 {
		if err := lease.Fail(ctx, failure, 2); err != nil {
			t.Fatal(err)
		}
	}
	if err := lease.Fail(ctx, PluginEventFailure{Sequence: 2, Reason: "expired"}, 2); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT count(*) FROM plugin_event_failures WHERE plugin_name = 'example'`).Scan(&count); err != nil || count != keptEventFailures {
		t.Fatalf("kept failures = %d, %v", count, err)
	}
	statuses, err := store.Status(ctx, 2)
	if err != nil || len(statuses) != 1 {
		t.Fatalf("status = %+v, %v", statuses, err)
	}
	status := statuses[0]
	if status.Plugin != "example" || status.Sequence != 2 || status.Horizon != 2 || len(status.Failures) != 2 || status.Failures[0].Reason != "expired" || status.Failures[0].EventID != "" || status.Failures[1].EventID != failure.EventID || status.Failures[1].Attempts != 10 {
		t.Fatalf("status = %+v", status)
	}
	if _, err := f.owner.Exec(`SELECT forget_plugin('example')`); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT (SELECT count(*) FROM plugin_event_failures) + (SELECT count(*) FROM plugin_event_cursors)`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("event state after forget_plugin = %d, %v", count, err)
	}
}

func TestPluginEventReadBelowTheRetentionFloorExpires(t *testing.T) {
	f, store, rename := eventFixture(t)
	ctx := t.Context()
	lease, err := store.Acquire(ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	rename("Second")
	rename("Third")
	if _, err := f.owner.Exec(`SELECT prune_change_history(now(), now())`); err != nil {
		t.Fatal(err)
	}
	page, err := lease.Read(ctx, 1, []string{"tenant.updated.v1"}, 10)
	if err != nil || !page.Expired || page.Through != 3 || len(page.Events) != 0 {
		t.Fatalf("page below the floor = %+v, %v", page, err)
	}
	if page, err := lease.Read(ctx, 3, []string{"tenant.updated.v1"}, 10); err != nil || page.Expired || page.Through != 3 {
		t.Fatalf("page at the floor = %+v, %v", page, err)
	}
}

func TestPluginEventsMigrationRunsDownAndUp(t *testing.T) {
	f, store, _ := eventFixture(t)
	ctx := t.Context()
	lease, err := store.Acquire(ctx, "example")
	if err != nil {
		t.Fatal(err)
	}
	lease.Release()
	engine, owner, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = engine.Close()
		_ = owner.Close()
	}()
	if err := engine.Steps(-1); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := owner.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename LIKE 'plugin_event_%'`).Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("event tables after down = %d, %v", tables, err)
	}
	if _, err := owner.Exec(`SELECT forget_plugin('example')`); err != nil {
		t.Fatalf("forget_plugin after down: %v", err)
	}
	if err := engine.Steps(1); err != nil {
		t.Fatal(err)
	}
	if err := owner.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname = 'public' AND tablename LIKE 'plugin_event_%'`).Scan(&tables); err != nil || tables != 2 {
		t.Fatalf("event tables after up = %d, %v", tables, err)
	}
}

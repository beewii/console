//go:build integration

package persistence

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/beewii/console/internal/adapter/driven/persistence/migrations"
	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	"github.com/beewii/console/internal/core/tenancy/domain"
)

const (
	activationTenantA = "93000000-0000-0000-0000-00000000000a"
	activationTenantB = "93000000-0000-0000-0000-00000000000b"
)

func activationFixture(t *testing.T) (platformStoreFixture, *PluginActivationStore) {
	t.Helper()
	f := newPlatformStoreFixture(t)
	tenancy := NewTenancyStore(journalPool(t, f, "console_provisioner"))
	for _, id := range []string{activationTenantA, activationTenantB} {
		if _, err := tenancy.EnsureTenant(t.Context(), journalActor, domain.Tenant{ID: id, Slug: "activation-" + id[len(id)-1:], Name: "Activation", Status: domain.StatusActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	return f, NewPluginActivationStore(journalPool(t, f, "console_app"))
}

func activationEvents(t *testing.T, f platformStoreFixture, tenantID string) []string {
	t.Helper()
	rows, err := f.owner.QueryContext(t.Context(), `SELECT plugin_name || ' ' || action FROM plugin_activation_events WHERE tenant_id = $1 ORDER BY id`, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var events []string
	for rows.Next() {
		var event string
		if err := rows.Scan(&event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}

func TestPluginOfferRevisions(t *testing.T) {
	f, store := activationFixture(t)
	ctx := t.Context()
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	// Two editors who read revision 0: the second is stale.
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceNone}); !errors.Is(err, pluginsdomain.ErrStale) {
		t.Fatalf("stale first offer: %v", err)
	}
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceListed, Tenants: []string{activationTenantA}, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceAll, Revision: 1}); !errors.Is(err, pluginsdomain.ErrStale) {
		t.Fatalf("stale offer: %v", err)
	}
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceListed, Tenants: []string{"93000000-0000-0000-0000-0000000000ff"}, Revision: 2}); !errors.Is(err, pluginsdomain.ErrNotFound) {
		t.Fatalf("offer to an unknown tenant: %v", err)
	}
	// The down migration refuses while an offer remains, the audit of
	// another tenant's activations included.
	owner := journalPool(t, f, "console")
	down, err := migrations.Files.ReadFile("000036_plugin_activation.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, string(down)); err == nil || !strings.Contains(err.Error(), "plugin offers or activations exist") {
		t.Fatalf("down migration with an offer: %v", err)
	}
	_ = tx.Rollback(ctx)
	offers, err := store.Offers(ctx)
	if err != nil || len(offers) != 1 || offers[0].Audience != pluginsdomain.AudienceListed || offers[0].Revision != 2 || !slices.Equal(offers[0].Tenants, []string{activationTenantA}) {
		t.Fatalf("offers = %+v, %v", offers, err)
	}
	for tenant, want := range map[string][]string{activationTenantA: {"example"}, activationTenantB: nil} {
		if offered, err := store.OfferedTo(ctx, tenant); err != nil || !slices.Equal(offered, want) {
			t.Fatalf("offered to %s = %v, %v", tenant, offered, err)
		}
	}
}

func TestPluginActivationAndItsAudit(t *testing.T) {
	f, store := activationFixture(t)
	ctx := t.Context()
	var tenancyEvents int
	if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM tenancy_events`).Scan(&tenancyEvents); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(ctx, activationTenantA, "example", ""); !errors.Is(err, pluginsdomain.ErrNotOffered) {
		t.Fatalf("enable a plugin not offered: %v", err)
	}
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	if enabled, err := store.Enable(ctx, activationTenantA, "example", ""); err != nil || !enabled {
		t.Fatalf("enable = %v, %v", enabled, err)
	}
	// A repeated enable changes nothing.
	if enabled, err := store.Enable(ctx, activationTenantA, "example", ""); err != nil || enabled {
		t.Fatalf("repeated enable = %v, %v", enabled, err)
	}
	if got, err := store.Enabled(ctx, activationTenantA); err != nil || !slices.Equal(got, []string{"example"}) {
		t.Fatalf("enabled = %v, %v", got, err)
	}
	if got, err := store.Enabled(ctx, activationTenantB); err != nil || len(got) != 0 {
		t.Fatalf("another tenant sees %v, %v", got, err)
	}
	if disabled, err := store.Disable(ctx, activationTenantA, "example", ""); err != nil || !disabled {
		t.Fatalf("disable = %v, %v", disabled, err)
	}
	if disabled, err := store.Disable(ctx, activationTenantA, "example", ""); err != nil || disabled {
		t.Fatalf("repeated disable = %v, %v", disabled, err)
	}
	if events := activationEvents(t, f, activationTenantA); strings.Join(events, "|") != "example enabled|example disabled" {
		t.Fatalf("events = %q", events)
	}
	var after int
	if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM tenancy_events`).Scan(&after); err != nil || after != tenancyEvents {
		t.Fatalf("tenancy_events grew from %d to %d: %v", tenancyEvents, after, err)
	}
	if _, err := store.Enable(ctx, "93000000-0000-0000-0000-0000000000ff", "example", ""); !errors.Is(err, pluginsdomain.ErrNotFound) {
		t.Fatalf("enable for an unknown tenant: %v", err)
	}
}

// repeatableReadPool connects as role with repeatable read as the default
// isolation, which a store must override where it relies on read committed.
func repeatableReadPool(t *testing.T, f platformStoreFixture, role string) *pgxpool.Pool {
	t.Helper()
	pool, err := Open(t.Context(), roleDatabaseURL(t, f.databaseURL, role, role)+"&default_transaction_isolation=repeatable%20read", 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var isolation string
	if err := pool.QueryRow(t.Context(), `SHOW default_transaction_isolation`).Scan(&isolation); err != nil || isolation != "repeatable read" {
		t.Fatalf("isolation = %q, %v", isolation, err)
	}
	return pool
}

// An offer change waits for an enable in progress, then withdraws what it
// committed: no activation outlives the offer that allowed it, whatever the
// default isolation of the connection.
func TestPluginWithdrawalWaitsForAnEnableInProgress(t *testing.T) {
	for _, repeatable := range []bool{false, true} {
		t.Run(fmt.Sprintf("repeatable=%v", repeatable), func(t *testing.T) {
			f, store := activationFixture(t)
			if repeatable {
				store = NewPluginActivationStore(repeatableReadPool(t, f, "console_app"))
			}
			testWithdrawalWaitsForAnEnable(t, f, store)
		})
	}
}

func testWithdrawalWaitsForAnEnable(t *testing.T, f platformStoreFixture, store *PluginActivationStore) {
	ctx := t.Context()
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	// An uncommitted row of the same pair stalls the enable at its insert,
	// once it holds the offer.
	owner := journalPool(t, f, "console")
	blocker, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `INSERT INTO plugin_activations (tenant_id, plugin_name) VALUES ($1, 'example')`, activationTenantA); err != nil {
		t.Fatal(err)
	}
	enableDone := make(chan error, 1)
	go func() {
		_, err := store.Enable(ctx, activationTenantA, "example", "")
		enableDone <- err
	}()
	waitForLockWaiters(t, f, 1)
	type result struct {
		revoked []string
		err     error
	}
	withdrawn := make(chan result, 1)
	go func() {
		revoked, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceListed, Tenants: []string{activationTenantB}, Revision: 1})
		withdrawn <- result{revoked, err}
	}()
	waitForLockWaiters(t, f, 2)
	select {
	case got := <-withdrawn:
		t.Fatalf("the withdrawal did not wait for the enable: %+v", got)
	default:
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-enableDone; err != nil {
		t.Fatal(err)
	}
	got := <-withdrawn
	if got.err != nil || !slices.Equal(got.revoked, []string{activationTenantA}) {
		t.Fatalf("withdrawal = %+v", got)
	}
	if enabled, err := store.Enabled(ctx, activationTenantA); err != nil || len(enabled) != 0 {
		t.Fatalf("enabled after the withdrawal = %v, %v", enabled, err)
	}
	if events := activationEvents(t, f, activationTenantA); strings.Join(events, "|") != "example enabled|example withdrawn" {
		t.Fatalf("events = %q", events)
	}
	// An enable started after the withdrawal is refused.
	if _, err := store.Enable(ctx, activationTenantA, "example", ""); !errors.Is(err, pluginsdomain.ErrNotOffered) {
		t.Fatalf("enable after the withdrawal: %v", err)
	}
}

func TestPluginActivationOfATenantPendingDeletionAndItsPurge(t *testing.T) {
	f, store := activationFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "console_provisioner")
	worker := journalPool(t, f, "console_webhook")
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "other", Audience: pluginsdomain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	for _, plugin := range []string{"example", "other"} {
		if _, err := store.Enable(ctx, activationTenantB, plugin, ""); err != nil {
			t.Fatal(err)
		}
	}
	// other is off again, yet its data may remain: the purge notices it too.
	if _, err := store.Disable(ctx, activationTenantB, "other", ""); err != nil {
		t.Fatal(err)
	}
	life := NewLifecycleStore(provision)
	deletion, err := life.ScheduleDeletion(ctx, journalActor, "tenant", activationTenantB, activationTenantB, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Writable(ctx, activationTenantB); !errors.Is(err, pluginsdomain.ErrDeleted) {
		t.Fatalf("writable tenant pending deletion: %v", err)
	}
	if err := store.Writable(ctx, activationTenantA); err != nil {
		t.Fatalf("writable live tenant: %v", err)
	}
	if err := store.Writable(ctx, "93000000-0000-0000-0000-0000000000ff"); !errors.Is(err, pluginsdomain.ErrNotFound) {
		t.Fatalf("writable unknown tenant: %v", err)
	}
	if _, err := store.Enable(ctx, activationTenantB, "other", ""); !errors.Is(err, pluginsdomain.ErrDeleted) {
		t.Fatalf("enable for a tenant pending deletion: %v", err)
	}
	if _, err := store.Disable(ctx, activationTenantB, "example", ""); !errors.Is(err, pluginsdomain.ErrDeleted) {
		t.Fatalf("disable for a tenant pending deletion: %v", err)
	}

	type notice struct {
		tenant  string
		plugins []string
		live    bool
	}
	var notices []notice
	noticing := NewNoticingLifecycleStore(worker, func(ctx context.Context, tenantID string, plugins []string) {
		// The notice runs before the purge, which has not deleted the tenant.
		var live bool
		if err := f.owner.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tenants WHERE id = $1)`, tenantID).Scan(&live); err != nil {
			t.Error(err)
		}
		notices = append(notices, notice{tenantID, plugins, live})
	})
	// Neither an unconfirmed nor an early deletion is noticed.
	if purged, _, err := noticing.PurgeDue(ctx); err != nil || purged != 0 || len(notices) != 0 {
		t.Fatalf("unconfirmed purge = %d, %v, notices %+v", purged, err, notices)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", activationTenantB, activationTenantB, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	if noticed, err := noticing.purgeNoticedTenant(ctx, activationTenantB); err != nil || noticed || len(notices) != 0 {
		t.Fatalf("early purge = %v, %v, notices %+v", noticed, err, notices)
	}
	// A withdrawal reaches a tenant pending deletion.
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceListed, Tenants: []string{activationTenantA}, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if events := activationEvents(t, f, activationTenantB); strings.Join(events, "|") != "example enabled|other enabled|other disabled|example withdrawn" {
		t.Fatalf("events = %q", events)
	}
	if _, err := f.owner.ExecContext(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE tenant_id=$1`, activationTenantB); err != nil {
		t.Fatal(err)
	}
	if purged, deferred, err := noticing.PurgeDue(ctx); err != nil || purged != 1 || deferred != 0 {
		t.Fatalf("tenant purge = %d purged, %d deferred, %v", purged, deferred, err)
	}
	if len(notices) != 1 || notices[0].tenant != activationTenantB || !slices.Equal(notices[0].plugins, []string{"example", "other"}) || !notices[0].live {
		t.Fatalf("notices = %+v", notices)
	}
	var left int
	if err := f.owner.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM plugin_activations WHERE tenant_id=$1) + (SELECT count(*) FROM plugin_activation_events WHERE tenant_id=$1) + (SELECT count(*) FROM tenants WHERE id=$1)`, activationTenantB).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows left after the purge = %d, %v", left, err)
	}
}

// A deletion cancelled while the worker waits for the lifecycle lock is
// neither announced nor purged, whatever the default isolation.
func TestPurgeNoticeSkipsADeletionCancelledWhileItWaited(t *testing.T) {
	f, store := activationFixture(t)
	ctx := t.Context()
	provision := journalPool(t, f, "console_provisioner")
	owner := journalPool(t, f, "console")
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(ctx, activationTenantB, "example", ""); err != nil {
		t.Fatal(err)
	}
	life := NewLifecycleStore(provision)
	deletion, err := life.ScheduleDeletion(ctx, journalActor, "tenant", activationTenantB, activationTenantB, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", activationTenantB, activationTenantB, &domain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("e", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at=clock_timestamp()-interval '2 hours',purge_after=clock_timestamp()-interval '1 hour' WHERE tenant_id=$1`, activationTenantB); err != nil {
		t.Fatal(err)
	}
	// A canceller holds the exclusive lock while the worker waits for it,
	// then withdraws the confirmation and commits.
	cancel, err := owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cancel.Rollback(ctx) }()
	if _, err := cancel.Exec(ctx, `SELECT pg_advisory_xact_lock(1935761755,2)`); err != nil {
		t.Fatal(err)
	}
	var notices []string
	noticing := NewNoticingLifecycleStore(repeatableReadPool(t, f, "console_webhook"), func(_ context.Context, tenantID string, _ []string) {
		notices = append(notices, tenantID)
	})
	type result struct {
		purged bool
		err    error
	}
	done := make(chan result, 1)
	go func() {
		purged, err := noticing.purgeNoticedTenant(ctx, activationTenantB)
		done <- result{purged, err}
	}()
	waitForLockWaiters(t, f, 1)
	if _, err := cancel.Exec(ctx, `UPDATE resource_deletions SET confirmed_at = NULL, export_sha256 = NULL WHERE tenant_id = $1 AND resource_id = $1`, activationTenantB); err != nil {
		t.Fatal(err)
	}
	if err := cancel.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.purged || len(notices) != 0 {
		t.Fatalf("purge after a cancellation = %+v, notices %v", got, notices)
	}
}

func TestForgetPluginRemovesWhatTheHostKeeps(t *testing.T) {
	f, store := activationFixture(t)
	ctx := t.Context()
	app := journalPool(t, f, "console_app")
	settings, err := NewPluginSettingsStore(app, bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	for _, plugin := range []string{"example", "other"} {
		if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: plugin, Audience: pluginsdomain.AudienceAll}); err != nil {
			t.Fatal(err)
		}
		for _, tenant := range []string{activationTenantA, activationTenantB} {
			if _, err := store.Enable(ctx, tenant, plugin, ""); err != nil {
				t.Fatal(err)
			}
			if err := settings.SaveConfig(ctx, tenant, plugin, `{"kept": true}`); err != nil {
				t.Fatal(err)
			}
			if err := settings.SetSecret(ctx, tenant, plugin, "token", "s3cret"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := f.owner.ExecContext(ctx, `INSERT INTO plugin_role_grants (plugin_name, permission, role) VALUES ('example', 'example.manage', 'tenant:owner'), ('other', 'other.manage', 'tenant:owner')`); err != nil {
		t.Fatal(err)
	}
	if err := store.Forget(ctx, "example"); err == nil {
		t.Fatal("the application role forgot a plugin")
	}
	if err := NewPluginActivationStore(journalPool(t, f, "console")).Forget(ctx, "example"); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"plugin_offers", "plugin_activations", "plugin_activation_events", "plugin_role_grants", "plugin_configs", "plugin_secrets"} {
		var example, other int
		if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE plugin_name = 'example'), count(*) FILTER (WHERE plugin_name = 'other') FROM `+table).Scan(&example, &other); err != nil {
			t.Fatal(err)
		}
		if example != 0 || other == 0 {
			t.Errorf("%s: example rows = %d, other rows = %d", table, example, other)
		}
	}
	if _, err := app.Exec(ctx, `SELECT plugin_activated_tenants()`); err == nil {
		t.Fatal("the application role reads the activated tenants of a plugin")
	}
}

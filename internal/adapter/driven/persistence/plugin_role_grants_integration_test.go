//go:build integration

package persistence

import (
	"os"
	"reflect"
	"sync"
	"testing"
)

func TestPluginRoleGrantsSeedAndLookup(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	app := journalPool(t, f, "console_app")
	grants := NewPluginRoleGrants(app)
	granted := func(plugin string, roles ...string) map[string][]string {
		t.Helper()
		keys, err := grants.Granted(ctx, plugin, roles)
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}

	defaults := map[string][]string{
		"billing.read":  {"tenant:owner", "organization:member"},
		"billing.write": {"tenant:owner"},
		"billing.audit": nil,
	}
	for range 2 {
		if err := grants.Seed(ctx, "billing", defaults); err != nil {
			t.Fatal(err)
		}
	}
	if err := grants.Seed(ctx, "other", map[string][]string{"other.read": {"tenant:owner"}}); err != nil {
		t.Fatal(err)
	}
	if got := granted("billing", "tenant:owner"); !reflect.DeepEqual(got, map[string][]string{"billing.read": {"tenant:owner"}, "billing.write": {"tenant:owner"}}) {
		t.Fatalf("owner grants = %v", got)
	}
	if got := granted("billing", "organization:member", "tenant:owner"); !reflect.DeepEqual(got["billing.read"], []string{"organization:member", "tenant:owner"}) {
		t.Fatalf("grants by role = %v", got)
	}
	if got := granted("billing"); len(got) != 0 {
		t.Fatalf("grants without a role = %v", got)
	}

	// Seeding another manifest, as a replica on another binary does, adds
	// its defaults and removes nothing; another plugin keeps its grants.
	if err := grants.Seed(ctx, "billing", map[string][]string{"billing.read": {"tenant:member"}}); err != nil {
		t.Fatal(err)
	}
	if got := granted("billing", "tenant:owner", "tenant:member"); !reflect.DeepEqual(got, map[string][]string{"billing.read": {"tenant:member", "tenant:owner"}, "billing.write": {"tenant:owner"}}) {
		t.Fatalf("grants after another manifest = %v", got)
	}
	if got := granted("other", "tenant:owner"); !reflect.DeepEqual(got, map[string][]string{"other.read": {"tenant:owner"}}) {
		t.Fatalf("another plugin lost its grants: %v", got)
	}

	// Concurrent seeds of one new key, listing its roles in opposite orders,
	// keep every row of each and never deadlock.
	for round := range 4 {
		plugin := "concurrent" + string(rune('a'+round))
		var running sync.WaitGroup
		for index := range 8 {
			running.Go(func() {
				roles := []string{"organization:admin", "organization:owner", "tenant:owner"}
				if index%2 == 1 {
					roles = []string{"tenant:owner", "organization:owner", "organization:admin"}
				}
				if err := grants.Seed(ctx, plugin, map[string][]string{plugin + ".read": roles, plugin + ".write": roles}); err != nil {
					t.Error(err)
				}
			})
		}
		running.Wait()
		want := []string{"organization:admin", "organization:owner", "tenant:owner"}
		if got := granted(plugin, want...); !reflect.DeepEqual(got, map[string][]string{plugin + ".read": want, plugin + ".write": want}) {
			t.Fatalf("grants after concurrent seeds = %v", got)
		}
	}

	// A row the table cannot hold fails the whole seed, and the application
	// role cannot remove grants.
	if err := grants.Seed(ctx, "fresh", map[string][]string{"fresh.read": {"tenant:owner"}, "fresh.write": {"owner"}}); err == nil {
		t.Fatal("an unknown role was stored")
	}
	if err := grants.Seed(ctx, "fresh", map[string][]string{"other.read": {"tenant:owner"}}); err == nil {
		t.Fatal("a foreign permission was stored")
	}
	if got := granted("fresh", "tenant:owner"); len(got) != 0 {
		t.Fatalf("a failed seed stored rows: %v", got)
	}
	if _, err := app.Exec(ctx, `DELETE FROM plugin_role_grants`); err == nil {
		t.Fatal("the application role deleted grants")
	}
}

func TestPluginRoleGrantsMigrationRoundTrip(t *testing.T) {
	databaseURL := os.Getenv("CONSOLE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("CONSOLE_TEST_DATABASE_URL is not set")
	}
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	engine, _, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = engine.Close() })
	owner := journalPool(t, f, "console")
	exists := func() bool {
		var found bool
		if err := owner.QueryRow(ctx, `SELECT to_regclass('public.plugin_role_grants') IS NOT NULL`).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if version, _, err := engine.Version(); err != nil {
		t.Fatal(err)
	} else if version > 30 {
		if err := engine.Steps(30 - int(version)); err != nil {
			t.Fatalf("roll back to 000030: %v", err)
		}
	}
	grants := NewPluginRoleGrants(journalPool(t, f, "console_app"))
	if err := grants.Seed(ctx, "billing", map[string][]string{"billing.read": {"tenant:owner"}}); err != nil {
		t.Fatal(err)
	}
	if err := engine.Steps(-1); err != nil {
		t.Fatalf("down with grants: %v", err)
	}
	if exists() {
		t.Fatal("plugin_role_grants survives the rollback")
	}
	if err := engine.Steps(1); err != nil {
		t.Fatal(err)
	}
	if err := grants.Seed(ctx, "billing", map[string][]string{"billing.read": {"tenant:owner"}}); err != nil {
		t.Fatalf("the application role cannot write after up, down, up: %v", err)
	}
	if keys, err := grants.Granted(ctx, "billing", []string{"tenant:owner"}); err != nil || !reflect.DeepEqual(keys, map[string][]string{"billing.read": {"tenant:owner"}}) {
		t.Fatalf("grants after up, down, up = %v, %v", keys, err)
	}
}

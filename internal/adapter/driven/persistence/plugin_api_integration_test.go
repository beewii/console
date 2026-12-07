//go:build integration

package persistence

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/beewii/console/internal/adapter/driven/persistence/migrations"
	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

var (
	tenantPluginViews   = []string{"tenants", "domains", "organizations", "members", "memberships", "teams", "team_memberships"}
	platformPluginViews = []string{"platform_tenants", "platform_domains"}
)

// pluginLogin provisions a plugin as deployment.md tells the operator, with
// super, a role that can create roles, and logs in as the plugin: a separate
// login, never SET ROLE, since the views key on session_user.
func pluginLogin(t *testing.T, super *sql.DB, databaseURL, name, group string) *sql.DB {
	t.Helper()
	role, schema := "console_plugin_"+name, "plugin_"+strings.ReplaceAll(name, "-", "_")
	for _, statement := range []string{
		fmt.Sprintf(`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '%[1]s') THEN CREATE ROLE "%[1]s" LOGIN PASSWORD '%[1]s'; END IF; END $$`, role),
		fmt.Sprintf(`GRANT %s TO "%s"`, group, role),
		fmt.Sprintf(`GRANT CONNECT ON DATABASE console TO "%s"`, role),
		fmt.Sprintf(`CREATE SCHEMA IF NOT EXISTS %s AUTHORIZATION "%s"`, schema, role),
	} {
		if _, err := super.Exec(statement); err != nil {
			t.Fatalf("provision %s: %v", name, err)
		}
	}
	t.Cleanup(func() {
		if _, err := super.Exec(`DROP SCHEMA IF EXISTS ` + schema + ` CASCADE`); err != nil {
			t.Errorf("drop %s: %v", schema, err)
		}
	})
	db := openRoleDB(t, databaseURL, role, role)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// seedPluginTenant gives a tenant one row in every family the tenant views read.
func seedPluginTenant(t *testing.T, owner *sql.DB, tenantID string, suffix byte) {
	t.Helper()
	tx, err := owner.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	id := func(kind byte) string { return fmt.Sprintf("94000000-0000-0000-00%02x-0000000000%02x", kind, suffix) }
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`SELECT set_config('app.tenant_id', $1, true)`, []any{tenantID}},
		{`INSERT INTO tenant_domains (hostname, tenant_id) VALUES ($1, $2)`, []any{fmt.Sprintf("api-%02x.example.test", suffix), tenantID}},
		{`INSERT INTO organizations (id, tenant_id, slug, name) VALUES ($1, $2, 'org', 'Organization')`, []any{id(1), tenantID}},
		{`INSERT INTO users (id, tenant_id, email) VALUES ($1, $2, $3)`, []any{id(2), tenantID, fmt.Sprintf("private-%02x@example.test", suffix)}},
		{`INSERT INTO organization_memberships (tenant_id, organization_id, user_id, role) VALUES ($1, $2, $3, 'admin')`, []any{tenantID, id(1), id(2)}},
		{`INSERT INTO teams (id, tenant_id, organization_id, slug, name) VALUES ($1, $2, $3, 'team', 'Team')`, []any{id(3), tenantID, id(1)}},
		{`INSERT INTO team_memberships (tenant_id, organization_id, team_id, user_id) VALUES ($1, $2, $3, $4)`, []any{tenantID, id(1), id(3), id(2)}},
	} {
		if _, err := tx.Exec(statement.query, statement.args...); err != nil {
			t.Fatalf("%s: %v", statement.query, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

type pluginQuerier interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

// viewTenants returns, per tenant view, the tenants of the rows a plugin
// reads with app.tenant_id set to scope, empty for no scope.
func viewTenants(t *testing.T, db pluginQuerier, scope string) map[string][]string {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`SELECT set_config('app.tenant_id', $1, true)`, scope); err != nil {
		t.Fatal(err)
	}
	read := map[string][]string{}
	for _, view := range tenantPluginViews {
		column := "tenant_id"
		if view == "tenants" {
			column = "id"
		}
		rows, err := tx.Query(`SELECT ` + column + `::text FROM plugin_api_v1.` + view)
		if err != nil {
			t.Fatalf("read %s: %v", view, err)
		}
		for rows.Next() {
			var tenant string
			if err := rows.Scan(&tenant); err != nil {
				t.Fatal(err)
			}
			read[view] = append(read[view], tenant)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
	}
	return read
}

func assertViewTenants(t *testing.T, label string, read map[string][]string, want ...string) {
	t.Helper()
	for _, view := range tenantPluginViews {
		if !slices.Equal(read[view], want) {
			t.Errorf("%s: %s returns tenants %v, want %v", label, view, read[view], want)
		}
	}
}

func isPermissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

func TestPluginAPIViewsFollowTenantAndActivation(t *testing.T) {
	f, store := activationFixture(t)
	ctx := t.Context()
	seedPluginTenant(t, f.owner, activationTenantA, 0xa)
	seedPluginTenant(t, f.owner, activationTenantB, 0xb)
	example := pluginLogin(t, f.owner, f.databaseURL, "example", "console_plugin")
	other := pluginLogin(t, f.owner, f.databaseURL, "other-one", "console_plugin")
	for _, plugin := range []string{"example", "other-one"} {
		if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: plugin, Audience: pluginsdomain.AudienceAll}); err != nil {
			t.Fatal(err)
		}
	}

	// Offered to both tenants, enabled by none.
	assertViewTenants(t, "offered only", viewTenants(t, example, activationTenantA))

	if _, err := store.Enable(ctx, activationTenantA, "example", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(ctx, activationTenantB, "other-one", ""); err != nil {
		t.Fatal(err)
	}
	assertViewTenants(t, "example in A", viewTenants(t, example, activationTenantA), activationTenantA)
	assertViewTenants(t, "example in B", viewTenants(t, example, activationTenantB))
	assertViewTenants(t, "example without a tenant", viewTenants(t, example, ""))
	assertViewTenants(t, "other-one in A", viewTenants(t, other, activationTenantA))
	assertViewTenants(t, "other-one in B", viewTenants(t, other, activationTenantB), activationTenantB)

	// A connection open across the disable sees it at its next statement.
	conn, err := example.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	assertViewTenants(t, "open connection", viewTenants(t, conn, activationTenantA), activationTenantA)
	if _, err := store.Disable(ctx, activationTenantA, "example", ""); err != nil {
		t.Fatal(err)
	}
	assertViewTenants(t, "after the disable", viewTenants(t, conn, activationTenantA))

	if _, err := store.Enable(ctx, activationTenantA, "example", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceNone, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	assertViewTenants(t, "after the withdrawal", viewTenants(t, example, activationTenantA))

	// The views carry no personal column, so the seeded addresses never show.
	var leaked bool
	if err := f.owner.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'plugin_api_v1'
		AND column_name ~ '(email|display_name|locale|contact|principal|login)')`).Scan(&leaked); err != nil || leaked {
		t.Fatalf("a view exposes a personal column: %t %v", leaked, err)
	}
}

func TestPluginAPIPlatformViewsServePlatformPluginsOnly(t *testing.T) {
	f, store := activationFixture(t)
	ctx := t.Context()
	seedPluginTenant(t, f.owner, activationTenantA, 0xa)
	seedPluginTenant(t, f.owner, activationTenantB, 0xb)
	platform := pluginLogin(t, f.owner, f.databaseURL, "board", "console_plugin_platform")
	tenant := pluginLogin(t, f.owner, f.databaseURL, "example", "console_plugin")
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(ctx, activationTenantA, "example", ""); err != nil {
		t.Fatal(err)
	}

	var tenants, domains int
	if err := platform.QueryRow(`SELECT count(*) FROM plugin_api_v1.platform_tenants WHERE id IN ($1, $2)`, activationTenantA, activationTenantB).Scan(&tenants); err != nil {
		t.Fatal(err)
	}
	if err := platform.QueryRow(`SELECT count(*) FROM plugin_api_v1.platform_domains WHERE tenant_id IN ($1, $2)`, activationTenantA, activationTenantB).Scan(&domains); err != nil {
		t.Fatal(err)
	}
	if tenants != 2 || domains < 2 {
		t.Fatalf("platform views: tenants=%d domains=%d", tenants, domains)
	}
	for _, view := range tenantPluginViews {
		if _, err := platform.Exec(`SELECT * FROM plugin_api_v1.` + view); !isPermissionDenied(err) {
			t.Errorf("a platform plugin reads %s: %v", view, err)
		}
	}
	for _, view := range platformPluginViews {
		if _, err := tenant.Exec(`SELECT * FROM plugin_api_v1.` + view); !isPermissionDenied(err) {
			t.Errorf("a tenant plugin reads %s: %v", view, err)
		}
	}
}

func TestPluginRolesReachOnlyTheirSchemaAndViews(t *testing.T) {
	f, _ := activationFixture(t)
	ctx := t.Context()
	example := pluginLogin(t, f.owner, f.databaseURL, "example", "console_plugin")
	other := pluginLogin(t, f.owner, f.databaseURL, "other-one", "console_plugin")
	platform := pluginLogin(t, f.owner, f.databaseURL, "board", "console_plugin_platform")

	for _, db := range []*sql.DB{example, platform} {
		for _, table := range []string{"tenants", "tenant_domains", "users", "organizations", "organization_memberships", "teams", "principals", "tenant_contacts", "plugin_activations", "plugin_configs", "plugin_secrets"} {
			if _, err := db.Exec(`SELECT 1 FROM public.` + table + ` LIMIT 1`); !isPermissionDenied(err) {
				t.Errorf("a plugin reads %s: %v", table, err)
			}
		}
		// Every definer function of the core is closed to it, but the one the
		// tenant views call.
		rows, err := db.QueryContext(ctx, `SELECT p.proname FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace
			WHERE n.nspname = 'public' AND p.prosecdef AND has_function_privilege(p.oid, 'EXECUTE') ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		var callable []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			callable = append(callable, name)
		}
		_ = rows.Close()
		if db == example && !slices.Equal(callable, []string{"plugin_activated_tenants"}) || db == platform && len(callable) != 0 {
			t.Errorf("definer functions a plugin can call: %v", callable)
		}
	}
	// The simple views are automatically updatable: only the missing grant stops a write.
	for _, write := range []string{
		`INSERT INTO plugin_api_v1.members (tenant_id, id, role) VALUES (gen_random_uuid(), gen_random_uuid(), 'owner')`,
		`UPDATE plugin_api_v1.members SET role = 'owner'`,
		`DELETE FROM plugin_api_v1.memberships`,
	} {
		if _, err := example.Exec(write); !isPermissionDenied(err) {
			t.Errorf("%s: %v", write, err)
		}
	}
	if _, err := example.Exec(`CREATE TABLE plugin_api_v1.planted (id int)`); !isPermissionDenied(err) {
		t.Errorf("a plugin creates in plugin_api_v1: %v", err)
	}
	if _, err := example.Exec(`CREATE TABLE plugin_example.items (id int)`); err != nil {
		t.Fatalf("own schema: %v", err)
	}
	if _, err := other.Exec(`SELECT * FROM plugin_example.items`); !isPermissionDenied(err) {
		t.Errorf("a plugin reads the schema of another: %v", err)
	}
	if _, err := other.Exec(`CREATE TABLE plugin_example.planted (id int)`); !isPermissionDenied(err) {
		t.Errorf("a plugin creates in the schema of another: %v", err)
	}
}

// The SDK migrator runs as the plugin role on the schema the operator gave it.
func TestPluginMigratorRunsAsThePluginRole(t *testing.T) {
	f, _ := activationFixture(t)
	ctx := t.Context()
	example := pluginLogin(t, f.owner, f.databaseURL, "example", "console_plugin")
	other := pluginLogin(t, f.owner, f.databaseURL, "other-one", "console_plugin")
	if _, err := other.Exec(`CREATE TABLE plugin_other_one.kept (id int)`); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"001_items.up.sql":   {Data: []byte(`CREATE TABLE items (id int)`)},
		"001_items.down.sql": {Data: []byte(`DROP TABLE items`)},
	}
	migrator, err := pluginsdk.NewMigrator(example, "plugin_example", files)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := migrator.Up(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if version, err := migrator.Version(ctx); err != nil || version != 1 {
		t.Fatalf("version=%d err=%v", version, err)
	}
	if _, err := example.Exec(`INSERT INTO plugin_example.items VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	if foreign, err := pluginsdk.NewMigrator(example, "plugin_other_one", files); err != nil {
		t.Fatal(err)
	} else if err := foreign.Up(ctx); err == nil || !strings.Contains(err.Error(), "not owned") {
		t.Fatalf("migrate the schema of another plugin: %v", err)
	}
	if err := migrator.DropSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var kept bool
	if err := f.owner.QueryRow(`SELECT to_regclass('plugin_other_one.kept') IS NOT NULL AND to_regnamespace('plugin_example') IS NULL`).Scan(&kept); err != nil || !kept {
		t.Fatalf("drop schema: kept=%t err=%v", kept, err)
	}
}

func TestPluginAPIColumnsAreFrozen(t *testing.T) {
	f, _ := activationFixture(t)
	want := map[string]string{
		"tenants":          "id uuid, slug text, name text, status text",
		"domains":          "tenant_id uuid, hostname text, status text",
		"organizations":    "tenant_id uuid, id uuid, slug text, name text, status text",
		"members":          "tenant_id uuid, id uuid, role text, status text",
		"memberships":      "tenant_id uuid, organization_id uuid, member_id uuid, role text, status text",
		"teams":            "tenant_id uuid, organization_id uuid, id uuid, slug text, name text, status text",
		"team_memberships": "tenant_id uuid, organization_id uuid, team_id uuid, member_id uuid, status text",
		"platform_tenants": "id uuid, slug text, name text, status text",
		"platform_domains": "tenant_id uuid, hostname text, status text",
	}
	rows, err := f.owner.Query(`SELECT c.relname, string_agg(a.attname || ' ' || format_type(a.atttypid, a.atttypmod), ', ' ORDER BY a.attnum),
			COALESCE('security_barrier=true' = ANY(c.reloptions), false)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE n.nspname = 'plugin_api_v1' GROUP BY c.relname, c.relkind, c.reloptions`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	got := map[string]string{}
	for rows.Next() {
		var view, columns string
		var barrier bool
		if err := rows.Scan(&view, &columns, &barrier); err != nil {
			t.Fatal(err)
		}
		if !barrier {
			t.Errorf("%s is not a security barrier", view)
		}
		got[view] = columns
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("plugin_api_v1 = %v, want %v", got, want)
	}
}

// The migration names the group an operator has not created, and changes
// nothing.
func TestPluginAPIMigrationRequiresThePluginGroups(t *testing.T) {
	f, _ := activationFixture(t)
	up, err := migrations.Files.ReadFile("000037_plugin_api_v1.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{
		`ALTER ROLE console_plugin RENAME TO console_plugin_renamed`,
		`ALTER ROLE console_plugin_platform RENAME TO console_plugin_platform_renamed`,
		`ALTER ROLE console_plugin LOGIN`,
		`ALTER ROLE console_plugin_platform BYPASSRLS`,
	} {
		tx, err := f.owner.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(change); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(string(up))
		_ = tx.Rollback()
		if err == nil || !strings.Contains(err.Error(), "console_plugin and console_plugin_platform") {
			t.Errorf("%s: migration error = %v", change, err)
		}
	}
}

// Under the production owner, row security binds the views: they still serve
// the activated tenant the transaction selects, and nothing else.
func TestRestrictedOwnerPluginAPIViews(t *testing.T) {
	f := newRestrictedFixture(t)
	ctx := t.Context()
	first, second := f.tenant(t, "plugin-api-a", "owner@plugin-api-a.test"), f.tenant(t, "plugin-api-b", "owner@plugin-api-b.test")
	seedPluginTenant(t, f.super, first, 0x1a)
	seedPluginTenant(t, f.super, second, 0x1b)
	const plugin = "restricted-views"
	t.Cleanup(func() { f.exec(t, `DELETE FROM plugin_offers WHERE plugin_name = $1`, plugin) })
	login := pluginLogin(t, f.super, f.databaseURL, plugin, "console_plugin")
	platform := pluginLogin(t, f.super, f.databaseURL, "restricted-board", "console_plugin_platform")
	store := NewPluginActivationStore(f.app)
	if _, err := store.ReplaceOffer(ctx, pluginsdomain.Offer{Plugin: plugin, Audience: pluginsdomain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Enable(ctx, first, plugin, ""); err != nil {
		t.Fatal(err)
	}
	read := viewTenants(t, login, first)
	for _, view := range tenantPluginViews {
		if len(read[view]) == 0 {
			t.Errorf("%s returns nothing for the activated tenant", view)
		}
		for _, tenant := range read[view] {
			if tenant != first {
				t.Errorf("%s returns tenant %s", view, tenant)
			}
		}
	}
	members := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1`, first)
	if len(read["members"]) != members {
		t.Errorf("members = %d, want %d", len(read["members"]), members)
	}
	assertViewTenants(t, "second tenant", viewTenants(t, login, second))
	var tenants int
	if err := platform.QueryRow(`SELECT count(*) FROM plugin_api_v1.platform_tenants WHERE id IN ($1, $2)`, first, second).Scan(&tenants); err != nil || tenants != 2 {
		t.Fatalf("platform tenants = %d, %v", tenants, err)
	}
}

//go:build integration && linux

package cli

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/config"
	platformservice "github.com/beewii/console/internal/core/platform/service"
)

// TestATenantAPluginCreatesReachesTheDeclaredApplications runs a platform
// plugin that declares CreateTenant under the server's plugin manager, and
// checks that the tenant it creates reaches a declared application through the
// change feed alone, with the plugin as the actor of both journals.
func TestATenantAPluginCreatesReachesTheDeclaredApplications(t *testing.T) {
	databaseURL := os.Getenv("CONSOLE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("CONSOLE_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	if _, err := persistence.Migrate(ctx, databaseURL, persistence.MigrationUp); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	owner, err := persistence.Open(ctx, databaseURL, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{`DELETE FROM access_email_outbox`, `DELETE FROM tenancy_events`, `DELETE FROM platform_events`, `DELETE FROM organization_memberships`, `DELETE FROM organizations`, `DELETE FROM users`, `DELETE FROM tenant_domains`, `DELETE FROM tenant_profiles`, `DELETE FROM tenants`, `DELETE FROM app_sync_cursors`, `DELETE FROM app_event_cursors`} {
			if _, err := owner.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
		owner.Close()
		if _, err := persistence.Migrate(context.Background(), databaseURL, persistence.MigrationDownAll); err != nil {
			t.Errorf("migrate down: %v", err)
		}
	})
	appPool, err := persistence.Open(ctx, roleURL(t, databaseURL, "console_app"), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(appPool.Close)

	application := newCoveredApplication()
	server := httptest.NewUnstartedServer(application)
	serverTLS, certFile, keyFile, caFile := certificates(t)
	server.TLS = serverTLS
	server.StartTLS()
	t.Cleanup(server.Close)

	pluginsDir := t.TempDir()
	buildBinary(t, filepath.Join(pluginsDir, "tenancy-plugin"), "./testdata/tenancy-plugin")
	record := filepath.Join(t.TempDir(), "record")
	cfg := config.Config{
		ProvisioningDatabaseURL: roleURL(t, databaseURL, "console_provisioner"), DatabaseMaxConns: 4,
		Applications:          []config.Application{{ID: "covered", Name: "Covered", ProvisioningURL: server.URL, PublicURL: "https://covered.example.com", LaunchPath: "/"}},
		AppSyncClientCertFile: certFile, AppSyncClientKeyFile: keyFile, AppSyncCAFile: caFile,
		AppSyncTimeout: time.Second, AppSyncPollInterval: 100 * time.Millisecond, AppSyncFullInterval: time.Hour,
		DeploymentMode: config.DeploymentStandalone, DeletionRetention: 720 * time.Hour,
		PluginsDir: pluginsDir, PluginsStartTimeout: 10 * time.Second, PluginsRestartCooldown: time.Second,
		PluginEnv: map[string]map[string]string{"tenancy-plugin": {"RECORD": record, "SLUG": "plugged", "OWNER": "owner@plugged.test", "LIMIT": "1"}},
	}

	// The worker's first full pass is over before the plugin runs, and the
	// next one is an hour away: the tenant can only arrive through the feed.
	startWorker(t, cfg)
	eventually(t, "the first full pass completes", func() bool {
		var done bool
		err := owner.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_sync_cursors WHERE app_id = 'covered')`).Scan(&done)
		return err == nil && done
	})

	platform := platformservice.New(persistence.NewPlatformStore(appPool), nil, "apps.test")
	manager, _, err := startPlugins(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), appPool, nil, platform)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)

	var lines []string
	eventually(t, "the plugin runs its commands", func() bool {
		lines = readLines(t, record)
		return len(lines) == 2
	})
	tenantID, found := strings.CutPrefix(lines[0], "CreateTenant ")
	if !found || len(tenantID) != 36 || lines[1] != "SetTenantLimits "+tenantID {
		t.Fatalf("record = %q", lines)
	}

	var ownerID, organizationID string
	if err := owner.QueryRow(ctx, `SELECT u.id, o.id FROM users u JOIN organizations o ON o.tenant_id = u.tenant_id WHERE u.tenant_id = $1`, tenantID).Scan(&ownerID, &organizationID); err != nil {
		t.Fatal(err)
	}
	tenantPath := "/v1/tenants/" + tenantID
	eventually(t, "the tenant, its owner and its organization reach the application", func() bool {
		tenant, hasTenant := application.unit(tenantPath)
		_, hasOwner := application.unit(tenantPath + "/members/" + ownerID)
		_, hasOrganization := application.unit(tenantPath + "/organizations/" + organizationID)
		_, hasMembership := application.unit(tenantPath + "/organizations/" + organizationID + "/members/" + ownerID)
		return hasTenant && tenant["slug"] == "plugged" && tenant["status"] == "active" && hasOwner && hasOrganization && hasMembership
	})

	var platformRecords, tenantRecords, otherActors int
	var limit int64
	if err := owner.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM platform_events WHERE actor_uri = 'urn:console:actor:plugin:tenancy-plugin' AND actor_principal_id IS NULL),
		(SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND actor_uri = 'urn:console:actor:plugin:tenancy-plugin'),
		(SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND actor_uri IS DISTINCT FROM 'urn:console:actor:plugin:tenancy-plugin'),
		(SELECT max_active_members FROM tenants WHERE id = $1)`, tenantID).Scan(&platformRecords, &tenantRecords, &otherActors, &limit); err != nil {
		t.Fatal(err)
	}
	// tenant.created, tenant_domain.created and tenant.limits_changed.
	if platformRecords != 3 || tenantRecords != 3 || otherActors != 0 || limit != 1 {
		t.Fatalf("platform records %d, tenant records %d, other actors %d, limit %d", platformRecords, tenantRecords, otherActors, limit)
	}
	var hostname string
	if err := owner.QueryRow(ctx, `SELECT hostname FROM tenant_domains WHERE tenant_id = $1`, tenantID).Scan(&hostname); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	if hostname != "plugged.apps.test" {
		t.Fatalf("hostname = %q, want the default one", hostname)
	}
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var lines []string
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
	}
	return lines
}

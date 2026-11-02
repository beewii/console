//go:build integration

package cli

import (
	"context"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/config"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenancydomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// A correction made in either shell reaches an application through the change
// feed alone: the console writes its own state and the worker follows.
func TestTenantCorrectionsReachTheApplications(t *testing.T) {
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
	// Rolling back migration 000004 is refused once tenants exist.
	t.Cleanup(func() {
		for _, statement := range []string{`DELETE FROM access_email_outbox`, `DELETE FROM platform_events`, `DELETE FROM tenancy_events`, `DELETE FROM organization_memberships`, `DELETE FROM organizations`, `DELETE FROM users`, `DELETE FROM tenant_domains`, `DELETE FROM tenants`, `DELETE FROM app_sync_cursors`, `DELETE FROM app_event_cursors`, `DELETE FROM principals`} {
			if _, err := owner.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
		owner.Close()
		if _, err := persistence.Migrate(context.Background(), databaseURL, persistence.MigrationDownAll); err != nil {
			t.Errorf("migrate down: %v", err)
		}
	})
	consoleApp, err := persistence.Open(ctx, roleURL(t, databaseURL, "console_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consoleApp.Close)

	application := newCoveredApplication()
	server := httptest.NewUnstartedServer(application)
	serverTLS, certFile, keyFile, caFile := certificates(t)
	server.TLS = serverTLS
	server.StartTLS()
	t.Cleanup(server.Close)
	startWorker(t, config.Config{
		ProvisioningDatabaseURL: roleURL(t, databaseURL, "console_provisioner"), DatabaseMaxConns: 4,
		Applications:          []config.Application{{ID: "covered", Name: "Covered", ProvisioningURL: server.URL, PublicURL: "https://covered.example.com", LaunchPath: "/"}},
		AppSyncClientCertFile: certFile, AppSyncClientKeyFile: keyFile, AppSyncCAFile: caFile,
		AppSyncTimeout: time.Second, AppSyncPollInterval: 100 * time.Millisecond, AppSyncFullInterval: time.Hour,
	})

	principal, _, err := persistence.NewUserStore(consoleApp).ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "platform-admin", Email: "platform@example.test", EmailVerified: true}, "admin:platform", true, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	admin := platformdomain.Actor{PrincipalID: principal.ID, PlatformRole: "admin:platform", RequestID: "0123456789abcdef0123456789abcdef"}
	platform := persistence.NewPlatformStore(consoleApp)
	tenant, err := platform.CreateTenant(ctx, admin, platformdomain.CreateTenant{Slug: "correctable", Name: "Typo", Domain: "correctable.console.test", OwnerEmail: "wrong@correctable.test"})
	if err != nil {
		t.Fatal(err)
	}
	var ownerID string
	if err := owner.QueryRow(ctx, `SELECT id FROM users WHERE tenant_id = $1`, tenant.ID).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	tenantPath, memberPath := "/v1/tenants/"+tenant.ID, "/v1/tenants/"+tenant.ID+"/members/"+ownerID
	field := func(path, name string) string {
		body, _ := application.unit(path)
		return body[name]
	}
	eventually(t, "the application holds the tenant and its owner", func() bool {
		return field(tenantPath, "name") == "Typo" && field(memberPath, "email") == "wrong@correctable.test"
	})

	if err := platform.RenameTenant(ctx, admin, tenant.ID, "Corrected"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the platform's rename reaches the application", func() bool { return field(tenantPath, "name") == "Corrected" })

	if err := platform.CorrectInitialOwner(ctx, admin, tenant.ID, "right@correctable.test"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the corrected address reaches the application", func() bool { return field(memberPath, "email") == "right@correctable.test" })

	actor := tenancydomain.Actor{TenantID: tenant.ID, UserID: ownerID, TenantRole: tenancydomain.TenantRoleOwner}
	if err := persistence.NewTenancyStore(consoleApp).RenameTenant(ctx, actor, "Renamed by its owner"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the owner's rename reaches the application", func() bool { return field(tenantPath, "name") == "Renamed by its owner" })
}

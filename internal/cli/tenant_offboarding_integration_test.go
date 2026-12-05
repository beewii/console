//go:build integration

package cli

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/config"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// The operator's side of an offboarding, through the real commands' functions: a file
// confirms only the deletion it was exported from, and the receipt outlives the tenant.
func TestOperatorOffboardsATenantFromTheCommandLine(t *testing.T) {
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
		for _, statement := range []string{`DELETE FROM resource_deletions`, `DELETE FROM resource_purge_events`, `DELETE FROM access_email_outbox`, `DELETE FROM platform_events`, `DELETE FROM tenancy_events`, `DELETE FROM organization_memberships`, `DELETE FROM organizations`, `DELETE FROM users`, `DELETE FROM tenant_domains`, `DELETE FROM tenants`, `DELETE FROM principals`} {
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
	webhook, err := persistence.Open(ctx, roleURL(t, databaseURL, "console_webhook"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(webhook.Close)
	principal, _, err := persistence.NewUserStore(consoleApp).ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "platform-admin", Email: "platform@example.test", EmailVerified: true}, authdomain.PlatformSources{IdP: "admin:platform"}, true, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	admin := platformdomain.Actor{PrincipalID: principal.ID, Permissions: platformdomain.Permissions(), RequestID: "0123456789abcdef0123456789abcdef"}
	platform := persistence.NewPlatformStore(consoleApp)
	tenant, err := platform.CreateTenant(ctx, admin, platformdomain.CreateTenant{Slug: "leaving", Name: "Leaving", Domain: "leaving.console.test", OwnerEmail: "owner@leaving.test", Record: platformdomain.Record{LegalName: "Leaving SAS"}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DeploymentMode: config.DeploymentStandalone, ProvisioningDatabaseURL: roleURL(t, databaseURL, "console_provisioner"), DatabaseMaxConns: 2, DeletionRetention: time.Hour}
	dir := t.TempDir()
	exportTo := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		export, err := exportTenant(ctx, cfg, tenant.ID, path)
		if err != nil {
			t.Fatalf("export %s: %v", name, err)
		}
		if decoded, err := hex.DecodeString(export.SHA256); err != nil || len(decoded) != 32 {
			t.Fatalf("digest %q", export.SHA256)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("file %v %v", info, err)
		}
		return path
	}
	refuse := func(path, want string) {
		t.Helper()
		if _, err := confirmTenantExport(ctx, cfg, tenant.ID, path); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("confirm %s: %v", filepath.Base(path), err)
		}
	}

	if _, err := exportTenant(ctx, cfg, "00000000-0000-4000-8000-000000000999", filepath.Join(dir, "unknown")); err == nil {
		t.Fatal("an unknown tenant was exported")
	}
	if _, err := os.Stat(filepath.Join(dir, "unknown")); !os.IsNotExist(err) {
		t.Fatal("a failed export left a file")
	}

	early := exportTo("early")
	refuse(early, "before the tenant's deletion")

	if err := platform.ScheduleTenantDeletion(ctx, admin, tenant.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	refuse(early, "before the tenant's deletion")
	cancelled := exportTo("cancelled")
	if err := platform.CancelTenantDeletion(ctx, admin, tenant.ID); err != nil {
		t.Fatal(err)
	}
	refuse(cancelled, "does not match the tenant's current deletion")
	if err := platform.ScheduleTenantDeletion(ctx, admin, tenant.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	refuse(cancelled, "does not match the tenant's current deletion")

	good := exportTo("good")
	data, err := os.ReadFile(good)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"format":"console-tenant-export-v1"`, "Leaving SAS", "owner@leaving.test", `"status": "deleted"`} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("the export lacks %q", want)
		}
	}
	tampered := filepath.Join(dir, "tampered")
	if err := os.WriteFile(tampered, bytes.Replace(data, []byte("Leaving SAS"), []byte("Altered SAS"), 1), 0600); err != nil {
		t.Fatal(err)
	}
	refuse(tampered, "digest does not match")

	deletion, err := confirmTenantExport(ctx, cfg, tenant.ID, good)
	if err != nil {
		t.Fatal(err)
	}
	if deletion.ConfirmedAt == nil || len(deletion.ExportSHA256) != 64 || !deletion.PurgeAfter.After(time.Now()) {
		t.Fatalf("deletion=%+v", deletion)
	}
	if again, err := confirmTenantExport(ctx, cfg, tenant.ID, good); err != nil || again.ExportSHA256 != deletion.ExportSHA256 {
		t.Fatalf("confirming twice: %+v %v", again, err)
	}
	// Confirming early does not hurry the purge.
	worker := persistence.NewLifecycleStore(webhook)
	if purged, _, err := worker.PurgeDue(ctx); err != nil || purged != 0 {
		t.Fatalf("purged=%d %v", purged, err)
	}
	if _, err := owner.Exec(ctx, `UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour' WHERE tenant_id = $1`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if purged, _, err := worker.PurgeDue(ctx); err != nil || purged != 1 {
		t.Fatalf("purged=%d %v", purged, err)
	}
	refuse(good, "does not match the tenant's current deletion")

	var receipts bytes.Buffer
	if err := writePurgeReceipts(ctx, cfg, &receipts); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"type":"purge_receipt"`, tenant.ID, deletion.ExportSHA256, tenant.Reference} {
		if !strings.Contains(receipts.String(), want) {
			t.Errorf("the receipts lack %q: %s", want, receipts.String())
		}
	}
	if strings.Contains(receipts.String(), "@") {
		t.Fatalf("a receipt names a person: %s", receipts.String())
	}
}

// In standalone, nothing but this worker applies the configured retention.
func TestRetentionWorkerAppliesTheConfiguredRetention(t *testing.T) {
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
		for _, statement := range []string{`DELETE FROM access_email_outbox`, `DELETE FROM platform_events`, `DELETE FROM tenancy_events`, `DELETE FROM organization_memberships`, `DELETE FROM organizations`, `DELETE FROM users`, `DELETE FROM tenant_domains`, `DELETE FROM tenants`, `DELETE FROM principals`} {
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
	principal, _, err := persistence.NewUserStore(consoleApp).ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "platform-admin", Email: "platform@example.test", EmailVerified: true}, authdomain.PlatformSources{IdP: "admin:platform"}, true, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	admin := platformdomain.Actor{PrincipalID: principal.ID, Permissions: platformdomain.Permissions(), RequestID: "0123456789abcdef0123456789abcdef"}
	platform := persistence.NewPlatformStore(consoleApp)
	if _, err := platform.CreateTenant(ctx, admin, platformdomain.CreateTenant{Slug: "ageing", Name: "Ageing", Domain: "ageing.console.test", OwnerEmail: "owner@ageing.test"}); err != nil {
		t.Fatal(err)
	}
	count := func(query string) int {
		t.Helper()
		var rows int
		if err := owner.QueryRow(ctx, query).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	if count(`SELECT count(*) FROM tenancy_events`) == 0 || count(`SELECT count(*) FROM change_publication`) == 0 {
		t.Fatal("nothing to expire")
	}
	cfg := config.Config{WebhookDatabaseURL: roleURL(t, databaseURL, "console_webhook"), DatabaseMaxConns: 2, ChangeAuditRetention: time.Millisecond, ChangePublicationRetention: time.Millisecond, OrphanPrincipalRetention: time.Hour, WebhookDeliveryRetention: time.Hour}
	time.Sleep(10 * time.Millisecond)
	workerContext, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- retentionWorker(workerContext, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	eventually(t, "retention removes the expired audit and publication", func() bool {
		return count(`SELECT count(*) FROM tenancy_events`) == 0 && count(`SELECT count(*) FROM change_publication`) == 0
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("worker returned %v", err)
	}
	// The tenant itself and its orphan-protected principal are untouched.
	if count(`SELECT count(*) FROM tenants`) != 1 || count(`SELECT count(*) FROM principals`) == 0 {
		t.Fatal("retention removed live data")
	}
}

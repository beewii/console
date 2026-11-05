package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/beewii/console/internal/config"
	tenantservice "github.com/beewii/console/internal/core/tenancy/service"
)

const offboardedTenant = "00000000-0000-4000-8000-000000000101"

// writeTenantExport writes a file the way exportTenant does, without a database.
func writeTenantExport(t *testing.T, tenantID, format, status string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tenant.ndjson")
	err := writePrivateExport(path, func(out io.Writer) (int64, error) {
		if err := json.NewEncoder(out).Encode(tenantExportHeader{Type: "header", Format: format, Source: "source", TenantID: tenantID}); err != nil {
			return 0, err
		}
		_, err := fmt.Fprintf(out, `{"type":"resource","resource_type":"tenant","key":{"tenant_id":%q},"representation":{"slug":"demo","name":"Demo","status":%q},"etag":"W/\"u-1762300800000000\""}`+"\n"+`{"type":"record","resource_type":"tenant_record","key":{"tenant_id":%q},"representation":{"reference":"BW-2026-00001"}}`+"\n", tenantID, status, tenantID)
		return 2, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadTenantExportAcceptsACompleteFile(t *testing.T) {
	export, err := readTenantExport(writeTenantExport(t, offboardedTenant, tenantExportFormat, "deleted"), offboardedTenant)
	if err != nil {
		t.Fatal(err)
	}
	if len(export.SHA256) != 64 || export.Status != "deleted" || export.ETag != `W/"u-1762300800000000"` {
		t.Fatalf("export: %+v", export)
	}
}

func TestReadTenantExportRefusesABadFile(t *testing.T) {
	edit := func(change func(string) string) string {
		path := writeTenantExport(t, offboardedTenant, tenantExportFormat, "deleted")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(change(string(data))), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0600); err != nil {
		t.Fatal(err)
	}
	dropLine := func(index int) func(string) string {
		return func(content string) string {
			lines := strings.SplitAfter(content, "\n")
			return strings.Join(append(lines[:index:index], lines[index+1:]...), "")
		}
	}
	for _, test := range []struct {
		name, path, want string
	}{
		{"missing", filepath.Join(t.TempDir(), "none"), "open export file"},
		{"empty", empty, "no completion record"},
		{"another tenant", writeTenantExport(t, "00000000-0000-4000-8000-000000000999", tenantExportFormat, "deleted"), "another tenant"},
		{"an adoption export", writeTenantExport(t, offboardedTenant, "console-provisioning-export-v1", "deleted"), "format"},
		{"modified", edit(func(content string) string { return strings.Replace(content, "BW-2026-00001", "BW-2026-00002", 1) }), "digest does not match"},
		{"cut mid-line", edit(func(content string) string { return content[:len(content)-20] }), "cut off"},
		{"without its footer", edit(func(content string) string {
			lines := strings.SplitAfter(content, "\n")
			return strings.Join(lines[:2], "")
		}), "no completion record"},
		{"missing a line", edit(dropLine(2)), "line count"},
		{"not starting with its tenant", edit(dropLine(1)), "does not start with its tenant"},
		{"a line that is not JSON", edit(func(content string) string { return "garbage\n" + content }), "not a valid tenant export"},
	} {
		if _, err := readTenantExport(test.path, offboardedTenant); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", test.name, err)
		}
	}
}

// These refusals come before any connection: the configuration has no database.
func TestConfirmTenantExportRefusesBeforeConnecting(t *testing.T) {
	standalone := config.Config{DeploymentMode: config.DeploymentStandalone}
	ctx := context.Background()
	deleted := writeTenantExport(t, offboardedTenant, tenantExportFormat, "deleted")
	if _, err := confirmTenantExport(ctx, config.Config{DeploymentMode: config.DeploymentManaged}, offboardedTenant, deleted); err == nil || !strings.Contains(err.Error(), "control plane") {
		t.Fatalf("managed: %v", err)
	}
	for _, status := range []string{"active", "suspended"} {
		early := writeTenantExport(t, offboardedTenant, tenantExportFormat, status)
		if _, err := confirmTenantExport(ctx, standalone, offboardedTenant, early); err == nil || !strings.Contains(err.Error(), "before the tenant's deletion") {
			t.Fatalf("%s: %v", status, err)
		}
	}
	if _, err := confirmTenantExport(ctx, standalone, offboardedTenant, filepath.Join(t.TempDir(), "none")); err == nil || !strings.Contains(err.Error(), "open export file") {
		t.Fatalf("missing: %v", err)
	}
}

func TestOffboardingCommandsUseInjectedDependencies(t *testing.T) {
	var output bytes.Buffer
	exports, confirms, receipts := 0, 0, 0
	purgeAfter := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	status := "deleted"
	options := Options{Out: &output, Err: io.Discard, LoadConfig: func() (config.Config, error) { return config.Config{}, nil },
		Export: func(context.Context, config.Config, string) error {
			t.Fatal("a tenant export ran the instance export")
			return nil
		},
		ExportTenant: func(_ context.Context, _ config.Config, tenantID, path string) (TenantExport, error) {
			if tenantID != offboardedTenant || path != "tenant.ndjson" {
				t.Fatalf("export %q %q", tenantID, path)
			}
			exports++
			return TenantExport{SHA256: "exportdigest", Status: status}, nil
		},
		ConfirmExport: func(_ context.Context, _ config.Config, tenantID, path string) (tenantservice.Deletion, error) {
			if tenantID != offboardedTenant || path != "tenant.ndjson" {
				t.Fatalf("confirm %q %q", tenantID, path)
			}
			confirms++
			return tenantservice.Deletion{ExportSHA256: "confirmeddigest", PurgeAfter: purgeAfter}, nil
		},
		PurgeReceipts: func(_ context.Context, _ config.Config, out io.Writer) error {
			receipts++
			_, err := io.WriteString(out, "{}\n")
			return err
		},
	}
	run := func(args ...string) error {
		output.Reset()
		cmd := New(options)
		cmd.SetArgs(args)
		cmd.SilenceUsage = true
		return cmd.Execute()
	}
	for _, args := range [][]string{
		{"provision", "export", "--tenant", "NOT-A-UUID", "--output", "tenant.ndjson"},
		{"provision", "export", "--tenant", offboardedTenant, "--output", "-"},
		{"provision", "confirm-export", "--tenant", "NOT-A-UUID", "--export", "tenant.ndjson"},
		{"provision", "confirm-export", "--tenant", offboardedTenant},
		{"provision", "confirm-export", "--export", "tenant.ndjson"},
	} {
		if err := run(args...); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if exports+confirms != 0 {
		t.Fatal("validation did not precede dependency")
	}
	if err := run("provision", "export", "--tenant", offboardedTenant, "--output", "tenant.ndjson"); err != nil || exports != 1 {
		t.Fatalf("export: %v", err)
	}
	if !strings.Contains(output.String(), "exportdigest") || strings.Contains(output.String(), "cannot confirm") {
		t.Fatalf("export output: %q", output.String())
	}
	status = "suspended"
	if err := run("provision", "export", "--tenant", offboardedTenant, "--output", "tenant.ndjson"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "cannot confirm a purge") {
		t.Fatalf("early export output: %q", output.String())
	}
	if err := run("provision", "confirm-export", "--tenant", offboardedTenant, "--export", "tenant.ndjson"); err != nil || confirms != 1 {
		t.Fatalf("confirm: %v", err)
	}
	if !strings.Contains(output.String(), "confirmeddigest") || !strings.Contains(output.String(), "2026-12-05T12:00:00Z") {
		t.Fatalf("confirm output: %q", output.String())
	}
	if err := run("provision", "purges"); err != nil || receipts != 1 || output.String() != "{}\n" {
		t.Fatalf("purges: %v %q", err, output.String())
	}
	failing := errors.New("confirm failed")
	options.ConfirmExport = func(context.Context, config.Config, string, string) (tenantservice.Deletion, error) {
		return tenantservice.Deletion{}, failing
	}
	if err := run("provision", "confirm-export", "--tenant", offboardedTenant, "--export", "tenant.ndjson"); !errors.Is(err, failing) {
		t.Fatalf("failure: %v", err)
	}
}

func TestHistoryWorkerFollowsWebhookOwnership(t *testing.T) {
	pointer := func(worker func(context.Context, config.Config, *slog.Logger) error) uintptr {
		return reflect.ValueOf(worker).Pointer()
	}
	if got := historyWorker(config.Config{DeploymentMode: config.DeploymentStandalone}); pointer(got) != pointer(retentionWorker) {
		t.Fatal("standalone does not apply its retention")
	}
	if got := historyWorker(config.Config{DeploymentMode: config.DeploymentManaged}); pointer(got) != pointer(managedWorker) {
		t.Fatal("managed does not run the webhook worker")
	}
}

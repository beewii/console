package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	provisioning "github.com/beewii/console/internal/adapter/driving/provisioning"
	"github.com/beewii/console/internal/config"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	tenantservice "github.com/beewii/console/internal/core/tenancy/service"
)

// tenantExportFormat is an end-of-contract export. It is not an adoption export: it has
// no feed cursor to replay from, and it adds what a purge destroys.
const tenantExportFormat = "console-tenant-export-v1"

// TenantExport is what a tenant export file says about itself.
type TenantExport struct {
	SHA256 string
	// Status and ETag are the tenant's when the file was written.
	Status string
	ETag   string
}

func runTenantExport(cmd *cobra.Command, options Options, tenant, path string) error {
	tenantID, err := tenantdomain.NormalizeID("tenant", tenant)
	if err != nil {
		return err
	}
	cfg, err := options.LoadConfig()
	if err != nil {
		return err
	}
	export, err := options.ExportTenant(cmd.Context(), cfg, tenantID, path)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(options.Out, "Tenant export completed. SHA-256: %s\n", export.SHA256); err != nil {
		return err
	}
	if export.Status != string(tenantdomain.StatusDeleted) {
		_, err = fmt.Fprintln(options.Out, "The tenant is not deleted, so this file cannot confirm a purge. Export it again after scheduling the deletion.")
	}
	return err
}

func exportTenant(ctx context.Context, cfg config.Config, tenantID, path string) (TenantExport, error) {
	err := writePrivateExport(path, func(out io.Writer) (int64, error) {
		pool, err := persistence.Open(ctx, cfg.ProvisioningDatabaseURL, cfg.DatabaseMaxConns)
		if err != nil {
			return 0, err
		}
		defer pool.Close()
		source, err := persistence.NewChangeStore(pool).Source(ctx)
		if err != nil {
			return 0, err
		}
		if err := json.NewEncoder(out).Encode(tenantExportHeader{Type: "header", Format: tenantExportFormat, Source: source, TenantID: tenantID}); err != nil {
			return 0, err
		}
		return persistence.NewProvisioningReadStore(pool).ExportTenant(ctx, tenantID, out)
	})
	if err != nil {
		return TenantExport{}, err
	}
	return readTenantExport(path, tenantID)
}

type tenantExportHeader struct {
	Type     string `json:"type"`
	Format   string `json:"format"`
	Source   string `json:"source"`
	TenantID string `json:"tenant_id"`
}

type tenantExportLine struct {
	Type         string `json:"type"`
	ResourceType string `json:"resource_type"`
	Key          struct {
		TenantID string `json:"tenant_id"`
	} `json:"key"`
	Representation struct {
		Status string `json:"status"`
	} `json:"representation"`
	ETag string `json:"etag"`
}

// readTenantExport checks a file is the complete and unmodified export of this tenant:
// its header, its tenant line, and a footer whose count and digest match what precedes
// it. The digest detects corruption and truncation, not authenticity.
func readTenantExport(path, tenantID string) (TenantExport, error) {
	file, err := os.Open(path)
	if err != nil {
		return TenantExport{}, fmt.Errorf("open export file: %w", err)
	}
	defer func() { _ = file.Close() }()
	reader, digest := bufio.NewReader(file), sha256.New()
	var header tenantExportHeader
	var tenant tenantExportLine
	var pending []byte
	lines := int64(0)
	for {
		line, err := reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) != 0 {
				return TenantExport{}, errors.New("export file is incomplete: its last line is cut off")
			}
			break
		}
		if err != nil {
			return TenantExport{}, fmt.Errorf("read export file: %w", err)
		}
		// Every line but the last is covered by the digest, so hash it once the next
		// one proves it is not the footer.
		if pending != nil {
			digest.Write(pending)
			switch lines {
			case 0:
				err = json.Unmarshal(pending, &header)
			case 1:
				err = json.Unmarshal(pending, &tenant)
			}
			if err != nil {
				return TenantExport{}, errors.New("export file is not a valid tenant export")
			}
			lines++
		}
		pending = line
	}
	var footer struct {
		Type      string `json:"type"`
		Resources int64  `json:"resources"`
		SHA256    string `json:"sha256"`
	}
	if err := json.Unmarshal(pending, &footer); err != nil || footer.Type != "complete" {
		return TenantExport{}, errors.New("export file is incomplete: it has no completion record")
	}
	switch {
	case header.Type != "header" || header.Format != tenantExportFormat:
		return TenantExport{}, fmt.Errorf("export file is not in the %s format", tenantExportFormat)
	case header.TenantID != tenantID || tenant.Key.TenantID != tenantID:
		return TenantExport{}, errors.New("export file belongs to another tenant")
	case tenant.Type != "resource" || tenant.ResourceType != "tenant":
		return TenantExport{}, errors.New("export file does not start with its tenant")
	case footer.Resources != lines-1:
		return TenantExport{}, errors.New("export file is incomplete: its line count does not match")
	case footer.SHA256 != hex.EncodeToString(digest.Sum(nil)):
		return TenantExport{}, errors.New("export file was modified: its digest does not match")
	}
	return TenantExport{SHA256: footer.SHA256, Status: tenant.Representation.Status, ETag: tenant.ETag}, nil
}

func newProvisionConfirmExportCommand(options Options) *cobra.Command {
	var tenant, path string
	command := &cobra.Command{Use: "confirm-export", Short: "Attest a tenant's export, which lets its purge run once its deletion is due", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		tenantID, err := tenantdomain.NormalizeID("tenant", tenant)
		if err != nil {
			return err
		}
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		deletion, err := options.ConfirmExport(cmd.Context(), cfg, tenantID, path)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(options.Out, "Export confirmed. SHA-256: %s\nThe tenant can be purged from %s, as soon as every application has its suspension. Keep the file safe until then.\n", deletion.ExportSHA256, deletion.PurgeAfter.UTC().Format(time.RFC3339))
		return err
	}}
	command.Flags().StringVar(&tenant, "tenant", "", "tenant UUID")
	command.Flags().StringVar(&path, "export", "", "file written by provision export --tenant after the deletion was scheduled")
	_ = command.MarkFlagRequired("tenant")
	_ = command.MarkFlagRequired("export")
	return command
}

// confirmTenantExport is the step that makes a purge possible. It takes the file rather
// than a digest, so nobody confirms an export they do not hold, and the tenant's version
// in the file refuses one taken before this deletion, even after a cancelled one.
func confirmTenantExport(ctx context.Context, cfg config.Config, tenantID, path string) (tenantservice.Deletion, error) {
	if cfg.Ownership()["tenant"] != "local" {
		return tenantservice.Deletion{}, errors.New("this deployment's tenants belong to its control plane, which confirms exports through the provisioning API")
	}
	export, err := readTenantExport(path, tenantID)
	if err != nil {
		return tenantservice.Deletion{}, err
	}
	if export.Status != string(tenantdomain.StatusDeleted) {
		return tenantservice.Deletion{}, errors.New("this file was exported before the tenant's deletion; export it again")
	}
	condition, err := provisioning.ParseResourceETag(export.ETag)
	if err != nil {
		return tenantservice.Deletion{}, fmt.Errorf("export file has an invalid tenant version: %w", err)
	}
	pool, err := persistence.Open(ctx, cfg.ProvisioningDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return tenantservice.Deletion{}, err
	}
	defer pool.Close()
	lifecycle := tenantservice.NewLifecycle(persistence.NewLifecycleStore(pool), cfg.DeletionRetention)
	deletion, err := lifecycle.ConfirmExport(ctx, provisioningCLIActor(), "tenant", tenantID, tenantID, condition, export.SHA256)
	switch {
	case errors.Is(err, tenantdomain.ErrPreconditionFailed):
		return tenantservice.Deletion{}, errors.New("this file does not match the tenant's current deletion, which may have been cancelled or purged; export it again")
	case errors.Is(err, tenantdomain.ErrConflict):
		return tenantservice.Deletion{}, errors.New("no deletion is scheduled for this tenant, or another export is already confirmed for it")
	}
	return deletion, err
}

func newProvisionPurgesCommand(options Options) *cobra.Command {
	return &cobra.Command{Use: "purges", Short: "Print the purge receipts still retained, as NDJSON", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		return options.PurgeReceipts(cmd.Context(), cfg, options.Out)
	}}
}

func writePurgeReceipts(ctx context.Context, cfg config.Config, out io.Writer) error {
	pool, err := persistence.Open(ctx, cfg.ProvisioningDatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer pool.Close()
	receipts, err := persistence.NewLifecycleStore(pool).PurgeReceipts(ctx)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(out)
	for _, receipt := range receipts {
		if err := encoder.Encode(receipt); err != nil {
			return err
		}
	}
	return nil
}

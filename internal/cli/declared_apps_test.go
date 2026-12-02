package cli

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/beewii/console/internal/config"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
)

func TestDeclaredAppsKeepDeclarationOrderAndFields(t *testing.T) {
	apps := declaredApps([]config.Application{
		{ID: "xolo", Name: "Xolo", ProvisioningURL: "https://xolo.internal:8443", PublicURL: "https://xolo.example.com", HealthPath: "/v1/xolo/healthz", OwnershipPath: "/v1/xolo/ownership", LaunchPath: "/usage", SettingsLinks: []string{"Quotas=/orgs/{organization}/admin/quota"}, SupportReads: []string{"Quotas=/v1/xolo/tenants/{tenant}/quotas|scope|currency"}, APIPath: "/api/v1", Audience: "xolo"},
		{ID: "chat", Name: "chat", ProvisioningURL: "https://chat.internal:8443", PublicURL: "https://chat.example.com", LaunchPath: "/", Headless: true, Bindings: []string{"xolo"}},
	})
	want := []appsyncdomain.App{
		{ID: "xolo", Name: "Xolo", ProvisioningURL: "https://xolo.internal:8443", PublicURL: "https://xolo.example.com", HealthPath: "/v1/xolo/healthz", OwnershipPath: "/v1/xolo/ownership", LaunchPath: "/usage", SettingsLinks: []appsyncdomain.SettingsLink{{Label: "Quotas", Path: "/orgs/{organization}/admin/quota"}},
			SupportReads: []appsyncdomain.SupportRead{{Label: "Quotas", Path: "/v1/xolo/tenants/{tenant}/quotas", Fields: []string{"scope", "currency"}}}},
		{ID: "chat", Name: "chat", ProvisioningURL: "https://chat.internal:8443", PublicURL: "https://chat.example.com", LaunchPath: "/", SettingsLinks: []appsyncdomain.SettingsLink{}, Headless: true, SupportReads: []appsyncdomain.SupportRead{},
			Bindings: []appsyncdomain.Binding{{ServiceID: "xolo", PublicURL: "https://xolo.example.com", APIPath: "/api/v1", Audience: "xolo"}}},
	}
	if !reflect.DeepEqual(apps, want) {
		t.Fatalf("apps = %+v", apps)
	}
}

type recordedApps []string

func (r recordedApps) RecordedAppIDs(context.Context) ([]string, error) { return r, nil }

func TestWarnUndeclaredAppsNamesOnlyRetiredApplications(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, nil))
	declared := []config.Application{{ID: "xolo"}}
	warnUndeclaredApps(context.Background(), recordedApps{"chat", "xolo"}, declared, logger)
	if !strings.Contains(output.String(), "level=WARN") || !strings.Contains(output.String(), "applications=[chat]") {
		t.Fatalf("log = %q", output.String())
	}
	output.Reset()
	warnUndeclaredApps(context.Background(), recordedApps{"xolo"}, declared, logger)
	if output.Len() != 0 {
		t.Fatalf("log = %q, want nothing when every recorded application is declared", output.String())
	}
}

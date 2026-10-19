package cli

import (
	"slices"
	"testing"

	"github.com/beewii/console/internal/config"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
)

func TestDeclaredAppsKeepDeclarationOrderAndFields(t *testing.T) {
	apps := declaredApps([]config.Application{
		{ID: "xolo", Name: "Xolo", ProvisioningURL: "https://xolo.internal:8443", PublicURL: "https://xolo.example.com", HealthPath: "/v1/xolo/healthz", OwnershipPath: "/v1/xolo/ownership"},
		{ID: "chat", Name: "chat", ProvisioningURL: "https://chat.internal:8443", PublicURL: "https://chat.example.com"},
	})
	want := []appsyncdomain.App{
		{ID: "xolo", Name: "Xolo", ProvisioningURL: "https://xolo.internal:8443", PublicURL: "https://xolo.example.com", HealthPath: "/v1/xolo/healthz", OwnershipPath: "/v1/xolo/ownership"},
		{ID: "chat", Name: "chat", ProvisioningURL: "https://chat.internal:8443", PublicURL: "https://chat.example.com"},
	}
	if !slices.Equal(apps, want) {
		t.Fatalf("apps = %+v", apps)
	}
}

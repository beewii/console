package cli

import (
	"testing"

	"github.com/beewii/console/internal/config"
)

func TestConsoleModesMountThePlatformPluginConsoleInStandaloneOnly(t *testing.T) {
	for name, test := range map[string]struct {
		env                         map[string]string
		standalone, platformPlugins bool
	}{
		"standalone": {map[string]string{}, true, true},
		"managed, local resources": {map[string]string{
			"DEPLOYMENT_MODE":                      "managed",
			"RESOURCE_OWNERSHIP":                   "member:local,organization_membership:local",
			"PROVISIONING_HTTP_ADDRESS":            ":8443",
			"PROVISIONING_TLS_CERT_FILE":           "cert",
			"PROVISIONING_TLS_KEY_FILE":            "key",
			"PROVISIONING_CLIENT_CA_FILE":          "ca",
			"PROVISIONING_ALLOWED_CLIENT_URI_SANS": "spiffe://control.example/test",
		}, true, false},
		"managed": {map[string]string{
			"DEPLOYMENT_MODE":                      "managed",
			"PROVISIONING_HTTP_ADDRESS":            ":8443",
			"PROVISIONING_TLS_CERT_FILE":           "cert",
			"PROVISIONING_TLS_KEY_FILE":            "key",
			"PROVISIONING_CLIENT_CA_FILE":          "ca",
			"PROVISIONING_ALLOWED_CLIENT_URI_SANS": "spiffe://control.example/test",
		}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			for key, value := range test.env {
				t.Setenv(config.Prefix+key, value)
			}
			cfg, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			if standalone, platformPlugins := consoleModes(cfg); standalone != test.standalone || platformPlugins != test.platformPlugins {
				t.Fatalf("consoleModes = %t, %t, want %t, %t", standalone, platformPlugins, test.standalone, test.platformPlugins)
			}
		})
	}
}

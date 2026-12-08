package config

import (
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var authEnvironmentKeys = []string{
	"AUTH_GITHUB_CLIENT_ID",
	"AUTH_GITHUB_CLIENT_SECRET",
	"AUTH_GOOGLE_CLIENT_ID",
	"AUTH_GOOGLE_CLIENT_SECRET",
	"AUTH_OIDC_ISSUER_URL",
	"AUTH_OIDC_CLIENT_ID",
	"AUTH_OIDC_CLIENT_SECRET",
	"AUTH_OIDC_SCOPES",
	"AUTH_OIDC_PROVIDER_NAME",
	"AUTH_REQUEST_TTL",
	"AUTH_HANDOFF_TTL",
	"AUTH_DISCOVERY_TIMEOUT",
	"AUTH_PROVIDER_TIMEOUT",
	"AUTH_RATE_LIMIT_PER_CLIENT",
	"AUTH_RATE_LIMIT_GLOBAL",
	"TRUSTED_PROXIES",
	"PROVISIONING_RATE_LIMIT_PER_URI",
	"PROVISIONING_RATE_LIMIT_WINDOW",
	"SOURCE_URL",
	"PLUGINS_SECRET_KEY",
	"PLATFORM_ADMIN_EMAILS",
	"DEV_PLATFORM_ADMIN_EMAIL",
}

func TestSourceURLValidation(t *testing.T) {
	longPath := "https://git.example.com/"
	atLimit := longPath + strings.Repeat("a", maxSourceURLLength-len(longPath))
	for _, tt := range []struct {
		name        string
		environment Environment
		value       string
		wantErr     string
	}{
		{name: "empty in development", environment: Development},
		{name: "empty in production", environment: Production, wantErr: "required outside development"},
		{name: "https with path and query", environment: Production, value: "https://git.example.com/app?ref=v1&x=2"},
		{name: "https in development", environment: Development, value: "https://git.example.com/app"},
		{name: "at the length limit", environment: Production, value: atLimit},
		{name: "over the length limit", environment: Production, value: atLimit + "a", wantErr: "at most 2048"},
		{name: "relative", environment: Development, value: "/source", wantErr: "absolute https"},
		{name: "scheme relative", environment: Development, value: "//git.example.com/app", wantErr: "absolute https"},
		{name: "http", environment: Development, value: "http://git.example.com/app", wantErr: "absolute https"},
		{name: "credentials", environment: Production, value: "https://user:pass@git.example.com/app", wantErr: "absolute https"},
		{name: "fragment", environment: Production, value: "https://git.example.com/app#readme", wantErr: "absolute https"},
		{name: "bare fragment marker", environment: Production, value: "https://git.example.com/app#", wantErr: "absolute https"},
		{name: "surrounding whitespace", environment: Production, value: "https://git.example.com/app ", wantErr: "absolute https"},
		{name: "no host", environment: Production, value: "https:///app", wantErr: "absolute https"},
		{name: "port without host", environment: Production, value: "https://:443/app", wantErr: "absolute https"},
		{name: "explicit port", environment: Production, value: "https://git.example.com:8443/app"},
		{name: "port zero", environment: Production, value: "https://git.example.com:0/app", wantErr: "absolute https"},
		{name: "port out of range", environment: Production, value: "https://git.example.com:65536/app", wantErr: "absolute https"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			errs := validateSourceURL(tt.value, tt.environment)
			if tt.wantErr == "" {
				if len(errs) != 0 {
					t.Fatalf("validateSourceURL(%q) = %v, want no error", tt.value, errs)
				}
				return
			}
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), tt.wantErr) {
				t.Fatalf("validateSourceURL(%q) = %v, want %q", tt.value, errs, tt.wantErr)
			}
			if tt.value != "" && strings.Contains(errs[0].Error(), tt.value) {
				t.Fatalf("error echoes the configured value: %v", errs[0])
			}
		})
	}
}

func TestPluginsConfigurationDefaults(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PluginsEventTimeout != 10*time.Second || cfg.PluginsEventMaxAttempts != 10 || cfg.PluginsSlotTimeout != 500*time.Millisecond {
		t.Fatalf("plugin event and slot defaults = %s %d %s", cfg.PluginsEventTimeout, cfg.PluginsEventMaxAttempts, cfg.PluginsSlotTimeout)
	}
	if cfg.PluginsDir != "" || cfg.PluginsStartTimeout != 10*time.Second || cfg.PluginsRestartCooldown != 30*time.Second || cfg.PluginsMemLimit != "" {
		t.Fatalf("plugins defaults = %q %s %s %q", cfg.PluginsDir, cfg.PluginsStartTimeout, cfg.PluginsRestartCooldown, cfg.PluginsMemLimit)
	}
}

// The environment cannot carry NUL, but Validate also guards a Config built
// in code.
func TestPluginsDirectoryRejectsNUL(t *testing.T) {
	clearAuthEnvironment(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.PluginsDir = "/opt/\x00plugins"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "plugins directory") {
		t.Fatalf("Validate() error = %v", err)
	}
}

func TestPluginsSecretKeyBytes(t *testing.T) {
	if key := (Config{}).PluginsSecretKeyBytes(); key != nil {
		t.Fatalf("empty key = %v", key)
	}
	if key := (Config{PluginsSecretKey: "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE="}).PluginsSecretKeyBytes(); len(key) != 32 || key[0] != 1 {
		t.Fatalf("decoded key = %v", key)
	}
}

func TestPluginsConfigurationBounds(t *testing.T) {
	for _, tt := range []struct {
		key, value string
		valid      bool
	}{
		{"PLUGINS_DIR", "/opt/plugins", true},
		{"PLUGINS_DIR", " /opt/plugins", false},
		{"PLUGINS_START_TIMEOUT", "1s", true},
		{"PLUGINS_START_TIMEOUT", "2m", true},
		{"PLUGINS_START_TIMEOUT", "999ms", false},
		{"PLUGINS_START_TIMEOUT", "2m1s", false},
		{"PLUGINS_RESTART_COOLDOWN", "1s", true},
		{"PLUGINS_RESTART_COOLDOWN", "1h", true},
		{"PLUGINS_RESTART_COOLDOWN", "0s", false},
		{"PLUGINS_RESTART_COOLDOWN", "1h1s", false},
		{"PLUGINS_EVENT_TIMEOUT", "1s", true},
		{"PLUGINS_EVENT_TIMEOUT", "2m", true},
		{"PLUGINS_EVENT_TIMEOUT", "999ms", false},
		{"PLUGINS_EVENT_TIMEOUT", "2m1s", false},
		{"PLUGINS_EVENT_MAX_ATTEMPTS", "1", true},
		{"PLUGINS_EVENT_MAX_ATTEMPTS", "100", true},
		{"PLUGINS_EVENT_MAX_ATTEMPTS", "0", false},
		{"PLUGINS_EVENT_MAX_ATTEMPTS", "-1", false},
		{"PLUGINS_EVENT_MAX_ATTEMPTS", "101", false},
		{"PLUGINS_SLOT_TIMEOUT", "50ms", true},
		{"PLUGINS_SLOT_TIMEOUT", "5s", true},
		{"PLUGINS_SLOT_TIMEOUT", "49ms", false},
		{"PLUGINS_SLOT_TIMEOUT", "5001ms", false},
		{"PLUGINS_MEM_LIMIT", "512MiB", true},
		{"PLUGINS_MEM_LIMIT", "1GiB", true},
		{"PLUGINS_MEM_LIMIT", "1024", true},
		{"PLUGINS_MEM_LIMIT", "10B", true},
		{"PLUGINS_MEM_LIMIT", "0", false},
		{"PLUGINS_MEM_LIMIT", "01MiB", false},
		{"PLUGINS_MEM_LIMIT", "512MB", false},
		{"PLUGINS_MEM_LIMIT", "1.5GiB", false},
		{"PLUGINS_MEM_LIMIT", "512 MiB", false},
		{"PLUGINS_SECRET_KEY", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=", true},
		{"PLUGINS_SECRET_KEY", "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQ==", false},
		{"PLUGINS_SECRET_KEY", "-_v7-_v7-_v7-_v7-_v7-_v7-_v7-_v7-_v7-_v7-_s=", false},
		{"PLUGINS_SECRET_KEY", "not base64", false},
		{"PLUGINS_MEM_LIMIT", "8388607TiB", true},
		{"PLUGINS_MEM_LIMIT", "8388608TiB", false},
		{"PLUGINS_MEM_LIMIT", "9223372036854775808", false},
	} {
		t.Run(tt.key+"="+tt.value, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(Prefix+tt.key, tt.value)
			_, err := Load()
			if tt.valid && err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if !tt.valid && (err == nil || !strings.Contains(err.Error(), "plugins")) {
				t.Fatalf("Load() error = %v, want a plugins validation error", err)
			}
		})
	}
}

func TestLoadRequiresSourceURLInProduction(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "source URL is required outside development") {
		t.Fatalf("Load() error = %v, want the source URL requirement", err)
	}
}

func TestWebhookConfigurationBounds(t *testing.T) {
	for name, value := range map[string]string{
		"WEBHOOK_POLL_INTERVAL": "0s", "WEBHOOK_TIMEOUT": "61s", "WEBHOOK_LEASE": "10s",
		"WEBHOOK_MAX_ATTEMPTS": "101", "WEBHOOK_DELIVERY_LIFETIME": "30s", "WEBHOOK_DELIVERY_RETENTION": "0s",
		"CHANGE_AUDIT_RETENTION": "0s", "CHANGE_PUBLICATION_RETENTION": "0s", "WEBHOOK_CA_FILE": " bad.pem ",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(Prefix+name, value)
			if _, err := Load(); err == nil {
				t.Fatal("invalid webhook setting accepted")
			}
		})
	}
}

func clearAuthEnvironment(t *testing.T) {
	t.Helper()
	for _, key := range authEnvironmentKeys {
		t.Setenv(Prefix+key, "")
	}
}

func TestLoadDefaultsAllowNoProvider(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "")
	t.Setenv(Prefix+"HTTP_ADDRESS", "")
	t.Setenv(Prefix+"DATABASE_URL", "")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "")
	t.Setenv(Prefix+"DATABASE_MAX_CONNS", "")
	t.Setenv(Prefix+"DATABASE_AUTO_MIGRATE", "")
	t.Setenv(Prefix+"LOG_LEVEL", "")
	t.Setenv(Prefix+"SHUTDOWN_TIMEOUT", "")
	t.Setenv(Prefix+"BASE_URL", "")
	t.Setenv(Prefix+"SESSION_TTL", "")
	t.Setenv(Prefix+"DEFAULT_LOCALE", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Environment != Development || cfg.DeploymentMode != DeploymentStandalone || cfg.HTTPAddress != ":8080" {
		t.Errorf("unexpected runtime defaults: %+v", cfg)
	}
	if cfg.LogLevel != slog.LevelInfo || cfg.ShutdownTimeout != 10*time.Second {
		t.Errorf("unexpected logging defaults: %+v", cfg)
	}
	if cfg.DatabaseMaxConns != 0 || !cfg.Automigrate {
		t.Errorf("unexpected database defaults: %+v", cfg)
	}
	if cfg.BaseURL != "http://localhost:8080" || cfg.SessionTTL != 336*time.Hour || cfg.DefaultLocale != "en" {
		t.Errorf("unexpected HTTP/session defaults: %+v", cfg)
	}
	if cfg.GitHubEnabled() || cfg.GoogleEnabled() || cfg.OIDCEnabled() {
		t.Errorf("no provider should be enabled by default: %+v", cfg)
	}
	if cfg.AuthRequestTTL != 10*time.Minute || cfg.AuthHandoffTTL != time.Minute || cfg.AuthDiscoveryTimeout != 10*time.Second || cfg.AuthProviderTimeout != 15*time.Second {
		t.Errorf("unexpected auth defaults: %+v", cfg)
	}
	if cfg.ProvisioningRateLimitPerURI != 600 || cfg.ProvisioningRateLimitWindow != time.Minute {
		t.Error("unexpected provisioning rate-limit defaults")
	}
	if cfg.AuthRateLimitPerClient != 30 || cfg.AuthRateLimitGlobal != 6000 {
		t.Errorf("unexpected auth rate-limit defaults: %+v", cfg)
	}
	if !slices.Equal(cfg.AuthOIDCScopes, []string{"openid", "profile", "email"}) || cfg.AuthOIDCProviderName != "OpenID Connect" {
		t.Errorf("unexpected generic OIDC defaults: %+v", cfg)
	}
}

func TestLoadProviderCombinations(t *testing.T) {
	tests := []struct {
		name       string
		values     map[string]string
		wantGitHub bool
		wantGoogle bool
		wantOIDC   bool
	}{
		{name: "none"},
		{name: "GitHub only", values: map[string]string{
			"AUTH_GITHUB_CLIENT_ID": "github-id", "AUTH_GITHUB_CLIENT_SECRET": "github-secret",
		}, wantGitHub: true},
		{name: "Google only", values: map[string]string{
			"AUTH_GOOGLE_CLIENT_ID": "google-id", "AUTH_GOOGLE_CLIENT_SECRET": "google-secret",
		}, wantGoogle: true},
		{name: "OIDC only", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "https://idp.example.com", "AUTH_OIDC_CLIENT_ID": "oidc-id", "AUTH_OIDC_CLIENT_SECRET": "oidc-secret",
		}, wantOIDC: true},
		{name: "all", values: map[string]string{
			"AUTH_GITHUB_CLIENT_ID": "github-id", "AUTH_GITHUB_CLIENT_SECRET": "github-secret",
			"AUTH_GOOGLE_CLIENT_ID": "google-id", "AUTH_GOOGLE_CLIENT_SECRET": "google-secret",
			"AUTH_OIDC_ISSUER_URL": "https://idp.example.com", "AUTH_OIDC_CLIENT_ID": "oidc-id", "AUTH_OIDC_CLIENT_SECRET": "oidc-secret",
		}, wantGitHub: true, wantGoogle: true, wantOIDC: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			for key, value := range tt.values {
				t.Setenv(Prefix+key, value)
			}
			cfg, err := Load()
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.GitHubEnabled() != tt.wantGitHub || cfg.GoogleEnabled() != tt.wantGoogle || cfg.OIDCEnabled() != tt.wantOIDC {
				t.Errorf("enabled providers = GitHub %v, Google %v, OIDC %v", cfg.GitHubEnabled(), cfg.GoogleEnabled(), cfg.OIDCEnabled())
			}
		})
	}
}

func TestLoadRejectsPartialProviderConfiguration(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "GitHub ID only", key: "AUTH_GITHUB_CLIENT_ID", value: "github-id"},
		{name: "GitHub secret only", key: "AUTH_GITHUB_CLIENT_SECRET", value: "github-secret"},
		{name: "Google ID only", key: "AUTH_GOOGLE_CLIENT_ID", value: "google-id"},
		{name: "Google secret only", key: "AUTH_GOOGLE_CLIENT_SECRET", value: "google-secret"},
		{name: "OIDC issuer only", key: "AUTH_OIDC_ISSUER_URL", value: "https://idp.example.com"},
		{name: "OIDC ID only", key: "AUTH_OIDC_CLIENT_ID", value: "oidc-id"},
		{name: "OIDC secret only", key: "AUTH_OIDC_CLIENT_SECRET", value: "oidc-secret"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(Prefix+tt.key, tt.value)
			if _, err := Load(); err == nil {
				t.Fatal("Load() error = nil, want partial-pair validation error")
			}
		})
	}
}

func TestLoadOverrides(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"HTTP_ADDRESS", "127.0.0.1:9000")
	t.Setenv(Prefix+"DATABASE_URL", "postgresql://user:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgresql://owner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgresql://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MAX_CONNS", "16")
	t.Setenv(Prefix+"DATABASE_AUTO_MIGRATE", "false")
	t.Setenv(Prefix+"LOG_LEVEL", "debug")
	t.Setenv(Prefix+"SHUTDOWN_TIMEOUT", "25s")
	t.Setenv(Prefix+"BASE_URL", "https://app.example.com/")
	t.Setenv(Prefix+"SESSION_TTL", "24h")
	t.Setenv(Prefix+"DEFAULT_LOCALE", "fr")
	t.Setenv(Prefix+"AUTH_OIDC_ISSUER_URL", "https://accounts.example.com")
	t.Setenv(Prefix+"AUTH_OIDC_CLIENT_ID", "client-id")
	t.Setenv(Prefix+"AUTH_OIDC_CLIENT_SECRET", "client-secret")
	t.Setenv(Prefix+"AUTH_OIDC_SCOPES", "openid,email")
	t.Setenv(Prefix+"AUTH_OIDC_PROVIDER_NAME", "Example SSO")
	t.Setenv(Prefix+"AUTH_REQUEST_TTL", "2m")
	t.Setenv(Prefix+"AUTH_HANDOFF_TTL", "30s")
	t.Setenv(Prefix+"AUTH_DISCOVERY_TIMEOUT", "3s")
	t.Setenv(Prefix+"AUTH_PROVIDER_TIMEOUT", "4s")
	t.Setenv(Prefix+"AUTH_RATE_LIMIT_PER_CLIENT", "12")
	t.Setenv(Prefix+"AUTH_RATE_LIMIT_GLOBAL", "1200")
	t.Setenv(Prefix+"PROVISIONING_RATE_LIMIT_PER_URI", "10")
	t.Setenv(Prefix+"PROVISIONING_RATE_LIMIT_WINDOW", "2s")
	t.Setenv(Prefix+"SOURCE_URL", "https://git.example.com/console/tree/v1.2.3?a=1&b=2")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ProvisioningRateLimitPerURI != 10 || cfg.ProvisioningRateLimitWindow != 2*time.Second {
		t.Error("provisioning rate-limit overrides were not loaded")
	}
	if cfg.DefaultLocale != "fr" {
		t.Errorf("default locale=%q", cfg.DefaultLocale)
	}
	if cfg.SourceURL != "https://git.example.com/console/tree/v1.2.3?a=1&b=2" {
		t.Errorf("source URL=%q", cfg.SourceURL)
	}
	if cfg.Environment != Production || cfg.HTTPAddress != "127.0.0.1:9000" || cfg.Automigrate {
		t.Fatalf("unexpected runtime config: %+v", cfg)
	}
	if cfg.LogLevel != slog.LevelDebug || cfg.ShutdownTimeout != 25*time.Second || cfg.DatabaseMaxConns != 16 {
		t.Fatalf("unexpected operational config: %+v", cfg)
	}
	if cfg.AuthOIDCIssuerURL != "https://accounts.example.com" || cfg.AuthOIDCProviderName != "Example SSO" {
		t.Fatalf("unexpected provider config: %+v", cfg)
	}
	if !slices.Equal(cfg.AuthOIDCScopes, []string{"openid", "email"}) || cfg.AuthRequestTTL != 2*time.Minute || cfg.AuthHandoffTTL != 30*time.Second || cfg.AuthDiscoveryTimeout != 3*time.Second || cfg.AuthProviderTimeout != 4*time.Second || cfg.AuthRateLimitPerClient != 12 || cfg.AuthRateLimitGlobal != 1200 {
		t.Fatalf("unexpected auth config: %+v", cfg)
	}
}

func TestAuthRedirectURL(t *testing.T) {
	want := map[string]string{"oidc": "/oidc/callback", "google": "/oidc/google/callback", "github": "/oauth/github/callback"}
	for provider, path := range want {
		for _, baseURL := range []string{"https://app.example.com", "https://app.example.com/"} {
			if got := (Config{BaseURL: baseURL}).AuthRedirectURL(provider); got != "https://app.example.com"+path {
				t.Errorf("AuthRedirectURL(%q) = %q", provider, got)
			}
		}
	}
}

func TestLegacyOIDCVariablesAreIgnored(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"OIDC_ISSUER_URL", "https://legacy.example.com")
	t.Setenv(Prefix+"OIDC_CLIENT_ID", "legacy-id")
	t.Setenv(Prefix+"OIDC_CLIENT_SECRET", "legacy-secret")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.OIDCEnabled() {
		t.Fatal("legacy CONSOLE_OIDC_* variables must not enable a provider")
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	tests := []struct {
		name   string
		values map[string]string
	}{
		{name: "environment", values: map[string]string{"ENVIRONMENT": "staging"}},
		{name: "database scheme", values: map[string]string{"DATABASE_URL": "mysql://localhost/app"}},
		{name: "shutdown timeout", values: map[string]string{"SHUTDOWN_TIMEOUT": "0s"}},
		{name: "database max conns", values: map[string]string{"DATABASE_MAX_CONNS": "-1"}},
		{name: "base URL relative", values: map[string]string{"BASE_URL": "/app"}},
		{name: "base URL path", values: map[string]string{"BASE_URL": "https://app.example.com/app"}},
		{name: "base URL IP address", values: map[string]string{"BASE_URL": "http://127.0.0.1:8080"}},
		{name: "base URL non-ASCII hostname", values: map[string]string{"BASE_URL": "https://auth.exämple.com"}},
		{name: "session TTL", values: map[string]string{"SESSION_TTL": "0s"}},
		{name: "unsupported default locale", values: map[string]string{"DEFAULT_LOCALE": "de"}},
		{name: "non-canonical default locale", values: map[string]string{"DEFAULT_LOCALE": "FR"}},
		{name: "privacy notice over http", values: map[string]string{"PRIVACY_NOTICE_URL": "http://example.com/privacy"}},
		{name: "privacy notice relative", values: map[string]string{"PRIVACY_NOTICE_URL": "/privacy"}},
		{name: "privacy notice with credentials", values: map[string]string{"PRIVACY_NOTICE_URL": "https://user:secret@example.com/privacy"}},
		{name: "OIDC issuer relative", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "/issuer", "AUTH_OIDC_CLIENT_ID": "id", "AUTH_OIDC_CLIENT_SECRET": "secret",
		}},
		{name: "OIDC scopes", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "https://idp.example.com", "AUTH_OIDC_CLIENT_ID": "id", "AUTH_OIDC_CLIENT_SECRET": "secret", "AUTH_OIDC_SCOPES": "profile,email",
		}},
		{name: "OIDC provider name", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "https://idp.example.com", "AUTH_OIDC_CLIENT_ID": "id", "AUTH_OIDC_CLIENT_SECRET": "secret", "AUTH_OIDC_PROVIDER_NAME": " ",
		}},
		{name: "request TTL", values: map[string]string{"AUTH_REQUEST_TTL": "0s"}},
		{name: "handoff TTL", values: map[string]string{"AUTH_HANDOFF_TTL": "0s"}},
		{name: "excessive handoff TTL", values: map[string]string{"AUTH_HANDOFF_TTL": "61s"}},
		{name: "discovery timeout", values: map[string]string{"AUTH_DISCOVERY_TIMEOUT": "-1s"}},
		{name: "excessive discovery timeout", values: map[string]string{"AUTH_DISCOVERY_TIMEOUT": "61s"}},
		{name: "provider timeout", values: map[string]string{"AUTH_PROVIDER_TIMEOUT": "0s"}},
		{name: "excessive provider timeout", values: map[string]string{"AUTH_PROVIDER_TIMEOUT": "61s"}},
		{name: "per-client rate limit", values: map[string]string{"AUTH_RATE_LIMIT_PER_CLIENT": "0"}},
		{name: "global below per-client rate limit", values: map[string]string{"AUTH_RATE_LIMIT_PER_CLIENT": "10", "AUTH_RATE_LIMIT_GLOBAL": "9"}},
		{name: "provisioning rate zero budget", values: map[string]string{"PROVISIONING_RATE_LIMIT_PER_URI": "0"}},
		{name: "provisioning rate negative budget", values: map[string]string{"PROVISIONING_RATE_LIMIT_PER_URI": "-1"}},
		{name: "provisioning rate invalid budget", values: map[string]string{"PROVISIONING_RATE_LIMIT_PER_URI": "oops"}},
		{name: "provisioning rate zero window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "0s"}},
		{name: "provisioning rate negative window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "-1s"}},
		{name: "provisioning rate short window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "999ms"}},
		{name: "provisioning rate long window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "61s"}},
		{name: "provisioning rate invalid window", values: map[string]string{"PROVISIONING_RATE_LIMIT_WINDOW": "oops"}},
		{name: "trusted proxy hostname", values: map[string]string{"TRUSTED_PROXIES": "proxy.internal"}},
		{name: "trusted proxy prefix", values: map[string]string{"TRUSTED_PROXIES": "10.0.0.0/33"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			for key, value := range tt.values {
				t.Setenv(Prefix+key, value)
			}
			if _, err := Load(); err == nil {
				t.Fatal("Load() error = nil, want validation error")
			} else if strings.TrimSpace(err.Error()) == "" {
				t.Fatal("validation error is empty")
			}
		})
	}
}

func TestLoadRejectsInsecureProductionTransport(t *testing.T) {
	tests := []struct {
		name    string
		values  map[string]string
		wantErr string
	}{
		{name: "HTTP base URL", values: map[string]string{"BASE_URL": "http://app.example.com"}, wantErr: "production base URL must use https"},
		{name: "disabled database TLS", values: map[string]string{"DATABASE_URL": "postgres://user:pass@db.example/app?sslmode=disable"}, wantErr: "must set sslmode=verify-full"},
		{name: "unencrypted OIDC issuer", values: map[string]string{
			"AUTH_OIDC_ISSUER_URL": "http://idp.example.com", "AUTH_OIDC_CLIENT_ID": "id", "AUTH_OIDC_CLIENT_SECRET": "secret",
		}, wantErr: "production OIDC issuer URL must use https"},
		{name: "SMTP authentication without STARTTLS", values: map[string]string{
			"SMTP_USERNAME": "mailer", "SMTP_PASSWORD": "secret", "SMTP_STARTTLS": "false",
		}, wantErr: "production SMTP authentication requires STARTTLS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(Prefix+"ENVIRONMENT", "production")
			t.Setenv(Prefix+"BASE_URL", "https://app.example.com")
			t.Setenv(Prefix+"DATABASE_URL", "postgres://user:pass@db.example/app?sslmode=verify-full")
			t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://owner:pass@db.example/app?sslmode=verify-full")
			t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
			t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
			t.Setenv(Prefix+"SOURCE_URL", "https://git.example.com/console")
			for key, value := range tt.values {
				t.Setenv(Prefix+key, value)
			}
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tt.wantErr) || strings.Contains(err.Error(), "source URL") {
				t.Fatalf("Load() error = %v, want only %q", err, tt.wantErr)
			}
		})
	}
}

func TestTrustedProxyPrefixes(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"TRUSTED_PROXIES", "10.0.0.7, 192.168.1.9/16,fd00::/8,::ffff:10.0.0.8")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	prefixes, err := cfg.TrustedProxyPrefixes()
	if err != nil {
		t.Fatalf("TrustedProxyPrefixes() error = %v", err)
	}
	got := make([]string, 0, len(prefixes))
	for _, prefix := range prefixes {
		got = append(got, prefix.String())
	}
	want := []string{"10.0.0.7/32", "192.168.0.0/16", "fd00::/8", "10.0.0.8/32"}
	if !slices.Equal(got, want) {
		t.Fatalf("TrustedProxyPrefixes() = %v, want %v", got, want)
	}
}

func TestProvisioningConfigurationIsAllOrNothing(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"DEPLOYMENT_MODE", "managed")
	t.Setenv(Prefix+"PROVISIONING_HTTP_ADDRESS", ":8443")
	if _, err := Load(); err == nil {
		t.Fatal("partial provisioning configuration accepted")
	}
	t.Setenv(Prefix+"PROVISIONING_TLS_CERT_FILE", "/secrets/server.crt")
	t.Setenv(Prefix+"PROVISIONING_TLS_KEY_FILE", "/secrets/server.key")
	t.Setenv(Prefix+"PROVISIONING_CLIENT_CA_FILE", "/secrets/ca.crt")
	t.Setenv(Prefix+"PROVISIONING_ALLOWED_CLIENT_URI_SANS", "spiffe://control.example/provisioner,spiffe://backup.example/provisioner")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ProvisioningHTTPAddress != ":8443" || len(cfg.ProvisioningAllowedClientURIs) != 2 {
		t.Fatalf("config=%+v", cfg)
	}
}

func TestProductionRequiresDistinctDatabaseUsers(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"BASE_URL", "https://auth.example.com")
	t.Setenv(Prefix+"DATABASE_URL", "postgres://same:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://same:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "distinct PostgreSQL usernames") {
		t.Fatalf("error=%v", err)
	}
}

func TestDeploymentModeIsValidated(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"DEPLOYMENT_MODE", "hybrid")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "deployment mode") {
		t.Fatalf("error=%v", err)
	}
}

func TestDeploymentModeControlsProvisioningListener(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"PROVISIONING_HTTP_ADDRESS", ":8443")
	t.Setenv(Prefix+"PROVISIONING_TLS_CERT_FILE", "/secrets/server.crt")
	t.Setenv(Prefix+"PROVISIONING_TLS_KEY_FILE", "/secrets/server.key")
	t.Setenv(Prefix+"PROVISIONING_CLIENT_CA_FILE", "/secrets/ca.crt")
	t.Setenv(Prefix+"PROVISIONING_ALLOWED_CLIENT_URI_SANS", "spiffe://control.example/provisioner")
	if _, err := Load(); err != nil {
		t.Fatalf("standalone error=%v", err)
	}
	t.Setenv(Prefix+"DEPLOYMENT_MODE", "managed")
	if _, err := Load(); err != nil {
		t.Fatalf("managed config error=%v", err)
	}
}

func TestSMTPStartTLSRequirement(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"SMTP_USERNAME", "mailer")
	t.Setenv(Prefix+"SMTP_PASSWORD", "secret")
	t.Setenv(Prefix+"SMTP_STARTTLS", "false")
	if _, err := Load(); err != nil {
		t.Fatalf("development SMTP credentials without STARTTLS error=%v", err)
	}
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"BASE_URL", "https://app.example.com")
	t.Setenv(Prefix+"DATABASE_URL", "postgres://app:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://owner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"SOURCE_URL", "https://git.example.com/console")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "requires STARTTLS") {
		t.Fatalf("production SMTP credentials without STARTTLS error=%v", err)
	}
	t.Setenv(Prefix+"SMTP_STARTTLS", "true")
	if _, err := Load(); err != nil {
		t.Fatalf("production SMTP credentials with STARTTLS error=%v", err)
	}
}

func TestPlatformAdminEmails(t *testing.T) {
	long := strings.Repeat("a", 320-len("@example.com")) + "@example.com"
	many := func(n int) string {
		emails := make([]string, n)
		for i := range emails {
			emails[i] = fmt.Sprintf("admin%d@example.com", i)
		}
		return strings.Join(emails, ",")
	}
	tests := []struct {
		name  string
		value string
		want  []string
		err   string
	}{
		{name: "empty", value: "", want: nil},
		{name: "one", value: "ada@example.com", want: []string{"ada@example.com"}},
		{name: "several", value: "ada@example.com,grace@example.org", want: []string{"ada@example.com", "grace@example.org"}},
		{name: "320 bytes", value: long, want: []string{long}},
		{name: "50 entries", value: many(50)},
		{name: "321 bytes", value: "a" + long, err: "entry 1 must be at most 320 bytes"},
		{name: "51 entries", value: many(51), err: "must list at most 50 addresses"},
		{name: "mixed case", value: "ada@example.com,Grace@example.org", err: "entry 2 must be lowercase"},
		{name: "no at", value: "ada.example.com", err: "entry 1 must be a bare email address"},
		{name: "empty local part", value: "@example.com", err: "entry 1 must be a bare email address"},
		{name: "two at", value: "ada@x@example.com", err: "entry 1 must be a bare email address"},
		{name: "angle brackets", value: "<ada@example.com>", err: "entry 1 must be a bare email address"},
		{name: "display name", value: "Ada<ada@example.com>", err: "entry 1 must be a bare email address"},
		{name: "comment", value: "ada@example.com(ops)", err: "entry 1 must be a bare email address"},
		{name: "group", value: "staff:ada@example.org;", err: "entry 1 must be a bare email address"},
		{name: "quoted local part", value: `"ops(west)"@example.org`, err: "entry 1 must not quote its local part"},
		{name: "space", value: "ada@example.com, grace@example.org", err: "entry 2 must not contain spaces or control characters"},
		{name: "comma only", value: ",", err: "entry 1 is empty"},
		{name: "doubled comma", value: "ada@example.com,,grace@example.org", err: "entry 2 is empty"},
		{name: "trailing comma", value: "ada@example.com,", err: "entry 2 is empty"},
		{name: "duplicate", value: "ada@example.com,grace@example.org,ada@example.com", err: "entry 3 repeats an earlier address"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(Prefix+"PLATFORM_ADMIN_EMAILS", test.value)
			cfg, err := Load()
			if test.err != "" {
				if err == nil || !strings.Contains(err.Error(), "CONSOLE_PLATFORM_ADMIN_EMAILS "+test.err) {
					t.Fatalf("error=%v, want %q", err, test.err)
				}
				if strings.Contains(err.Error(), "example") {
					t.Fatalf("error names an address: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if test.want != nil && !slices.Equal(cfg.PlatformAdminEmails, test.want) {
				t.Fatalf("emails=%q, want %q", cfg.PlatformAdminEmails, test.want)
			}
			if test.value == "" && len(cfg.PlatformAdminEmails) != 0 {
				t.Fatalf("emails=%q", cfg.PlatformAdminEmails)
			}
		})
	}
}

func TestPlatformAdminEmailsInProduction(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"BASE_URL", "https://app.example.com")
	t.Setenv(Prefix+"DATABASE_URL", "postgres://app:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://owner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"SOURCE_URL", "https://git.example.com/console")
	t.Setenv(Prefix+"PLATFORM_ADMIN_EMAILS", "ada@example.com")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.PlatformAdminEmails, []string{"ada@example.com"}) {
		t.Fatalf("emails=%q", cfg.PlatformAdminEmails)
	}
}

func TestRemovedDevelopmentPlatformAdminEmail(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"DEV_PLATFORM_ADMIN_EMAIL", "ada@example.com")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "list platform administrators in CONSOLE_PLATFORM_ADMIN_EMAILS") || strings.Contains(err.Error(), "ada@") {
		t.Fatalf("error=%v", err)
	}
	t.Setenv(Prefix+"PLATFORM_ADMIN_EMAILS", "ada@example.com")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "DEV_PLATFORM_ADMIN_EMAIL was removed") {
		t.Fatalf("alongside the new variable error=%v", err)
	}
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"DEV_PLATFORM_ADMIN_EMAIL", "")
	if _, err := Load(); err != nil {
		t.Fatalf("an empty removed variable error=%v", err)
	}
}

func TestProductionRejectsDirectProviders(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv(Prefix+"ENVIRONMENT", "production")
	t.Setenv(Prefix+"BASE_URL", "https://app.example.com")
	t.Setenv(Prefix+"DATABASE_URL", "postgres://app:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"DATABASE_MIGRATION_URL", "postgres://owner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"PROVISIONING_DATABASE_URL", "postgres://provisioner:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"WEBHOOK_DATABASE_URL", "postgres://webhook:pass@db.example/app?sslmode=verify-full")
	t.Setenv(Prefix+"AUTH_GITHUB_CLIENT_ID", "id")
	t.Setenv(Prefix+"AUTH_GITHUB_CLIENT_SECRET", "secret")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "only the generic OpenID Connect provider") {
		t.Fatalf("error=%v", err)
	}
}

func validApplicationEnvironment() map[string]string {
	return map[string]string{
		"BASE_URL":                  "http://console.localhost:18080",
		"APPS":                      "chat, xolo",
		"APPSYNC_CLIENT_CERT_FILE":  "/pki/console.crt",
		"APPSYNC_CLIENT_KEY_FILE":   "/pki/console.key",
		"APPSYNC_CA_FILE":           "/pki/ca.crt",
		"APP_CHAT_NAME":             "Chat",
		"APP_CHAT_PROVISIONING_URL": "https://localhost:18443",
		"APP_CHAT_PUBLIC_URL":       "http://chat.localhost:18081",
		"APP_CHAT_HEALTH_PATH":      "/health/ready",
		"APP_CHAT_OWNERSHIP_PATH":   "/v1/manifest?profile=chat-v1",
		"APP_XOLO_PROVISIONING_URL": "https://localhost:13003/",
		"APP_XOLO_PUBLIC_URL":       "http://xolo.localhost:13002",
		"APP_XOLO_OWNERSHIP_PATH":   "/v1/xolo/ownership",
	}
}

func setEnvironment(t *testing.T, values map[string]string) {
	t.Helper()
	clearAuthEnvironment(t)
	for key, value := range values {
		t.Setenv(Prefix+key, value)
	}
}

func TestLoadApplications(t *testing.T) {
	setEnvironment(t, validApplicationEnvironment())
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := []Application{
		{ID: "chat", Name: "Chat", ProvisioningURL: "https://localhost:18443", PublicURL: "http://chat.localhost:18081", HealthPath: "/health/ready", OwnershipPath: "/v1/manifest?profile=chat-v1", LaunchPath: "/"},
		{ID: "xolo", Name: "xolo", ProvisioningURL: "https://localhost:13003/", PublicURL: "http://xolo.localhost:13002", OwnershipPath: "/v1/xolo/ownership", LaunchPath: "/"},
	}
	if !reflect.DeepEqual(cfg.Applications, want) {
		t.Fatalf("applications = %+v", cfg.Applications)
	}
	if cfg.AppSyncTimeout != 10*time.Second || cfg.AppSyncPollInterval != 2*time.Second || cfg.AppSyncFullInterval != 5*time.Minute {
		t.Errorf("application sync defaults = %s %s %s", cfg.AppSyncTimeout, cfg.AppSyncPollInterval, cfg.AppSyncFullInterval)
	}
}

func TestLoadWithoutApplicationsNeedsNoCertificates(t *testing.T) {
	setEnvironment(t, map[string]string{"APPS": "", "APPSYNC_CLIENT_CERT_FILE": "", "APPSYNC_CLIENT_KEY_FILE": "", "APPSYNC_CA_FILE": "", "APPSYNC_TIMEOUT": "2m"})
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Applications) != 0 {
		t.Fatalf("applications = %+v", cfg.Applications)
	}
}

func TestLoadRejectsInvalidApplications(t *testing.T) {
	tests := map[string]map[string]string{
		"ID pattern":                       {"APPS": "Chat"},
		"ID length":                        {"APPS": "abcdefghijklmnopq"},
		"duplicate ID":                     {"APPS": "chat,xolo,chat"},
		"too many":                         {"APPS": "a,b,c,d,e,f,g,h,i"},
		"missing certificate":              {"APPSYNC_CLIENT_CERT_FILE": ""},
		"missing key":                      {"APPSYNC_CLIENT_KEY_FILE": " "},
		"missing CA":                       {"APPSYNC_CA_FILE": ""},
		"short timeout":                    {"APPSYNC_TIMEOUT": "999ms"},
		"long timeout":                     {"APPSYNC_TIMEOUT": "61s"},
		"short poll":                       {"APPSYNC_POLL_INTERVAL": "99ms"},
		"long poll":                        {"APPSYNC_POLL_INTERVAL": "61s"},
		"short full pass":                  {"APPSYNC_FULL_INTERVAL": "59s"},
		"long full pass":                   {"APPSYNC_FULL_INTERVAL": "25h"},
		"full pass not above poll":         {"APPSYNC_POLL_INTERVAL": "1m", "APPSYNC_FULL_INTERVAL": "1m"},
		"name control character":           {"APP_CHAT_NAME": "Chat\napp"},
		"missing provisioning URL":         {"APP_CHAT_PROVISIONING_URL": ""},
		"http provisioning URL":            {"APP_CHAT_PROVISIONING_URL": "http://localhost:18443"},
		"provisioning URL path":            {"APP_CHAT_PROVISIONING_URL": "https://localhost:18443/v1"},
		"provisioning URL credentials":     {"APP_CHAT_PROVISIONING_URL": "https://user:pass@localhost:18443"},
		"missing public URL":               {"APP_XOLO_PUBLIC_URL": ""},
		"public URL path":                  {"APP_XOLO_PUBLIC_URL": "http://xolo.localhost:13002/app"},
		"public URL query":                 {"APP_XOLO_PUBLIC_URL": "http://xolo.localhost:13002?x=1"},
		"public URL scheme":                {"APP_XOLO_PUBLIC_URL": "ftp://xolo.localhost"},
		"public URL IP address":            {"APP_XOLO_PUBLIC_URL": "http://127.0.0.1:13002"},
		"public URL console host":          {"APP_XOLO_PUBLIC_URL": "http://CONSOLE.localhost:13002"},
		"relative health path":             {"APP_CHAT_HEALTH_PATH": "health"},
		"network health path":              {"APP_CHAT_HEALTH_PATH": "//evil.example/health"},
		"health path fragment":             {"APP_CHAT_HEALTH_PATH": "/health#x"},
		"absolute ownership URL":           {"APP_XOLO_OWNERSHIP_PATH": "https://evil.example/v1/xolo/ownership"},
		"relative launch path":             {"APP_XOLO_LAUNCH_PATH": "usage"},
		"empty launch path":                {"APP_XOLO_LAUNCH_PATH": " "},
		"settings without label":           {"APP_XOLO_SETTINGS_LINKS": "/orgs/{organization}/admin/quota"},
		"settings unknown placeholder":     {"APP_XOLO_SETTINGS_LINKS": "Quota=/orgs/{tenant}/admin/quota"},
		"settings absolute URL":            {"APP_XOLO_SETTINGS_LINKS": "Quota=https://evil.example/quota"},
		"settings network path":            {"APP_XOLO_SETTINGS_LINKS": "Quota=//evil.example/quota"},
		"headless with settings":           {"APP_XOLO_HEADLESS": "true", "APP_XOLO_SETTINGS_LINKS": "Quota=/orgs/{organization}/admin/quota"},
		"headless not a boolean":           {"APP_XOLO_HEADLESS": "maybe"},
		"support read without tenant":      {"APP_XOLO_SUPPORT_READS": "Quotas=/v1/xolo/quotas|scope"},
		"support read unknown placeholder": {"APP_XOLO_SUPPORT_READS": "Quotas=/v1/xolo/tenants/{tenant}/{user}|scope"},
		"support read absolute URL":        {"APP_XOLO_SUPPORT_READS": "Quotas=https://evil.example/{tenant}|scope"},
		"support read without fields":      {"APP_XOLO_SUPPORT_READS": "Quotas=/v1/xolo/tenants/{tenant}/quotas"},
		"support read bad field":           {"APP_XOLO_SUPPORT_READS": "Quotas=/v1/xolo/tenants/{tenant}/quotas|Scope"},
		"support read too many fields":     {"APP_XOLO_SUPPORT_READS": "Quotas=/v1/xolo/tenants/{tenant}/quotas|a|b|c|d|e|f|g|h|i|j|k|l|m"},
		"binding to an undeclared app":     withBinding(map[string]string{"APP_CHAT_BINDINGS": "xolo,search"}),
		"binding to itself":                withBinding(map[string]string{"APP_CHAT_BINDINGS": "chat"}),
		"binding twice":                    withBinding(map[string]string{"APP_CHAT_BINDINGS": "xolo, xolo"}),
		"binding target without API path":  withBinding(map[string]string{"APP_XOLO_API_PATH": ""}),
		"binding target relative API path": withBinding(map[string]string{"APP_XOLO_API_PATH": "api/v1"}),
		"binding target API path query":    withBinding(map[string]string{"APP_XOLO_API_PATH": "/api/v1?x=1"}),
		"binding target network API path":  withBinding(map[string]string{"APP_XOLO_API_PATH": "//evil.example/api"}),
		"binding target without audience":  withBinding(map[string]string{"APP_XOLO_AUDIENCE": ""}),
		"binding target audience control":  withBinding(map[string]string{"APP_XOLO_AUDIENCE": "xo\x01lo"}),
		"binding target audience too long": withBinding(map[string]string{"APP_XOLO_AUDIENCE": strings.Repeat("a", 256)}),
		"binding target blank audience":    withBinding(map[string]string{"APP_XOLO_AUDIENCE": " "}),
		"binding target padded audience":   withBinding(map[string]string{"APP_XOLO_AUDIENCE": " xolo"}),
	}
	for name, overrides := range tests {
		t.Run(name, func(t *testing.T) {
			values := validApplicationEnvironment()
			for key, value := range overrides {
				values[key] = value
			}
			setEnvironment(t, values)
			if _, err := Load(); err == nil {
				t.Fatal("Load() error = nil, want validation error")
			}
		})
	}
}

// withBinding adds a valid chat-to-xolo binding under overrides.
func withBinding(overrides map[string]string) map[string]string {
	values := map[string]string{"APP_CHAT_BINDINGS": "xolo", "APP_XOLO_API_PATH": "/api/v1", "APP_XOLO_AUDIENCE": "xolo"}
	maps.Copy(values, overrides)
	return values
}

func TestLoadBindings(t *testing.T) {
	values := validApplicationEnvironment()
	maps.Copy(values, withBinding(map[string]string{"APP_CHAT_BINDINGS": " xolo "}))
	setEnvironment(t, values)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	chat, xolo := cfg.Applications[0], cfg.Applications[1]
	if !reflect.DeepEqual(chat.Bindings, []string{"xolo"}) || xolo.APIPath != "/api/v1" || xolo.Audience != "xolo" {
		t.Fatalf("applications = %+v", cfg.Applications)
	}
	// Only a binding target needs an API path and an audience.
	values = validApplicationEnvironment()
	maps.Copy(values, map[string]string{"APP_CHAT_BINDINGS": "", "APP_XOLO_API_PATH": "", "APP_XOLO_AUDIENCE": "", "APP_CHAT_API_PATH": "not a path"})
	setEnvironment(t, values)
	if _, err := Load(); err != nil {
		t.Fatalf("Load() without bindings error = %v", err)
	}
}

func TestProductionApplicationsRequireHTTPSPublicURL(t *testing.T) {
	values := validApplicationEnvironment()
	values["ENVIRONMENT"] = "production"
	setEnvironment(t, values)
	_, err := Load()
	if err == nil || !strings.Contains(err.Error(), `application "chat" public URL`) {
		t.Fatalf("Load() error = %v, want an https public URL error", err)
	}
}

func TestLoadLauncherSettings(t *testing.T) {
	values := validApplicationEnvironment()
	values["APP_XOLO_LAUNCH_PATH"] = "/usage"
	values["APP_XOLO_SETTINGS_LINKS"] = "Providers=/orgs/{organization}/admin/providers, Quotas = /orgs/{organization}/admin/quota"
	setEnvironment(t, values)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	xolo := cfg.Applications[1]
	links, err := xolo.ParsedSettingsLinks()
	if err != nil || xolo.LaunchPath != "/usage" || len(links) != 2 || links[1] != (SettingsLink{Label: "Quotas", Path: "/orgs/{organization}/admin/quota"}) {
		t.Fatalf("launch=%q links=%+v err=%v", xolo.LaunchPath, links, err)
	}
}

func TestLoadHeadlessApplication(t *testing.T) {
	values := validApplicationEnvironment()
	values["APP_XOLO_HEADLESS"] = "true"
	setEnvironment(t, values)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Applications[0].Headless || !cfg.Applications[1].Headless {
		t.Fatalf("headless = %v, %v, want false, true", cfg.Applications[0].Headless, cfg.Applications[1].Headless)
	}
}

func TestLoadSupportReads(t *testing.T) {
	values := validApplicationEnvironment()
	values["APP_XOLO_SUPPORT_READS"] = "Quotas=/v1/xolo/tenants/{tenant}/quotas|scope|currency|monthly_budget, Alerts = /v1/xolo/tenants/{tenant}/organizations/{organization}/alerts | name | enabled"
	setEnvironment(t, values)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	reads, err := cfg.Applications[1].ParsedSupportReads()
	if err != nil || len(reads) != 2 {
		t.Fatalf("reads = %+v, %v", reads, err)
	}
	if !reflect.DeepEqual(reads[1], SupportRead{Label: "Alerts", Path: "/v1/xolo/tenants/{tenant}/organizations/{organization}/alerts", Fields: []string{"name", "enabled"}}) {
		t.Fatalf("alerts = %+v", reads[1])
	}
}

func TestPrivacyNoticeURLIsOptional(t *testing.T) {
	cfg, err := Load()
	if err != nil || cfg.PrivacyNoticeURL != "" {
		t.Fatalf("default=%q err=%v", cfg.PrivacyNoticeURL, err)
	}
	t.Setenv(Prefix+"PRIVACY_NOTICE_URL", "https://example.com/privacy")
	if cfg, err = Load(); err != nil || cfg.PrivacyNoticeURL != "https://example.com/privacy" {
		t.Fatalf("set=%q err=%v", cfg.PrivacyNoticeURL, err)
	}
}

func TestPluginEnvGroupsVariablesByPlugin(t *testing.T) {
	variables, errs := pluginEnv([]string{
		"PATH=/bin",
		"CONSOLE_PLUGINS_DIR=/opt/plugins",
		"CONSOLE_PLUGIN_EXAMPLE__DATABASE_URL=postgres://u:p@db/app?a=b",
		"CONSOLE_PLUGIN_MY_PLUGIN__API_KEY=k",
		"CONSOLE_PLUGIN_MY_PLUGIN__EMPTY=",
		"CONSOLE_PLUGIN_A1_B2__X__Y=z",
	})
	if len(errs) != 0 {
		t.Fatalf("errors = %v", errs)
	}
	want := map[string]map[string]string{
		"example":   {"DATABASE_URL": "postgres://u:p@db/app?a=b"},
		"my-plugin": {"API_KEY": "k", "EMPTY": ""},
		"a1-b2":     {"X__Y": "z"},
	}
	if len(variables) != len(want) {
		t.Fatalf("plugins = %v, want %v", slices.Sorted(maps.Keys(variables)), slices.Sorted(maps.Keys(want)))
	}
	for plugin, own := range want {
		if !maps.Equal(variables[plugin], own) {
			t.Errorf("%s has variables %v, want %v", plugin, slices.Sorted(maps.Keys(variables[plugin])), slices.Sorted(maps.Keys(own)))
		}
	}
}

func TestPluginDatabaseURLNamesThePluginRole(t *testing.T) {
	const sentinel = "sentinel-credential"
	long := strings.Repeat("a", 49)
	for _, test := range []struct {
		plugin, value string
		environment   Environment
		ok            bool
	}{
		{"example", "postgres://console_plugin_example:" + sentinel + "@db/console?sslmode=verify-full", Production, true},
		{"my-plugin", "postgresql://console_plugin_my-plugin:" + sentinel + "@db/console", Development, true},
		{"example", "postgres://console_plugin_example:" + sentinel + "@db/console?sslmode=disable&pool_max_conns=4&password=" + sentinel, Development, true},
		{"example", "", Production, true},
		{strings.Repeat("a", 48), "postgres://console_plugin_" + strings.Repeat("a", 48) + "@db/console", Development, true},
		{"example", "postgres://console_plugin_example:" + sentinel + "@db/console?sslmode=disable", Production, false},
		{"example", "postgres://console_plugin_example:" + sentinel + "@db/console", Production, false},
		{"example", "postgres://console_app:" + sentinel + "@db/console", Development, false},
		{"example", "postgres://console:" + sentinel + "@db/console", Development, false},
		{"example", "postgres://console_plugin_other:" + sentinel + "@db/console", Development, false},
		{"example", "postgres://db/console?user=console_plugin_example&password=" + sentinel, Development, false},
		{"example", "postgres://console_plugin_example@db/console?user=console_app&password=" + sentinel, Development, false},
		{"example", "postgres://console_plugin_example@db/console?service=" + sentinel, Development, false},
		{"example", "postgres://console_plugin_example@db/console?servicefile=" + sentinel, Development, false},
		{"example", "postgres://console_plugin_example@db/console?application_name=x#&user=console_app&password=" + sentinel, Development, false},
		{"example", "postgres://console_plugin_example:" + sentinel + "@db/console#", Development, false},
		{"example", "postgres://console_plugin_example:" + sentinel + "@db/console?sslmode=verify-full&sslmode=disable", Production, false},
		{"example", "host=db user=console_plugin_example password=" + sentinel, Development, false},
		{"example", "mysql://console_plugin_example:" + sentinel + "@db/console", Development, false},
		{long, "postgres://console_plugin_" + long + ":" + sentinel + "@db/console", Development, false},
	} {
		err := checkPluginVariable(test.plugin, "DATABASE_URL", test.value, test.environment)
		if test.ok != (err == nil) {
			t.Errorf("%s %s %q: error = %v", test.environment, test.plugin, test.value, err)
		}
		if err != nil && (strings.Contains(err.Error(), sentinel) || !strings.Contains(err.Error(), "__DATABASE_URL")) {
			t.Errorf("error = %v, want the key without the value", err)
		}
		cfg := Config{Environment: test.environment, PluginEnv: PluginVariables{test.plugin: {"DATABASE_URL": test.value}}}
		if err := cfg.Validate(); !test.ok && (err == nil || !strings.Contains(err.Error(), "__DATABASE_URL")) {
			t.Errorf("Validate() of %s = %v", test.plugin, err)
		}
	}
}

func TestPluginVariablesPrintTheirKeysOnly(t *testing.T) {
	cfg := Config{PluginEnv: PluginVariables{"example": {"TOKEN": "sentinel-credential", "API_KEY": "k"}, "other": {}}}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if got := fmt.Sprintf(verb, cfg); strings.Contains(got, "sentinel-credential") || !strings.Contains(got, "PluginVariables[example:API_KEY,TOKEN other:]") {
			t.Errorf("%s of Config = %s", verb, got)
		}
	}
}

func TestPluginVariablesAreLoaded(t *testing.T) {
	clearAuthEnvironment(t)
	t.Setenv("CONSOLE_PLUGIN_EXAMPLE__API_TOKEN", "t")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// Only the fixture is checked: the environment of the test may hold
	// other plugin variables, whose values must never be printed.
	if cfg.PluginEnv["example"]["API_TOKEN"] != "t" {
		t.Fatalf("example variables = %v", slices.Sorted(maps.Keys(cfg.PluginEnv["example"])))
	}
}

func TestPluginVariablesRefuseAMalformedKeyWithoutTheValue(t *testing.T) {
	const sentinel = "sentinel-credential"
	long := "A" + strings.Repeat("B", maxPluginNameLength-1)
	for _, key := range []string{
		"CONSOLE_PLUGIN_EXAMPLE_TOKEN",
		"CONSOLE_PLUGIN_example__TOKEN",
		"CONSOLE_PLUGIN_EXAMPLE__",
		"CONSOLE_PLUGIN_EXAMPLE__1X",
		"CONSOLE_PLUGIN_EXAMPLE__TO-KEN",
		"CONSOLE_PLUGIN_EXAMPLE___TOKEN",
		"CONSOLE_PLUGIN___TOKEN",
		"CONSOLE_PLUGIN_1X__TOKEN",
		"CONSOLE_PLUGIN_" + long + "C__TOKEN",
		"CONSOLE_PLUGIN_EXAMPLE__GOMEMLIMIT",
		"CONSOLE_PLUGIN_EXAMPLE__PLUGIN_LOG_LEVEL",
		"CONSOLE_PLUGIN_EXAMPLE__PLUGIN_HOST",
	} {
		t.Run(key, func(t *testing.T) {
			clearAuthEnvironment(t)
			t.Setenv(key, sentinel)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "plugin variable") {
				t.Fatalf("Load() error = %v, want a plugin variable refusal", err)
			}
			if strings.Contains(err.Error(), sentinel) {
				t.Fatalf("the error shows the value: %v", err)
			}
		})
	}
	clearAuthEnvironment(t)
	t.Setenv("CONSOLE_PLUGIN_"+long+"__TOKEN", "t")
	if _, err := Load(); err != nil {
		t.Fatalf("a %d-character name is refused: %v", maxPluginNameLength, err)
	}
	cfg := Config{PluginEnv: PluginVariables{"example": {"TOKEN": "a\x00" + sentinel}}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "CONSOLE_PLUGIN_EXAMPLE__TOKEN must not contain NUL") || strings.Contains(err.Error(), sentinel) {
		t.Fatalf("Validate() error = %v", err)
	}
}

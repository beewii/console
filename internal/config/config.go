package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/caarlos0/env/v11"

	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/internal/i18n"
)

const Prefix = "CONSOLE_"

const maxSourceURLLength = 2048

var pluginsMemLimitPattern = regexp.MustCompile(`^[1-9][0-9]*(B|KiB|MiB|GiB|TiB)?$`)

// PluginEnvPrefix starts a variable the host passes to one plugin. The
// plural CONSOLE_PLUGINS_ settings do not match it.
const PluginEnvPrefix = Prefix + "PLUGIN_"

var (
	// pluginEnvName is a plugin name in upper case with '-' as '_': single
	// underscores only, so the first "__" of a key ends it.
	pluginEnvName = regexp.MustCompile(`^[A-Z](?:_?[A-Z0-9])*$`)
	// pluginEnvVariable is the name the plugin receives.
	pluginEnvVariable = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

// maxPluginNameLength is the longest plugin name the plugin host accepts.
const maxPluginNameLength = 63

// PluginVariables holds the own variables of each plugin by plugin name, then
// by variable name. It prints its keys only, so a formatted Config never
// shows a plugin credential.
type PluginVariables map[string]map[string]string

func (v PluginVariables) String() string {
	plugins := make([]string, 0, len(v))
	for _, name := range slices.Sorted(maps.Keys(v)) {
		plugins = append(plugins, name+":"+strings.Join(slices.Sorted(maps.Keys(v[name])), ","))
	}
	return "PluginVariables[" + strings.Join(plugins, " ") + "]"
}

func (v PluginVariables) GoString() string { return v.String() }

type Environment string

const (
	Development Environment = "development"
	Production  Environment = "production"
)

type DeploymentMode string

const (
	DeploymentStandalone DeploymentMode = "standalone"
	DeploymentManaged    DeploymentMode = "managed"
)

type Config struct {
	DeletionRetention time.Duration     `env:"DELETION_RETENTION" envDefault:"720h"`
	PurgePollInterval time.Duration     `env:"PURGE_POLL_INTERVAL" envDefault:"1m"`
	ResourceOwnership map[string]string `env:"RESOURCE_OWNERSHIP" envDefault:""`

	WebhookDatabaseURL         string        `env:"WEBHOOK_DATABASE_URL" envDefault:"postgres://console_webhook:console_webhook@localhost:5432/console?sslmode=disable"`
	WebhookCAFile              string        `env:"WEBHOOK_CA_FILE" envDefault:""`
	WebhookPollInterval        time.Duration `env:"WEBHOOK_POLL_INTERVAL" envDefault:"1s"`
	WebhookTimeout             time.Duration `env:"WEBHOOK_TIMEOUT" envDefault:"10s"`
	WebhookLease               time.Duration `env:"WEBHOOK_LEASE" envDefault:"30s"`
	WebhookMaxAttempts         int           `env:"WEBHOOK_MAX_ATTEMPTS" envDefault:"24"`
	WebhookDeliveryLifetime    time.Duration `env:"WEBHOOK_DELIVERY_LIFETIME" envDefault:"24h"`
	WebhookDeliveryRetention   time.Duration `env:"WEBHOOK_DELIVERY_RETENTION" envDefault:"168h"`
	ChangeAuditRetention       time.Duration `env:"CHANGE_AUDIT_RETENTION" envDefault:"2160h"`
	ChangePublicationRetention time.Duration `env:"CHANGE_PUBLICATION_RETENTION" envDefault:"168h"`

	Environment             Environment    `env:"ENVIRONMENT" envDefault:"development"`
	DeploymentMode          DeploymentMode `env:"DEPLOYMENT_MODE" envDefault:"standalone"`
	HTTPAddress             string         `env:"HTTP_ADDRESS" envDefault:":8080"`
	DatabaseURL             string         `env:"DATABASE_URL" envDefault:"postgres://console_app:console_app@localhost:5432/console?sslmode=disable"`
	DatabaseMigrationURL    string         `env:"DATABASE_MIGRATION_URL" envDefault:"postgres://console:console@localhost:5432/console?sslmode=disable"`
	ProvisioningDatabaseURL string         `env:"PROVISIONING_DATABASE_URL" envDefault:"postgres://console_provisioner:console_provisioner@localhost:5432/console?sslmode=disable"`
	DatabaseMaxConns        int32          `env:"DATABASE_MAX_CONNS" envDefault:"0"`
	Automigrate             bool           `env:"DATABASE_AUTO_MIGRATE" envDefault:"true"`
	LogLevel                slog.Level     `env:"LOG_LEVEL" envDefault:"info"`
	ShutdownTimeout         time.Duration  `env:"SHUTDOWN_TIMEOUT" envDefault:"10s"`

	BaseURL        string        `env:"BASE_URL" envDefault:"http://localhost:8080"`
	SessionTTL     time.Duration `env:"SESSION_TTL" envDefault:"336h"`
	TenantCacheTTL time.Duration `env:"TENANT_CACHE_TTL" envDefault:"5s"`
	DefaultLocale  string        `env:"DEFAULT_LOCALE" envDefault:"en"`
	// PrivacyNoticeURL is shown at sign-in and in every email when set.
	PrivacyNoticeURL string `env:"PRIVACY_NOTICE_URL"`
	// SourceURL is the AGPLv3 section 13 source offer linked from every page.
	SourceURL string `env:"SOURCE_URL" envDefault:""`

	PluginsDir             string        `env:"PLUGINS_DIR" envDefault:""`
	PluginsStartTimeout    time.Duration `env:"PLUGINS_START_TIMEOUT" envDefault:"10s"`
	PluginsRestartCooldown time.Duration `env:"PLUGINS_RESTART_COOLDOWN" envDefault:"30s"`
	PluginsMemLimit        string        `env:"PLUGINS_MEM_LIMIT" envDefault:""`
	PluginsSecretKey       string        `env:"PLUGINS_SECRET_KEY" envDefault:""`
	// PluginsEventTimeout bounds one event delivery to a plugin, the wait for
	// its restart included; PluginsEventMaxAttempts is how many times an event
	// is tried before it is recorded as failed and skipped.
	PluginsEventTimeout     time.Duration `env:"PLUGINS_EVENT_TIMEOUT" envDefault:"10s"`
	PluginsEventMaxAttempts int           `env:"PLUGINS_EVENT_MAX_ATTEMPTS" envDefault:"10"`
	// PluginsSlotTimeout bounds the rendering of every plugin slot of a page.
	PluginsSlotTimeout time.Duration `env:"PLUGINS_SLOT_TIMEOUT" envDefault:"500ms"`
	// PluginEnv holds every CONSOLE_PLUGIN_<NAME>__<VAR> variable by plugin
	// name, then by VAR, with its value verbatim: CONSOLE_PLUGIN_MY_PLUGIN__TOKEN
	// is PluginEnv["my-plugin"]["TOKEN"]. The plugin host passes them to that
	// plugin only.
	PluginEnv PluginVariables `env:"-"`
	// pluginEnvErrors are the malformed CONSOLE_PLUGIN_ keys Load found; the
	// values are dropped.
	pluginEnvErrors []error
	// removedDevPlatformAdminEmail is set when Load finds a value in the
	// removed CONSOLE_DEV_PLATFORM_ADMIN_EMAIL.
	removedDevPlatformAdminEmail bool

	AuthGitHubClientID               string   `env:"AUTH_GITHUB_CLIENT_ID"`
	AuthGitHubClientSecret           string   `env:"AUTH_GITHUB_CLIENT_SECRET"`
	AuthGoogleClientID               string   `env:"AUTH_GOOGLE_CLIENT_ID"`
	AuthGoogleClientSecret           string   `env:"AUTH_GOOGLE_CLIENT_SECRET"`
	AuthOIDCIssuerURL                string   `env:"AUTH_OIDC_ISSUER_URL"`
	AuthOIDCClientID                 string   `env:"AUTH_OIDC_CLIENT_ID"`
	AuthOIDCClientSecret             string   `env:"AUTH_OIDC_CLIENT_SECRET"`
	AuthOIDCScopes                   []string `env:"AUTH_OIDC_SCOPES" envDefault:"openid,profile,email"`
	AuthOIDCProviderName             string   `env:"AUTH_OIDC_PROVIDER_NAME" envDefault:"OpenID Connect"`
	AuthOIDCPlatformPermissionsClaim string   `env:"AUTH_OIDC_PLATFORM_PERMISSIONS_CLAIM" envDefault:"permissions"`
	// PlatformAdminEmails are the addresses granted admin:platform on a
	// verified sign-in and kept as platform administrators at startup.
	// Every replica must carry the same list.
	PlatformAdminEmails    []string      `env:"PLATFORM_ADMIN_EMAILS" envDefault:""`
	AuthRequestTTL         time.Duration `env:"AUTH_REQUEST_TTL" envDefault:"10m"`
	AuthHandoffTTL         time.Duration `env:"AUTH_HANDOFF_TTL" envDefault:"1m"`
	AuthDiscoveryTimeout   time.Duration `env:"AUTH_DISCOVERY_TIMEOUT" envDefault:"10s"`
	AuthProviderTimeout    time.Duration `env:"AUTH_PROVIDER_TIMEOUT" envDefault:"15s"`
	AuthRateLimitPerClient int           `env:"AUTH_RATE_LIMIT_PER_CLIENT" envDefault:"30"`
	AuthRateLimitGlobal    int           `env:"AUTH_RATE_LIMIT_GLOBAL" envDefault:"6000"`
	TrustedProxies         []string      `env:"TRUSTED_PROXIES" envDefault:""`

	ProvisioningHTTPAddress       string        `env:"PROVISIONING_HTTP_ADDRESS"`
	ProvisioningTLSCertFile       string        `env:"PROVISIONING_TLS_CERT_FILE"`
	ProvisioningTLSKeyFile        string        `env:"PROVISIONING_TLS_KEY_FILE"`
	ProvisioningClientCAFile      string        `env:"PROVISIONING_CLIENT_CA_FILE"`
	ProvisioningAllowedClientURIs []string      `env:"PROVISIONING_ALLOWED_CLIENT_URI_SANS"`
	ProvisioningRateLimitPerURI   int           `env:"PROVISIONING_RATE_LIMIT_PER_URI" envDefault:"600"`
	ProvisioningRateLimitWindow   time.Duration `env:"PROVISIONING_RATE_LIMIT_WINDOW" envDefault:"1m"`

	SMTPAddress              string        `env:"SMTP_ADDRESS" envDefault:"localhost:1025"`
	SMTPFrom                 string        `env:"SMTP_FROM" envDefault:"no-reply@localhost"`
	SMTPUsername             string        `env:"SMTP_USERNAME"`
	SMTPPassword             string        `env:"SMTP_PASSWORD"`
	SMTPStartTLS             bool          `env:"SMTP_STARTTLS" envDefault:"false"`
	WorkerPollInterval       time.Duration `env:"WORKER_POLL_INTERVAL" envDefault:"1s"`
	WorkerLease              time.Duration `env:"WORKER_LEASE" envDefault:"30s"`
	WorkerMaxAttempts        int           `env:"WORKER_MAX_ATTEMPTS" envDefault:"5"`
	AccessEmailRetention     time.Duration `env:"ACCESS_EMAIL_RETENTION" envDefault:"720h"`
	OrphanPrincipalRetention time.Duration `env:"ORPHAN_PRINCIPAL_RETENTION" envDefault:"720h"`

	// Apps lists the IDs of the applications this console controls out of
	// band. Load reads each one's CONSOLE_APP_<ID>_* variables into
	// Applications.
	Apps                  []string      `env:"APPS" envDefault:""`
	Applications          []Application `env:"-"`
	AppSyncClientCertFile string        `env:"APPSYNC_CLIENT_CERT_FILE"`
	AppSyncClientKeyFile  string        `env:"APPSYNC_CLIENT_KEY_FILE"`
	AppSyncCAFile         string        `env:"APPSYNC_CA_FILE"`
	AppSyncTimeout        time.Duration `env:"APPSYNC_TIMEOUT" envDefault:"10s"`
	AppSyncPollInterval   time.Duration `env:"APPSYNC_POLL_INTERVAL" envDefault:"2s"`
	AppSyncFullInterval   time.Duration `env:"APPSYNC_FULL_INTERVAL" envDefault:"5m"`
}

// Application is one entry of Apps. An empty Name defaults to the ID.
type Application struct {
	ID              string `env:"-"`
	Name            string `env:"NAME"`
	ProvisioningURL string `env:"PROVISIONING_URL"`
	PublicURL       string `env:"PUBLIC_URL"`
	HealthPath      string `env:"HEALTH_PATH"`
	OwnershipPath   string `env:"OWNERSHIP_PATH"`
	// LaunchPath is where the launcher opens the application on the tenant
	// host. SettingsLinks are label=path entries shown to tenant owners; a
	// path may contain {organization}, replaced by the organization slug.
	LaunchPath    string   `env:"LAUNCH_PATH" envDefault:"/"`
	SettingsLinks []string `env:"SETTINGS_LINKS"`
	// Headless declares an application with no page for its users, such as
	// a bridge to an identity provider: the launcher shows no card for it.
	// It is provisioned, observed and listed on the platform pages like any
	// other.
	Headless bool `env:"HEADLESS" envDefault:"false"`
	// SupportReads are label=path|field|... entries the core can read from
	// the provisioning API for a future support mode, limited to the listed
	// fields; no page renders them.
	SupportReads []string `env:"SUPPORT_READS"`
	// Bindings are the IDs of the other declared applications this one
	// calls: the console writes it an App Covenant service binding to each,
	// per tenant. A target needs APIPath, appended to its tenant host to
	// form the binding endpoint, and Audience, the aud its tokens require.
	Bindings []string `env:"BINDINGS"`
	APIPath  string   `env:"API_PATH"`
	Audience string   `env:"AUDIENCE"`
}

const maxApplications = 8

var applicationIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

// AuthRedirectURL is derived from BaseURL rather than configured, so the
// redirect URI registered at the provider can never drift from the public URL
// the application actually serves.
func (c Config) AuthRedirectURL(providerID string) string {
	path := "/oidc/callback"
	switch providerID {
	case "google":
		path = "/oidc/google/callback"
	case "github":
		path = "/oauth/github/callback"
	}
	return strings.TrimSuffix(c.BaseURL, "/") + path
}

func (c Config) GitHubEnabled() bool {
	return strings.TrimSpace(c.AuthGitHubClientID) != "" && strings.TrimSpace(c.AuthGitHubClientSecret) != ""
}

func (c Config) GoogleEnabled() bool {
	return strings.TrimSpace(c.AuthGoogleClientID) != "" && strings.TrimSpace(c.AuthGoogleClientSecret) != ""
}

// PluginsSecretKeyBytes decodes PluginsSecretKey; nil disables plugin secrets.
func (c Config) PluginsSecretKeyBytes() []byte {
	if c.PluginsSecretKey == "" {
		return nil
	}
	key, _ := base64.StdEncoding.DecodeString(c.PluginsSecretKey)
	return key
}

func (c Config) Standalone() bool { return c.DeploymentMode == DeploymentStandalone }

func (c Config) OIDCEnabled() bool {
	return strings.TrimSpace(c.AuthOIDCIssuerURL) != "" && strings.TrimSpace(c.AuthOIDCClientID) != "" && strings.TrimSpace(c.AuthOIDCClientSecret) != ""
}

// TrustedProxyPrefixes parses TrustedProxies. A bare address is a single-host
// prefix. An empty list means the application is exposed directly and
// forwarding headers are never read.
func (c Config) TrustedProxyPrefixes() ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(c.TrustedProxies))
	for _, value := range c.TrustedProxies {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if !strings.Contains(value, "/") {
			addr, err := netip.ParseAddr(value)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q must be an IP address or CIDR prefix", value)
			}
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
			continue
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q must be an IP address or CIDR prefix", value)
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

func Load() (Config, error) {
	var cfg Config
	if err := env.ParseWithOptions(&cfg, env.Options{Prefix: Prefix}); err != nil {
		return Config{}, fmt.Errorf("parse environment: %w", err)
	}
	for _, id := range cfg.Apps {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		app := Application{ID: id}
		if err := env.ParseWithOptions(&app, env.Options{Prefix: Prefix + "APP_" + strings.ToUpper(id) + "_"}); err != nil {
			return Config{}, fmt.Errorf("parse application %q environment: %w", id, err)
		}
		if strings.TrimSpace(app.Name) == "" {
			app.Name = id
		}
		for i, target := range app.Bindings {
			app.Bindings[i] = strings.TrimSpace(target)
		}
		cfg.Applications = append(cfg.Applications, app)
	}
	cfg.PluginEnv, cfg.pluginEnvErrors = pluginEnv(os.Environ())
	// Only an empty variable is an empty list: an empty entry is an error,
	// reported at its position.
	if len(cfg.PlatformAdminEmails) == 1 && cfg.PlatformAdminEmails[0] == "" {
		cfg.PlatformAdminEmails = nil
	}
	cfg.removedDevPlatformAdminEmail = os.Getenv(Prefix+"DEV_PLATFORM_ADMIN_EMAIL") != ""
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func (c Config) Validate() error {
	var errs []error
	if c.DeletionRetention < time.Second || c.DeletionRetention > 3650*24*time.Hour {
		errs = append(errs, errors.New("deletion retention must be between one second and ten years"))
	}
	if c.PurgePollInterval < time.Second || c.PurgePollInterval > time.Hour {
		errs = append(errs, errors.New("purge poll interval must be between one second and one hour"))
	}

	switch c.Environment {
	case Development, Production:
	default:
		errs = append(errs, fmt.Errorf("environment must be %q or %q", Development, Production))
	}
	switch c.DeploymentMode {
	case DeploymentStandalone, DeploymentManaged:
	default:
		errs = append(errs, fmt.Errorf("deployment mode must be %q or %q", DeploymentStandalone, DeploymentManaged))
	}
	if strings.TrimSpace(c.HTTPAddress) == "" {
		errs = append(errs, errors.New("HTTP address must not be empty"))
	}
	if c.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("shutdown timeout must be positive"))
	}

	databaseURLs := []struct{ name, value string }{
		{"database URL", c.DatabaseURL},
		{"database migration URL", c.DatabaseMigrationURL},
		{"provisioning database URL", c.ProvisioningDatabaseURL},
		{"webhook database URL", c.WebhookDatabaseURL},
	}
	usernames := make(map[string]string, len(databaseURLs))
	for _, item := range databaseURLs {
		parsed, parseErr := validateDatabaseURL(item.name, item.value, c.Environment)
		if parseErr != nil {
			errs = append(errs, parseErr)
			continue
		}
		username := ""
		if parsed.User != nil {
			username = parsed.User.Username()
		}
		if c.Environment == Production {
			if username == "" {
				errs = append(errs, fmt.Errorf("production %s must contain a PostgreSQL username", item.name))
			} else if previous, exists := usernames[username]; exists {
				errs = append(errs, fmt.Errorf("production %s and %s must use distinct PostgreSQL usernames", previous, item.name))
			} else {
				usernames[username] = item.name
			}
		}
	}
	if c.DatabaseMaxConns < 0 {
		errs = append(errs, errors.New("database max connections must be zero (pgx default) or positive"))
	}
	if c.PrivacyNoticeURL != "" {
		notice, err := url.Parse(c.PrivacyNoticeURL)
		if err != nil || notice.Scheme != "https" || notice.Host == "" || notice.User != nil {
			errs = append(errs, errors.New("privacy notice URL must be an absolute https URL without credentials"))
		}
	}
	errs = append(errs, validateSourceURL(c.SourceURL, c.Environment)...)
	if strings.ContainsRune(c.PluginsDir, 0) || strings.TrimSpace(c.PluginsDir) != c.PluginsDir {
		errs = append(errs, errors.New("plugins directory must not contain NUL or surrounding whitespace"))
	}
	if c.PluginsStartTimeout < time.Second || c.PluginsStartTimeout > 2*time.Minute {
		errs = append(errs, errors.New("plugins start timeout must be between one second and two minutes"))
	}
	if c.PluginsRestartCooldown < time.Second || c.PluginsRestartCooldown > time.Hour {
		errs = append(errs, errors.New("plugins restart cooldown must be between one second and one hour"))
	}
	if c.PluginsEventTimeout < time.Second || c.PluginsEventTimeout > 2*time.Minute {
		errs = append(errs, errors.New("plugins event timeout must be between one second and two minutes"))
	}
	if c.PluginsEventMaxAttempts < 1 || c.PluginsEventMaxAttempts > 100 {
		errs = append(errs, errors.New("plugins event max attempts must be between 1 and 100"))
	}
	if c.PluginsSlotTimeout < 50*time.Millisecond || c.PluginsSlotTimeout > 5*time.Second {
		errs = append(errs, errors.New("plugins slot timeout must be between 50 milliseconds and five seconds"))
	}
	if c.PluginsSecretKey != "" {
		if key, err := base64.StdEncoding.DecodeString(c.PluginsSecretKey); err != nil || len(key) != 32 {
			errs = append(errs, errors.New("plugins secret key must be standard base64 of exactly 32 bytes"))
		}
	}
	errs = append(errs, c.pluginEnvErrors...)
	for _, name := range slices.Sorted(maps.Keys(c.PluginEnv)) {
		for _, variable := range slices.Sorted(maps.Keys(c.PluginEnv[name])) {
			if err := checkPluginVariable(name, variable, c.PluginEnv[name][variable], c.Environment); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if c.PluginsMemLimit != "" && !validMemLimit(c.PluginsMemLimit) {
		errs = append(errs, errors.New("plugins memory limit must be empty or a GOMEMLIMIT size such as 512MiB, at most 8 EiB"))
	}

	baseURL, err := url.Parse(c.BaseURL)
	if err != nil || !baseURL.IsAbs() || baseURL.Host == "" {
		errs = append(errs, errors.New("base URL must be an absolute http or https URL"))
	} else if baseURL.Scheme != "http" && baseURL.Scheme != "https" {
		errs = append(errs, errors.New("base URL scheme must be http or https"))
	} else {
		if baseURL.User != nil || baseURL.RawQuery != "" || baseURL.Fragment != "" || (baseURL.Path != "" && baseURL.Path != "/") {
			errs = append(errs, errors.New("base URL must not contain credentials, a path, query, or fragment"))
		}
		if _, hostnameErr := tenantdomain.NormalizeHostname(strings.TrimSuffix(baseURL.Hostname(), ".")); hostnameErr != nil {
			errs = append(errs, errors.New("base URL hostname must be a valid ASCII DNS hostname"))
		}
		if c.Environment == Production && baseURL.Scheme != "https" {
			errs = append(errs, errors.New("production base URL must use https"))
		}
	}
	if c.SessionTTL <= 0 {
		errs = append(errs, errors.New("session TTL must be positive"))
	}
	if locales, err := i18n.Load(); err != nil {
		errs = append(errs, err)
	} else if _, ok := locales.Lookup(c.DefaultLocale); !ok {
		errs = append(errs, fmt.Errorf("default locale must be one of %v", locales.Supported()))
	}
	// Zero disables the cache. The upper bound keeps a suspended tenant or a
	// removed hostname from staying reachable for long after provisioning.
	if c.TenantCacheTTL < 0 || c.TenantCacheTTL > time.Minute {
		errs = append(errs, errors.New("tenant cache TTL must not be negative and must be at most one minute"))
	}
	errs = append(errs, validateCredentialPair("GitHub", c.AuthGitHubClientID, c.AuthGitHubClientSecret)...)
	errs = append(errs, validateCredentialPair("Google", c.AuthGoogleClientID, c.AuthGoogleClientSecret)...)

	oidcConfigured := c.AuthOIDCIssuerURL != "" || c.AuthOIDCClientID != "" || c.AuthOIDCClientSecret != ""
	if oidcConfigured {
		if strings.TrimSpace(c.AuthOIDCIssuerURL) == "" || strings.TrimSpace(c.AuthOIDCClientID) == "" || strings.TrimSpace(c.AuthOIDCClientSecret) == "" {
			errs = append(errs, errors.New("OIDC issuer URL, client ID, and client secret must be configured together"))
		} else {
			issuerURL, err := url.Parse(c.AuthOIDCIssuerURL)
			if err != nil || !issuerURL.IsAbs() || issuerURL.Host == "" {
				errs = append(errs, errors.New("OIDC issuer URL must be an absolute http or https URL"))
			} else if issuerURL.Scheme != "http" && issuerURL.Scheme != "https" {
				errs = append(errs, errors.New("OIDC issuer URL scheme must be http or https"))
			} else {
				if issuerURL.User != nil || issuerURL.RawQuery != "" || issuerURL.Fragment != "" {
					errs = append(errs, errors.New("OIDC issuer URL must not contain credentials, a query, or fragment"))
				}
				if c.Environment == Production && issuerURL.Scheme != "https" {
					errs = append(errs, errors.New("production OIDC issuer URL must use https"))
				}
			}
		}
		if !slices.Contains(c.AuthOIDCScopes, "openid") {
			errs = append(errs, errors.New("OIDC scopes must contain openid"))
		}
		if strings.TrimSpace(c.AuthOIDCProviderName) == "" {
			errs = append(errs, errors.New("OIDC provider name must not be empty"))
		}
	}
	if strings.TrimSpace(c.AuthOIDCPlatformPermissionsClaim) == "" || strings.ContainsAny(c.AuthOIDCPlatformPermissionsClaim, " \t\r\n") {
		errs = append(errs, errors.New("OIDC platform permissions claim must be a non-empty claim name without whitespace"))
	}
	if c.removedDevPlatformAdminEmail {
		errs = append(errs, errors.New(Prefix+"DEV_PLATFORM_ADMIN_EMAIL was removed: list platform administrators in "+Prefix+"PLATFORM_ADMIN_EMAILS"))
	}
	errs = append(errs, checkPlatformAdminEmails(c.PlatformAdminEmails)...)
	if c.Environment == Production && (c.GitHubEnabled() || c.GoogleEnabled()) {
		errs = append(errs, errors.New("production allows only the generic OpenID Connect provider"))
	}
	if c.AuthRequestTTL <= 0 {
		errs = append(errs, errors.New("authorization request TTL must be positive"))
	}
	if c.AuthHandoffTTL <= 0 || c.AuthHandoffTTL > time.Minute {
		errs = append(errs, errors.New("authentication handoff TTL must be positive and at most one minute"))
	}
	if c.AuthDiscoveryTimeout <= 0 || c.AuthDiscoveryTimeout > time.Minute {
		errs = append(errs, errors.New("authentication discovery timeout must be positive and at most one minute"))
	}
	if c.AuthProviderTimeout <= 0 || c.AuthProviderTimeout > time.Minute {
		errs = append(errs, errors.New("authentication provider timeout must be positive and at most one minute"))
	}
	if c.AuthRateLimitPerClient <= 0 {
		errs = append(errs, errors.New("authentication per-client rate limit must be positive"))
	}
	if c.AuthRateLimitGlobal <= 0 || c.AuthRateLimitGlobal < c.AuthRateLimitPerClient {
		errs = append(errs, errors.New("authentication global rate limit must be positive and at least the per-client limit"))
	}
	if _, err := c.TrustedProxyPrefixes(); err != nil {
		errs = append(errs, err)
	}

	if c.ProvisioningRateLimitPerURI <= 0 {
		errs = append(errs, errors.New("provisioning per-URI rate limit must be positive"))
	}
	if c.ProvisioningRateLimitWindow < time.Second || c.ProvisioningRateLimitWindow > time.Minute {
		errs = append(errs, errors.New("provisioning rate-limit window must be between one second and one minute"))
	}
	provisioningEnabled := strings.TrimSpace(c.ProvisioningHTTPAddress) != ""
	for resource, owner := range c.ResourceOwnership {
		if !slices.Contains(resourceTypes, resource) || (owner != "local" && owner != "control_plane") {
			errs = append(errs, errors.New("resource ownership must map a known resource type to local or control_plane"))
		}
		if owner == "control_plane" && !provisioningEnabled {
			errs = append(errs, errors.New("control-plane resource ownership requires the provisioning listener"))
		}
	}
	if c.DeploymentMode == DeploymentManaged && !provisioningEnabled {
		errs = append(errs, errors.New("managed deployment mode requires the external provisioning listener"))
	}
	if provisioningEnabled {
		for name, value := range map[string]string{
			"provisioning TLS certificate file": c.ProvisioningTLSCertFile,
			"provisioning TLS key file":         c.ProvisioningTLSKeyFile,
			"provisioning client CA file":       c.ProvisioningClientCAFile,
		} {
			if strings.TrimSpace(value) == "" {
				errs = append(errs, fmt.Errorf("%s must not be empty when provisioning is enabled", name))
			}
		}
		if len(c.ProvisioningAllowedClientURIs) == 0 {
			errs = append(errs, errors.New("provisioning allowed client URI SANs must not be empty when provisioning is enabled"))
		}
		seen := make(map[string]struct{}, len(c.ProvisioningAllowedClientURIs))
		for _, value := range c.ProvisioningAllowedClientURIs {
			value = strings.TrimSpace(value)
			parsed, err := url.Parse(value)
			if err != nil || !parsed.IsAbs() || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
				errs = append(errs, fmt.Errorf("provisioning allowed client URI SAN %q must be an absolute URI", value))
				continue
			}
			if _, exists := seen[value]; exists {
				errs = append(errs, fmt.Errorf("provisioning allowed client URI SAN %q is duplicated", value))
			}
			seen[value] = struct{}{}
		}
	}
	if strings.TrimSpace(c.SMTPAddress) == "" {
		errs = append(errs, errors.New("SMTP address must not be empty"))
	}
	if from := strings.TrimSpace(c.SMTPFrom); from == "" || !strings.Contains(from, "@") || strings.ContainsAny(from, "\r\n") {
		errs = append(errs, errors.New("SMTP from must be an email address"))
	}
	errs = append(errs, validateCredentialPair("SMTP", c.SMTPUsername, c.SMTPPassword)...)
	// net/smtp refuses PLAIN authentication over an unencrypted connection to
	// a remote host, so without STARTTLS every access email would fail at send
	// time instead of at startup.
	if c.Environment == Production && strings.TrimSpace(c.SMTPUsername) != "" && !c.SMTPStartTLS {
		errs = append(errs, errors.New("production SMTP authentication requires STARTTLS"))
	}
	if c.WorkerPollInterval <= 0 || c.WorkerPollInterval > time.Minute {
		errs = append(errs, errors.New("worker poll interval must be positive and at most one minute"))
	}
	if c.WorkerLease <= 0 || c.WorkerLease > 10*time.Minute {
		errs = append(errs, errors.New("worker lease must be positive and at most ten minutes"))
	}
	if c.WorkerMaxAttempts <= 0 || c.WorkerMaxAttempts > 100 {
		errs = append(errs, errors.New("worker max attempts must be between 1 and 100"))
	}
	if c.AccessEmailRetention <= 0 {
		errs = append(errs, errors.New("access email retention must be positive"))
	}
	if c.OrphanPrincipalRetention <= 0 {
		errs = append(errs, errors.New("orphan principal retention must be positive"))
	}

	if c.WebhookPollInterval <= 0 || c.WebhookPollInterval > time.Minute {
		errs = append(errs, errors.New("webhook poll interval must be positive and at most one minute"))
	}
	if c.WebhookTimeout <= 0 || c.WebhookTimeout > time.Minute {
		errs = append(errs, errors.New("webhook timeout must be positive and at most one minute"))
	}
	if c.WebhookLease <= c.WebhookTimeout || c.WebhookLease > 10*time.Minute {
		errs = append(errs, errors.New("webhook lease must exceed the timeout and be at most ten minutes"))
	}
	if c.WebhookMaxAttempts < 1 || c.WebhookMaxAttempts > 100 {
		errs = append(errs, errors.New("webhook max attempts must be between 1 and 100"))
	}
	if c.WebhookDeliveryLifetime <= c.WebhookLease || c.WebhookDeliveryRetention <= 0 || c.ChangeAuditRetention <= 0 || c.ChangePublicationRetention <= 0 {
		errs = append(errs, errors.New("webhook lifetime must exceed its lease and retention durations must be positive"))
	}
	if strings.TrimSpace(c.WebhookCAFile) != c.WebhookCAFile || strings.ContainsAny(c.WebhookCAFile, "\r\n\x00") {
		errs = append(errs, errors.New("webhook CA file must be empty or a valid path"))
	}
	errs = append(errs, c.validateApplications(baseURL)...)
	return errors.Join(errs...)
}

// validateApplications checks the declared applications against the parsed
// console base URL, which may be nil or invalid when BaseURL is rejected.
func (c Config) validateApplications(baseURL *url.URL) []error {
	var errs []error
	if len(c.Applications) == 0 {
		return errs
	}
	if c.AppSyncTimeout < time.Second || c.AppSyncTimeout > time.Minute {
		errs = append(errs, errors.New("application sync timeout must be between one second and one minute"))
	}
	if c.AppSyncPollInterval < 100*time.Millisecond || c.AppSyncPollInterval > time.Minute {
		errs = append(errs, errors.New("application sync poll interval must be between 100ms and one minute"))
	}
	if c.AppSyncFullInterval < time.Minute || c.AppSyncFullInterval > 24*time.Hour || c.AppSyncFullInterval <= c.AppSyncPollInterval {
		errs = append(errs, errors.New("application sync full interval must be between one minute and 24 hours and exceed the poll interval"))
	}
	if len(c.Applications) > maxApplications {
		errs = append(errs, fmt.Errorf("at most %d applications may be declared", maxApplications))
	}
	for _, file := range []struct{ name, value string }{
		{"application sync client certificate file", c.AppSyncClientCertFile},
		{"application sync client key file", c.AppSyncClientKeyFile},
		{"application sync CA file", c.AppSyncCAFile},
	} {
		if strings.TrimSpace(file.value) == "" {
			errs = append(errs, fmt.Errorf("%s must not be empty when applications are declared", file.name))
		}
	}
	publicSchemes := []string{"http", "https"}
	if c.Environment == Production {
		publicSchemes = []string{"https"}
	}
	seen := make(map[string]struct{}, len(c.Applications))
	for _, app := range c.Applications {
		if !applicationIDPattern.MatchString(app.ID) {
			errs = append(errs, fmt.Errorf("application ID %q must match %s", app.ID, applicationIDPattern))
			continue
		}
		if _, exists := seen[app.ID]; exists {
			errs = append(errs, fmt.Errorf("application ID %q is declared twice", app.ID))
		}
		seen[app.ID] = struct{}{}
		if len(app.Name) > 100 || strings.IndexFunc(app.Name, unicode.IsControl) >= 0 {
			errs = append(errs, fmt.Errorf("application %q name must be at most 100 characters without control characters", app.ID))
		}
		if !isOrigin(app.ProvisioningURL, "https") {
			errs = append(errs, fmt.Errorf("application %q provisioning URL must be an https origin without path, query, or fragment", app.ID))
		}
		if !isOrigin(app.PublicURL, publicSchemes...) {
			errs = append(errs, fmt.Errorf("application %q public URL must be an origin without path, query, or fragment (https in production)", app.ID))
		} else {
			public, _ := url.Parse(app.PublicURL)
			hostname := strings.ToLower(public.Hostname())
			if _, err := tenantdomain.NormalizeHostname(hostname); err != nil {
				errs = append(errs, fmt.Errorf("application %q public URL hostname must be a valid ASCII DNS hostname", app.ID))
			} else if baseURL != nil && strings.EqualFold(hostname, baseURL.Hostname()) {
				errs = append(errs, fmt.Errorf("application %q public URL hostname must differ from the console base URL", app.ID))
			}
		}
		if !isRequestPath(app.LaunchPath) {
			errs = append(errs, fmt.Errorf("application %q launch path must be an absolute path with an optional query", app.ID))
		}
		for _, path := range []struct{ name, value string }{{"health path", app.HealthPath}, {"ownership path", app.OwnershipPath}} {
			if path.value != "" && !isRequestPath(path.value) {
				errs = append(errs, fmt.Errorf("application %q %s must be an absolute path with an optional query", app.ID, path.name))
			}
		}
		if _, err := app.ParsedSettingsLinks(); err != nil {
			errs = append(errs, fmt.Errorf("application %q settings links: %w", app.ID, err))
		}
		if app.Headless && len(app.SettingsLinks) > 0 {
			errs = append(errs, fmt.Errorf("application %q is headless and cannot declare settings links", app.ID))
		}
		if _, err := app.ParsedSupportReads(); err != nil {
			errs = append(errs, fmt.Errorf("application %q support reads: %w", app.ID, err))
		}
	}
	// Binding targets are checked once every application is known.
	targets := make(map[string]struct{})
	for _, app := range c.Applications {
		bound := make(map[string]struct{}, len(app.Bindings))
		for _, target := range app.Bindings {
			if _, declared := seen[target]; !declared || target == app.ID {
				errs = append(errs, fmt.Errorf("application %q binding %q must name another declared application", app.ID, target))
				continue
			}
			if _, twice := bound[target]; twice {
				errs = append(errs, fmt.Errorf("application %q binds %q twice", app.ID, target))
			}
			bound[target] = struct{}{}
			targets[target] = struct{}{}
		}
	}
	for _, app := range c.Applications {
		if _, target := targets[app.ID]; !target {
			continue
		}
		if !isRequestPath(app.APIPath) || strings.Contains(app.APIPath, "?") {
			errs = append(errs, fmt.Errorf("application %q is a binding target: its API path must be an absolute path without query", app.ID))
		}
		if app.Audience == "" || strings.TrimSpace(app.Audience) != app.Audience || len(app.Audience) > 255 || !utf8.ValidString(app.Audience) || strings.IndexFunc(app.Audience, unicode.IsControl) >= 0 {
			errs = append(errs, fmt.Errorf("application %q is a binding target: its audience must be 1 to 255 bytes without surrounding spaces or control characters", app.ID))
		}
	}
	return errs
}

// SettingsLink is one parsed SettingsLinks entry.
type SettingsLink struct{ Label, Path string }

// ParsedSettingsLinks splits label=path entries. A label has 1 to 40
// characters without control characters; a path is absolute, may carry a
// query, and may contain the {organization} placeholder only.
func (a Application) ParsedSettingsLinks() ([]SettingsLink, error) {
	links := make([]SettingsLink, 0, len(a.SettingsLinks))
	for _, entry := range a.SettingsLinks {
		label, path, ok := strings.Cut(entry, "=")
		label, path = strings.TrimSpace(label), strings.TrimSpace(path)
		if !ok || label == "" || len(label) > 40 || strings.IndexFunc(label, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("entry %q must be label=path with a 1 to 40 character label", entry)
		}
		bare := strings.ReplaceAll(path, "{organization}", "organization")
		if !isRequestPath(bare) || strings.ContainsAny(bare, "{}") {
			return nil, fmt.Errorf("entry %q path must be absolute and may contain only the {organization} placeholder", entry)
		}
		links = append(links, SettingsLink{Label: label, Path: path})
	}
	return links, nil
}

// SupportRead is one parsed SupportReads entry.
type SupportRead struct {
	Label, Path string
	Fields      []string
}

// maxSupportFields bounds the fields one support read may show.
const maxSupportFields = 12

var supportFieldPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ParsedSupportReads splits label=path|field|... entries. A label has 1 to 40
// characters without control characters. A path is absolute, may carry a
// query, must contain {tenant}, so that a read is always scoped to one tenant,
// and may contain {organization}, which repeats the read for each of the
// tenant's organizations. Between 1 and 12 fields name what is shown; nothing
// else of a read is ever rendered.
func (a Application) ParsedSupportReads() ([]SupportRead, error) {
	reads := make([]SupportRead, 0, len(a.SupportReads))
	for _, entry := range a.SupportReads {
		label, rest, ok := strings.Cut(entry, "=")
		label = strings.TrimSpace(label)
		if !ok || label == "" || len(label) > 40 || strings.IndexFunc(label, unicode.IsControl) >= 0 {
			return nil, fmt.Errorf("entry %q must be label=path|field with a 1 to 40 character label", entry)
		}
		parts := strings.Split(strings.TrimSpace(rest), "|")
		path, fields := strings.TrimSpace(parts[0]), parts[1:]
		bare := strings.NewReplacer("{tenant}", "tenant", "{organization}", "organization").Replace(path)
		if !strings.Contains(path, "{tenant}") || !isRequestPath(bare) || strings.ContainsAny(bare, "{}") {
			return nil, fmt.Errorf("entry %q path must be absolute, contain {tenant} and no placeholder but {tenant} and {organization}", entry)
		}
		if len(fields) == 0 || len(fields) > maxSupportFields {
			return nil, fmt.Errorf("entry %q must name between 1 and %d fields", entry, maxSupportFields)
		}
		for i, field := range fields {
			fields[i] = strings.TrimSpace(field)
			if !supportFieldPattern.MatchString(fields[i]) {
				return nil, fmt.Errorf("entry %q field %q must be a lowercase identifier", entry, field)
			}
		}
		reads = append(reads, SupportRead{Label: label, Path: path, Fields: fields})
	}
	return reads, nil
}

func isOrigin(value string, schemes ...string) bool {
	parsed, err := url.Parse(value)
	return err == nil && slices.Contains(schemes, parsed.Scheme) && parsed.Host != "" && parsed.User == nil &&
		(parsed.Path == "" || parsed.Path == "/") && parsed.RawQuery == "" && parsed.Fragment == "" && !parsed.ForceQuery
}

func isRequestPath(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "//") && parsed.Scheme == "" &&
		parsed.Host == "" && parsed.Fragment == "" && !strings.ContainsAny(value, " \t\r\n#")
}

func validateDatabaseURL(name, value string, environment Environment) (*url.URL, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%s must be an absolute PostgreSQL URL", name)
	}
	if parsed.Scheme != "postgres" && parsed.Scheme != "postgresql" {
		return nil, fmt.Errorf("%s scheme must be postgres or postgresql", name)
	}
	if environment == Production && parsed.Query().Get("sslmode") != "verify-full" {
		return nil, fmt.Errorf("production %s must set sslmode=verify-full", name)
	}
	return parsed, nil
}

func validateCredentialPair(name, clientID, clientSecret string) []error {
	if clientID == "" && clientSecret == "" {
		return nil
	}
	idSet := strings.TrimSpace(clientID) != ""
	secretSet := strings.TrimSpace(clientSecret) != ""
	if idSet && secretSet {
		return nil
	}
	return []error{fmt.Errorf("%s client ID and client secret must be configured together", name)}
}

func validateSourceURL(value string, environment Environment) []error {
	if value == "" {
		if environment != Development {
			return []error{errors.New("source URL is required outside development")}
		}
		return nil
	}
	if len(value) > maxSourceURLLength {
		return []error{fmt.Errorf("source URL must be at most %d characters", maxSourceURLLength)}
	}
	// A bare trailing "#" parses to an empty Fragment, so the raw value is checked.
	source, err := url.Parse(value)
	if err != nil || strings.TrimSpace(value) != value || !source.IsAbs() || source.Scheme != "https" || source.Hostname() == "" || source.User != nil || strings.Contains(value, "#") || !validPort(source.Port()) {
		return []error{errors.New("source URL must be an absolute https URL without credentials or fragment")}
	}
	return nil
}

// validPort accepts no port or one from 1 to 65535: url.Parse only checks
// that a port is made of digits.
func validPort(port string) bool {
	if port == "" {
		return true
	}
	number, err := strconv.Atoi(port)
	return err == nil && number >= 1 && number <= 65535
}

// pluginEnv groups the CONSOLE_PLUGIN_<NAME>__<VAR> variables of environ by
// plugin name. A malformed key becomes an error naming it, never its value.
func pluginEnv(environ []string) (PluginVariables, []error) {
	variables := PluginVariables{}
	var errs []error
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		suffix, ok := strings.CutPrefix(key, PluginEnvPrefix)
		if !ok {
			continue
		}
		name, variable, ok := strings.Cut(suffix, "__")
		if !ok || len(name) > maxPluginNameLength || !pluginEnvName.MatchString(name) {
			errs = append(errs, fmt.Errorf("plugin variable %q must be %s<NAME>__<VAR>, where NAME is a plugin name in upper case with '-' as '_'", key, PluginEnvPrefix))
			continue
		}
		plugin := strings.ToLower(strings.ReplaceAll(name, "_", "-"))
		if variables[plugin] == nil {
			variables[plugin] = map[string]string{}
		}
		variables[plugin][variable] = value
	}
	return variables, errs
}

// checkPluginVariable refuses a variable a plugin could not receive as is.
// The error names the key, never the value.
func checkPluginVariable(plugin, variable, value string, environment Environment) error {
	key := PluginEnvPrefix + strings.ToUpper(strings.ReplaceAll(plugin, "-", "_")) + "__" + variable
	switch {
	case !pluginEnvVariable.MatchString(variable):
		return fmt.Errorf("plugin variable %q must name the variable after \"__\" in upper case, digits and underscores, starting with a letter", key)
	case variable == "GOMEMLIMIT" || strings.HasPrefix(variable, "PLUGIN_"):
		return fmt.Errorf("plugin variable %s sets %s, which the host sets itself", key, variable)
	case strings.ContainsRune(value, 0):
		return fmt.Errorf("plugin variable %s must not contain NUL", key)
	case variable == "DATABASE_URL" && value != "":
		return checkPluginDatabaseURL(plugin, key, value, environment)
	}
	return nil
}

// checkPluginDatabaseURL keeps the credentials of the host out of a plugin:
// its database URL names its own role, console_plugin_<name>, and no query
// parameter may name another, since drivers apply them after the user info.
// libpq reads a '#' as part of the query and the last of repeated values, so
// a fragment or a second sslmode could hide what this check reads.
func checkPluginDatabaseURL(plugin, key, value string, environment Environment) error {
	role := "console_plugin_" + plugin
	if len(role) > 63 {
		return fmt.Errorf("plugin variable %s: the role %s is longer than the 63 bytes of a PostgreSQL name", key, role)
	}
	parsed, err := validateDatabaseURL("plugin variable "+key, value, environment)
	if err != nil {
		return err
	}
	if parsed.User == nil || parsed.User.Username() != role {
		return fmt.Errorf("plugin variable %s must name the user %s", key, role)
	}
	if strings.Contains(value, "#") {
		return fmt.Errorf("plugin variable %s must not have a fragment", key)
	}
	if len(parsed.Query()["sslmode"]) > 1 {
		return fmt.Errorf("plugin variable %s must set sslmode at most once", key)
	}
	for _, parameter := range []string{"user", "service", "servicefile"} {
		if parsed.Query().Has(parameter) {
			return fmt.Errorf("plugin variable %s must not set %s in its query", key, parameter)
		}
	}
	return nil
}

// validMemLimit accepts a GOMEMLIMIT size that the Go runtime of a plugin can
// parse: a byte count with an optional binary unit, within an int64.
func validMemLimit(value string) bool {
	match := pluginsMemLimitPattern.FindStringSubmatch(value)
	if match == nil {
		return false
	}
	number, err := strconv.ParseInt(strings.TrimSuffix(value, match[1]), 10, 64)
	if err != nil {
		return false
	}
	shift := map[string]uint{"": 0, "B": 0, "KiB": 10, "MiB": 20, "GiB": 30, "TiB": 40}[match[1]]
	return number <= math.MaxInt64>>shift
}

// checkPlatformAdminEmails reports by position, never by address: the list
// names people.
func checkPlatformAdminEmails(emails []string) []error {
	const variable = Prefix + "PLATFORM_ADMIN_EMAILS"
	var errs []error
	if len(emails) > 50 {
		errs = append(errs, fmt.Errorf("%s must list at most 50 addresses", variable))
	}
	seen := make(map[string]bool, len(emails))
	for i, email := range emails {
		parsed, err := mail.ParseAddress(email)
		switch {
		case email == "":
			errs = append(errs, fmt.Errorf("%s entry %d is empty", variable, i+1))
		case strings.ContainsFunc(email, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
			errs = append(errs, fmt.Errorf("%s entry %d must not contain spaces or control characters", variable, i+1))
		// ParseAddress unquotes a quoted local part, which a provider may
		// spell otherwise: such addresses cannot be matched reliably.
		case strings.Contains(email, `"`):
			errs = append(errs, fmt.Errorf("%s entry %d must not quote its local part", variable, i+1))
		// A name, brackets, a comment or a group parse to another address.
		case err != nil || parsed.Name != "" || parsed.Address != email:
			errs = append(errs, fmt.Errorf("%s entry %d must be a bare email address", variable, i+1))
		case email != strings.ToLower(email):
			errs = append(errs, fmt.Errorf("%s entry %d must be lowercase", variable, i+1))
		case len(email) > 320:
			errs = append(errs, fmt.Errorf("%s entry %d must be at most 320 bytes", variable, i+1))
		case seen[email]:
			errs = append(errs, fmt.Errorf("%s entry %d repeats an earlier address", variable, i+1))
		}
		seen[email] = true
	}
	return errs
}

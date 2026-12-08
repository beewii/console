package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/spf13/cobra"

	"github.com/beewii/console/internal/adapter/driven/appcovenant"
	githubadapter "github.com/beewii/console/internal/adapter/driven/github"
	"github.com/beewii/console/internal/adapter/driven/oidc"
	"github.com/beewii/console/internal/adapter/driven/persistence"
	httpadapter "github.com/beewii/console/internal/adapter/driving/http"
	provisioningadapter "github.com/beewii/console/internal/adapter/driving/provisioning"
	"github.com/beewii/console/internal/config"
	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	appsyncservice "github.com/beewii/console/internal/core/appsync/service"
	"github.com/beewii/console/internal/core/auth/port/driven"
	authservice "github.com/beewii/console/internal/core/auth/service"
	platformservice "github.com/beewii/console/internal/core/platform/service"
	tenantservice "github.com/beewii/console/internal/core/tenancy/service"
	webhookcore "github.com/beewii/console/internal/core/webhook"
	"github.com/beewii/console/internal/i18n"
)

func newServeCommand(options Options) *cobra.Command {
	return &cobra.Command{Use: "serve", Short: "Start the HTTP server", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		cfg, err := options.LoadConfig()
		if err != nil {
			return err
		}
		return options.Serve(cmd.Context(), cfg, newLogger(cfg, options.Err))
	}}
}

func newLogger(cfg config.Config, output io.Writer) *slog.Logger {
	options := &slog.HandlerOptions{Level: cfg.LogLevel}
	if cfg.Environment == config.Production {
		return slog.New(slog.NewJSONHandler(output, options))
	}
	return slog.New(slog.NewTextHandler(output, options))
}

func wrapWithAutoMigrate(migrate func(context.Context, string, persistence.MigrationAction) (string, error), next func(context.Context, config.Config, *slog.Logger) error) func(context.Context, config.Config, *slog.Logger) error {
	return func(ctx context.Context, cfg config.Config, logger *slog.Logger) error {
		if cfg.Automigrate {
			result, err := migrate(ctx, cfg.DatabaseMigrationURL, persistence.MigrationUp)
			if err != nil {
				return fmt.Errorf("auto-migrate: %w", err)
			}
			logger.Info("database migrations applied", "result", result)
		}
		return next(ctx, cfg, logger)
	}
}

type runningServer struct {
	name     string
	server   *http.Server
	listener net.Listener
}

func serve(ctx context.Context, cfg config.Config, logger *slog.Logger, build BuildInfo) error {
	publicPool, err := persistence.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return err
	}
	defer publicPool.Close()
	baseURL, _ := url.Parse(cfg.BaseURL)
	providers, err := configureProviders(ctx, cfg)
	if err != nil {
		return err
	}
	users := persistence.NewUserStore(publicPool)
	// Before any listener opens, so no sign-in sees a stale list.
	if err := users.SyncConfiguredAdmins(ctx, cfg.PlatformAdminEmails, time.Now()); err != nil {
		return fmt.Errorf("synchronize configured platform administrators: %w", err)
	}
	logger.InfoContext(ctx, "configured platform administrators synchronized", "count", len(cfg.PlatformAdminEmails))
	auth, err := authservice.New(authservice.Dependencies{Users: users, Sessions: persistence.NewSessionStore(publicPool), AuthRequests: persistence.NewAuthRequestStore(publicPool), Handoffs: persistence.NewHandoffStore(publicPool), Providers: providers, Logger: logger, Standalone: cfg.LocalAdministration(), PlatformAdminEmails: cfg.PlatformAdminEmails}, cfg.SessionTTL, cfg.AuthRequestTTL, cfg.AuthHandoffTTL)
	if err != nil {
		return fmt.Errorf("configure authentication service: %w", err)
	}
	tenancy := tenantservice.New(persistence.NewTenancyStore(publicPool))
	platformRoles := newPlatformAccess()
	var platform *platformservice.Service
	var directory *appsyncservice.Directory
	if cfg.LocalAdministration() {
		platform = platformservice.New(persistence.NewPlatformStore(publicPool), platformRoles, baseURL.Hostname())
	}
	// The launcher on tenant hosts needs the directory in every mode; only the
	// platform pages that list applications need local administration.
	if len(cfg.Applications) > 0 {
		if !cfg.LocalAdministration() {
			logger.InfoContext(ctx, "the platform applications page requires local administration; tenant hosts still show the launcher", "applications", len(cfg.Applications))
		}
		client, err := appcovenant.New(cfg.AppSyncClientCertFile, cfg.AppSyncClientKeyFile, cfg.AppSyncCAFile, cfg.AppSyncTimeout)
		if err != nil {
			return err
		}
		defer client.Close()
		directory = appsyncservice.NewDirectory(declaredApps(cfg.Applications), client, persistence.NewAppSyncStore(publicPool), cfg.AppSyncTimeout)
	}
	trustedProxies, err := cfg.TrustedProxyPrefixes()
	if err != nil {
		return err
	}
	logger.InfoContext(ctx, "deployment mode configured", "mode", cfg.DeploymentMode, "ownership", cfg.Ownership())
	locales, err := i18n.Load()
	if err != nil {
		return err
	}
	var pluginPages pluginUI
	var pluginGrants httpadapter.PluginGrants
	var pluginActivation httpadapter.PluginActivation
	var pluginDelivery httpadapter.PluginEvents
	if cfg.PluginsDir != "" {
		grants := persistence.NewPluginRoleGrants(publicPool)
		pluginGrants = grants
		plugins, activation, err := startPlugins(ctx, cfg, logger, publicPool, grants, platform)
		if err != nil {
			return err
		}
		// Registered after the public pool defer, which the settings store
		// uses: plugins stop once runServers has drained the requests, before
		// that pool closes.
		defer plugins.Shutdown()
		// Withdrawal notices still running are delivered before the plugins
		// stop.
		defer activation.Wait()
		// Only the server delivers events: the dispatcher stops before the
		// plugins and the pool its leases come from.
		events := pluginEvents{store: persistence.NewPluginEventStore(publicPool)}
		defer startEventDispatcher(ctx, cfg, logger, plugins, events, activation)()
		pluginPages.manager, pluginActivation, pluginDelivery = plugins, activation, events
	}
	handlerOptions := httpadapter.Options{Locales: locales, DefaultLocale: cfg.DefaultLocale, Ownership: cfg.Ownership(), Logger: logger, Readiness: publicPool, Auth: auth, Tenancy: tenancy, Teams: tenantservice.NewTeams(persistence.NewTeamStore(publicPool)), Platform: platform, PlatformAccess: platformRoles, Plugins: pluginPages.host(), PluginGrants: pluginGrants, PluginActivation: pluginActivation, PluginEvents: pluginDelivery, PluginSlotTimeout: cfg.PluginsSlotTimeout, BaseURL: cfg.BaseURL, PrivacyNoticeURL: cfg.PrivacyNoticeURL, SourceURL: cfg.SourceURL, DeletionRetention: cfg.DeletionRetention, FormActionOrigins: auth.FormActionOrigins(), SessionTTL: cfg.SessionTTL, AuthRequestTTL: cfg.AuthRequestTTL, AuthHandoffTTL: cfg.AuthHandoffTTL, AuthRateLimitPerClient: cfg.AuthRateLimitPerClient, AuthRateLimitGlobal: cfg.AuthRateLimitGlobal, TrustedProxies: trustedProxies, TenantCacheTTL: cfg.TenantCacheTTL, Development: cfg.Environment == config.Development}
	handlerOptions.Standalone, handlerOptions.PlatformPlugins = consoleModes(cfg)
	// A typed nil *Directory would make the interface non-nil.
	if directory != nil {
		handlerOptions.Applications = directory
	}
	publicServer := &http.Server{Addr: cfg.HTTPAddress, Handler: httpadapter.NewHandler(handlerOptions), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	publicListener, err := net.Listen("tcp", publicServer.Addr)
	if err != nil {
		return fmt.Errorf("listen on public address %s: %w", publicServer.Addr, err)
	}
	servers := []runningServer{{name: "public", server: publicServer, listener: publicListener}}

	var provisioningPool interface{ Close() }
	if cfg.ProvisioningHTTPAddress != "" {
		pool, err := persistence.Open(ctx, cfg.ProvisioningDatabaseURL, cfg.DatabaseMaxConns)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		provisioningPool = pool
		defer provisioningPool.Close()
		provisioningTenancy := tenantservice.New(persistence.NewTenancyStore(pool))
		changes := persistence.NewChangeStore(pool)
		eventSource, err := changes.Source(ctx)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		reads := persistence.NewProvisioningReadStore(pool)
		cursorKey, err := reads.CursorKey(ctx)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		provisioningMembers, err := authservice.New(authservice.Dependencies{Users: persistence.NewUserStore(pool), Sessions: persistence.NewSessionStore(pool), AuthRequests: persistence.NewAuthRequestStore(pool), Handoffs: persistence.NewHandoffStore(pool)}, cfg.SessionTTL, cfg.AuthRequestTTL, cfg.AuthHandoffTTL)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		tlsConfig, err := provisioningadapter.LoadTLSConfig(cfg.ProvisioningTLSCertFile, cfg.ProvisioningTLSKeyFile, cfg.ProvisioningClientCAFile, cfg.ProvisioningAllowedClientURIs)
		if err != nil {
			_ = publicListener.Close()
			return err
		}
		provisioningServer := &http.Server{Addr: cfg.ProvisioningHTTPAddress, Handler: provisioningadapter.NewHandler(provisioningadapter.Options{Lifecycle: tenantservice.NewLifecycle(persistence.NewLifecycleStore(pool), cfg.DeletionRetention), Deletions: tenantservice.NewResourceDeleter(persistence.NewTenancyStore(pool)), Ownership: cfg.Ownership(), Webhooks: webhookcore.NewService(persistence.NewWebhookStore(pool)), Changes: tenantservice.NewChangeReader(changes), EventSource: eventSource, Reads: tenantservice.NewProvisioningReader(reads), CursorKey: cursorKey, Logger: logger, Readiness: pool, Tenancy: provisioningTenancy, Teams: tenantservice.NewTeams(persistence.NewTeamStore(pool)), Members: provisioningMembers, BaseHostname: baseURL.Hostname(), AllowedClientURIs: cfg.ProvisioningAllowedClientURIs, ApplicationVersion: valueOrUnknown(build.Version), ApplicationCommit: valueOrUnknown(build.Commit), RateLimitPerURI: cfg.ProvisioningRateLimitPerURI, RateLimitWindow: cfg.ProvisioningRateLimitWindow}), TLSConfig: tlsConfig, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
		listener, err := net.Listen("tcp", provisioningServer.Addr)
		if err != nil {
			_ = publicListener.Close()
			return fmt.Errorf("listen on provisioning address %s: %w", provisioningServer.Addr, err)
		}
		servers = append(servers, runningServer{name: "provisioning", server: provisioningServer, listener: tls.NewListener(listener, tlsConfig)})
	}
	return runServers(ctx, logger, cfg.ShutdownTimeout, servers)
}

// declaredApps converts the configuration and resolves each binding target
// into the provider's public URL, API path and audience.
func declaredApps(applications []config.Application) []appsyncdomain.App {
	byID := make(map[string]config.Application, len(applications))
	for _, app := range applications {
		byID[app.ID] = app
	}
	apps := make([]appsyncdomain.App, 0, len(applications))
	for _, app := range applications {
		// Configuration validation already rejected malformed links.
		parsed, _ := app.ParsedSettingsLinks()
		links := make([]appsyncdomain.SettingsLink, 0, len(parsed))
		for _, link := range parsed {
			links = append(links, appsyncdomain.SettingsLink{Label: link.Label, Path: link.Path})
		}
		parsedReads, _ := app.ParsedSupportReads()
		reads := make([]appsyncdomain.SupportRead, 0, len(parsedReads))
		for _, read := range parsedReads {
			reads = append(reads, appsyncdomain.SupportRead{Label: read.Label, Path: read.Path, Fields: read.Fields})
		}
		var bindings []appsyncdomain.Binding
		// Configuration validation already rejected undeclared targets.
		for _, id := range app.Bindings {
			target := byID[id]
			bindings = append(bindings, appsyncdomain.Binding{ServiceID: target.ID, PublicURL: target.PublicURL, APIPath: target.APIPath, Audience: target.Audience})
		}
		apps = append(apps, appsyncdomain.App{ID: app.ID, Name: app.Name, ProvisioningURL: app.ProvisioningURL, PublicURL: app.PublicURL, HealthPath: app.HealthPath, OwnershipPath: app.OwnershipPath, LaunchPath: app.LaunchPath, SettingsLinks: links, Headless: app.Headless, SupportReads: reads, Bindings: bindings})
	}
	return apps
}

func runServers(ctx context.Context, logger *slog.Logger, shutdownTimeout time.Duration, servers []runningServer) error {
	type result struct {
		name string
		err  error
	}
	results := make(chan result, len(servers))
	for _, item := range servers {
		item := item
		go func() {
			logger.Info("HTTP server started", "listener", item.name, "address", item.listener.Addr().String())
			results <- result{name: item.name, err: item.server.Serve(item.listener)}
		}()
	}
	var runtimeErr error
	select {
	case <-ctx.Done():
	case result := <-results:
		if !errors.Is(result.err, http.ErrServerClosed) {
			runtimeErr = fmt.Errorf("serve %s HTTP: %w", result.name, result.err)
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	for _, item := range servers {
		if err := item.server.Shutdown(shutdownCtx); err != nil {
			_ = item.server.Close()
			if runtimeErr == nil {
				runtimeErr = fmt.Errorf("graceful %s HTTP shutdown: %w", item.name, err)
			}
		}
		_ = item.listener.Close()
	}
	return runtimeErr
}

func configureProviders(ctx context.Context, cfg config.Config) ([]driven.IdentityProvider, error) {
	providers := make([]driven.IdentityProvider, 0, 3)
	client := newProviderHTTPClient(cfg.AuthProviderTimeout)
	if cfg.GitHubEnabled() {
		providers = append(providers, githubadapter.NewWithHTTPClient(cfg.AuthGitHubClientID, cfg.AuthGitHubClientSecret, cfg.AuthRedirectURL("github"), client))
	}
	newOIDC := func(id, issuer, clientID, secret, name string, scopes []string, platformClaim string) error {
		discoveryCtx, cancel := context.WithTimeout(ctx, cfg.AuthDiscoveryTimeout)
		defer cancel()
		provider, err := oidc.New(discoveryCtx, oidc.Config{ID: id, IssuerURL: issuer, ClientID: clientID, ClientSecret: secret, RedirectURL: cfg.AuthRedirectURL(id), Scopes: scopes, DisplayName: name, HTTPClient: client, PlatformPermissionsClaim: platformClaim})
		if err != nil {
			return fmt.Errorf("configure %s identity provider: %w", id, err)
		}
		providers = append(providers, provider)
		return nil
	}
	if cfg.GoogleEnabled() {
		if err := newOIDC("google", "https://accounts.google.com", cfg.AuthGoogleClientID, cfg.AuthGoogleClientSecret, "Google", []string{"openid", "profile", "email"}, ""); err != nil {
			return nil, err
		}
	}
	if cfg.OIDCEnabled() {
		if err := newOIDC("oidc", cfg.AuthOIDCIssuerURL, cfg.AuthOIDCClientID, cfg.AuthOIDCClientSecret, cfg.AuthOIDCProviderName, cfg.AuthOIDCScopes, cfg.AuthOIDCPlatformPermissionsClaim); err != nil {
			return nil, err
		}
	}
	return providers, nil
}

// consoleModes says which administration consoles the public server mounts:
// the local administration pages when the console owns some of their
// resources, and the platform plugin console in standalone mode only, since
// in managed mode the control plane runs the platform.
func consoleModes(cfg config.Config) (standalone, platformPlugins bool) {
	return cfg.LocalAdministration(), cfg.Standalone()
}

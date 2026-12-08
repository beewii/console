package httpadapter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/a-h/templ"
	"golang.org/x/text/language"

	"github.com/beewii/console/assets"
	"github.com/beewii/console/internal/adapter/driving/http/ui"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/internal/i18n"
)

const maxRequestBody = 1 << 20

type readinessChecker interface{ Ping(context.Context) error }

type Options struct {
	Ownership map[string]string
	Logger    *slog.Logger
	Readiness readinessChecker
	Auth      authenticator
	Tenancy   tenancyResolver
	Teams     teamManager
	Platform  platformManager
	// PlatformAccess resolves a stored platform role into its platform
	// permissions. Without it, nobody holds any.
	PlatformAccess platformAccess
	// Plugins serves the plugin pages when set; PluginGrants holds the roles
	// their permissions are granted to, none without it.
	Plugins      PluginHost
	PluginGrants PluginGrants
	// PluginActivation offers tenant plugins and turns them on per tenant;
	// without it every tenant plugin is off.
	PluginActivation PluginActivation
	// PluginEvents shows the delivery of the change feed on
	// /platform/plugins; nil shows none.
	PluginEvents PluginEvents
	// PluginSlotTimeout bounds the plugin slots of one page; zero is 500ms.
	PluginSlotTimeout time.Duration
	// Applications reads the declared applications for /platform/applications.
	// Nil means none are declared.
	Applications applicationDirectory

	BaseURL string
	// PrivacyNoticeURL is linked from the sign-in page when set.
	PrivacyNoticeURL string
	// SourceURL is the AGPLv3 section 13 source offer linked from every page;
	// empty renders no link.
	SourceURL              string
	FormActionOrigins      []string
	SessionTTL             time.Duration
	AuthRequestTTL         time.Duration
	AuthHandoffTTL         time.Duration
	AuthRateLimitPerClient int
	AuthRateLimitGlobal    int
	// DeletionRetention is the grace period of a tenant deletion scheduled from the
	// administrator shell.
	DeletionRetention time.Duration
	// TrustedProxies lists the peers whose X-Forwarded-For entries identify
	// the client for authentication rate limits. Empty means direct exposure.
	TrustedProxies []netip.Prefix
	TenantCacheTTL time.Duration
	// TenantConsoleWrites supplies the fallback for resources absent from Ownership.
	// The production composition root always supplies every built-in owner.
	TenantConsoleWrites bool
	Standalone          bool
	// PlatformPlugins mounts the platform plugin console, /platform/plugins,
	// for a standalone deployment only: in managed mode the control plane
	// runs the platform, even when some administration resources are local.
	PlatformPlugins bool
	Development     bool
	// Locales defaults to the embedded catalogs. DefaultLocale is the
	// canonical tag used when the request selects no supported language;
	// empty means the source language.
	Locales       *i18n.Bundle
	DefaultLocale string
}

type handler struct {
	ownership              map[string]string
	logger                 *slog.Logger
	readiness              readinessChecker
	auth                   authenticator
	tenancy                tenancyResolver
	teamConsole            teamManager
	platform               platformManager
	platformAccess         platformAccess
	plugins                PluginHost
	pluginGrants           PluginGrants
	pluginActivation       PluginActivation
	pluginEvents           PluginEvents
	pluginSlotTimeout      time.Duration
	pluginTransport        http.RoundTripper
	applications           applicationDirectory
	authOrigin             *url.URL
	baseHostname           string
	privacyNoticeURL       string
	sourceURL              string
	deletionRetention      time.Duration
	sessionTTL             time.Duration
	authRequestTTL         time.Duration
	authHandoffTTL         time.Duration
	secureCookies          bool
	consoleWrites          bool
	standalone             bool
	platformPluginsConsole bool
	// formActionOrigins are the origins the shared policy lets forms lead
	// to, which the pages of a plugin extend with its redirect origins.
	formActionOrigins     []string
	development           bool
	sessionCookieName     string
	authRequestCookieName string
	authHandoffCookieName string
	locales               *i18n.Bundle
	defaultLocale         language.Tag
	globalMux             *http.ServeMux
	baseMux               *http.ServeMux
	tenantMux             *http.ServeMux
	overview              overviewCache
}

func NewHandler(options Options) http.Handler {
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = slog.New(requestIDHandler{Handler: logger.Handler()})
	authOrigin, err := url.Parse(options.BaseURL)
	if err != nil {
		panic(fmt.Sprintf("parse configured base URL: %v", err))
	}
	baseHostname, err := normalizeRequestHostname(authOrigin.Host)
	if err != nil {
		panic(fmt.Sprintf("normalize configured base URL hostname: %v", err))
	}
	locales := options.Locales
	if locales == nil {
		if locales, err = i18n.Load(); err != nil {
			panic(fmt.Sprintf("load embedded locales: %v", err))
		}
	}
	defaultLocale := i18n.Source
	if options.DefaultLocale != "" {
		var ok bool
		if defaultLocale, ok = locales.Lookup(options.DefaultLocale); !ok {
			panic(fmt.Sprintf("default locale %q is not supported", options.DefaultLocale))
		}
	}
	tenancy := options.Tenancy
	if tenancy != nil && options.TenantCacheTTL > 0 {
		tenancy = newCachedTenancyResolver(tenancy, options.TenantCacheTTL)
	}
	h := &handler{
		ownership: maps.Clone(options.Ownership), logger: logger, readiness: options.Readiness, auth: options.Auth, tenancy: tenancy, teamConsole: options.Teams, platform: options.Platform, platformAccess: options.PlatformAccess, applications: options.Applications, plugins: options.Plugins, pluginGrants: options.PluginGrants, pluginActivation: options.PluginActivation, pluginEvents: options.PluginEvents, pluginSlotTimeout: cmp.Or(options.PluginSlotTimeout, 500*time.Millisecond), pluginTransport: newPluginTransport(),
		authOrigin:       authOrigin,
		privacyNoticeURL: options.PrivacyNoticeURL, sourceURL: options.SourceURL, deletionRetention: options.DeletionRetention, baseHostname: baseHostname,
		sessionTTL: options.SessionTTL, authRequestTTL: options.AuthRequestTTL, authHandoffTTL: options.AuthHandoffTTL,
		secureCookies:          !options.Development,
		consoleWrites:          options.TenantConsoleWrites,
		standalone:             options.Standalone,
		platformPluginsConsole: options.Standalone && options.PlatformPlugins,
		development:            options.Development,
		sessionCookieName:      sessionCookieName(options.Development),
		authRequestCookieName:  authRequestCookieName(options.Development),
		authHandoffCookieName:  authHandoffCookieName(options.Development),
		locales:                locales,
		defaultLocale:          defaultLocale,
	}
	perClientLimit, globalLimit := options.AuthRateLimitPerClient, options.AuthRateLimitGlobal
	if perClientLimit <= 0 {
		perClientLimit = 30
	}
	if globalLimit < perClientLimit {
		globalLimit = 6000
	}
	authLimiter := newAuthRateLimiter(perClientLimit, globalLimit, options.TrustedProxies)

	h.globalMux = http.NewServeMux()
	h.globalMux.HandleFunc("GET /health/live", h.live)
	h.globalMux.HandleFunc("GET /health/ready", h.ready)
	h.globalMux.Handle("GET /assets/", assetHandler(options.Development))

	h.baseMux = http.NewServeMux()
	h.registerApplicationRoutes(h.baseMux, authLimiter)
	h.baseMux.HandleFunc("GET /tenants", h.requireAuth(h.tenants))
	if h.plugins != nil {
		h.baseMux.HandleFunc("/me/plugins/{plugin}/{path...}", h.requireAuth(h.principalPluginProxy))
	}
	h.baseMux.HandleFunc("POST /tenants/{tenantID}/select", h.requireAuth(h.selectTenant))
	if options.Standalone && options.Platform != nil {
		h.baseMux.HandleFunc("GET /platform", h.requireAuth(h.platformHome))
		h.baseMux.HandleFunc("GET /platform/search", h.requirePlatformPermission(platformdomain.PermissionTenantsRead, h.platformSearch))
		h.baseMux.HandleFunc("GET /platform/applications", h.requirePlatformPermission(platformdomain.PermissionApplicationsRead, h.platformApplications))
		h.baseMux.HandleFunc("GET /platform/applications/{appID}", h.requirePlatformPermission(platformdomain.PermissionApplicationsRead, h.platformApplication))
		h.baseMux.HandleFunc("GET /platform/tenants", h.requirePlatformPermission(platformdomain.PermissionTenantsRead, h.platformTenants))
		h.baseMux.HandleFunc("GET /platform/tenants/new", h.requirePlatformPermission(platformdomain.PermissionTenantsCreate, h.requireLocalBootstrap(h.platformNewTenant)))
		h.baseMux.HandleFunc("GET /platform/tenants/address", h.requirePlatformPermission(platformdomain.PermissionTenantsCreate, h.platformAddress))
		h.baseMux.HandleFunc("GET /platform/tenants/{tenantID}", h.requirePlatformPermission(platformdomain.PermissionTenantsRead, h.platformTenant))
		h.baseMux.HandleFunc("GET /platform/tenants/{tenantID}/provisioning", h.requirePlatformPermission(platformdomain.PermissionTenantsRead, h.platformTenantProvisioning))
		h.baseMux.HandleFunc("GET /platform/tenants/{tenantID}/edit", h.requirePlatformPermission(platformdomain.PermissionTenantsEdit, h.platformEditTenant))
		h.baseMux.HandleFunc("POST /platform/tenants", h.requirePlatformPermission(platformdomain.PermissionTenantsCreate, h.requireLocalBootstrap(h.platformCreateTenant)))
		h.baseMux.HandleFunc("POST /platform/tenants/new", h.requirePlatformPermission(platformdomain.PermissionTenantsCreate, h.requireLocalBootstrap(h.platformCreateStep)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/status", h.requirePlatformPermission(platformdomain.PermissionTenantsSuspend, h.requireConsoleWrites("tenant", h.platformSetTenantStatus)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/deletion", h.requirePlatformPermission(platformdomain.PermissionTenantsDelete, h.requireConsoleWrites("tenant", h.platformScheduleTenantDeletion)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/deletion/cancel", h.requirePlatformPermission(platformdomain.PermissionTenantsDelete, h.requireConsoleWrites("tenant", h.platformCancelTenantDeletion)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/record", h.requirePlatformPermission(platformdomain.PermissionTenantsEdit, h.requireConsoleWrites("tenant", h.platformUpdateRecord)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/domains/{hostname}/status", h.requirePlatformPermission(platformdomain.PermissionDomainsManage, h.requireConsoleWrites("tenant_domain", h.platformSetDomainStatus)))
		h.baseMux.HandleFunc("GET /platform/tenants/{tenantID}/contacts", h.requirePlatformPermission(platformdomain.PermissionContactsRead, h.platformTenantContacts))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/contacts", h.requirePlatformPermission(platformdomain.PermissionContactsManage, h.requireConsoleWrites("member", h.platformAddContact)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/contacts/owner", h.requirePlatformPermission(platformdomain.PermissionOwnersAdd, h.requireConsoleWrites("member", h.platformAddOwner)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/contacts/{userID}/functions", h.requirePlatformPermission(platformdomain.PermissionContactsManage, h.requireConsoleWrites("member", h.platformSetContactFunctions)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/contacts/{userID}/address", h.requirePlatformPermission(platformdomain.PermissionContactsManage, h.requireConsoleWrites("member", h.platformCorrectContact)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/contacts/{userID}/status", h.requirePlatformPermission(platformdomain.PermissionContactsManage, h.requireConsoleWrites("member", h.platformSetContactStatus)))
		h.baseMux.HandleFunc("POST /platform/tenants/{tenantID}/contacts/{userID}/access-email", h.requirePlatformPermission(platformdomain.PermissionContactsManage, h.requireConsoleWrites("member", h.platformRequeueContactEmail)))
		// The platform team is the console's own: no control plane owns it.
		h.baseMux.HandleFunc("GET /platform/team", h.requirePlatformPermission(platformdomain.PermissionTeamRead, h.platformTeam))
		h.baseMux.HandleFunc("POST /platform/team", h.requirePlatformPermission(platformdomain.PermissionTeamManage, h.platformAddMember))
		h.baseMux.HandleFunc("POST /platform/team/{principalID}/role", h.requirePlatformPermission(platformdomain.PermissionTeamManage, h.platformChangeMemberRole))
		h.baseMux.HandleFunc("POST /platform/team/{principalID}/revoke", h.requirePlatformPermission(platformdomain.PermissionTeamManage, h.platformRevokeMember))
		h.baseMux.HandleFunc("GET /platform/roles", h.requirePlatformPermission(platformdomain.PermissionTeamRead, h.platformRoles))
		h.baseMux.HandleFunc("POST /platform/roles", h.requirePlatformPermission(platformdomain.PermissionRolesManage, h.platformCreateRole))
		h.baseMux.HandleFunc("POST /platform/roles/{roleID}/update", h.requirePlatformPermission(platformdomain.PermissionRolesManage, h.platformUpdateRole))
		h.baseMux.HandleFunc("POST /platform/roles/{roleID}/delete", h.requirePlatformPermission(platformdomain.PermissionRolesManage, h.platformDeleteRole))
		h.baseMux.HandleFunc("POST /platform/roles/{roleID}/permissions", h.requirePlatformPermission(platformdomain.PermissionRolesManage, h.platformSetRolePermission))
		// The journal is read-only: no route writes to it.
		h.baseMux.HandleFunc("GET /platform/audit", h.requirePlatformPermission(platformdomain.PermissionAuditRead, h.platformAudit))
		h.baseMux.HandleFunc("GET /platform/audit.csv", h.requirePlatformPermission(platformdomain.PermissionAuditRead, h.platformAuditExport))
	}
	if h.platformPluginsConsole {
		// Registered without plugins too, so the console link never leads to a
		// 404; only a platform plugin opens under it.
		h.baseMux.HandleFunc("GET /platform/plugins", h.requirePlatformPermission(platformdomain.PermissionPluginsUse, h.platformPlugins))
		if h.plugins != nil && h.pluginActivation != nil && h.platform != nil {
			h.baseMux.HandleFunc("POST /platform/plugins", h.requirePlatformPermission(platformdomain.PermissionPluginsOffer, h.platformOfferPlugin))
		}
		if h.plugins != nil {
			h.baseMux.HandleFunc("/platform/plugins/{plugin}/{path...}", h.requirePlatformPermission(platformdomain.PermissionPluginsUse, h.platformPluginProxy))
		}
	}
	continueSignIn := authLimiter.middleware(h.continueSignIn)
	h.baseMux.HandleFunc("GET /oidc/continue", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		continueSignIn(w, r)
	})
	h.baseMux.HandleFunc("/oidc/continue", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	})
	h.baseMux.HandleFunc("GET /oidc/callback", h.providerCallback("oidc"))
	h.baseMux.HandleFunc("POST /oidc/backchannel-logout", authLimiter.middleware(h.backChannelLogout("oidc")))
	if options.Development {
		h.baseMux.HandleFunc("POST /oidc/google/backchannel-logout", authLimiter.middleware(h.backChannelLogout("google")))
		h.baseMux.HandleFunc("GET /oidc/google/callback", h.providerCallback("google"))
		h.baseMux.HandleFunc("GET /oauth/github/callback", h.providerCallback("github"))
	}
	h.tenantMux = http.NewServeMux()
	h.registerApplicationRoutes(h.tenantMux, authLimiter)
	h.tenantMux.HandleFunc("GET /{$}", h.requireAuth(h.home))
	// Public plugin routes come after every host route, which they never
	// shadow; a plugin that owns the base root replaces the home page there.
	// Public plugin pages get limiters of their own, so browsing them never
	// spends the sign-in budget.
	if !h.registerPublicPluginRoutes(newAuthRateLimiter(perClientLimit, globalLimit, options.TrustedProxies)) {
		h.baseMux.HandleFunc("GET /{$}", h.requireAuth(h.home))
	}
	h.baseMux.HandleFunc("/", h.notFound)
	h.tenantMux.HandleFunc("/", h.notFound)

	var result http.Handler = http.HandlerFunc(h.dispatch)
	result = withTheme(result)
	result = http.NewCrossOriginProtection().Handler(result)
	result = maxBody(result, maxRequestBody)
	result = requestLogging(logger, result)
	result = localize(locales, defaultLocale, result)
	result = recoverPanic(logger, result)
	result = requestID(result)
	formActionOrigins := make([]string, 0, len(options.FormActionOrigins)+1)
	formActionOrigins = append(formActionOrigins, authOrigin.Scheme+"://"+authOrigin.Host)
	formActionOrigins = append(formActionOrigins, options.FormActionOrigins...)
	h.formActionOrigins = formActionOrigins
	result = securityHeaders(formActionOrigins, result)
	return result
}

func (h *handler) registerApplicationRoutes(mux *http.ServeMux, authLimiter *authRateLimiter) {
	mux.HandleFunc("GET /sign-in", h.signInForm)
	mux.HandleFunc("POST /theme", h.setTheme)
	mux.HandleFunc("POST /locale", h.setLocale)
	mux.HandleFunc("POST /sign-in/{provider}", authLimiter.middleware(h.signIn))
	mux.HandleFunc("GET /auth/complete", h.sessionHandoff)
	mux.HandleFunc("POST /sign-out", h.requireAuth(h.signOut))
	mux.HandleFunc("GET /organizations", h.requireAuth(h.organizations))
	mux.HandleFunc("GET /search", h.requireAuth(h.search))
	mux.HandleFunc("GET /account", h.requireAuth(h.profile))
	mux.HandleFunc("GET /account/access", h.requireAuth(h.yourAccess))

	// The Organization group: one organization's pages for the people who
	// manage its members. A non-member gets the ordinary 404.
	manageMembers := func(next http.HandlerFunc) http.HandlerFunc {
		return h.requireOrganizationPermission(tenantdomain.PermissionManageOrganizationMembers, next)
	}
	mux.HandleFunc("GET /o/{organizationSlug}/{$}", h.requireAuth(h.organization))
	mux.HandleFunc("GET /o/{organizationSlug}/overview", manageMembers(h.organizationOverview))
	mux.HandleFunc("GET /o/{organizationSlug}/members", manageMembers(h.organizationMembers))
	mux.HandleFunc("GET /o/{organizationSlug}/members/new", manageMembers(h.organizationAddMember))
	mux.HandleFunc("GET /o/{organizationSlug}/members/{userID}", manageMembers(h.organizationMember))
	mux.HandleFunc("GET /o/{organizationSlug}/activity", manageMembers(h.organizationActivity))
	mux.HandleFunc("POST /o/{organizationSlug}/members", h.requireConsoleWrites("organization_membership", manageMembers(h.setOrganizationMembership)))
	if h.teamConsole != nil {
		h.registerTeamRoutes(mux)
	}

	// The Workspace group is the tenant console. Reads stay available in every
	// console mode because they are the tenant role's reason to exist; only
	// the writes follow CONSOLE_DEPLOYMENT_MODE.
	organizations := func(next http.HandlerFunc) http.HandlerFunc {
		return h.requirePermission(tenantdomain.PermissionManageOrganizations, next)
	}
	accounts := func(next http.HandlerFunc) http.HandlerFunc {
		return h.requirePermission(tenantdomain.PermissionManageAccounts, next)
	}
	mux.HandleFunc("GET /admin", organizations(h.adminOverview))
	mux.HandleFunc("GET /admin/organizations", organizations(h.adminOrganizations))
	mux.HandleFunc("GET /admin/organizations/{organizationSlug}/members", organizations(h.adminOrganizationMembers))
	mux.HandleFunc("GET /admin/applications", organizations(h.adminApplications))
	mux.HandleFunc("GET /admin/access", organizations(accounts(h.adminAccess)))
	mux.HandleFunc("GET /admin/accounts", accounts(h.adminAccounts))
	mux.HandleFunc("GET /admin/accounts/new", h.requireConsoleWrites("member", accounts(h.adminAddPeopleForm)))
	mux.HandleFunc("GET /admin/accounts/{userID}", accounts(h.adminAccount))
	mux.HandleFunc("GET /admin/audit", h.requirePermission(tenantdomain.PermissionViewAuditLog, h.adminAudit))
	mux.HandleFunc("GET /admin/settings", h.requirePermission(tenantdomain.PermissionManageTenant, h.adminSettings))
	mux.HandleFunc("POST /admin/settings", h.requireConsoleWrites("tenant", h.requirePermission(tenantdomain.PermissionManageTenant, h.adminUpdateRecord)))
	mux.HandleFunc("POST /admin/settings/contacts", h.requireConsoleWrites("member", h.requirePermission(tenantdomain.PermissionManageTenant, h.adminAddContact)))
	mux.HandleFunc("POST /admin/settings/contacts/{userID}/functions", h.requireConsoleWrites("member", h.requirePermission(tenantdomain.PermissionManageTenant, h.adminSetContactFunctions)))
	mux.HandleFunc("POST /admin/accounts", h.requireConsoleWrites("member", accounts(h.adminCreateAccount)))
	mux.HandleFunc("POST /admin/accounts/{userID}/identity", h.requireConsoleWrites("member", accounts(h.adminUpdateIdentity)))
	mux.HandleFunc("POST /admin/accounts/new", h.requireConsoleWrites("member", accounts(h.adminAddPeople)))
	mux.HandleFunc("POST /admin/accounts/bulk", h.requireConsoleWrites("member", accounts(h.adminBulkAccounts)))
	mux.HandleFunc("POST /admin/organizations", h.requireConsoleWrites("organization", organizations(h.adminCreateOrganization)))
	mux.HandleFunc("POST /admin/organizations/{organizationSlug}/status", h.requireConsoleWrites("organization", organizations(h.adminSetOrganizationStatus)))
	mux.HandleFunc("POST /admin/organizations/{organizationSlug}/members", h.requireConsoleWrites("organization_membership", organizations(h.adminSetOrganizationMembership)))
	mux.HandleFunc("POST /admin/accounts/{userID}/status", h.requireConsoleWrites("member", accounts(h.adminSetAccountStatus)))
	mux.HandleFunc("POST /admin/accounts/{userID}/role", h.requireConsoleWrites("member", accounts(h.adminSetAccountRole)))
	mux.HandleFunc("POST /admin/accounts/{userID}/access-email", h.requireConsoleWrites("member", accounts(h.adminRequeueAccessEmail)))
	// Registered without plugins too, so the console link never leads to a
	// 404. Plugin settings are not a resource an external control plane owns,
	// so the plugin pages are gated by the permission alone.
	mux.HandleFunc("GET /admin/plugins", h.requirePermission(tenantdomain.PermissionManagePlugins, h.adminPlugins))
	if h.plugins != nil && h.pluginActivation != nil {
		mux.HandleFunc("POST /admin/plugins", h.requirePermission(tenantdomain.PermissionManagePlugins, h.adminSetPlugin))
	}
	if h.plugins != nil {
		mux.HandleFunc("/plugins/{plugin}/{path...}", h.requirePluginPermission(h.pluginProxy))
		mux.HandleFunc("/o/{organizationSlug}/plugins/{plugin}/{path...}", h.requireAuth(h.memberPluginProxy))
	}
}

func (h *handler) dispatch(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/assets/") || strings.HasPrefix(r.URL.Path, "/health/") {
		h.globalMux.ServeHTTP(w, r)
		return
	}
	hostname, err := normalizeRequestHostname(r.Host)
	if err != nil {
		h.notFound(w, r)
		return
	}
	if hostname == h.baseHostname {
		h.baseMux.ServeHTTP(w, r)
		return
	}
	if h.tenancy == nil {
		h.notFound(w, r)
		return
	}
	tenant, err := h.tenancy.ResolveActiveTenantByHostname(r.Context(), hostname)
	if err != nil {
		if errors.Is(err, tenantdomain.ErrNotFound) {
			h.notFound(w, r)
		} else {
			h.logger.ErrorContext(r.Context(), "resolve tenant hostname", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		}
		return
	}
	ctx := context.WithValue(r.Context(), tenantKey, tenant)
	h.tenantMux.ServeHTTP(w, r.WithContext(ctx))
}

func normalizeRequestHostname(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("empty hostname")
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	} else if strings.Contains(raw, ":") {
		return "", fmt.Errorf("invalid host and port")
	}
	raw = strings.TrimSuffix(raw, ".")
	return tenantdomain.NormalizeHostname(raw)
}

func (h *handler) trustedTenantURL(hostname, path string) string {
	host := hostname
	if port := h.authOrigin.Port(); port != "" {
		host = net.JoinHostPort(hostname, port)
	}
	return (&url.URL{Scheme: h.authOrigin.Scheme, Host: host, Path: path}).String()
}

func (h *handler) sharedURL(path string, query url.Values) string {
	result := *h.authOrigin
	result.Path, result.RawQuery, result.Fragment = path, query.Encode(), ""
	return result.String()
}

func assetHandler(development bool) http.Handler {
	var fileSystem http.Handler
	if development {
		fileSystem = http.FileServer(http.Dir("assets"))
	} else {
		sub, err := fs.Sub(assets.Files, ".")
		if err != nil {
			panic(fmt.Sprintf("create embedded asset filesystem: %v", err))
		}
		fileSystem = http.FileServerFS(sub)
	}
	return http.StripPrefix("/assets/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if development {
			w.Header().Set("Cache-Control", "no-store")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=3600")
		}
		fileSystem.ServeHTTP(w, r)
	}))
}

func (h *handler) notFound(w http.ResponseWriter, r *http.Request) {
	h.renderPageOrFragment(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
}
func (h *handler) live(w http.ResponseWriter, _ *http.Request) { writeHealth(w, http.StatusOK, "live") }
func (h *handler) ready(w http.ResponseWriter, r *http.Request) {
	if h.readiness == nil {
		writeHealth(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := h.readiness.Ping(ctx); err != nil {
		h.logger.WarnContext(r.Context(), "readiness check failed", "error", err)
		writeHealth(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	writeHealth(w, http.StatusOK, "ready")
}
func writeHealth(w http.ResponseWriter, status int, state string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"status":%q}`+"\n", state)
}
func (h *handler) render(w http.ResponseWriter, r *http.Request, status int, component templ.Component) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := component.Render(ui.WithSourceURL(r.Context(), h.sourceURL), w); err != nil {
		h.logger.ErrorContext(r.Context(), "render response", "error", err)
	}
}
func (h *handler) renderPageOrFragment(w http.ResponseWriter, r *http.Request, status int, page, fragment templ.Component) {
	if isHTMX(r) {
		h.render(w, r, status, fragment)
		return
	}
	h.render(w, r, status, page)
}
func isHTMX(r *http.Request) bool { return strings.EqualFold(r.Header.Get("HX-Request"), "true") }

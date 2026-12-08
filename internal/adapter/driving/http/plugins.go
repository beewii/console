package httpadapter

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/a-h/templ"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

var (
	// ErrPluginNotFound reports an unknown plugin or one that serves no UI.
	ErrPluginNotFound = errors.New("plugin not found")
	// ErrPluginUnavailable reports a plugin that cannot answer now.
	ErrPluginUnavailable = errors.New("plugin unavailable")
)

// PluginTarget is where the UI of a running plugin listens, on 127.0.0.1, and
// the token every request to it carries.
type PluginTarget struct {
	Port  uint32
	Token string
	// DisplayName titles the pages the host renders around the plugin.
	DisplayName string
	// Routes and Permissions, with their default roles, are those of the
	// process that serves the target.
	Routes      []pluginsdk.Route
	Permissions []pluginsdk.Permission
	// RedirectOrigins are the external https origins the process that
	// serves the target may redirect to.
	RedirectOrigins []string
}

// PluginInfo describes a loaded plugin for the consoles.
type PluginInfo struct {
	Name        string
	Version     string
	DisplayName string
	Description string
	HasUI       bool
	Manifest    pluginsdk.Manifest
}

// PluginHost lists the loaded plugins and resolves the UI target of one of
// the given scope; it returns errors wrapping ErrPluginNotFound, also for a
// plugin of another scope, or ErrPluginUnavailable.
type PluginHost interface {
	List() []PluginInfo
	UITarget(ctx context.Context, name string, scope pluginsdk.Scope) (PluginTarget, error)
	// RenderSlot answers the HTML of request.Slot from a tenant plugin whose
	// live process declares it, when the slot names no permission or grant,
	// given the permissions that process declares, returns it, else an
	// error wrapping ErrPluginNotFound. The request carries the keys grant
	// returns; ctx bounds it.
	RenderSlot(ctx context.Context, name string, request pluginsdk.SlotRequest, grant func(declared []pluginsdk.Permission) ([]string, error)) (string, error)
}

// PluginEvents reports where each plugin stands in the change feed.
type PluginEvents interface {
	EventStatus(ctx context.Context) ([]PluginEventStatus, error)
}

// PluginEventStatus is the delivery of the change feed to one plugin:
// Sequence settled out of Horizon, a pending retry when Attempts is not 0, and
// the latest failures, most recent first.
type PluginEventStatus struct {
	Plugin        string
	Sequence      int64
	Horizon       int64
	Attempts      int
	NextAttemptAt time.Time
	Failures      []PluginEventFailure
}

// PluginEventFailure is an event, or expired history, a plugin never got,
// with one of the reasons failed, timeout, unavailable or expired.
type PluginEventFailure struct {
	Sequence  int64
	EventType string
	Reason    string
	Attempts  int
	FailedAt  time.Time
}

// PluginActivation offers tenant plugins and turns them on and off for a
// tenant, with the errors of the plugins core: Enable fails with
// ErrNotOffered, ErrDeleted or ErrHookFailed, Offer with ErrStale.
type PluginActivation interface {
	Enabled(ctx context.Context, tenantID string) ([]string, error)
	OfferedTo(ctx context.Context, tenantID string) ([]string, error)
	Enable(ctx context.Context, tenantID, plugin, userID string) error
	Disable(ctx context.Context, tenantID, plugin, userID string) error
	Offers(ctx context.Context) ([]pluginsdomain.Offer, error)
	Offer(ctx context.Context, offer pluginsdomain.Offer) error
}

// PluginGrants returns, by permission key of a plugin, which of roles, such
// as tenant:owner, the key is granted to. The host reads them on every plugin
// request.
type PluginGrants interface {
	Granted(ctx context.Context, plugin string, roles []string) (map[string][]string, error)
}

// pluginMount is where a plugin UI is served and who it is served to: the
// public base path, the number of path segments before the plugin path, the
// scope a plugin needs there, the host whose routes it serves, and the
// identity headers the host states.
type pluginMount struct {
	name     string
	basePath string
	segments int
	scope    pluginsdk.Scope
	host     pluginsdk.RouteHost
	identity func(http.Header)
	// access is the access level of the routes a signed-in mount serves, and
	// roles those the visitor holds there, which plugin permissions are
	// granted to.
	access pluginsdk.RouteAccess
	roles  []string
	// public marks an anonymous route of host: it is served only while the
	// plugin declares the path anonymous, and keeps its own Cache-Control.
	public    bool
	prefix    string
	exactRoot bool
	// shell frames the pages of the routes that are not full documents, and
	// organization is the one an organization shell shows.
	shell        pluginShell
	organization tenantdomain.OrganizationAccess
}

// pluginResponseHeaders are the upstream headers the host never relays: a
// plugin sets no cookie, and the host's security headers are the only ones.
var pluginResponseHeaders = []string{
	"Set-Cookie", "Content-Security-Policy", "Content-Security-Policy-Report-Only", "X-Frame-Options",
	"X-Content-Type-Options", "Referrer-Policy", "Permissions-Policy", "Strict-Transport-Security",
	"Cross-Origin-Opener-Policy", "Cross-Origin-Embedder-Policy", "Cross-Origin-Resource-Policy", "X-Request-Id",
	"Cache-Control", "Expires", "Pragma",
	// Clear-Site-Data would sign the owner out of the host; Refresh would
	// navigate past the Location confinement; Service-Worker-Allowed would let
	// a plugin worker control host pages.
	"Clear-Site-Data", "Refresh", "Service-Worker-Allowed",
}

// pluginNavigationHeaders carry an HTMX navigation target, which the host
// confines under the plugin base path like Location.
var pluginNavigationHeaders = []string{"HX-Redirect", "HX-Location", "HX-Push", "HX-Push-Url", "HX-Replace-Url"}

// pluginHistoryHeaders accept false, which skips the history update.
var pluginHistoryHeaders = map[string]bool{"HX-Push": true, "HX-Push-Url": true, "HX-Replace-Url": true}

var errPluginLocation = errors.New("plugin redirect outside its base path")

// escapedOctet is an escape left in a path once decoded, which a plugin
// decoding again would read as another character.
var escapedOctet = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// pluginRequestTimeout bounds a whole plugin exchange, body included, like
// the public server's write timeout: a plugin that stops writing after its
// headers must not hold the request.
const pluginRequestTimeout = 30 * time.Second

func newPluginTransport() http.RoundTripper {
	return withoutInterimResponses{timeout: pluginRequestTimeout, base: &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		ResponseHeaderTimeout: 15 * time.Second,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       90 * time.Second,
		// The plugin answer reaches the client in its own encoding, with
		// validators that describe it: the transport never decodes it.
		DisableCompression: true,
	}}
}

// withoutInterimResponses sends a request in a context without the client
// trace ReverseProxy installs, so the transport skips 1xx responses instead
// of relaying them: ReverseProxy would copy their headers past
// ModifyResponse, then clear the host's own headers. Cancellation of the
// incoming request still reaches the transport, and the exchange ends after
// timeout.
type withoutInterimResponses struct {
	base    http.RoundTripper
	timeout time.Duration
}

func (t withoutInterimResponses) RoundTrip(request *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), t.timeout)
	stop := context.AfterFunc(request.Context(), cancel)
	response, err := t.base.RoundTrip(request.WithContext(ctx))
	if err != nil {
		stop()
		cancel()
		return nil, err
	}
	response.Body = &cancelOnClose{ReadCloser: response.Body, release: func() { stop(); cancel() }}
	return response, nil
}

// withoutTrailers drops the trailers the transport records once the body is
// read, before ReverseProxy relays them.
type withoutTrailers struct {
	io.ReadCloser
	response *http.Response
}

func (b *withoutTrailers) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.response.Trailer = nil
	}
	return n, err
}

type cancelOnClose struct {
	io.ReadCloser
	release func()
}

func (b *cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}

// pluginProxy forwards a request under /plugins/{plugin}/, the tenant
// console, to the admin routes of a tenant plugin, for the tenant user
// asking.
func (h *handler) pluginProxy(w http.ResponseWriter, r *http.Request) {
	name, actor := r.PathValue("plugin"), actorFromRequest(r)
	h.proxyPlugin(w, r, pluginMount{name: name, basePath: "/plugins/" + name + "/", segments: 2, scope: pluginsdk.ScopeTenant, host: pluginsdk.RouteHostTenant, access: pluginsdk.RouteAccessAdmin, roles: tenantRoles(r), shell: shellTenantConsole, identity: func(header http.Header) {
		header.Set(pluginsdk.HeaderTenantID, actor.TenantID)
		header.Set(pluginsdk.HeaderUserID, actor.UserID)
	}})
}

// memberPluginProxy forwards a request under
// /o/{organizationSlug}/plugins/{plugin}/ to the member routes of a tenant
// plugin, once the organization resolves through the membership of the user
// asking: a non-member, a tenant owner included, gets the 404 of a missing
// plugin page.
func (h *handler) memberPluginProxy(w http.ResponseWriter, r *http.Request) {
	tenant, identity := tenantFromRequest(r), identityFromRequest(r)
	access, err := h.tenancy.ResolveAccessibleOrganization(r.Context(), tenant.ID, identity.ID, r.PathValue("organizationSlug"))
	if errors.Is(err, tenantdomain.ErrNotFound) {
		h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
		return
	}
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		h.tenancyFailure(w, r, "resolve organization", err)
		return
	}
	name, actor := r.PathValue("plugin"), actorFromRequest(r)
	roles := tenantRoles(r)
	if role, err := tenantdomain.ParseOrganizationRole(string(access.Role)); err == nil {
		roles = append(roles, "organization:"+string(role))
	}
	basePath := "/o/" + url.PathEscape(access.Organization.Slug) + "/plugins/" + name + "/"
	h.proxyPlugin(w, r, pluginMount{name: name, basePath: basePath, segments: 4, scope: pluginsdk.ScopeTenant, host: pluginsdk.RouteHostTenant, access: pluginsdk.RouteAccessMember, roles: roles, shell: shellOrganization, organization: access, identity: func(header http.Header) {
		header.Set(pluginsdk.HeaderTenantID, actor.TenantID)
		header.Set(pluginsdk.HeaderUserID, actor.UserID)
		header.Set(pluginsdk.HeaderOrganizationID, access.Organization.ID)
	}})
}

// principalPluginProxy forwards a request under /me/plugins/{plugin}/ to the
// principal routes of a platform plugin, for any signed-in principal, with or
// without a tenant. Only platform staff who may use plugins hold a role there,
// where the platform plugin console is mounted: in standalone mode.
func (h *handler) principalPluginProxy(w http.ResponseWriter, r *http.Request) {
	name, identity := r.PathValue("plugin"), identityFromRequest(r)
	roles := h.platformPluginRoles(r)
	h.proxyPlugin(w, r, pluginMount{name: name, basePath: "/me/plugins/" + name + "/", segments: 3, scope: pluginsdk.ScopePlatform, host: pluginsdk.RouteHostBase, access: pluginsdk.RouteAccessPrincipal, roles: roles, shell: shellPrincipal, identity: func(header http.Header) {
		header.Set(pluginsdk.HeaderPrincipalID, identity.PrincipalID)
	}})
}

// platformPluginProxy forwards a request under /platform/plugins/{plugin}/
// to the admin routes of a platform plugin, for platform staff who may use
// plugins. The plugin sees them as the platform administrator, its only
// platform role. It names no tenant or user, even for staff who own a tenant.
func (h *handler) platformPluginProxy(w http.ResponseWriter, r *http.Request) {
	name, actor := r.PathValue("plugin"), h.platformActor(r)
	h.proxyPlugin(w, r, pluginMount{name: name, basePath: "/platform/plugins/" + name + "/", segments: 3, scope: pluginsdk.ScopePlatform, host: pluginsdk.RouteHostBase, access: pluginsdk.RouteAccessAdmin, roles: []string{pluginsdk.RolePlatformAdmin}, shell: shellPlatform, identity: func(header http.Header) {
		header.Set(pluginsdk.HeaderPrincipalID, actor.PrincipalID)
		header.Set(pluginsdk.HeaderPlatformRole, pluginsdk.RolePlatformAdmin)
	}})
}

// tenantRoles is the tenant role of the user asking, or none when the stored
// value is not a tenant role: plugin permissions fail closed, unlike
// actorFromRequest.
func tenantRoles(r *http.Request) []string {
	role, err := tenantdomain.ParseTenantRole(identityFromRequest(r).TenantRole)
	if err != nil {
		return nil
	}
	return []string{"tenant:" + string(role)}
}

// grantedPermissions are, sorted, the declared permission keys of plugin
// granted to one of roles that the declaration also grants it to by default:
// the stored grants of a replica on another manifest never widen those of
// the serving process, which declared is.
func (h *handler) grantedPermissions(ctx context.Context, plugin string, roles []string, declared []pluginsdk.Permission) ([]string, error) {
	if h.pluginGrants == nil || len(roles) == 0 {
		return nil, nil
	}
	granted, err := h.pluginGrants.Granted(ctx, plugin, roles)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, permission := range declared {
		if slices.ContainsFunc(granted[permission.Key], func(role string) bool { return slices.Contains(permission.DefaultRoles, role) }) {
			keys = append(keys, permission.Key)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

// proxyPlugin forwards a request under a mount to the plugin UI. It runs
// after authentication and the access check, inside every global middleware.
// The client's credentials never reach the plugin: the host states who is
// asking through its own headers.
func (h *handler) proxyPlugin(w http.ResponseWriter, r *http.Request, mount pluginMount) {
	name := mount.name
	// The body is read first so an oversized one is refused before the
	// plugin is resolved, which may restart it, or sees anything.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.Header().Set("Cache-Control", "no-store")
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, http.StatusText(http.StatusRequestEntityTooLarge), http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	// A tenant plugin serves the tenants that enabled it only: any other is
	// the 404 of an unknown plugin, before its process is reached or started.
	if mount.scope == pluginsdk.ScopeTenant {
		enabled, err := h.pluginEnabled(r.Context(), tenantFromRequest(r).ID, name)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin activation", "plugin", name, "error", err)
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if !enabled {
			h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
			return
		}
	}
	target, err := h.plugins.UITarget(r.Context(), name, mount.scope)
	switch {
	case errors.Is(err, ErrPluginNotFound):
		h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
		return
	case err != nil:
		if !errors.Is(err, ErrPluginUnavailable) {
			h.logger.ErrorContext(r.Context(), "resolve plugin UI", "plugin", name, "error", err)
		}
		h.pluginNotice(w, r, http.StatusServiceUnavailable, pluginUnavailablePage(), pluginUnavailableMain())
		return
	}
	upstreamPath, escapedUpstreamPath, err := pluginRequestPath(r.URL, mount.segments)
	if err != nil {
		http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
		return
	}
	// The check reads the path once decoded, which the plugin must read the
	// same way: a dot or empty segment, or a segment still escaped, could
	// lead it to another path than the one checked.
	// The live process must still declare the prefix the mount comes from,
	// anonymous, and the path must be anonymous for it.
	// A signed-in mount serves the routes of its access level only: the most
	// specific live route covering the path decides, and its permission must
	// be granted to a role the visitor holds, read again on every request.
	var permissions []string
	var route pluginsdk.Route
	if mount.public {
		if ambiguousPath(upstreamPath, escapedUpstreamPath) || !declaresAnonymous(target.Routes, mount.host, mount.prefix) || !publicAllowed(target.Routes, mount.host, upstreamPath, mount.exactRoot) {
			h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
			return
		}
		route, _ = matchRoute(target.Routes, mount.host, upstreamPath, mount.exactRoot)
	} else {
		// A router that keeps an escaped slash inside its segment may
		// dispatch to a parent route of other permission: both readings must
		// match the same route.
		var ok bool
		route, ok = matchRoute(target.Routes, mount.host, upstreamPath, false)
		dispatched, _ := matchRoute(target.Routes, mount.host, routerPath(upstreamPath, escapedUpstreamPath), false)
		if resplittablePath(upstreamPath) || !ok || dispatched != route || route.Access != mount.access {
			h.pluginNotice(w, r, http.StatusNotFound, notFoundPage(), notFoundMain())
			return
		}
		if permissions, err = h.grantedPermissions(r.Context(), name, mount.roles, target.Permissions); err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin grants", "plugin", name, "error", err)
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if route.Permission != "" && !slices.Contains(permissions, route.Permission) {
			h.pluginNotice(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
			return
		}
	}
	// A form of a framed page may lead to a declared origin through a
	// redirect, which the browser checks against the form-action of the
	// document holding the form: those pages extend it. A boosted navigation
	// swaps a page into the document it starts from, which keeps its policy,
	// so they are reached by a full navigation, and their frame leaves them
	// the same way. A full document keeps the shared policy, since the host
	// does not control how it is left.
	extendsFormAction := len(target.RedirectOrigins) > 0 && !route.FullDocument
	if extendsFormAction && r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("HX-Boosted"), "true") {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("HX-Redirect", r.URL.RequestURI())
		w.WriteHeader(http.StatusOK)
		return
	}
	basePath := mount.basePath
	requestID, _ := r.Context().Value(requestIDKey).(string)
	upstream := "127.0.0.1:" + strconv.FormatUint(uint64(target.Port), 10)
	proxy := &httputil.ReverseProxy{
		Transport: h.pluginTransport,
		Rewrite: func(proxied *httputil.ProxyRequest) {
			out := proxied.Out
			out.URL.Scheme, out.URL.Host, out.Host = "http", upstream, upstream
			out.URL.Path, out.URL.RawPath = upstreamPath, escapedUpstreamPath
			out.URL.RawQuery = r.URL.RawQuery
			for header := range out.Header {
				// delete, not Del: Del canonicalizes the key and would miss a
				// field stored under another spelling.
				if strings.HasPrefix(http.CanonicalHeaderKey(header), http.CanonicalHeaderKey(pluginsdk.HeaderPrefix)) {
					delete(out.Header, header)
				}
			}
			out.Header.Del("Cookie")
			out.Header.Del("Authorization")
			out.Header.Del("Proxy-Authorization")
			mount.identity(out.Header)
			if len(permissions) > 0 {
				out.Header.Set(pluginsdk.HeaderPermissions, strings.Join(permissions, ","))
			}
			out.Header.Set(pluginsdk.HeaderLocale, lang(r.Context()))
			out.Header.Set(pluginsdk.HeaderBasePath, basePath)
			out.Header.Set(pluginsdk.HeaderRequestID, requestID)
			out.Header.Set(pluginsdk.HeaderSourceURL, h.sourceURL)
			out.Header.Set(pluginsdk.HeaderTheme, themeFromContext(r.Context()))
			out.Header.Set(pluginsdk.HeaderToken, target.Token)
			// On a route the host may frame, the plugin answers in full, in
			// an encoding the host decodes, without a range or a 304 that
			// would describe its content instead of the framed page. A route
			// marked FullDocument keeps them all.
			if !route.FullDocument {
				if acceptsGzip(out.Header.Values("Accept-Encoding")) {
					out.Header.Set("Accept-Encoding", "gzip")
				} else {
					out.Header.Set("Accept-Encoding", "identity")
				}
				out.Header.Del("Range")
				out.Header.Del("If-Range")
				// Only a read gets a 304; a write keeps its preconditions,
				// such as If-None-Match: * on a create.
				if r.Method == http.MethodGet || r.Method == http.MethodHead {
					out.Header.Del("If-None-Match")
					out.Header.Del("If-Modified-Since")
				}
			}
			// Trailers of the client request would carry fields past this
			// filter; an empty body is sent without chunking, which carries
			// them.
			out.Trailer = nil
			out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
			if len(body) == 0 {
				out.Body = http.NoBody
			}
			out.TransferEncoding = nil
		},
		ModifyResponse: func(response *http.Response) error {
			cacheControl := strings.Join(response.Header.Values("Cache-Control"), ", ")
			for _, header := range pluginResponseHeaders {
				response.Header.Del(header)
			}
			// Trailers would carry fields past this filter after the body.
			response.Trailer = nil
			response.Header.Del("Trailer")
			response.Body = &withoutTrailers{ReadCloser: response.Body, response: response}
			// Console pages are private: no cache may keep one. A public page
			// keeps the plugin's choice, no-store by default, and varies with
			// HX-Request, which selects the document or the fragment.
			switch {
			case !mount.public || cacheControl == "":
				response.Header.Set("Cache-Control", "no-store")
			default:
				response.Header.Set("Cache-Control", cacheControl)
			}
			for header := range response.Header {
				if strings.HasPrefix(http.CanonicalHeaderKey(header), http.CanonicalHeaderKey(pluginsdk.HeaderPrefix)) {
					delete(response.Header, header)
				}
			}
			if location := response.Header.Get("Location"); location != "" {
				confined, ok := confinePluginLocation(location, response.Request.URL, basePath, target.RedirectOrigins)
				if !ok {
					return fmt.Errorf("%w: %q", errPluginLocation, location)
				}
				response.Header.Set("Location", confined)
			}
			for _, header := range pluginNavigationHeaders {
				value := response.Header.Get(header)
				if value == "" || (value == "false" && pluginHistoryHeaders[header]) {
					continue
				}
				// Only HX-Redirect navigates the window: HX-Location fetches its
				// target and the history headers stay on the page origin.
				var origins []string
				if header == "HX-Redirect" {
					origins = target.RedirectOrigins
				}
				if confined, ok := confinePluginNavigation(value, response.Request.URL, basePath, origins); ok {
					response.Header.Set(header, confined)
				} else {
					response.Header.Del(header)
				}
			}
			// A route that is not a full document answers the content of the
			// page, which the host renders in the frame of the mount.
			framed := false
			if !route.FullDocument {
				framed, _ = pluginPageAnswer(response)
				if err := h.renderPluginPage(r, response, pluginPageView{Title: cmp.Or(target.DisplayName, name), Shell: mount.shell, Organization: mount.organization, FullNavigation: extendsFormAction}); err != nil {
					return err
				}
			}
			// Only a page in the frame extends the policy: an answer the host
			// relays as is, such as HTML in another charset, and the host
			// error pages keep the shared one.
			if extendsFormAction && framed {
				w.Header().Set("Content-Security-Policy", contentSecurityPolicy(append(slices.Clone(h.formActionOrigins), target.RedirectOrigins...)))
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			h.logger.WarnContext(r.Context(), "plugin UI request failed", "plugin", name, "error", err)
			h.pluginNotice(w, r, http.StatusBadGateway, pluginUpstreamPage(), pluginUpstreamMain())
		},
	}
	proxy.ServeHTTP(w, r)
}

// pluginRow is one plugin on the Plugins page, with its texts resolved,
// whether the tenant enabled it, and the link to its console, empty when it
// is off or the viewer is granted none.
type pluginRow struct {
	Name, Version, Title, Description string
	HasUI, Enabled                    bool
	Link                              ui.PluginLink
}

// requirePluginPermission is requirePermission for the plugin pages, whose
// refusal is a plugin notice like their other failures.
func (h *handler) requirePluginPermission(next http.HandlerFunc) http.HandlerFunc {
	return h.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !actorFromRequest(r).TenantRole.Permits(tenantdomain.PermissionManagePlugins) {
			h.pluginNotice(w, r, http.StatusForbidden, forbiddenAdminPage(), forbiddenAdminMain())
			return
		}
		next(w, r)
	})
}

// pluginNotice answers a refused or failed plugin request with a host
// notice. A plugin document carries its own head, without the console.js
// handler that swaps a boosted 4xx or 5xx notice, so a boosted GET is also
// told to load the same URL as a full page: htmx follows HX-Redirect whatever
// the status. Other HTMX requests, such as a plugin's polling, keep htmx's
// handling. The fragment and the document share the URL, so neither is
// stored.
func (h *handler) pluginNotice(w http.ResponseWriter, r *http.Request, status int, page, fragment templ.Component) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "HX-Request")
	if r.Method == http.MethodGet && isHTMX(r) && strings.EqualFold(r.Header.Get("HX-Boosted"), "true") {
		w.Header().Set("HX-Redirect", r.URL.RequestURI())
	}
	h.renderPageOrFragment(w, r, status, page, fragment)
}

// pluginConsoleLinks maps each plugin with a console page the visitor is
// granted to its link under mount. A plugin whose grants cannot be read gets
// no link.
func (h *handler) pluginConsoleLinks(r *http.Request, plugins []PluginInfo, mount string, host pluginsdk.RouteHost, roles []string) map[string]ui.PluginLink {
	links := map[string]ui.PluginLink{}
	for _, plugin := range plugins {
		if !plugin.HasUI {
			continue
		}
		granted, err := h.grantedPermissions(r.Context(), plugin.Name, roles, plugin.Manifest.Permissions)
		if err != nil {
			h.logger.ErrorContext(r.Context(), "read plugin grants", "plugin", plugin.Name, "error", err)
			continue
		}
		if path, route := pluginConsolePath(plugin, mount+plugin.Name, host, granted); path != "" {
			links[plugin.Name] = ui.PluginLink{Href: path, Full: route.FullDocument || len(plugin.Manifest.RedirectOrigins) > 0}
		}
	}
	return links
}

// pluginConsolePath is the link to the console of plugin under mount, such
// as /plugins/example: its shortest admin route on host whose permission is
// granted, with that route, or "" when there is none, since the console
// serves nothing else.
func pluginConsolePath(plugin PluginInfo, mount string, host pluginsdk.RouteHost, granted []string) (string, pluginsdk.Route) {
	var shortest pluginsdk.Route
	for _, route := range plugin.Manifest.Routes {
		if route.Host == host && route.Access == pluginsdk.RouteAccessAdmin && slices.Contains(granted, route.Permission) && (shortest.Prefix == "" || len(route.Prefix) < len(shortest.Prefix)) {
			shortest = route
		}
	}
	switch shortest.Prefix {
	case "":
		return "", shortest
	case "/":
		return mount + "/", shortest
	default:
		return mount + shortest.Prefix, shortest
	}
}

// routeHostKey is the message key naming a route host.
func routeHostKey(host pluginsdk.RouteHost) string {
	if host == pluginsdk.RouteHostBase {
		return "platform.plugins.host_base"
	}
	return "platform.plugins.host_tenant"
}

// deliveryReasonKey is the message key naming why an event was not
// delivered.
func deliveryReasonKey(reason string) string {
	switch reason {
	case "timeout":
		return "platform.plugins.delivery.reason_timeout"
	case "unavailable":
		return "platform.plugins.delivery.reason_unavailable"
	}
	return "platform.plugins.delivery.reason_failed"
}

// routeAccessKey is the message key naming a route access.
func routeAccessKey(access pluginsdk.RouteAccess) string {
	switch access {
	case pluginsdk.RouteAccessAnonymous:
		return "platform.plugins.access_anonymous"
	case pluginsdk.RouteAccessPrincipal:
		return "platform.plugins.access_principal"
	case pluginsdk.RouteAccessMember:
		return "platform.plugins.access_member"
	}
	return "platform.plugins.access_admin"
}

// pluginTitle is the display name the plugin describes itself with, or its
// name. A plugin ships its own catalogs, so the host translates no plugin
// text; templ escapes it like any value.
func pluginTitle(plugin PluginInfo) string {
	if plugin.DisplayName != "" {
		return plugin.DisplayName
	}
	return plugin.Name
}

// pluginRequestPath is the request path below the first mount segments, such
// as /plugins/{plugin}, decoded and escaped. The mount is removed by segment
// from the escaped form: the plugin name may itself be escaped, and the
// remainder keeps its escaped segments.
func pluginRequestPath(requestURL *url.URL, mount int) (string, string, error) {
	// Any mount segment may be escaped, so they are skipped by position, not
	// matched.
	segments := strings.SplitN(strings.TrimPrefix(requestURL.EscapedPath(), "/"), "/", mount+1)
	if len(segments) <= mount {
		return "/", "", nil
	}
	escaped := "/" + segments[mount]
	decoded, err := url.PathUnescape(escaped)
	if err != nil {
		return "", "", err
	}
	return decoded, escaped, nil
}

// ambiguousPath reports a path the plugin could split otherwise than the
// host checks it: an escaped slash or backslash in the escaped form, which a
// plugin router keeps inside one segment, or a resplittable path.
func ambiguousPath(path, escaped string) bool {
	if lower := strings.ToLower(escaped); strings.Contains(lower, "%2f") || strings.Contains(lower, "%5c") {
		return true
	}
	return resplittablePath(path)
}

// resplittablePath reports a decoded path a plugin could split into finer
// segments than the host matches: a dot or empty segment, which a router may
// clean, or a segment still escaped or holding a backslash, which it may
// decode again. A trailing slash is kept.
func resplittablePath(path string) bool {
	if escapedOctet.MatchString(path) || strings.Contains(path, "\\") {
		return true
	}
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for index, segment := range segments {
		if segment == "." || segment == ".." || segment == "" && index < len(segments)-1 {
			return true
		}
	}
	return false
}

// routerPath is the path as a router that splits the escaped path reads it,
// such as ServeMux: a segment holding an escaped slash or backslash stays
// escaped, so it matches no route prefix.
func routerPath(path, escaped string) string {
	if escaped == "" {
		return path
	}
	segments := strings.Split(escaped, "/")
	for index, segment := range segments {
		if decoded, err := url.PathUnescape(segment); err == nil && !strings.ContainsAny(decoded, "/\\") {
			segments[index] = decoded
		}
	}
	return strings.Join(segments, "/")
}

// declaredOrigin reports whether target is an https URL on one of origins,
// bare https origins whose host is a lower-case name: the host is compared
// without ASCII case, and the port by its number, 443 when missing. A host
// with another byte is refused: Unicode case mapping folds some letters, such
// as U+0130, onto ASCII ones, which the browser maps to another domain.
func declaredOrigin(target *url.URL, origins []string) bool {
	if target.Scheme != "https" || target.Host == "" || strings.ContainsFunc(target.Host, func(r rune) bool { return r >= utf8.RuneSelf || r == '%' }) {
		return false
	}
	port, err := strconv.Atoi(cmp.Or(target.Port(), "443"))
	if err != nil {
		return false
	}
	for _, origin := range origins {
		declared, err := url.Parse(origin)
		if err == nil && declared.Hostname() == strings.ToLower(target.Hostname()) && cmp.Or(declared.Port(), "443") == strconv.Itoa(port) {
			return true
		}
	}
	return false
}

// confinePluginNavigation confines an HTMX navigation header. HX-Location
// may also be a JSON object whose path field is the target.
func confinePluginNavigation(value string, request *url.URL, basePath string, origins []string) (string, bool) {
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		return confinePluginLocation(value, request, basePath, origins)
	}
	var object map[string]any
	if err := json.Unmarshal([]byte(value), &object); err != nil {
		return "", false
	}
	target, ok := object["path"].(string)
	if !ok {
		return "", false
	}
	if object["path"], ok = confinePluginLocation(target, request, basePath, origins); !ok {
		return "", false
	}
	encoded, err := json.Marshal(object)
	return string(encoded), err == nil
}

// confinePluginLocation maps a redirect target of the plugin, resolved
// against the upstream request path, under the plugin base path, keeping its
// escaped segments. An https target on one of origins, which the plugin
// declared, is kept as it is. A target on another origin, or with a dot
// segment left after resolution (such as an escaped one), is refused.
func confinePluginLocation(location string, request *url.URL, basePath string, origins []string) (string, bool) {
	target, err := url.Parse(location)
	if err != nil || target.User != nil || target.Opaque != "" {
		return "", false
	}
	// An absolute target on the plugin's own loopback origin is a plugin
	// path; any other origin is refused.
	if target.Scheme != "" || target.Host != "" {
		if declaredOrigin(target, origins) {
			return target.String(), true
		}
		if target.Scheme != request.Scheme || target.Host != request.Host {
			return "", false
		}
		target.Scheme, target.Host = "", ""
		if target.Path == "" {
			target.Path = "/"
		}
	}
	// The base keeps the escaped form of the upstream path, so a relative
	// target keeps its escaped segments too.
	resolved := (&url.URL{Path: request.Path, RawPath: request.RawPath, RawQuery: request.RawQuery, ForceQuery: request.ForceQuery}).ResolveReference(target)
	for _, segment := range strings.Split(resolved.Path, "/") {
		if segment == "." || segment == ".." {
			return "", false
		}
	}
	prefix := strings.TrimSuffix(basePath, "/")
	escaped := resolved.EscapedPath()
	resolved.Path, resolved.RawPath = prefix+resolved.Path, prefix+escaped
	// Under the root mount a path starting with // would read as another
	// host.
	if strings.HasPrefix(resolved.Path, "//") || strings.HasPrefix(resolved.Path, "/\\") {
		return "", false
	}
	return resolved.String(), true
}

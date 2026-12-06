package httpadapter

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

// pluginShell is the console shell a plugin page is rendered in.
type pluginShell int

const (
	shellPublic pluginShell = iota
	shellTenantConsole
	shellOrganization
	shellPrincipal
	shellPlatform
)

// maxPluginPage bounds the content of a plugin page the host renders in its
// shell, which it reads whole.
const maxPluginPage = 4 << 20

var errPluginPage = errors.New("plugin page not rendered")

// pluginPageView is a plugin page in a console shell: the plugin content, the
// shell it belongs to, and the organization an organization shell shows.
type pluginPageView struct {
	Title        string
	Shell        pluginShell
	Organization tenantdomain.OrganizationAccess
	Content      string
	// FullNavigation turns boosting off in the shell, so leaving the page
	// loads the next one with its own policy.
	FullNavigation bool
}

// renderPluginPage replaces a plugin page, an inline HTML answer in UTF-8 of
// a status carrying a whole body, with the host page around it: the whole
// document, or the fragment of an HX-Request, keeping the plugin status. A
// HEAD of such a page gets the headers of the framed one, and a partial page
// is refused, since its range would not describe the framed one. Any other
// answer, such as a redirect, a bodiless answer, an attachment, HTML in
// another charset or an asset, ranges included, streams unchanged.
func (h *handler) renderPluginPage(r *http.Request, response *http.Response, view pluginPageView) error {
	page, partial := pluginPageAnswer(response)
	if partial {
		return fmt.Errorf("%w: a partial page", errPluginPage)
	}
	if !page {
		return nil
	}
	body := response.Body
	switch encoding := strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding"))); encoding {
	case "", "identity":
	case "gzip", "x-gzip":
		if r.Method != http.MethodHead {
			decoded, err := gzip.NewReader(response.Body)
			if err != nil {
				return fmt.Errorf("%w: %w", errPluginPage, err)
			}
			body = decoded
		}
	default:
		return fmt.Errorf("%w: encoded as %q", errPluginPage, encoding)
	}
	// The headers describe the plugin content, not the page the host sends.
	for _, header := range []string{"Content-Length", "Content-Encoding", "Accept-Ranges", "ETag", "Last-Modified", "Content-Digest", "Repr-Digest", "Digest"} {
		response.Header.Del(header)
	}
	response.Header.Set("Content-Type", "text/html; charset=utf-8")
	if r.Method == http.MethodHead {
		response.ContentLength = -1
		return nil
	}
	content, err := io.ReadAll(io.LimitReader(body, maxPluginPage+1))
	_ = response.Body.Close()
	if err != nil {
		return fmt.Errorf("%w: %w", errPluginPage, err)
	}
	if len(content) > maxPluginPage {
		return fmt.Errorf("%w: above %d bytes", errPluginPage, maxPluginPage)
	}
	view.Content = string(content)
	document, fragment := h.pluginFrame(r, view)
	component := document
	if isHTMX(r) {
		component = fragment
	}
	var framed bytes.Buffer
	if err := component.Render(ui.WithSourceURL(r.Context(), h.sourceURL), &framed); err != nil {
		return fmt.Errorf("%w: %w", errPluginPage, err)
	}
	response.Body, response.ContentLength = io.NopCloser(&framed), int64(framed.Len())
	response.Header.Set("Content-Length", strconv.Itoa(framed.Len()))
	return nil
}

// pluginPageAnswer reports whether an answer is a page the host frames, an
// inline HTML answer, in UTF-8 when it names a charset, of a status carrying
// a whole body, or a partial answer of such a page.
func pluginPageAnswer(response *http.Response) (page, partial bool) {
	mediaType, parameters, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if charset, declared := parameters["charset"]; mediaType != "text/html" || declared && !strings.EqualFold(charset, "utf-8") {
		return false, false
	}
	if disposition, _, err := mime.ParseMediaType(response.Header.Get("Content-Disposition")); err == nil && disposition != "inline" {
		return false, false
	}
	switch code := response.StatusCode; {
	case code == http.StatusPartialContent:
		return false, true
	case code < http.StatusOK, code == http.StatusNoContent, code == http.StatusResetContent,
		code >= http.StatusMultipleChoices && code < http.StatusBadRequest:
		return false, false
	}
	return true, false
}

// acceptsGzip reports whether an Accept-Encoding header accepts gzip: its
// quality when gzip is listed, else the quality of the wildcard.
func acceptsGzip(values []string) bool {
	gzipQuality, wildcardQuality := -1.0, -1.0
	for _, value := range values {
		for item := range strings.SplitSeq(value, ",") {
			coding, parameters, _ := strings.Cut(item, ";")
			quality, valid := 1.0, true
			for parameter := range strings.SplitSeq(parameters, ";") {
				name, weight, _ := strings.Cut(parameter, "=")
				if strings.EqualFold(strings.TrimSpace(name), "q") {
					parsed, err := strconv.ParseFloat(strings.TrimSpace(weight), 64)
					quality, valid = parsed, err == nil
				}
			}
			if !valid {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(coding)) {
			case "gzip", "x-gzip":
				gzipQuality = max(gzipQuality, quality)
			case "*":
				wildcardQuality = max(wildcardQuality, quality)
			}
		}
	}
	if gzipQuality >= 0 {
		return gzipQuality > 0
	}
	return wildcardQuality > 0
}

// pluginFrame is the document and the fragment of a plugin page in the
// console shell of its mount.
func (h *handler) pluginFrame(r *http.Request, view pluginPageView) (page, fragment templ.Component) {
	body := templ.Raw(view.Content)
	var frame templ.Component
	switch view.Shell {
	case shellTenantConsole:
		frame = pluginUserFrame(h.userShell(r, "plugins", view.Title, ui.Crumb{Label: t(r.Context(), "nav.group.workspace")}, ui.Crumb{Label: t(r.Context(), "nav.plugins"), Href: "/admin/plugins"}, ui.Crumb{Label: view.Title}), body)
	case shellOrganization:
		org := shellOrg(view.Organization, h.teamConsole != nil)
		r = r.WithContext(context.WithValue(r.Context(), organizationAccessKey, view.Organization))
		frame = pluginUserFrame(h.userShell(r, "plugin", view.Title, ui.Crumb{Label: org.Name, Href: org.Href()}, ui.Crumb{Label: view.Title}), body)
	case shellPrincipal:
		frame = pluginUserFrame(h.userShell(r, "plugin", view.Title, ui.Crumb{Label: view.Title}), body)
	case shellPlatform:
		frame = pluginPlatformFrame(h.platformShell(r, "plugins", view.Title, ui.Crumb{Label: t(r.Context(), "nav.plugins"), Href: "/platform/plugins"}, ui.Crumb{Label: view.Title}), body)
	default:
		frame = pluginPublicFrame(body)
	}
	return pluginDocument(view.Title, view.FullNavigation, frame), pluginFragment(view.Title, view.FullNavigation, frame)
}

// onBaseHost reports whether r reached the base host.
func (h *handler) onBaseHost(r *http.Request) bool {
	hostname, err := normalizeRequestHostname(r.Host)
	return err == nil && hostname == h.baseHostname
}

// userPluginNavigation fills the plugin entries of a user shell: on the base
// host those of the principal pages, and for the tenant of the request, the
// selected one on the base host, those of the tenant console for a viewer
// who manages plugins and the member entries of each organization of
// accesses, both mounts being served on either host, for the plugins the
// tenant enabled.
func (h *handler) userPluginNavigation(r *http.Request, s *ui.Shell, accesses []tenantdomain.OrganizationAccess) {
	if h.plugins == nil {
		return
	}
	if h.onBaseHost(r) {
		s.Plugins = h.principalPluginNavigation(r)
		if identityFromRequest(r).TenantID == "" {
			return
		}
	}
	// The tenant entries lead to the plugins the tenant enabled only.
	enabled, err := h.enabledPlugins(r.Context(), tenantFromRequest(r).ID)
	if err != nil {
		h.logger.ErrorContext(r.Context(), "read plugin activation", "error", err)
		return
	}
	navigation := pluginNavigator{h: h, r: r, plugins: h.plugins.List(), grants: map[string][]string{}, enabled: enabled}
	if s.Can.ManagePlugins {
		s.Plugins = append(s.Plugins, navigation.links(pluginsdk.ScopeTenant, pluginsdk.RouteHostTenant, pluginsdk.RouteAccessAdmin, tenantRoles(r), "/plugins/")...)
	}
	for _, access := range accesses {
		roles := tenantRoles(r)
		if role, err := tenantdomain.ParseOrganizationRole(string(access.Role)); err == nil {
			roles = append(roles, "organization:"+string(role))
		}
		if links := navigation.links(pluginsdk.ScopeTenant, pluginsdk.RouteHostTenant, pluginsdk.RouteAccessMember, roles, "/o/"+url.PathEscape(access.Organization.Slug)+"/plugins/"); len(links) > 0 {
			s.OrgPlugins = append(s.OrgPlugins, ui.PluginGroup{Label: access.Organization.Name, Links: links})
		}
	}
}

// platformPluginRoles are the plugin roles of the principal asking on the
// base host: the platform administrator role for staff who may use plugins,
// where the platform plugin console is mounted, none otherwise.
func (h *handler) platformPluginRoles(r *http.Request) []string {
	if h.platformPluginsConsole && h.platformCan(r, platformdomain.PermissionPluginsUse) {
		return []string{pluginsdk.RolePlatformAdmin}
	}
	return nil
}

// principalPluginNavigation is the plugin navigation of the principal pages
// on the base host, where only platform staff who may use plugins hold a
// role, in standalone mode.
func (h *handler) principalPluginNavigation(r *http.Request) []ui.PluginLink {
	if h.plugins == nil {
		return nil
	}
	roles := h.platformPluginRoles(r)
	navigation := pluginNavigator{h: h, r: r, plugins: h.plugins.List(), grants: map[string][]string{}}
	return navigation.links(pluginsdk.ScopePlatform, pluginsdk.RouteHostBase, pluginsdk.RouteAccessPrincipal, roles, "/me/plugins/")
}

// platformPluginNavigation is the plugin navigation of the platform console,
// mounted in standalone mode only, for staff who may use plugins.
func (h *handler) platformPluginNavigation(r *http.Request) []ui.PluginLink {
	if h.plugins == nil || len(h.platformPluginRoles(r)) == 0 {
		return nil
	}
	navigation := pluginNavigator{h: h, r: r, plugins: h.plugins.List(), grants: map[string][]string{}}
	return navigation.links(pluginsdk.ScopePlatform, pluginsdk.RouteHostBase, pluginsdk.RouteAccessAdmin, []string{pluginsdk.RolePlatformAdmin}, "/platform/plugins/")
}

// pluginNavigator resolves the plugin entries of one page, reading the grants
// of a plugin once per set of roles. enabled holds the tenant plugins the
// tenant of the page enabled; a tenant plugin outside it gets no entry.
type pluginNavigator struct {
	h       *handler
	r       *http.Request
	plugins []PluginInfo
	grants  map[string][]string
	enabled map[string]bool
}

// links lists the navigation entries of the plugins of scope that lead to a
// route of access on host the visitor is granted, with the entry permission
// when it names one, under mount. The entry of the current page is active. A
// link is a convenience: the proxy checks every request again on the live
// process. A plugin whose grants cannot be read gets no entry.
func (n *pluginNavigator) links(scope pluginsdk.Scope, host pluginsdk.RouteHost, access pluginsdk.RouteAccess, roles []string, mount string) []ui.PluginLink {
	ctx := n.r.Context()
	var links []ui.PluginLink
	for _, plugin := range n.plugins {
		if !plugin.HasUI || plugin.Manifest.Scope != scope || len(plugin.Manifest.Navigation) == 0 || (scope == pluginsdk.ScopeTenant && !n.enabled[plugin.Name]) {
			continue
		}
		key := plugin.Name + "\x00" + strings.Join(roles, ",")
		granted, read := n.grants[key]
		for _, entry := range plugin.Manifest.Navigation {
			route, ok := matchRoute(plugin.Manifest.Routes, host, entry.Path, false)
			if !ok || route.Access != access {
				continue
			}
			if !read {
				var err error
				if granted, err = n.h.grantedPermissions(ctx, plugin.Name, roles, plugin.Manifest.Permissions); err != nil {
					n.h.logger.ErrorContext(ctx, "read plugin grants", "plugin", plugin.Name, "error", err)
					break
				}
				n.grants[key], read = granted, true
			}
			if (route.Permission != "" && !slices.Contains(granted, route.Permission)) || (entry.Permission != "" && !slices.Contains(granted, entry.Permission)) {
				continue
			}
			href := mount + plugin.Name + entry.Path
			if entry.Path == "/" {
				href = mount + plugin.Name + "/"
			}
			links = append(links, ui.PluginLink{Label: navigationLabel(entry.Label, lang(ctx)), Href: href, Full: route.FullDocument || len(plugin.Manifest.RedirectOrigins) > 0})
		}
	}
	markCurrent(links, n.r.URL.EscapedPath())
	return links
}

// markCurrent marks the link of the current page: the longest one path
// equals or lies below by segment.
func markCurrent(links []ui.PluginLink, path string) {
	current := -1
	for index, link := range links {
		below := path == link.Href || strings.HasPrefix(path, strings.TrimSuffix(link.Href, "/")+"/")
		if below && (current < 0 || len(link.Href) > len(links[current].Href)) {
			current = index
		}
	}
	if current >= 0 {
		links[current].Active = true
	}
}

// navigationLabel is the label of the language tag, else of its base
// language, else the English one.
func navigationLabel(labels map[string]string, tag string) string {
	if label := labels[tag]; label != "" {
		return label
	}
	base, _, _ := strings.Cut(tag, "-")
	if label := labels[base]; label != "" {
		return label
	}
	return labels["en"]
}

// pluginLinkBoost loads a plugin page that needs its own document as a full
// page.
func pluginLinkBoost(link ui.PluginLink) templ.Attributes {
	if link.Full {
		return templ.Attributes{"hx-boost": "false"}
	}
	return nil
}

// boostValue is the hx-boost value of a document body.
func boostValue(boost bool) string {
	if boost {
		return "true"
	}
	return "false"
}

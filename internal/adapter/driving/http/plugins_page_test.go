package httpadapter

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

// htmlUpstream answers the content of a page, as a hosted route does.
func htmlUpstream(t *testing.T, respond func(http.ResponseWriter, *http.Request)) *pluginUpstream {
	t.Helper()
	return newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if respond != nil {
			respond(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<h1>Plugin `+r.URL.Path+`</h1>`)
	})
}

func TestHostedPluginPagesRenderInTheHostFrame(t *testing.T) {
	upstream := htmlUpstream(t, nil)
	auth, tenancy := ownerFakes()
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret", DisplayName: "Example plugin"}}
	handler := newPluginTestHandler(auth, tenancy, host)
	for _, fragment := range []bool{false, true} {
		response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/settings", nil, fragment))
		if response.Code != http.StatusOK {
			t.Fatalf("status %d", response.Code)
		}
		assertDocumentShape(t, response, fragment)
		body := response.Body.String()
		for _, want := range []string{
			"<title>Example plugin</title>", "<h1>Plugin /settings</h1>", `href="/admin/plugins"`, `action="/sign-out"`, "Source code", `action="/locale"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("fragment=%v: page lacks %q", fragment, want)
			}
		}
		if strings.Count(body, `id="main-content"`) != 1 || strings.Count(body, "<h1>Plugin") != 1 {
			t.Fatalf("fragment=%v: the plugin content is not framed once:\n%s", fragment, body)
		}
		if got := response.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) || response.Header().Get("Cache-Control") != "no-store" || response.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("headers: %v", response.Header())
		}
	}
	// HX-Request reaches the plugin unchanged; the host chooses the frame.
	if upstream.requests[0].Header.Get("HX-Request") != "" || upstream.requests[1].Header.Get("HX-Request") != "true" {
		t.Fatal("HX-Request was not passed through")
	}
}

func TestHostedPluginResponsesTheHostLeavesAlone(t *testing.T) {
	var respond func(http.ResponseWriter, *http.Request)
	upstream := htmlUpstream(t, func(w http.ResponseWriter, r *http.Request) { respond(w, r) })
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret"}})

	// A form error keeps its status, framed.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Digest", "sha-256=:AAAA:")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = io.WriteString(w, "<p>invalid</p>")
	}
	if response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/save", strings.NewReader("a=1"), false)); response.Code != http.StatusUnprocessableEntity || !strings.Contains(response.Body.String(), "<!doctype html>") || response.Header().Get("ETag") != "" || response.Header().Get("Content-Digest") != "" {
		t.Fatalf("422: %d %v", response.Code, response.Header())
	}
	// Assets, redirects, empty answers and HEAD stream unchanged.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css")
		_, _ = io.WriteString(w, "body{color:red}")
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/static/app.css", nil, false)); response.Body.String() != "body{color:red}" || response.Header().Get("Content-Type") != "text/css" || response.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("asset: %q %v", response.Body, response.Header())
	}
	respond = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		http.Redirect(w, r, "/done", http.StatusSeeOther)
	}
	if response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/save", nil, false)); response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/plugins/example/done" || strings.Contains(response.Body.String(), "<!doctype html>") {
		t.Fatalf("redirect: %d %v", response.Code, response.Header())
	}
	for _, code := range []int{http.StatusNoContent, http.StatusResetContent} {
		respond = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(code)
		}
		if response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/save", nil, false)); response.Code != code || response.Body.Len() != 0 {
			t.Fatalf("%d: %d %q", code, response.Code, response.Body)
		}
	}
	// A route the host may frame answers in full and unconditionally: no
	// range or validator of the client reaches it, an asset included.
	respond = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "", time.Unix(1, 0), strings.NewReader("0123456789"))
	}
	ranged := pluginRequest(http.MethodGet, "/plugins/example/static/clip", nil, false)
	ranged.Header.Set("Range", "bytes=2-5")
	ranged.Header.Set("If-None-Match", `"v1"`)
	ranged.Header.Set("If-Modified-Since", "Wed, 21 Oct 2099 07:28:00 GMT")
	if response := serve(handler, ranged); response.Code != http.StatusOK || response.Body.String() != "0123456789" {
		t.Fatalf("asset range: %d %v %q", response.Code, response.Header(), response.Body)
	}
	// A write keeps its preconditions.
	create := pluginRequest(http.MethodPut, "/plugins/example/items/a", strings.NewReader("x"), false)
	create.Header.Set("If-None-Match", "*")
	serve(handler, create)
	if got := upstream.requests[len(upstream.requests)-1].Header.Get("If-None-Match"); got != "*" {
		t.Fatalf("PUT If-None-Match = %q", got)
	}
	ranged = pluginRequest(http.MethodGet, "/plugins/example/static/clip", nil, false)
	ranged.Header.Set("Range", "bytes=2-5")
	ranged.Header.Set("If-None-Match", `"v1"`)
	ranged.Header.Set("If-Modified-Since", "Wed, 21 Oct 2099 07:28:00 GMT")
	serve(handler, ranged)
	for _, header := range []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since"} {
		if got := upstream.requests[len(upstream.requests)-1].Header.Get(header); got != "" {
			t.Fatalf("%s reached the plugin: %q", header, got)
		}
	}
	respond = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader("<p>page</p>"))
	}
	ranged = pluginRequest(http.MethodGet, "/plugins/example/page", nil, false)
	ranged.Header.Set("Range", "bytes=100-110")
	if response := serve(handler, ranged); response.Code != http.StatusOK || response.Header().Get("Accept-Ranges") != "" || !strings.Contains(response.Body.String(), "<!doctype html>") {
		t.Fatalf("page range: %d %v", response.Code, response.Header())
	}
	// A plugin that answers a range anyway is refused: its offsets would not
	// describe the framed page.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Range", "bytes 0-3/11")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, "<p>p")
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/page", nil, false)); response.Code != http.StatusBadGateway {
		t.Fatalf("partial page: %d", response.Code)
	}
	// HTML in another charset is relayed as the plugin labeled it; UTF-8
	// is framed whatever its spelling.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
		_, _ = w.Write([]byte("<p>caf\xe9</p>"))
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Body.String() != "<p>caf\xe9</p>" || response.Header().Get("Content-Type") != "text/html; charset=iso-8859-1" {
		t.Fatalf("latin-1 page: %q %v", response.Body, response.Header())
	}
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", `text/html; charset="UTF-8"`)
		_, _ = io.WriteString(w, "<p>café</p>")
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); !strings.Contains(response.Body.String(), "<!doctype html>") || !strings.Contains(response.Body.String(), "<p>café</p>") {
		t.Fatalf("UTF-8 page: %q", response.Body)
	}
	// HEAD of a page states the headers of the framed page, not those of
	// the plugin content.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Length", "11")
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Last-Modified", "Wed, 21 Oct 2015 07:28:00 GMT")
	}
	if response := serve(handler, pluginRequest(http.MethodHead, "/plugins/example/", nil, false)); response.Code != http.StatusOK || response.Body.Len() != 0 || response.Header().Get("Content-Length") == "11" || response.Header().Get("ETag") != "" || response.Header().Get("Last-Modified") != "" || response.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("HEAD: %d %v", response.Code, response.Header())
	}
	// An HTML attachment downloads as the plugin sent it.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Disposition", `attachment; filename="export.html"`)
		_, _ = io.WriteString(w, "<p>export</p>")
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/export", nil, false)); response.Body.String() != "<p>export</p>" {
		t.Fatalf("attachment: %q", response.Body)
	}
	// A page the host would buffer beyond its bound is a 502.
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, strings.Repeat("a", maxPluginPage+1))
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusBadGateway {
		t.Fatalf("oversized page: %d", response.Code)
	}
	// The plugin is offered gzip alone, when the client accepts it: the
	// host decodes a gzip page it frames, and an asset keeps its encoding
	// and validators.
	respond = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if strings.HasSuffix(r.URL.Path, ".css") {
			w.Header().Set("Content-Type", "text/css")
		}
		w.Header().Set("ETag", `"gz"`)
		switch offered := r.Header.Get("Accept-Encoding"); {
		case strings.Contains(offered, "br"):
			w.Header().Set("Content-Encoding", "br")
			_, _ = io.WriteString(w, "brotli")
		case strings.Contains(offered, "gzip"):
			w.Header().Set("Content-Encoding", "gzip")
			writer := gzip.NewWriter(w)
			_, _ = io.WriteString(writer, "<p>compressed</p>")
			_ = writer.Close()
		case offered == "identity":
			_, _ = io.WriteString(w, "<p>plain</p>")
		default:
			w.Header().Set("Content-Encoding", "br")
			_, _ = io.WriteString(w, "any coding")
		}
	}
	for offered, want := range map[string]string{
		"gzip, deflate, br, zstd": "<p>compressed</p>", "*": "<p>compressed</p>", "gzip;q=0.5": "<p>compressed</p>",
		"br, zstd": "<p>plain</p>", "gzip;q=0, br": "<p>plain</p>", "gzip;q=0, *;q=1": "<p>plain</p>", "*;q=1, gzip;q=0": "<p>plain</p>", "identity": "<p>plain</p>", "": "<p>plain</p>", "gzip;\tq=0": "<p>plain</p>", "gzip; foo=1; q=0": "<p>plain</p>",
	} {
		request := pluginRequest(http.MethodGet, "/plugins/example/", nil, false)
		request.Header.Set("Accept-Encoding", offered)
		if response := serve(handler, request); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), want) || response.Header().Get("Content-Encoding") != "" || response.Header().Get("ETag") != "" {
			t.Fatalf("Accept-Encoding %q: %d %v %q", offered, response.Code, response.Header(), response.Body)
		}
	}
	asset := pluginRequest(http.MethodGet, "/plugins/example/static/app.css", nil, false)
	asset.Header.Set("Accept-Encoding", "gzip, br")
	if response := serve(handler, asset); response.Header().Get("Content-Encoding") != "gzip" || response.Header().Get("ETag") != `"gz"` {
		t.Fatalf("compressed asset: %v", response.Header())
	}
	respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Encoding", "br")
		_, _ = io.WriteString(w, "binary")
	}
	if response := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, false)); response.Code != http.StatusBadGateway {
		t.Fatalf("brotli page: %d", response.Code)
	}
}

func TestFullDocumentRoutesStreamUnchanged(t *testing.T) {
	upstream := htmlUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<!doctype html><title>Showcase</title>")
	})
	routes := []pluginsdk.Route{
		{Prefix: "/", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAnonymous, FullDocument: true},
		{Prefix: "/help", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAnonymous},
	}
	handler, _ := newPublicPluginHandler(t, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret", DisplayName: "Site"}, plugins: []PluginInfo{
		{Name: "site", HasUI: true, Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform, Routes: routes}},
	}})
	for _, fragment := range []bool{false, true} {
		if response := serve(handler, publicRequest(http.MethodGet, "http://app.localhost:8080/", nil, fragment)); response.Body.String() != "<!doctype html><title>Showcase</title>" {
			t.Fatalf("fragment=%v: full document = %q", fragment, response.Body)
		}
	}
	// Ranges and validators reach a full-document route.
	ranged := publicRequest(http.MethodGet, "http://app.localhost:8080/", nil, false)
	ranged.Header.Set("Range", "bytes=0-1")
	ranged.Header.Set("If-None-Match", `"v1"`)
	ranged.Header.Set("Accept-Encoding", "br")
	serve(handler, ranged)
	if received := upstream.requests[len(upstream.requests)-1].Header; received.Get("Range") != "bytes=0-1" || received.Get("If-None-Match") != `"v1"` || received.Get("Accept-Encoding") != "br" {
		t.Fatalf("full-document request headers: %v", received)
	}
	// A hosted public page gets the public frame, which states no identity,
	// even to a signed-in visitor, and varies like any public page.
	request := publicRequest(http.MethodGet, "http://app.localhost:8080/help", nil, false)
	request.AddCookie(session())
	response := serve(handler, request)
	body := response.Body.String()
	if response.Code != http.StatusOK || strings.Count(body, "<!doctype html>") != 2 || !strings.Contains(body, "<title>Site</title>") || strings.Contains(body, `action="/sign-out"`) || strings.Contains(body, `href="/organizations"`) {
		t.Fatalf("public page: %d\n%s", response.Code, body)
	}
	if vary := strings.Join(response.Header().Values("Vary"), ","); !strings.Contains(vary, "HX-Request") || !strings.Contains(vary, "Accept-Language") {
		t.Fatalf("Vary = %q", vary)
	}
}

// sidebarGroup is the sidebar group labelled label, empty without one.
func sidebarGroup(body, label string) string {
	start := regexp.MustCompile(`data-sidebar="group-label"[^>]*>` + regexp.QuoteMeta(label) + `<`).FindStringIndex(body)
	if start == nil {
		return ""
	}
	rest := body[start[1]:]
	end := len(rest)
	for _, marker := range []string{`data-sidebar="group-label"`, `data-slot="sidebar-footer"`} {
		if index := strings.Index(rest, marker); index >= 0 && index < end {
			end = index
		}
	}
	return rest[:end]
}

// activeLink reports whether body links href as the current page.
func activeLink(body, href string) bool {
	return regexp.MustCompile(`<a href="` + regexp.QuoteMeta(href) + `"[^>]*aria-current="page"`).MatchString(body)
}

// navigationPlugins declare console, member, principal and platform links,
// each behind its route permission, some behind an entry permission too.
func navigationPlugins(port uint32) *fakePluginHost {
	label := func(en string) map[string]string { return map[string]string{"en": en, "fr": en + " FR"} }
	return &fakePluginHost{target: PluginTarget{Port: port, Token: "s3cret", DisplayName: "Billing"}, plugins: []PluginInfo{
		{Name: "billing", HasUI: true, Manifest: pluginsdk.Manifest{
			Scope: pluginsdk.ScopeTenant,
			Routes: []pluginsdk.Route{
				{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "billing.manage"},
				{Prefix: "/audit", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "billing.audit"},
				{Prefix: "/invoices", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessMember, Permission: "billing.read"},
			},
			Permissions: []pluginsdk.Permission{
				{Key: "billing.manage", DefaultRoles: allRoles}, {Key: "billing.audit", DefaultRoles: allRoles},
				{Key: "billing.read", DefaultRoles: allRoles}, {Key: "billing.export", DefaultRoles: allRoles},
			},
			Navigation: []pluginsdk.NavigationEntry{
				{Label: label("Billing"), Path: "/"},
				{Label: label("Audit"), Path: "/audit"},
				{Label: label("Export"), Path: "/", Permission: "billing.export"},
				{Label: label("Invoices"), Path: "/invoices"},
			},
		}},
		{Name: "site", HasUI: true, Manifest: pluginsdk.Manifest{
			Scope: pluginsdk.ScopePlatform,
			Routes: []pluginsdk.Route{
				{Prefix: "/", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAdmin, Permission: "site.manage"},
				{Prefix: "/account", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessPrincipal},
			},
			Permissions: []pluginsdk.Permission{{Key: "site.manage", DefaultRoles: []string{"admin:platform"}}},
			Navigation:  []pluginsdk.NavigationEntry{{Label: label("Site"), Path: "/"}, {Label: label("<b>Account</b>"), Path: "/account"}},
		}},
	}}
}

func TestPluginNavigationInTheTenantShells(t *testing.T) {
	upstream := htmlUpstream(t, nil)
	auth, tenancy := ownerFakes()
	tenancy.organizations = []tenantdomain.Organization{tenancy.resolveOrganization}
	grants := &fakePluginGrants{grants: map[string][]string{"tenant:owner": {"billing.manage"}, "organization:member": {"billing.read"}}}
	handler := newPluginGrantsHandler(auth, tenancy, navigationPlugins(upstream.port(t)), grants)
	organization := tenancy.resolveOrganization.Name
	for _, fragment := range []bool{false, true} {
		// The console lists the links the owner is granted, on host pages and
		// on the plugin pages it frames, where the current one is marked.
		for _, path := range []string{"/admin/plugins", "/account", "/plugins/billing/"} {
			body := serve(handler, pluginRequest(http.MethodGet, path, nil, fragment)).Body.String()
			console := sidebarGroup(body, "Plugins")
			if !strings.Contains(console, `href="/plugins/billing/"`) || activeLink(console, "/plugins/billing/") != (path == "/plugins/billing/") {
				t.Fatalf("fragment=%v %s: console links:\n%s", fragment, path, console)
			}
			for _, hidden := range []string{`href="/plugins/billing/audit"`, ">Export<", "/plugins/billing/invoices", ">Site<"} {
				if strings.Contains(console, hidden) {
					t.Fatalf("fragment=%v %s: shows %s", fragment, path, hidden)
				}
			}
			// Each organization shows the member links of its membership.
			members := sidebarGroup(body, organization)
			if !strings.Contains(members, `href="/o/main/plugins/billing/invoices"`) || strings.Contains(members, `href="/plugins/billing/"`) {
				t.Fatalf("fragment=%v %s: organization links:\n%s", fragment, path, members)
			}
		}
		framed := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/billing/invoices", nil, fragment)).Body.String()
		if !activeLink(sidebarGroup(framed, organization), "/o/main/plugins/billing/invoices") || !strings.Contains(framed, "<h1>Plugin /invoices</h1>") {
			t.Fatalf("fragment=%v: framed member page:\n%s", fragment, framed)
		}
	}
	// Grants are read for every page: granting the entry permission shows
	// its link on the next one.
	grants.set("tenant:owner", "billing.manage", "billing.export", "billing.audit", "billing.read")
	body := serve(handler, pluginRequest(http.MethodGet, "/admin/plugins", nil, false)).Body.String()
	console := sidebarGroup(body, "Plugins")
	if !strings.Contains(console, ">Export<") || !strings.Contains(console, `href="/plugins/billing/audit"`) {
		t.Fatalf("granted links missing:\n%s", console)
	}
	// A member page never shows in the console, granted or not.
	if strings.Contains(console, "/plugins/billing/invoices") {
		t.Fatalf("the console links a member page:\n%s", console)
	}
	// Labels follow the language, and a tenant member sees no console link.
	request := pluginRequest(http.MethodGet, "/account", nil, false)
	request.Header.Set("Accept-Language", "fr")
	if body := serve(handler, request).Body.String(); !strings.Contains(sidebarGroup(body, organization), "Invoices FR") {
		t.Fatalf("French label missing:\n%s", body)
	}
	// The base host serves both mounts for the selected tenant and links
	// them; without a selected tenant it links neither.
	for _, path := range []string{"/account", "/plugins/billing/", "/o/main/plugins/billing/invoices"} {
		body := serve(handler, platformRequest(http.MethodGet, path, nil, false)).Body.String()
		if !activeLink(body, path) && path != "/account" || !strings.Contains(sidebarGroup(body, "Plugins"), `href="/plugins/billing/"`) || !strings.Contains(sidebarGroup(body, organization), `href="/o/main/plugins/billing/invoices"`) || !strings.Contains(body, `href="/account/access"`) {
			t.Fatalf("base host %s: tenant links missing:\n%s", path, body)
		}
	}
	selected := auth.identity.TenantID
	auth.identity.TenantID = ""
	if body := serve(handler, platformRequest(http.MethodGet, "/account", nil, false)).Body.String(); strings.Contains(body, "plugins/billing/") {
		t.Fatalf("base host without a tenant links its plugins:\n%s", body)
	}
	auth.identity.TenantID = selected
	auth.identity.TenantRole = string(tenantdomain.TenantRoleMember)
	if body := serve(handler, pluginRequest(http.MethodGet, "/account", nil, false)).Body.String(); strings.Contains(body, `href="/plugins/billing/`) || !strings.Contains(sidebarGroup(body, organization), "/o/main/plugins/billing/invoices") {
		t.Fatalf("tenant member navigation:\n%s", body)
	}
}

func TestPluginNavigationInThePlatformShells(t *testing.T) {
	upstream := htmlUpstream(t, nil)
	auth, tenancy := defaultFakes()
	auth.identity = platformAdmin
	// Any organization read fails and logs: none may happen without a tenant.
	tenancy.listErr = errors.New("organization read")
	grants := &fakePluginGrants{grants: map[string][]string{"admin:platform": {"site.manage"}}}
	var logs bytes.Buffer
	options := pluginHandlerOptions(auth, tenancy, navigationPlugins(upstream.port(t)), grants, true)
	options.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	handler := NewHandler(options)
	// Without a tenant, no shell links the access page, which needs one.
	for _, fragment := range []bool{false, true} {
		for _, path := range []string{"/platform", "/platform/plugins", "/platform/plugins/site/"} {
			body := serve(handler, platformRequest(http.MethodGet, path, nil, fragment)).Body.String()
			nav := sidebarGroup(body, "Plugins")
			if !strings.Contains(nav, `href="/platform/plugins/site/"`) || activeLink(nav, "/platform/plugins/site/") != (path == "/platform/plugins/site/") || strings.Contains(body, "plugins/billing/") || strings.Contains(body, `href="/account/access"`) {
				t.Fatalf("fragment=%v %s: plugin navigation:\n%s", fragment, path, nav)
			}
		}
	}
	// The tenant selector and the base-host user shell carry the principal
	// links, escaped.
	for _, path := range []string{"/tenants", "/account"} {
		body := serve(handler, platformRequest(http.MethodGet, path, nil, false)).Body.String()
		if !strings.Contains(body, `href="/me/plugins/site/account"`) || !strings.Contains(body, "&lt;b&gt;Account&lt;/b&gt;") || strings.Contains(body, "/platform/plugins/site/") {
			t.Fatalf("%s: principal links:\n%s", path, body)
		}
	}
	// A principal page is framed in the user shell, which without a tenant
	// reads no organization.
	for _, fragment := range []bool{false, true} {
		response := serve(handler, platformRequest(http.MethodGet, "/me/plugins/site/account", nil, fragment))
		assertDocumentShape(t, response, fragment)
		framed := response.Body.String()
		if response.Code != http.StatusOK || !activeLink(sidebarGroup(framed, "Plugins"), "/me/plugins/site/account") || !strings.Contains(framed, "<h1>Plugin /account</h1>") || strings.Contains(framed, `"/account/access"`) {
			t.Fatalf("fragment=%v: framed principal page: %d\n%s", fragment, response.Code, framed)
		}
	}
	if response := serve(handler, platformRequest(http.MethodGet, "/search?q=ada", nil, true)); response.Code != http.StatusOK || strings.Contains(response.Body.String(), "cmdk-item") {
		t.Fatalf("search without a tenant: %d\n%s", response.Code, response.Body.String())
	}
	if strings.Contains(logs.String(), "organization read") {
		t.Fatalf("organizations read without a tenant:\n%s", logs.String())
	}
	// Without the platform role, or in managed mode, no platform link.
	auth.identity = authdomain.Identity{PrincipalID: "00000000-0000-0000-0000-000000000304"}
	if body := serve(handler, platformRequest(http.MethodGet, "/tenants", nil, false)).Body.String(); strings.Contains(body, "/platform/plugins/site/") || !strings.Contains(body, `href="/me/plugins/site/account"`) {
		t.Fatalf("principal without the platform role:\n%s", body)
	}
}

// A member page of an organization the viewer does not manage keeps the
// Organization group on the managed ones: the member organization only
// names the page.
func TestMemberPluginPageKeepsTheManagedOrganization(t *testing.T) {
	upstream := htmlUpstream(t, nil)
	auth, tenancy := defaultFakes()
	managed := tenantdomain.Organization{ID: "00000000-0000-0000-0000-000000000103", TenantID: httpTenantID, Slug: "ops", Name: "Ops", Status: tenantdomain.StatusActive}
	tenancy.organizations = []tenantdomain.Organization{managed, tenancy.resolveOrganization}
	tenancy.organizationRoles = map[string]tenantdomain.OrganizationRole{"ops": tenantdomain.OrganizationRoleAdmin}
	grants := &fakePluginGrants{grants: map[string][]string{"organization:member": {"billing.read"}}}
	handler := newPluginGrantsHandler(auth, tenancy, navigationPlugins(upstream.port(t)), grants)
	for _, fragment := range []bool{false, true} {
		response := serve(handler, pluginRequest(http.MethodGet, "/o/main/plugins/billing/invoices", nil, fragment))
		body := response.Body.String()
		if response.Code != http.StatusOK || !strings.Contains(body, `href="/o/ops/overview"`) || !activeLink(sidebarGroup(body, tenancy.resolveOrganization.Name), "/o/main/plugins/billing/invoices") {
			t.Fatalf("fragment=%v: %d\n%s", fragment, response.Code, body)
		}
		for _, hidden := range []string{`href="/o/main/overview"`, `href="/o/main/members"`, `href="/o/main/activity"`} {
			if strings.Contains(body, hidden) {
				t.Fatalf("fragment=%v: links %s", fragment, hidden)
			}
		}
	}
}

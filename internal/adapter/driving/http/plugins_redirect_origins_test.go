package httpadapter

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/beewii/console/pkg/pluginsdk"
)

var declaredOrigins = []string{"https://pay.example.com", "https://checkout.example.com:8443", "https://billing.example.com"}

func TestPluginProxyRedirectsToDeclaredOrigins(t *testing.T) {
	var location string
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/htmx" {
			for _, header := range []string{"HX-Redirect", "HX-Push", "HX-Push-Url", "HX-Replace-Url"} {
				w.Header().Set(header, location)
			}
			w.Header().Set("HX-Location", `{"path":"`+location+`","target":"#main"}`)
			_, _ = io.WriteString(w, "content")
			return
		}
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusSeeOther)
	})
	auth, tenancy := ownerFakes()
	handler := newPluginTestHandler(auth, tenancy, &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret", RedirectOrigins: declaredOrigins}})
	for _, allowed := range []string{
		"https://pay.example.com/c/a%2Fb?session=1#top",
		"https://pay.example.com",
		"https://pay.example.com:443/x",
		"https://PAY.example.com/x",
		"https://checkout.example.com:8443/x",
		"https://pay.example.com:0443/x",
	} {
		location = allowed
		for _, fragment := range []bool{false, true} {
			if response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/form", nil, fragment)); response.Code != http.StatusSeeOther || response.Header().Get("Location") != allowed {
				t.Fatalf("Location %q: status=%d location=%q", allowed, response.Code, response.Header().Get("Location"))
			}
		}
		response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/htmx", nil, true))
		if response.Code != http.StatusOK || response.Body.String() != "content" || response.Header().Get("HX-Redirect") != allowed {
			t.Fatalf("HX-Redirect %q: status=%d header=%q", allowed, response.Code, response.Header().Get("HX-Redirect"))
		}
		// HX-Location fetches its target, and history stays on the page
		// origin: neither leaves the host.
		for _, header := range []string{"HX-Location", "HX-Push", "HX-Push-Url", "HX-Replace-Url"} {
			if value := response.Header().Get(header); value != "" {
				t.Fatalf("%s to %q kept as %q", header, allowed, value)
			}
		}
	}
	for _, refused := range []string{
		"https://checkout.example.com/x",
		"https://pay.example.com:8443/x",
		"http://pay.example.com/x",
		"//pay.example.com/x",
		"https://u@pay.example.com/x",
		"https://pay.example.com.evil.test/x",
		"https://evil.pay.example.com/x",
		"https://example.com/x",
		"https://b\u0130lling.example.com/x",
		"https://b%C4%B0lling.example.com/x",
		"https://[2001:db8::1]/x",
		"https://192.0.2.1/x",
	} {
		location = refused
		for _, fragment := range []bool{false, true} {
			response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/form", nil, fragment))
			if response.Code != http.StatusBadGateway || response.Header().Get("Location") != "" {
				t.Fatalf("Location %q: status=%d location=%q, want 502 without it", refused, response.Code, response.Header().Get("Location"))
			}
			assertDocumentShape(t, response, fragment)
		}
		response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/htmx", nil, true))
		if response.Code != http.StatusOK || response.Body.String() != "content" {
			t.Fatalf("HTMX headers to %q: status=%d body=%q", refused, response.Code, response.Body.String())
		}
		for _, header := range pluginNavigationHeaders {
			if value := response.Header().Get(header); value != "" {
				t.Fatalf("%s to %q kept as %q", header, refused, value)
			}
		}
	}
	location = "/done"
	if response := serve(handler, pluginRequest(http.MethodPost, "/plugins/example/htmx", nil, true)); response.Header().Get("HX-Redirect") != "/plugins/example/done" || !strings.Contains(response.Header().Get("HX-Location"), `"path":"/plugins/example/done"`) || !strings.Contains(response.Header().Get("HX-Location"), `"target":"#main"`) {
		t.Fatalf("local HTMX targets: %v", response.Header())
	}
}

func TestRedirectOriginsExtendTheFormActionOfTheirPluginOnly(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "form-action *")
		if r.URL.Path == "/latin1" {
			w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
			_, _ = io.WriteString(w, "<p>page</p>")
			return
		}
		if r.URL.Path == "/refused" {
			w.Header().Set("Location", "https://evil.example/")
			w.WriteHeader(http.StatusSeeOther)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<form method="post" action="checkout"></form>`)
	})
	routes := []pluginsdk.Route{
		{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.manage"},
		{Prefix: "/full", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.manage", FullDocument: true},
	}
	notes := tenantPlugin("notes", pluginsdk.Route{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "notes.manage"})
	notes.Manifest.Permissions = []pluginsdk.Permission{{Key: "notes.manage", DefaultRoles: []string{"tenant:owner"}}}
	host := &fakePluginHost{
		target:  PluginTarget{Port: upstream.port(t), Token: "s3cret", Routes: routes, Permissions: examplePermissions},
		plugins: []PluginInfo{notes},
		origins: map[string][]string{"example": declaredOrigins},
	}
	auth, tenancy := ownerFakes()
	handler := newPluginGrantsHandler(auth, tenancy, host, &fakePluginGrants{grants: map[string][]string{"tenant:owner": {"example.manage", "notes.manage"}}})

	policy := func(path string, fragment bool, status int) string {
		t.Helper()
		response := serve(handler, pluginRequest(http.MethodGet, path, nil, fragment))
		if response.Code != status || len(response.Header().Values("Content-Security-Policy")) != 1 {
			t.Fatalf("%s: status=%d policies=%q", path, response.Code, response.Header().Values("Content-Security-Policy"))
		}
		return response.Header().Get("Content-Security-Policy")
	}
	shared := policy("/admin/plugins", false, http.StatusOK)
	const baseFormAction = "form-action 'self' http://app.localhost:8080"
	if !strings.Contains(shared, baseFormAction+";") {
		t.Fatalf("shared policy = %q", shared)
	}
	extended := strings.Replace(shared, baseFormAction, baseFormAction+" https://pay.example.com https://checkout.example.com:8443 https://billing.example.com", 1)
	for _, fragment := range []bool{false, true} {
		if got := policy("/plugins/example/", fragment, http.StatusOK); got != extended {
			t.Fatalf("framed page (fragment %v) policy = %q, want %q", fragment, got, extended)
		}
	}
	// A full document is left the way it says, which the host does not
	// control: it keeps the shared policy.
	for _, path := range []string{"/plugins/example/full", "/plugins/example/latin1", "/plugins/notes/", "/admin/plugins"} {
		if got := policy(path, false, http.StatusOK); got != shared {
			t.Fatalf("%s policy = %q, want the shared one", path, got)
		}
	}
	if got := policy("/plugins/example/refused", false, http.StatusBadGateway); got != shared {
		t.Fatalf("host error page policy = %q, want the shared one", got)
	}
	if got := policy("/plugins/example/", false, http.StatusOK); got != extended {
		t.Fatalf("policy after other requests = %q", got)
	}
}

func TestPluginPagesWithRedirectOriginsAreFullNavigations(t *testing.T) {
	upstream := newPluginUpstream(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<p>page</p>")
	})
	notes := tenantPlugin("notes", pluginsdk.Route{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "notes.manage"})
	notes.Manifest.Permissions = []pluginsdk.Permission{{Key: "notes.manage", DefaultRoles: []string{"tenant:owner"}}}
	routes := []pluginsdk.Route{
		{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.manage"},
		{Prefix: "/full", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.manage", FullDocument: true},
	}
	host := &fakePluginHost{target: PluginTarget{Port: upstream.port(t), Token: "s3cret", Routes: routes, Permissions: examplePermissions}, plugins: []PluginInfo{notes}, origins: map[string][]string{"example": declaredOrigins}}
	auth, tenancy := ownerFakes()
	handler := newPluginGrantsHandler(auth, tenancy, host, &fakePluginGrants{grants: map[string][]string{"tenant:owner": {"example.manage", "notes.manage"}}})
	boosted := func(method, path string) *http.Request {
		request := pluginRequest(method, path, nil, true)
		request.Header.Set("HX-Boosted", "true")
		return request
	}

	// Entering by a boosted navigation would keep the policy of the page it
	// starts from: the host asks for a full one, without reaching the plugin.
	before := upstream.count()
	response := serve(handler, boosted(http.MethodGet, "/plugins/example/a%2Fb?x=1"))
	if response.Code != http.StatusOK || response.Header().Get("HX-Redirect") != "/plugins/example/a%2Fb?x=1" || response.Body.Len() != 0 || response.Header().Get("Cache-Control") != "no-store" || upstream.count() != before {
		t.Fatalf("boosted entry: %d %v %q", response.Code, response.Header(), response.Body.String())
	}
	// A refusal is the console notice, which a boosted GET loads in full at
	// the same URL.
	denied := newPluginGrantsHandler(auth, tenancy, host, &fakePluginGrants{grants: map[string][]string{"tenant:owner": {"notes.manage"}}})
	if response := serve(denied, boosted(http.MethodGet, "/plugins/example/")); response.Code != http.StatusForbidden || response.Header().Get("HX-Redirect") != "/plugins/example/" || upstream.count() != before {
		t.Fatalf("boosted entry without the permission: %d %v", response.Code, response.Header())
	}
	for _, request := range []*http.Request{boosted(http.MethodPost, "/plugins/example/"), pluginRequest(http.MethodGet, "/plugins/example/", nil, true), boosted(http.MethodGet, "/plugins/notes/"), boosted(http.MethodGet, "/plugins/example/full")} {
		if response := serve(handler, request); response.Code != http.StatusOK || response.Header().Get("HX-Redirect") != "" || !strings.Contains(response.Body.String(), "<p>page</p>") {
			t.Fatalf("%s %s (boosted %q): %d %v", request.Method, request.URL, request.Header.Get("HX-Boosted"), response.Code, response.Header())
		}
	}

	// Leaving the page is a full navigation too: its document turns boosting
	// off, and so does its fragment.
	for _, fragment := range []bool{false, true} {
		unboosted := `<body class="min-h-screen style-nova" hx-boost="false">`
		if fragment {
			unboosted = `<div hx-boost="false" class="contents">`
		}
		page := serve(handler, pluginRequest(http.MethodGet, "/plugins/example/", nil, fragment))
		if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), unboosted) {
			t.Fatalf("declaring plugin page (fragment %v) keeps boosting: %s", fragment, page.Body.String())
		}
		assertDocumentShape(t, page, fragment)
		if other := serve(handler, pluginRequest(http.MethodGet, "/plugins/notes/", nil, fragment)); strings.Contains(other.Body.String(), `hx-boost="false" class="contents"`) || strings.Contains(other.Body.String(), `style-nova" hx-boost="false"`) {
			t.Fatalf("other plugin page (fragment %v) turns boosting off", fragment)
		}
	}
}

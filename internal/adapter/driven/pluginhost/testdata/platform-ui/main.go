// Command platform-ui is a test fixture: a platform plugin with a UI. It
// describes itself under its file name, so a copy can replace another plugin.
package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/beewii/console/pkg/pluginsdk"
)

type fixture struct{}

// Describe declares console pages for the platform administrator and pages
// for any signed-in principal.
func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	name := filepath.Base(os.Args[0])
	return pluginsdk.Descriptor{Name: name, Version: "0.0.0", Manifest: pluginsdk.Manifest{
		Scope: pluginsdk.ScopePlatform,
		Routes: []pluginsdk.Route{
			{Prefix: "/", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessAdmin, Permission: name + ".manage"},
			{Prefix: "/account", Host: pluginsdk.RouteHostBase, Access: pluginsdk.RouteAccessPrincipal},
		},
		Permissions: []pluginsdk.Permission{{Key: name + ".manage", DefaultRoles: []string{pluginsdk.RolePlatformAdmin}}},
	}}, nil
}

func main() {
	pluginsdk.ServeWithUI(fixture{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := pluginsdk.RequestFromContext(r.Context())
		_, _ = io.WriteString(w, "platform-ui principal="+request.PrincipalID+" role="+request.PlatformRole)
	}))
}

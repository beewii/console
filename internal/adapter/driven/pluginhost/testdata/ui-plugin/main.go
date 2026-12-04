// Command ui-plugin is a test fixture that serves a UI through
// pluginsdk.ServeWithUI, echoing what the host states about each request.
package main

import (
	"context"
	"io"
	"net/http"

	"github.com/beewii/console/pkg/pluginsdk"
)

type fixture struct{}

// Describe declares console pages for the tenant owner and member pages for
// organization members.
func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "ui-plugin", Version: "0.0.0", Manifest: pluginsdk.Manifest{
		Routes: []pluginsdk.Route{
			{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "ui-plugin.manage"},
			{Prefix: "/app", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessMember, Permission: "ui-plugin.use"},
		},
		Permissions: []pluginsdk.Permission{
			{Key: "ui-plugin.manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}},
			{Key: "ui-plugin.use", DefaultRoles: []string{pluginsdk.RoleOrganizationMember, pluginsdk.RoleOrganizationAdmin}},
		},
	}}, nil
}

func main() {
	pluginsdk.ServeWithUI(fixture{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := pluginsdk.RequestFromContext(r.Context())
		_, _ = io.WriteString(w, "ui-plugin "+r.URL.Path+" tenant="+request.TenantID+" base="+request.BasePath)
	}))
}

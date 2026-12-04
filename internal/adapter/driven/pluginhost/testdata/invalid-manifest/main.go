// Command invalid-manifest is a test fixture whose manifest the host refuses:
// it declares a route but serves no UI. It describes itself under its file
// name, so a copy can replace another plugin. Set INVALID_PERMISSION to
// declare a route under an undeclared permission instead.
package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/beewii/console/pkg/pluginsdk"
)

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	name := filepath.Base(os.Args[0])
	manifest := pluginsdk.Manifest{
		Routes:      []pluginsdk.Route{{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: name + ".manage"}},
		Permissions: []pluginsdk.Permission{{Key: name + ".manage", DefaultRoles: []string{pluginsdk.RoleTenantOwner}}},
	}
	if os.Getenv("INVALID_PERMISSION") != "" {
		manifest.Routes[0].Permission = name + ".missing"
	}
	return pluginsdk.Descriptor{Name: name, Version: "0.0.0", Manifest: manifest}, nil
}

func main() { pluginsdk.Serve(fixture{}) }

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

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: filepath.Base(os.Args[0]), Version: "0.0.0", Manifest: pluginsdk.Manifest{Scope: pluginsdk.ScopePlatform}}, nil
}

func main() {
	pluginsdk.ServeWithUI(fixture{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := pluginsdk.RequestFromContext(r.Context())
		_, _ = io.WriteString(w, "platform-ui principal="+request.PrincipalID+" role="+request.PlatformRole)
	}))
}

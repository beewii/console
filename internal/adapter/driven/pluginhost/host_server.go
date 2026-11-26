package pluginhost

import "github.com/beewii/console/pkg/pluginsdk/pluginv1"

// hostServer serves the Host service on the broker connection of one plugin.
// Every call answers Unimplemented until plugin settings are stored.
type hostServer struct {
	pluginv1.UnimplementedHostServer
}

// Command ui-plugin is a test fixture that reports a UI port, which the SDK
// Serve never does, so restart tests can observe a UI target.
package main

import (
	"context"
	"errors"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

type server struct {
	pluginv1.UnimplementedPluginServer
}

func (server) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.Descriptor, error) {
	return &pluginv1.Descriptor{Name: "ui-plugin", Version: "0.0.0"}, nil
}

func (server) Initialize(context.Context, *pluginv1.InitializeRequest) (*pluginv1.InitializeResponse, error) {
	return &pluginv1.InitializeResponse{UiPort: 1}, nil
}

type grpcPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
}

func (grpcPlugin) GRPCServer(_ *goplugin.GRPCBroker, s *grpc.Server) error {
	pluginv1.RegisterPluginServer(s, server{})
	return nil
}

func (grpcPlugin) GRPCClient(context.Context, *goplugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("plugin side only")
}

func main() {
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: pluginsdk.Handshake(),
		Plugins:         goplugin.PluginSet{pluginsdk.PluginKey: grpcPlugin{}},
		GRPCServer:      goplugin.DefaultGRPCServer,
	})
}

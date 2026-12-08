package pluginhost

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Extension returns the connection to service, an extension service the live
// process of plugin declares in Manifest.ExtensionServices, on which a
// product's host code builds the client its own protocol generates. A plugin
// that does not declare service, an unknown one included, is ErrNotFound; a
// dead plugin is restarted first, and ctx bounds the wait. The connection
// carries the methods of service only and dies with the process: call
// Extension again for each use. A tenant plugin is not checked against any
// activation here: the product code that calls it decides for which tenant.
func (m *Manager) Extension(ctx context.Context, plugin, service string) (grpc.ClientConnInterface, error) {
	live, err := m.live(ctx, plugin, func(p Plugin) bool { return slices.Contains(p.Manifest.ExtensionServices, service) })
	if err != nil {
		return nil, err
	}
	return serviceConn{conn: live.conn, prefix: "/" + service + "/"}, nil
}

// serviceConn is a plugin connection confined to the methods of one service,
// so the Plugin service and any undeclared one stay out of reach.
type serviceConn struct {
	conn   grpc.ClientConnInterface
	prefix string
}

func (c serviceConn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	if err := c.check(method); err != nil {
		return err
	}
	return c.conn.Invoke(ctx, method, args, reply, opts...)
}

func (c serviceConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if err := c.check(method); err != nil {
		return nil, err
	}
	return c.conn.NewStream(ctx, desc, method, opts...)
}

func (c serviceConn) check(method string) error {
	name, ok := strings.CutPrefix(method, c.prefix)
	if !ok || name == "" || strings.Contains(name, "/") {
		return status.Error(codes.PermissionDenied, fmt.Sprintf("method %s is not one of %s", method, strings.Trim(c.prefix, "/")))
	}
	return nil
}

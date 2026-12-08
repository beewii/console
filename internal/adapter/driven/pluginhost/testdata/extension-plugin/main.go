// Command extension-plugin is a test fixture of a tenant plugin that
// subscribes to member.updated.v1, renders both host slots and serves the
// extension service acme.echo.v1.Echo. It appends one line per event to the
// file RECORD names: the event ID, sequence, type and tenant. An event whose
// ID is in FAIL fails and a slot named in SLOW outlives any deadline. When
// the file DROP names exists at start, the plugin declares and serves neither
// the events nor the service, and grants its permission to the tenant owner
// instead of the organization members. When the file PLATFORM names exists
// at start, it is a platform plugin without slots.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/beewii/console/pkg/pluginsdk"
)

type fixture struct{ dropped, platform bool }

func (f fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	manifest := pluginsdk.Manifest{
		Permissions: []pluginsdk.Permission{{Key: "extension-plugin.read", DefaultRoles: []string{pluginsdk.RoleOrganizationMember}}},
		Slots:       []pluginsdk.Slot{{Name: pluginsdk.SlotTenantHome, Permission: "extension-plugin.read"}, {Name: pluginsdk.SlotTenantConsoleOverview}},
	}
	if f.dropped {
		manifest.Permissions[0].DefaultRoles = []string{pluginsdk.RoleTenantOwner}
	} else {
		manifest.EventTypes = []string{"member.updated.v1"}
		manifest.ExtensionServices = []string{"acme.echo.v1.Echo"}
	}
	if f.platform {
		manifest.Scope, manifest.Slots = pluginsdk.ScopePlatform, nil
	}
	return pluginsdk.Descriptor{Name: "extension-plugin", Version: "0.0.0", Manifest: manifest}, nil
}

func (fixture) HandleEvent(_ context.Context, event pluginsdk.Event) error {
	file, err := os.OpenFile(os.Getenv("RECORD"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := fmt.Fprintf(file, "%s %d %s %s %s\n", event.ID, event.Sequence, event.Type, event.TenantID, event.ResourceKey); err != nil {
		return err
	}
	if strings.Contains(os.Getenv("FAIL"), event.ID) {
		return errors.New("event " + event.ID + " refused")
	}
	return nil
}

func (fixture) RenderSlot(ctx context.Context, request pluginsdk.SlotRequest) (string, error) {
	if strings.Contains(os.Getenv("SLOW"), request.Slot) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return fmt.Sprintf("<p>%s %s %s %s</p>", request.Slot, request.TenantID, request.OrganizationSlug, strings.Join(request.Permissions, ",")), nil
}

var echoService = &grpc.ServiceDesc{
	ServiceName: "acme.echo.v1.Echo",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{MethodName: "Echo", Handler: func(_ any, _ context.Context, decode func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
		in := &wrapperspb.StringValue{}
		if err := decode(in); err != nil {
			return nil, err
		}
		return wrapperspb.String("echo " + in.GetValue()), nil
	}}},
}

func exists(variable string) bool {
	_, err := os.Stat(os.Getenv(variable))
	return os.Getenv(variable) != "" && err == nil
}

func main() {
	f := fixture{dropped: exists("DROP"), platform: exists("PLATFORM")}
	if f.dropped {
		pluginsdk.Serve(f)
		return
	}
	pluginsdk.ServeWithServices(f, nil, pluginsdk.ExtensionService{Desc: echoService, Impl: struct{}{}})
}

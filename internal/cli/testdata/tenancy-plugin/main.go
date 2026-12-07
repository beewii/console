// Command tenancy-plugin is a test fixture: a platform plugin that declares
// CreateTenant and SetTenantLimits. Once the host hands it its client, it
// creates the tenant SLUG owned by OWNER, sets its limit to LIMIT and appends
// one line per command to the file RECORD: the command, then the tenant ID or
// the gRPC code of its failure.
package main

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"time"

	"google.golang.org/grpc/status"

	"github.com/beewii/console/pkg/pluginsdk"
)

type fixture struct{}

func (fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "tenancy-plugin", Version: "0.0.0", Manifest: pluginsdk.Manifest{
		Scope:    pluginsdk.ScopePlatform,
		Commands: []string{pluginsdk.CommandCreateTenant, pluginsdk.CommandSetTenantLimits},
	}}, nil
}

func (fixture) SetHostClient(host pluginsdk.HostClient) {
	go run(host.(pluginsdk.TenancyCommands))
}

func run(tenancy pluginsdk.TenancyCommands) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tenantID, err := tenancy.CreateTenant(ctx, pluginsdk.NewTenant{Slug: os.Getenv("SLUG"), Name: "Plugged", OwnerEmail: os.Getenv("OWNER")})
	record("CreateTenant", tenantID, err)
	if err != nil {
		return
	}
	limit, _ := strconv.ParseUint(os.Getenv("LIMIT"), 10, 32)
	record("SetTenantLimits", tenantID, tenancy.SetTenantLimits(ctx, tenantID, uint32(limit)))
}

func record(command, tenantID string, err error) {
	file, openErr := os.OpenFile(os.Getenv("RECORD"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if openErr != nil {
		return
	}
	defer file.Close()
	result := tenantID
	if err != nil {
		result = status.Code(err).String()
	}
	_, _ = fmt.Fprintf(file, "%s %s\n", command, result)
}

func main() { pluginsdk.Serve(fixture{}) }

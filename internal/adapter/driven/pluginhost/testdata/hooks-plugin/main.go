// Command hooks-plugin is a test fixture that implements every lifecycle
// hook without a UI. It appends one line per hook to the file RECORD names:
// the hook, the tenant, the lifecycle variable and, on OnEnable, the gRPC
// code of a GetConfig call for that tenant. A hook named in FAIL fails, and
// one named in SLOW outlives any deadline.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"google.golang.org/grpc/status"

	"github.com/beewii/console/pkg/pluginsdk"
)

type fixture struct {
	mu   sync.Mutex
	host pluginsdk.HostClient
}

func (*fixture) Describe(context.Context) (pluginsdk.Descriptor, error) {
	return pluginsdk.Descriptor{Name: "hooks-plugin", Version: "0.0.0"}, nil
}

func (f *fixture) SetHostClient(host pluginsdk.HostClient) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.host = host
}

func (f *fixture) record(ctx context.Context, hook, tenantID, detail string) error {
	file, err := os.OpenFile(os.Getenv("RECORD"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := fmt.Fprintf(file, "%s %s %s %s\n", hook, tenantID, os.Getenv(pluginsdk.LifecycleEnv), detail); err != nil {
		return err
	}
	if strings.Contains(os.Getenv("SLOW"), hook) {
		<-ctx.Done()
		return ctx.Err()
	}
	if strings.Contains(os.Getenv("FAIL"), hook) {
		return errors.New(hook + " refused")
	}
	return nil
}

func (f *fixture) OnEnable(ctx context.Context, tenantID string) error {
	f.mu.Lock()
	host := f.host
	f.mu.Unlock()
	_, err := host.GetConfig(ctx, tenantID)
	return f.record(ctx, "OnEnable", tenantID, status.Code(err).String())
}

func (f *fixture) OnDisable(ctx context.Context, tenantID string) error {
	return f.record(ctx, "OnDisable", tenantID, "")
}

func (f *fixture) OnTenantPurge(ctx context.Context, tenantID string) error {
	return f.record(ctx, "OnTenantPurge", tenantID, "")
}

func (f *fixture) OnUninstall(ctx context.Context) error {
	return f.record(ctx, "OnUninstall", "-", "")
}

func main() { pluginsdk.Serve(&fixture{}) }

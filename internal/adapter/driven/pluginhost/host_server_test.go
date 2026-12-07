package pluginhost

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

const testTenant = "a1b2c3d4-0000-4000-8000-00000000000f"

type fakeSettings struct {
	mu      sync.Mutex
	plugins []string
	err     error
	values  map[string]string
}

func (f *fakeSettings) record(plugin string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.plugins = append(f.plugins, plugin)
	return f.err
}

func (f *fakeSettings) Config(_ context.Context, tenantID, plugin string) (string, error) {
	return `{"tenant":"` + tenantID + `"}`, f.record(plugin)
}

func (f *fakeSettings) SaveConfig(_ context.Context, _, plugin, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) Secret(_ context.Context, _, plugin, key string) (string, bool, error) {
	value, found := f.values[key]
	return value, found, f.record(plugin)
}

func (f *fakeSettings) SetSecret(_ context.Context, _, plugin, _, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) DeleteSecret(_ context.Context, _, plugin, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) InstanceConfig(_ context.Context, plugin string) (string, error) {
	return `{"instance":true}`, f.record(plugin)
}

func (f *fakeSettings) SaveInstanceConfig(_ context.Context, plugin, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) InstanceSecret(_ context.Context, plugin, key string) (string, bool, error) {
	value, found := f.values["instance/"+key]
	return value, found, f.record(plugin)
}

func (f *fakeSettings) SetInstanceSecret(_ context.Context, plugin, _, _ string) error {
	return f.record(plugin)
}

func (f *fakeSettings) DeleteInstanceSecret(_ context.Context, plugin, _ string) error {
	return f.record(plugin)
}

func dialHost(t *testing.T, host *hostServer) pluginv1.HostClient {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pluginv1.RegisterHostServer(server, host)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return listener.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return pluginv1.NewHostClient(conn)
}

func TestHostServerBindsEveryCallToItsPlugin(t *testing.T) {
	settings := &fakeSettings{values: map[string]string{"token": "s3cret"}}
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	if response, err := client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: testTenant}); err != nil || response.GetConfigJson() != `{"tenant":"`+testTenant+`"}` {
		t.Fatalf("GetConfig = %v, %v", response, err)
	}
	if _, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: ` {"greeting":"hi"}`}); err != nil {
		t.Fatal(err)
	}
	if response, err := client.GetSecret(ctx, &pluginv1.GetSecretRequest{TenantId: testTenant, Key: "token"}); err != nil || !response.GetFound() || response.GetValue() != "s3cret" {
		t.Fatalf("GetSecret = %v, %v", response, err)
	}
	if _, err := client.SetSecret(ctx, &pluginv1.SetSecretRequest{TenantId: testTenant, Key: "api.key-2", Value: "v"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.DeleteSecret(ctx, &pluginv1.DeleteSecretRequest{TenantId: testTenant, Key: "token"}); err != nil {
		t.Fatal(err)
	}
	if len(settings.plugins) != 5 {
		t.Fatalf("store calls = %v", settings.plugins)
	}
	for _, plugin := range settings.plugins {
		if plugin != "example" {
			t.Fatalf("store called for plugin %q, want the connection's plugin", plugin)
		}
	}
}

func TestHostServerValidatesBeforeTheStore(t *testing.T) {
	settings := &fakeSettings{}
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	oversized := strings.Repeat("a", pluginsdk.MaxPayloadSize+1)
	for name, call := range map[string]func() error{
		"uppercase tenant": func() error {
			_, err := client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: strings.ToUpper(testTenant)})
			return err
		},
		"invalid tenant": func() error {
			_, err := client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: "tenant-1"})
			return err
		},
		"config array": func() error {
			_, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `["a"]`})
			return err
		},
		"config not JSON": func() error {
			_, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `{"a":`})
			return err
		},
		"config oversized": func() error {
			_, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `{"a":"` + oversized + `"}`})
			return err
		},
		"secret key format": func() error {
			_, err := client.GetSecret(ctx, &pluginv1.GetSecretRequest{TenantId: testTenant, Key: "Token"})
			return err
		},
		"secret key empty": func() error {
			_, err := client.DeleteSecret(ctx, &pluginv1.DeleteSecretRequest{TenantId: testTenant})
			return err
		},
		"secret oversized": func() error {
			_, err := client.SetSecret(ctx, &pluginv1.SetSecretRequest{TenantId: testTenant, Key: "token", Value: oversized})
			return err
		},
	} {
		if err := call(); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: error = %v, want InvalidArgument", name, err)
		}
	}
	if len(settings.plugins) != 0 {
		t.Fatalf("an invalid request reached the store: %v", settings.plugins)
	}
}

func TestHostServerRefusesSecretsWithoutAKey(t *testing.T) {
	settings := &fakeSettings{}
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, logger: slog.New(slog.DiscardHandler)})
	_, err := client.SetSecret(t.Context(), &pluginv1.SetSecretRequest{TenantId: testTenant, Key: "token", Value: "v"})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("error = %v, want FailedPrecondition", err)
	}
	if _, err := client.GetConfig(t.Context(), &pluginv1.GetConfigRequest{TenantId: testTenant}); err != nil {
		t.Fatalf("config refused without a secret key: %v", err)
	}
}

func TestHostServerMapsStoreErrors(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code codes.Code
	}{
		{err: tenantdomain.ErrNotFound, code: codes.NotFound},
		{err: tenantdomain.ErrDeleted, code: codes.FailedPrecondition},
		{err: &tenantdomain.ValidationError{Field: "config", Message: "exceeds 64 KiB once stored"}, code: codes.InvalidArgument},
		{err: errors.New("connection refused to postgres://user:password@db"), code: codes.Internal},
	} {
		client := dialHost(t, &hostServer{plugin: "example", settings: &fakeSettings{err: tt.err}, secrets: true, logger: slog.New(slog.DiscardHandler)})
		_, err := client.SaveConfig(t.Context(), &pluginv1.SaveConfigRequest{TenantId: testTenant, ConfigJson: `{}`})
		if status.Code(err) != tt.code {
			t.Fatalf("store error %v: status = %v, want %s", tt.err, err, tt.code)
		}
		if strings.Contains(status.Convert(err).Message(), "password") {
			t.Fatalf("status leaks the store error: %v", err)
		}
	}
}

func TestHostServerBindsInstanceCallsToItsPlugin(t *testing.T) {
	settings := &fakeSettings{values: map[string]string{"instance/token": "s3cret"}}
	for _, plugin := range []string{"billing", "other"} {
		client := dialHost(t, &hostServer{plugin: plugin, settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
		ctx := t.Context()
		if response, err := client.GetInstanceConfig(ctx, &pluginv1.GetInstanceConfigRequest{}); err != nil || response.GetConfigJson() != `{"instance":true}` {
			t.Fatalf("GetInstanceConfig = %v, %v", response, err)
		}
		if _, err := client.SaveInstanceConfig(ctx, &pluginv1.SaveInstanceConfigRequest{ConfigJson: `{"plan":"pro"}`}); err != nil {
			t.Fatal(err)
		}
		if response, err := client.GetInstanceSecret(ctx, &pluginv1.GetInstanceSecretRequest{Key: "token"}); err != nil || !response.GetFound() || response.GetValue() != "s3cret" {
			t.Fatalf("GetInstanceSecret = %v, %v", response, err)
		}
		if _, err := client.SetInstanceSecret(ctx, &pluginv1.SetInstanceSecretRequest{Key: "api.key-2", Value: "v"}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.DeleteInstanceSecret(ctx, &pluginv1.DeleteInstanceSecretRequest{Key: "token"}); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"billing", "billing", "billing", "billing", "billing", "other", "other", "other", "other", "other"}
	if strings.Join(settings.plugins, ",") != strings.Join(want, ",") {
		t.Fatalf("store calls = %v, want each connection's plugin", settings.plugins)
	}
}

func TestHostServerValidatesInstanceCallsBeforeTheStore(t *testing.T) {
	settings := &fakeSettings{}
	client := dialHost(t, &hostServer{plugin: "billing", settings: settings, secrets: true, logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	oversized := strings.Repeat("a", pluginsdk.MaxPayloadSize+1)
	for name, call := range map[string]func() error{
		"config array": func() error {
			_, err := client.SaveInstanceConfig(ctx, &pluginv1.SaveInstanceConfigRequest{ConfigJson: `["a"]`})
			return err
		},
		"config oversized": func() error {
			_, err := client.SaveInstanceConfig(ctx, &pluginv1.SaveInstanceConfigRequest{ConfigJson: `{"a":"` + oversized + `"}`})
			return err
		},
		"secret key format": func() error {
			_, err := client.GetInstanceSecret(ctx, &pluginv1.GetInstanceSecretRequest{Key: "Token"})
			return err
		},
		"secret key empty": func() error {
			_, err := client.DeleteInstanceSecret(ctx, &pluginv1.DeleteInstanceSecretRequest{})
			return err
		},
		"secret oversized": func() error {
			_, err := client.SetInstanceSecret(ctx, &pluginv1.SetInstanceSecretRequest{Key: "token", Value: oversized})
			return err
		},
	} {
		if err := call(); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: error = %v, want InvalidArgument", name, err)
		}
	}
	if len(settings.plugins) != 0 {
		t.Fatalf("an invalid request reached the store: %v", settings.plugins)
	}
	disabled := dialHost(t, &hostServer{plugin: "billing", settings: settings, logger: slog.New(slog.DiscardHandler)})
	if _, err := disabled.SetInstanceSecret(ctx, &pluginv1.SetInstanceSecretRequest{Key: "token", Value: "v"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("instance secret without a key: %v", err)
	}
	if _, err := disabled.GetInstanceConfig(ctx, &pluginv1.GetInstanceConfigRequest{}); err != nil {
		t.Fatalf("instance config refused without a secret key: %v", err)
	}
}

// fakeTenancy records the tenancy commands it runs, by plugin, request ID and
// arguments.
type fakeTenancy struct {
	mu    sync.Mutex
	calls []string
	ids   []string
	err   error
}

func (f *fakeTenancy) record(plugin, requestID, call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, plugin+" "+call)
	f.ids = append(f.ids, requestID)
	return f.err
}

func (f *fakeTenancy) CreateTenant(_ context.Context, plugin, requestID string, tenant pluginsdk.NewTenant) (string, error) {
	return testTenant, f.record(plugin, requestID, "CreateTenant "+tenant.Slug+" "+tenant.Name+" "+tenant.Domain+" "+tenant.OwnerEmail)
}

func (f *fakeTenancy) SetTenantStatus(_ context.Context, plugin, requestID, tenantID, status string) error {
	return f.record(plugin, requestID, "SetTenantStatus "+tenantID+" "+status)
}

func (f *fakeTenancy) ScheduleTenantDeletion(_ context.Context, plugin, requestID, tenantID string) error {
	return f.record(plugin, requestID, "ScheduleTenantDeletion "+tenantID)
}

func (f *fakeTenancy) CancelTenantDeletion(_ context.Context, plugin, requestID, tenantID string) error {
	return f.record(plugin, requestID, "CancelTenantDeletion "+tenantID)
}

func (f *fakeTenancy) SetTenantLimits(_ context.Context, plugin, requestID, tenantID string, maxActiveMembers uint32) error {
	return f.record(plugin, requestID, "SetTenantLimits "+tenantID+" "+strconv.FormatUint(uint64(maxActiveMembers), 10))
}

// localOwnership owns every resource family locally.
func localOwnership() map[string]string {
	return map[string]string{"tenant": "local", "tenant_domain": "local", "organization": "local", "member": "local", "organization_membership": "local"}
}

// tenancyCalls calls each tenancy command once with valid arguments.
func tenancyCalls(ctx context.Context, client pluginv1.HostClient) map[string]func() error {
	return map[string]func() error{
		pluginsdk.CommandCreateTenant: func() error {
			response, err := client.CreateTenant(ctx, &pluginv1.CreateTenantRequest{Slug: "acme", Name: "Acme", Domain: "acme.example.com", OwnerEmail: "owner@example.com"})
			if err == nil && response.GetTenantId() != testTenant {
				return errors.New("unexpected tenant ID " + response.GetTenantId())
			}
			return err
		},
		pluginsdk.CommandSetTenantStatus: func() error {
			_, err := client.SetTenantStatus(ctx, &pluginv1.SetTenantStatusRequest{TenantId: testTenant, Status: pluginsdk.TenantSuspended})
			return err
		},
		pluginsdk.CommandScheduleTenantDeletion: func() error {
			_, err := client.ScheduleTenantDeletion(ctx, &pluginv1.ScheduleTenantDeletionRequest{TenantId: testTenant})
			return err
		},
		pluginsdk.CommandCancelTenantDeletion: func() error {
			_, err := client.CancelTenantDeletion(ctx, &pluginv1.CancelTenantDeletionRequest{TenantId: testTenant})
			return err
		},
		pluginsdk.CommandSetTenantLimits: func() error {
			_, err := client.SetTenantLimits(ctx, &pluginv1.SetTenantLimitsRequest{TenantId: testTenant, MaxActiveMembers: 4294967295})
			return err
		},
	}
}

func allCommands() map[string]bool {
	commands := map[string]bool{}
	for command := range commandResources {
		commands[command] = true
	}
	return commands
}

func TestHostServerRunsTheDeclaredTenancyCommandsUnderItsPlugin(t *testing.T) {
	tenancy := &fakeTenancy{}
	client := dialHost(t, &hostServer{plugin: "billing", commands: allCommands(), tenancy: tenancy, ownership: localOwnership(), logger: slog.New(slog.DiscardHandler)})
	for name, call := range tenancyCalls(t.Context(), client) {
		if err := call(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	want := map[string]bool{
		"billing CreateTenant acme Acme acme.example.com owner@example.com": true,
		"billing SetTenantStatus " + testTenant + " suspended":              true,
		"billing ScheduleTenantDeletion " + testTenant:                      true,
		"billing CancelTenantDeletion " + testTenant:                        true,
		"billing SetTenantLimits " + testTenant + " 4294967295":             true,
	}
	if len(tenancy.calls) != len(want) {
		t.Fatalf("calls = %v", tenancy.calls)
	}
	seen := map[string]bool{}
	for i, call := range tenancy.calls {
		if !want[call] {
			t.Errorf("unexpected call %q", call)
		}
		if id := tenancy.ids[i]; len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" || seen[id] {
			t.Errorf("request ID %q is not a fresh 32-digit hex ID", id)
		}
		seen[tenancy.ids[i]] = true
	}
}

func TestHostServerRefusesATenancyCommandBeforeRunningIt(t *testing.T) {
	managed := localOwnership()
	managed["member"] = "control_plane"
	tenantManaged := localOwnership()
	tenantManaged["tenant"] = "control_plane"
	for name, test := range map[string]struct {
		host *hostServer
		code codes.Code
		// allowed lists the commands that run anyway.
		allowed map[string]bool
	}{
		"tenant plugin":    {&hostServer{tenantScope: true, commands: allCommands(), ownership: localOwnership()}, codes.PermissionDenied, nil},
		"nothing declared": {&hostServer{commands: map[string]bool{}, ownership: localOwnership()}, codes.PermissionDenied, nil},
		"one declared":     {&hostServer{commands: map[string]bool{pluginsdk.CommandSetTenantLimits: true}, ownership: localOwnership()}, codes.PermissionDenied, map[string]bool{pluginsdk.CommandSetTenantLimits: true}},
		"no tenancy":       {&hostServer{commands: allCommands(), ownership: localOwnership(), tenancy: nil}, codes.FailedPrecondition, nil},
		"members managed":  {&hostServer{commands: allCommands(), ownership: managed}, codes.FailedPrecondition, map[string]bool{pluginsdk.CommandSetTenantStatus: true, pluginsdk.CommandScheduleTenantDeletion: true, pluginsdk.CommandCancelTenantDeletion: true, pluginsdk.CommandSetTenantLimits: true}},
		"tenants managed":  {&hostServer{commands: allCommands(), ownership: tenantManaged}, codes.FailedPrecondition, nil},
		"no ownership":     {&hostServer{commands: allCommands()}, codes.FailedPrecondition, nil},
	} {
		t.Run(name, func(t *testing.T) {
			tenancy := &fakeTenancy{}
			if name != "no tenancy" {
				test.host.tenancy = tenancy
			}
			test.host.plugin, test.host.logger = "billing", slog.New(slog.DiscardHandler)
			client := dialHost(t, test.host)
			for command, call := range tenancyCalls(t.Context(), client) {
				err := call()
				switch {
				case test.allowed[command] && err != nil:
					t.Errorf("%s refused: %v", command, err)
				case !test.allowed[command] && status.Code(err) != test.code:
					t.Errorf("%s error = %v, want %s", command, err, test.code)
				}
			}
			if len(tenancy.calls) != len(test.allowed) {
				t.Fatalf("calls = %v, want only %v", tenancy.calls, test.allowed)
			}
		})
	}
}

func TestHostServerValidatesTenancyArgumentsAndMapsFailures(t *testing.T) {
	tenancy := &fakeTenancy{}
	client := dialHost(t, &hostServer{plugin: "billing", commands: allCommands(), tenancy: tenancy, ownership: localOwnership(), logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	for name, call := range map[string]func() error{
		"status tenant": func() error {
			_, err := client.SetTenantStatus(ctx, &pluginv1.SetTenantStatusRequest{TenantId: "A1B2", Status: "active"})
			return err
		},
		"status value": func() error {
			_, err := client.SetTenantStatus(ctx, &pluginv1.SetTenantStatusRequest{TenantId: testTenant, Status: "deleted"})
			return err
		},
		"schedule tenant": func() error {
			_, err := client.ScheduleTenantDeletion(ctx, &pluginv1.ScheduleTenantDeletionRequest{})
			return err
		},
		"cancel tenant": func() error {
			_, err := client.CancelTenantDeletion(ctx, &pluginv1.CancelTenantDeletionRequest{TenantId: strings.ToUpper(testTenant)})
			return err
		},
		"limits tenant": func() error {
			_, err := client.SetTenantLimits(ctx, &pluginv1.SetTenantLimitsRequest{TenantId: "x"})
			return err
		},
	} {
		if err := call(); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: error = %v, want InvalidArgument", name, err)
		}
	}
	if len(tenancy.calls) != 0 {
		t.Fatalf("an invalid request ran: %v", tenancy.calls)
	}

	for err, want := range map[error]codes.Code{
		&platformdomain.ValidationError{Field: "slug", Message: "is invalid"}: codes.InvalidArgument,
		platformdomain.ErrConflict:  codes.AlreadyExists,
		platformdomain.ErrNotFound:  codes.NotFound,
		platformdomain.ErrRefused:   codes.FailedPrecondition,
		errors.New("database down"): codes.Internal,
	} {
		tenancy.err = err
		if _, got := client.CreateTenant(ctx, &pluginv1.CreateTenantRequest{Slug: "acme"}); status.Code(got) != want {
			t.Errorf("%v: error = %v, want %s", err, got, want)
		}
	}
	tenancy.err = errors.New("password=hunter2")
	if _, err := client.SetTenantLimits(ctx, &pluginv1.SetTenantLimitsRequest{TenantId: testTenant}); status.Code(err) != codes.Internal || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("an unexpected error leaked: %v", err)
	}
}

// fakeActivations enables the tenants it lists, for every plugin.
type fakeActivations struct {
	enabled map[string]bool
	err     error
}

func (f fakeActivations) IsEnabled(_ context.Context, tenantID, _ string) (bool, error) {
	return f.enabled[tenantID], f.err
}

func TestHostServerServesATenantPluginTheTenantsThatEnabledItOnly(t *testing.T) {
	const otherTenant = "a1b2c3d4-0000-4000-8000-0000000000aa"
	settings := &fakeSettings{values: map[string]string{"token": "s3cret"}}
	activations := fakeActivations{enabled: map[string]bool{testTenant: true}}
	client := dialHost(t, &hostServer{plugin: "example", settings: settings, secrets: true, activations: activations, tenantScope: true, logger: slog.New(slog.DiscardHandler)})
	ctx := t.Context()
	calls := func(tenantID string) map[string]func() error {
		return map[string]func() error{
			"GetConfig": func() error {
				_, err := client.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: tenantID})
				return err
			},
			"SaveConfig": func() error {
				_, err := client.SaveConfig(ctx, &pluginv1.SaveConfigRequest{TenantId: tenantID, ConfigJson: `{}`})
				return err
			},
			"GetSecret": func() error {
				_, err := client.GetSecret(ctx, &pluginv1.GetSecretRequest{TenantId: tenantID, Key: "token"})
				return err
			},
			"SetSecret": func() error {
				_, err := client.SetSecret(ctx, &pluginv1.SetSecretRequest{TenantId: tenantID, Key: "token", Value: "v"})
				return err
			},
			"DeleteSecret": func() error {
				_, err := client.DeleteSecret(ctx, &pluginv1.DeleteSecretRequest{TenantId: tenantID, Key: "token"})
				return err
			},
		}
	}
	for name, call := range calls(otherTenant) {
		if err := call(); status.Code(err) != codes.FailedPrecondition {
			t.Errorf("%s for a tenant that did not enable the plugin: error = %v, want FailedPrecondition", name, err)
		}
	}
	if len(settings.plugins) != 0 {
		t.Fatalf("a call for a tenant without the plugin reached the store: %v", settings.plugins)
	}
	for name, call := range calls(testTenant) {
		if err := call(); err != nil {
			t.Errorf("%s for a tenant that enabled the plugin: %v", name, err)
		}
	}
	if _, err := client.GetInstanceConfig(ctx, &pluginv1.GetInstanceConfigRequest{}); err != nil {
		t.Fatalf("instance calls depend on no tenant: %v", err)
	}

	withoutActivations := dialHost(t, &hostServer{plugin: "example", settings: settings, tenantScope: true, logger: slog.New(slog.DiscardHandler)})
	if _, err := withoutActivations.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: testTenant}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("a tenant plugin without activations: error = %v, want FailedPrecondition", err)
	}
	failing := dialHost(t, &hostServer{plugin: "example", settings: settings, activations: fakeActivations{err: errors.New("postgres://user:password@db down")}, tenantScope: true, logger: slog.New(slog.DiscardHandler)})
	if _, err := failing.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: testTenant}); status.Code(err) != codes.Internal || strings.Contains(err.Error(), "password") {
		t.Fatalf("a failed activation read: error = %v, want Internal without details", err)
	}
	platform := dialHost(t, &hostServer{plugin: "example", settings: settings, logger: slog.New(slog.DiscardHandler)})
	if _, err := platform.GetConfig(ctx, &pluginv1.GetConfigRequest{TenantId: otherTenant}); err != nil {
		t.Fatalf("a platform plugin reaches every tenant: %v", err)
	}
}

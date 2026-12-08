//go:build integration

package pluginhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/beewii/console/pkg/pluginsdk"
)

// startExtensionManager builds the extension fixture and starts it alone
// with its own variables.
func startExtensionManager(t *testing.T, env map[string]string) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	buildFixture(t, dir, "extension-plugin", "./testdata/extension-plugin")
	record := filepath.Join(t.TempDir(), "record")
	env["RECORD"] = record
	var logs bytes.Buffer
	manager := New(Options{Dir: dir, Env: map[string]map[string]string{"extension-plugin": env}, StartTimeout: 10 * time.Second, RestartCooldown: time.Millisecond, EventTimeout: 2 * time.Second, Logger: slog.New(slog.NewTextHandler(&logs, nil)), Settings: &fakeSettings{}, Activations: fakeActivations{}})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	if len(manager.Plugins()) != 1 {
		t.Fatalf("plugins = %v, logs:\n%s", manager.Plugins(), logs.String())
	}
	return manager, record
}

func TestManagerServesADeclaredExtensionService(t *testing.T) {
	manager, _ := startExtensionManager(t, map[string]string{})
	conn, err := manager.Extension(t.Context(), "extension-plugin", "acme.echo.v1.Echo")
	if err != nil {
		t.Fatal(err)
	}
	out := &wrapperspb.StringValue{}
	if err := conn.Invoke(t.Context(), "/acme.echo.v1.Echo/Echo", wrapperspb.String("hello"), out); err != nil || out.GetValue() != "echo hello" {
		t.Fatalf("Echo = %q, %v", out.GetValue(), err)
	}
	// The connection reaches the methods of that service only.
	for _, method := range []string{"/pluginsdk.v1.Plugin/Describe", "/acme.echo.v1.Echo", "/acme.echo.v1.Echo/", "/acme.echo.v1.Echo/Echo/x", "/acme.echo.v1.EchoMore/Echo"} {
		if err := conn.Invoke(t.Context(), method, wrapperspb.String("x"), out); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("%s: %v", method, err)
		}
	}
}

func TestManagerRefusesAnUndeclaredExtensionService(t *testing.T) {
	manager, _ := startExtensionManager(t, map[string]string{})
	for _, call := range []struct{ plugin, service string }{{"extension-plugin", "acme.echo.v1.Other"}, {"extension-plugin", "pluginsdk.v1.Plugin"}, {"missing", "acme.echo.v1.Echo"}} {
		if conn, err := manager.Extension(t.Context(), call.plugin, call.service); !errors.Is(err, ErrNotFound) || conn != nil {
			t.Fatalf("Extension(%s, %s) = %v, %v", call.plugin, call.service, conn, err)
		}
	}
}

func TestManagerChecksTheExtensionServiceOfARestartedPlugin(t *testing.T) {
	drop := filepath.Join(t.TempDir(), "drop")
	manager, _ := startExtensionManager(t, map[string]string{"DROP": drop})
	if err := os.WriteFile(drop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	killPlugin(t, manager, "extension-plugin")
	if _, err := manager.Extension(t.Context(), "extension-plugin", "acme.echo.v1.Echo"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Extension after a restart that dropped the service = %v", err)
	}
	if _, types := manager.Subscription("extension-plugin"); len(types) != 0 {
		t.Fatalf("subscription after the restart = %v", types)
	}
}

func TestManagerDeliversAnEventOfADeclaredType(t *testing.T) {
	manager, record := startExtensionManager(t, map[string]string{"FAIL": "e2"})
	event := pluginsdk.Event{ID: "e1", Sequence: 7, Type: "member.updated.v1", TenantID: hookTenant, ResourceType: "member", ResourceKey: json.RawMessage(`{"tenant_id":"t"}`), OccurredAt: time.Now()}
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", pluginsdk.ScopeTenant, event); err != nil {
		t.Fatal(err)
	}
	failing := event
	failing.ID = "e2"
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", pluginsdk.ScopeTenant, failing); err == nil || !strings.Contains(err.Error(), "event e2 refused") {
		t.Fatalf("failing event = %v", err)
	}
	other := event
	other.ID, other.Type = "e3", "tenant.created.v1"
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", pluginsdk.ScopeTenant, other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("undeclared type = %v", err)
	}
	want := []string{`e1 7 member.updated.v1 ` + hookTenant + ` {"tenant_id":"t"}`, `e2 7 member.updated.v1 ` + hookTenant + ` {"tenant_id":"t"}`}
	if got := recorded(t, record); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("recorded %q", got)
	}
}

// A delivery checked for one scope never reaches a process of another: a
// tenant plugin replaced by a platform build of the same name is refused,
// and the subscription then names the new scope.
func TestManagerDeliversAnEventToTheScopeItWasCheckedFor(t *testing.T) {
	platform := filepath.Join(t.TempDir(), "platform")
	manager, record := startExtensionManager(t, map[string]string{"PLATFORM": platform})
	event := pluginsdk.Event{ID: "e1", Sequence: 1, Type: "member.updated.v1", TenantID: hookTenant, ResourceKey: json.RawMessage(`{}`)}
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", pluginsdk.ScopeTenant, event); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(platform, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	killPlugin(t, manager, "extension-plugin")
	event.ID = "e2"
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", pluginsdk.ScopeTenant, event); !errors.Is(err, errScopeChanged) {
		t.Fatalf("delivery checked for the tenant scope = %v", err)
	}
	if scope, _ := manager.Subscription("extension-plugin"); scope != pluginsdk.ScopePlatform {
		t.Fatalf("subscription scope after the restart = %v", scope)
	}
	event.ID = "e3"
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", pluginsdk.ScopePlatform, event); err != nil {
		t.Fatal(err)
	}
	if got := recorded(t, record); len(got) != 2 || !strings.HasPrefix(got[0], "e1 ") || !strings.HasPrefix(got[1], "e3 ") {
		t.Fatalf("recorded %q", got)
	}
}

// grantTo grants the declared permissions whose default roles include role,
// and records what it was given.
func grantTo(role string, given *[]pluginsdk.Permission) func([]pluginsdk.Permission) ([]string, error) {
	return func(declared []pluginsdk.Permission) ([]string, error) {
		*given = declared
		var keys []string
		for _, permission := range declared {
			if slices.Contains(permission.DefaultRoles, role) {
				keys = append(keys, permission.Key)
			}
		}
		return keys, nil
	}
}

func TestManagerRendersADeclaredSlot(t *testing.T) {
	manager, _ := startExtensionManager(t, map[string]string{"SLOW": pluginsdk.SlotTenantConsoleOverview})
	var given []pluginsdk.Permission
	html, err := manager.RenderSlot(t.Context(), "extension-plugin", pluginsdk.SlotRequest{Slot: pluginsdk.SlotTenantHome, TenantID: hookTenant, OrganizationSlug: "main"}, grantTo(pluginsdk.RoleOrganizationMember, &given))
	if err != nil || html != "<p>tenant.home "+hookTenant+" main extension-plugin.read</p>" {
		t.Fatalf("RenderSlot = %q, %v", html, err)
	}
	// The slot permission is not granted, then the slot is not declared.
	if _, err := manager.RenderSlot(t.Context(), "extension-plugin", pluginsdk.SlotRequest{Slot: pluginsdk.SlotTenantHome}, grantTo(pluginsdk.RoleTenantOwner, &given)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ungranted slot = %v", err)
	}
	if _, err := manager.RenderSlot(t.Context(), "extension-plugin", pluginsdk.SlotRequest{Slot: "tenant.other"}, grantTo(pluginsdk.RoleOrganizationMember, &given)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("undeclared slot = %v", err)
	}
	if _, err := manager.RenderSlot(t.Context(), "extension-plugin", pluginsdk.SlotRequest{Slot: pluginsdk.SlotTenantHome}, func([]pluginsdk.Permission) ([]string, error) { return nil, errors.New("database down") }); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("unreadable grants = %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := manager.RenderSlot(ctx, "extension-plugin", pluginsdk.SlotRequest{Slot: pluginsdk.SlotTenantConsoleOverview}, grantTo(pluginsdk.RoleTenantOwner, &given)); err == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("slow slot = %v after %s", err, time.Since(started))
	}
}

// The grants of a slot count against the roles the serving process
// declares: a replacement that narrows them to the tenant owner no longer
// renders for an organization member.
func TestManagerGrantsTheSlotOfARestartedPlugin(t *testing.T) {
	drop := filepath.Join(t.TempDir(), "drop")
	manager, _ := startExtensionManager(t, map[string]string{"DROP": drop})
	if err := os.WriteFile(drop, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	killPlugin(t, manager, "extension-plugin")
	var given []pluginsdk.Permission
	if _, err := manager.RenderSlot(t.Context(), "extension-plugin", pluginsdk.SlotRequest{Slot: pluginsdk.SlotTenantHome}, grantTo(pluginsdk.RoleOrganizationMember, &given)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("slot of the narrowed replacement = %v", err)
	}
	if len(given) != 1 || !slices.Equal(given[0].DefaultRoles, []string{pluginsdk.RoleTenantOwner}) {
		t.Fatalf("grant was given %+v, want the replacement's permissions", given)
	}
}

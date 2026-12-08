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
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", event); err != nil {
		t.Fatal(err)
	}
	failing := event
	failing.ID = "e2"
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", failing); err == nil || !strings.Contains(err.Error(), "event e2 refused") {
		t.Fatalf("failing event = %v", err)
	}
	other := event
	other.ID, other.Type = "e3", "tenant.created.v1"
	if err := manager.DeliverEvent(t.Context(), "extension-plugin", other); !errors.Is(err, ErrNotFound) {
		t.Fatalf("undeclared type = %v", err)
	}
	want := []string{`e1 7 member.updated.v1 ` + hookTenant + ` {"tenant_id":"t"}`, `e2 7 member.updated.v1 ` + hookTenant + ` {"tenant_id":"t"}`}
	if got := recorded(t, record); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("recorded %q", got)
	}
}

func TestManagerRendersADeclaredSlot(t *testing.T) {
	manager, _ := startExtensionManager(t, map[string]string{"SLOW": pluginsdk.SlotTenantConsoleOverview})
	html, err := manager.RenderSlot(t.Context(), "extension-plugin", pluginsdk.SlotRequest{Slot: pluginsdk.SlotTenantHome, TenantID: hookTenant, OrganizationSlug: "main", Permissions: []string{"extension-plugin.read"}})
	if err != nil || html != "<p>tenant.home "+hookTenant+" main extension-plugin.read</p>" {
		t.Fatalf("RenderSlot = %q, %v", html, err)
	}
	// The slot permission is not granted, then the slot is not declared.
	for _, request := range []pluginsdk.SlotRequest{{Slot: pluginsdk.SlotTenantHome}, {Slot: "tenant.other", Permissions: []string{"extension-plugin.read"}}} {
		if _, err := manager.RenderSlot(t.Context(), "extension-plugin", request); !errors.Is(err, ErrNotFound) {
			t.Fatalf("RenderSlot(%+v) = %v", request, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := manager.RenderSlot(ctx, "extension-plugin", pluginsdk.SlotRequest{Slot: pluginsdk.SlotTenantConsoleOverview}); err == nil || time.Since(started) > 5*time.Second {
		t.Fatalf("slow slot = %v after %s", err, time.Since(started))
	}
}

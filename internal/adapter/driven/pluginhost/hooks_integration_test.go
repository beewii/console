//go:build integration

package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const hookTenant = "a1b2c3d4-0000-4000-8000-0000000000b1"

// startHooksManager builds the hooks fixture with the example plugin and
// starts them, the fixture with its own variables: the record file and the
// hooks it fails or stalls.
func startHooksManager(t *testing.T, env map[string]string, timeout time.Duration) (*Manager, string, *bytes.Buffer) {
	t.Helper()
	dir := buildPlugins(t)
	buildFixture(t, dir, "hooks-plugin", "./testdata/hooks-plugin")
	record := filepath.Join(t.TempDir(), "record")
	env["RECORD"] = record
	var logs bytes.Buffer
	manager := New(Options{Dir: dir, Env: map[string]map[string]string{"hooks-plugin": env}, StartTimeout: timeout, RestartCooldown: time.Millisecond, Logger: slog.New(slog.NewTextHandler(&logs, nil)), Settings: &fakeSettings{}, Activations: fakeActivations{}})
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	return manager, record, &logs
}

func recorded(t *testing.T, record string) []string {
	t.Helper()
	data, err := os.ReadFile(record)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for index, line := range lines {
		lines[index] = strings.Join(strings.Fields(line), " ")
	}
	return lines
}

func TestManagerCallsTheLifecycleHooks(t *testing.T) {
	manager, record, logs := startHooksManager(t, map[string]string{"FAIL": "OnDisable"}, 5*time.Second)
	ctx := t.Context()
	if err := manager.OnEnable(ctx, "hooks-plugin", hookTenant); err != nil {
		t.Fatalf("OnEnable: %v\n%s", err, logs)
	}
	if err := manager.OnDisable(ctx, "hooks-plugin", hookTenant); err == nil || !strings.Contains(err.Error(), "OnDisable refused") {
		t.Fatalf("a failing OnDisable: error = %v", err)
	}
	if err := manager.OnTenantPurge(ctx, "hooks-plugin", hookTenant); err != nil {
		t.Fatalf("OnTenantPurge: %v", err)
	}
	// While OnEnable runs the tenant has not enabled the plugin, so the Host
	// service refuses its settings.
	want := []string{"OnEnable " + hookTenant + " FailedPrecondition", "OnDisable " + hookTenant, "OnTenantPurge " + hookTenant}
	if got := recorded(t, record); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("hooks = %q, want %q", got, want)
	}
	// The example implements no hook: the SDK answers each with success.
	if err := manager.OnEnable(ctx, "example", hookTenant); err != nil {
		t.Fatalf("OnEnable of a plugin without hooks: %v", err)
	}
	if err := manager.OnEnable(ctx, "missing", hookTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("OnEnable of an unknown plugin: error = %v, want ErrNotFound", err)
	}
	if platform := manager.PlatformPlugins(); len(platform) != 0 {
		t.Fatalf("platform plugins = %v", platform)
	}
}

// A plugin without a UI is restarted for a hook like a UI plugin for a
// request.
func TestManagerRestartsAHeadlessPluginForAHook(t *testing.T) {
	manager, record, logs := startHooksManager(t, map[string]string{}, 5*time.Second)
	before := killPlugin(t, manager, "hooks-plugin")
	time.Sleep(5 * time.Millisecond)
	if err := manager.OnTenantPurge(t.Context(), "hooks-plugin", hookTenant); err != nil {
		t.Fatalf("OnTenantPurge after an exit: %v\n%s", err, logs)
	}
	if after := currentPID(manager, "hooks-plugin"); after == before {
		t.Fatal("the plugin was not restarted")
	}
	if got := recorded(t, record); len(got) != 1 || !strings.HasPrefix(got[0], "OnTenantPurge") {
		t.Fatalf("hooks = %q", got)
	}
}

func TestManagerBoundsAHook(t *testing.T) {
	manager, _, _ := startHooksManager(t, map[string]string{"SLOW": "OnTenantPurge"}, 2*time.Second)
	started := time.Now()
	err := manager.OnTenantPurge(t.Context(), "hooks-plugin", hookTenant)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a stalled hook: error = %v, want a deadline", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("a stalled hook took %v", elapsed)
	}
}

func TestUninstallStartsThePluginAloneForOnUninstall(t *testing.T) {
	dir := buildPlugins(t)
	buildFixture(t, dir, "hooks-plugin", "./testdata/hooks-plugin")
	record := filepath.Join(t.TempDir(), "record")
	options := func(fail string) Options {
		return Options{Dir: dir, Env: map[string]map[string]string{"hooks-plugin": {"RECORD": record, "FAIL": fail}}, StartTimeout: 5 * time.Second, Logger: slog.New(slog.DiscardHandler)}
	}
	if err := Uninstall(t.Context(), options("OnUninstall"), "hooks-plugin"); err == nil || !strings.Contains(err.Error(), "OnUninstall refused") {
		t.Fatalf("a failing OnUninstall: error = %v", err)
	}
	if err := Uninstall(t.Context(), options(""), "hooks-plugin"); err != nil {
		t.Fatalf("Uninstall: %v", err)
	}
	if got := recorded(t, record); len(got) != 2 || got[1] != "OnUninstall - uninstall" {
		t.Fatalf("hooks = %q, want OnUninstall with the uninstall lifecycle", got)
	}
	if err := Uninstall(t.Context(), options(""), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Uninstall of an unknown plugin: error = %v, want ErrNotFound", err)
	}
	if err := Uninstall(t.Context(), options(""), "../example"); err == nil {
		t.Fatal("a path was accepted as a plugin name")
	}
}

func TestStartAloneTellsATenantPluginItIsOff(t *testing.T) {
	dir := buildPlugins(t)
	buildFixture(t, dir, "hooks-plugin", "./testdata/hooks-plugin")
	record := filepath.Join(t.TempDir(), "record")
	options := Options{Dir: dir, Env: map[string]map[string]string{"hooks-plugin": {"RECORD": record}}, StartTimeout: 5 * time.Second, Logger: slog.New(slog.DiscardHandler)}
	lone, err := StartAlone(t.Context(), options, "hooks-plugin", "")
	if err != nil {
		t.Fatal(err)
	}
	defer lone.Close()
	if lone.Plugin().Name != "hooks-plugin" {
		t.Fatalf("plugin = %+v", lone.Plugin())
	}
	if err := lone.OnDisable(t.Context(), hookTenant); err != nil {
		t.Fatal(err)
	}
	if got := recorded(t, record); len(got) != 1 || got[0] != "OnDisable "+hookTenant {
		t.Fatalf("hooks = %q", got)
	}
}

// A hook waiting for a restart that another caller holds fails once its
// start timeout expires, instead of waiting for the restart.
func TestManagerBoundsAHookWaitingForARestart(t *testing.T) {
	manager, _, _ := startHooksManager(t, map[string]string{}, time.Second)
	manager.mu.Lock()
	loaded := manager.entries["hooks-plugin"]
	manager.mu.Unlock()
	loaded.restart.Lock()
	released := false
	defer func() {
		if !released {
			loaded.restart.Unlock()
		}
	}()
	started := time.Now()
	err := manager.OnTenantPurge(t.Context(), "hooks-plugin", hookTenant)
	elapsed := time.Since(started)
	loaded.restart.Unlock()
	released = true
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a hook behind a restart: error = %v, want a deadline", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("a hook behind a restart took %v", elapsed)
	}
	// The plugin serves the next hook.
	if err := manager.OnTenantPurge(t.Context(), "hooks-plugin", hookTenant); err != nil {
		t.Fatal(err)
	}
}

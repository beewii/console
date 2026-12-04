//go:build integration

package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/beewii/console/pkg/pluginsdk"
)

// buildPlugins builds the example plugin and the UI fixture into one
// directory and returns it.
func buildPlugins(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, pkg := range map[string]string{"example": "../../../../plugins/example", "ui-plugin": "./testdata/ui-plugin"} {
		build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, name), pkg)
		build.Env = append(os.Environ(), "CGO_ENABLED=0")
		if output, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, output)
		}
	}
	return dir
}

func startManager(t *testing.T, dir string, cooldown time.Duration) (*Manager, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	manager.options.RestartCooldown = cooldown
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	return manager, &logs
}

func killPlugin(t *testing.T, manager *Manager, name string) int {
	t.Helper()
	manager.mu.Lock()
	loaded := manager.entries[name]
	manager.mu.Unlock()
	loaded.mu.Lock()
	client := loaded.client
	loaded.mu.Unlock()
	pid := client.ReattachConfig().Pid
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !client.Exited() {
		if time.Now().After(deadline) {
			t.Fatalf("plugin %s did not exit", name)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return pid
}

func currentPID(manager *Manager, name string) int {
	manager.mu.Lock()
	loaded := manager.entries[name]
	manager.mu.Unlock()
	loaded.mu.Lock()
	defer loaded.mu.Unlock()
	return loaded.client.ReattachConfig().Pid
}

func TestManagerLoadsPluginsAndRefusesARenamedCopy(t *testing.T) {
	dir := buildPlugins(t)
	data, err := os.ReadFile(filepath.Join(dir, "example"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "renamed"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	manager, logs := startManager(t, dir, time.Second)

	plugins := manager.Plugins()
	if len(plugins) != 2 || plugins[0].Name != "example" || !plugins[0].HasUI || plugins[1].Name != "ui-plugin" || !plugins[1].HasUI {
		t.Fatalf("plugins = %+v\n%s", plugins, logs)
	}
	if plugins[0].Version != "0.1.0" || plugins[0].DisplayName != "Example plugin" {
		t.Fatalf("example = %+v", plugins[0])
	}
	if !bytes.Contains(logs.Bytes(), []byte(`plugin=renamed`)) || !bytes.Contains(logs.Bytes(), []byte("not as its file name")) {
		t.Fatalf("renamed copy not refused:\n%s", logs)
	}
	if target, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); err != nil || target.Port == 0 {
		t.Fatalf("UITarget(example) = %+v, %v", target, err)
	}
}

func TestManagerRefusesAnotherProtocolVersion(t *testing.T) {
	dir := buildPlugins(t)
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "old-protocol"), "./testdata/old-protocol")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build old-protocol: %v\n%s", err, output)
	}
	manager, logs := startManager(t, dir, time.Second)

	plugins := manager.Plugins()
	if len(plugins) != 2 || plugins[0].Name != "example" || plugins[1].Name != "ui-plugin" {
		t.Fatalf("plugins = %+v\n%s", plugins, logs)
	}
	for _, want := range []string{"level=WARN", "plugin not loaded", "plugin=old-protocol", "incompatible API version with plugin. Plugin version: 1, Client versions: [2]"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("old protocol not refused with %q:\n%s", want, logs)
		}
	}
}

func buildFixture(t *testing.T, dir, name, pkg string) {
	t.Helper()
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, name), pkg)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", name, err, output)
	}
}

func TestManagerRefusesAnInvalidManifest(t *testing.T) {
	dir := buildPlugins(t)
	buildFixture(t, dir, "invalid-manifest", "./testdata/invalid-manifest")
	manager, logs := startManager(t, dir, time.Second)

	plugins := manager.Plugins()
	if len(plugins) != 2 || plugins[0].Name != "example" || plugins[1].Name != "ui-plugin" {
		t.Fatalf("plugins = %+v\n%s", plugins, logs)
	}
	for _, want := range []string{"level=WARN", "plugin not loaded", "plugin=invalid-manifest", "manifest: routes: the plugin declares routes but serves no UI"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("invalid manifest not refused with %q:\n%s", want, logs)
		}
	}
	// The example declares its manifest; the fixture, a tenant plugin by
	// default, declares console and member pages.
	example := plugins[0].Manifest
	if example.Scope != pluginsdk.ScopeTenant || len(example.Routes) != 1 || example.Routes[0] != (pluginsdk.Route{Prefix: "/", Host: pluginsdk.RouteHostTenant, Access: pluginsdk.RouteAccessAdmin, Permission: "example.manage"}) {
		t.Fatalf("example manifest = %+v", example)
	}
	if plugins[1].Manifest.Scope != pluginsdk.ScopeTenant || len(plugins[1].Manifest.Routes) != 2 {
		t.Fatalf("ui-plugin manifest = %+v", plugins[1].Manifest)
	}
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); err != nil {
		t.Fatalf("ui-plugin target: %v", err)
	}
}

// A binary replaced by one with an invalid manifest is not restarted, and
// the manifest last accepted stays.
func TestManagerRefusesARestartIntoAnInvalidManifest(t *testing.T) {
	dir := buildPlugins(t)
	manager, logs := startManager(t, dir, time.Millisecond)
	before := manager.Plugins()[0]
	killPlugin(t, manager, "example")
	buildFixture(t, dir, "example", "./testdata/invalid-manifest")

	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(logs.String(), "plugin not restarted") {
		if _, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("UITarget error = %v, want ErrUnavailable", err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no restart refusal:\n%s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "manifest: routes: the plugin declares routes but serves no UI") {
		t.Fatalf("restart not refused for the manifest:\n%s", logs)
	}
	if after := manager.Plugins()[0]; after.Name != "example" || len(after.Manifest.Routes) != 1 || after.Manifest.Routes[0] != before.Manifest.Routes[0] {
		t.Fatalf("manifest after a refused restart = %+v, want %+v", after, before)
	}
}

// A plugin replaced by one of another scope restarts from its new mount,
// and the old mount gets no target.
func TestManagerChecksTheScopeOfARestartedPlugin(t *testing.T) {
	dir := buildPlugins(t)
	manager, logs := startManager(t, dir, time.Millisecond)
	if _, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopePlatform); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UITarget(platform) of a tenant plugin = %v", err)
	}
	if before, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); err != nil || len(before.Routes) != 1 {
		t.Fatalf("UITarget(tenant) = %+v, %v, want the example route", before, err)
	}
	killPlugin(t, manager, "example")
	buildFixture(t, dir, "example", "./testdata/platform-ui")

	// The first request comes from the new mount: it restarts the plugin.
	var target Target
	deadline := time.Now().Add(10 * time.Second)
	for {
		var err error
		if target, err = manager.UITarget(t.Context(), "example", pluginsdk.ScopePlatform); err == nil {
			break
		}
		if !errors.Is(err, ErrUnavailable) || time.Now().After(deadline) {
			t.Fatalf("UITarget(platform) after the replacement = %v\n%s", err, logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if target.Port == 0 || !strings.Contains(logs.String(), "plugin restarted") {
		t.Fatalf("no restart: %+v\n%s", target, logs)
	}
	// The target carries the routes and permissions of the process that
	// serves it.
	if len(target.Routes) != 2 || target.Routes[0].Host != pluginsdk.RouteHostBase || len(target.Permissions) != 1 || target.Permissions[0].Key != "example.manage" {
		t.Fatalf("target after the restart = %+v, want the replacement's base routes", target)
	}
	if _, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UITarget(tenant) after the restart = %v", err)
	}
	if scope := manager.Plugins()[0].Manifest.Scope; scope != pluginsdk.ScopePlatform {
		t.Fatalf("published scope = %v", scope)
	}
}

// A request of the old scope may restart a replacement of another scope, but
// it gets no target.
func TestManagerRefusesTheRestartingRequestOfAnotherScope(t *testing.T) {
	dir := buildPlugins(t)
	manager, logs := startManager(t, dir, time.Millisecond)
	killPlugin(t, manager, "example")
	buildFixture(t, dir, "example", "./testdata/platform-ui")

	deadline := time.Now().Add(10 * time.Second)
	for {
		_, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if !errors.Is(err, ErrUnavailable) || time.Now().After(deadline) {
			t.Fatalf("UITarget(tenant) = %v\n%s", err, logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(logs.String(), "plugin restarted") {
		t.Fatalf("the tenant request was refused without restarting the plugin:\n%s", logs)
	}
	if target, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopePlatform); err != nil || target.Port == 0 {
		t.Fatalf("UITarget(platform) = %+v, %v", target, err)
	}
}

// An exited platform plugin stays invisible to the tenant mount: during its
// cooldown it is not found there, and unavailable on its own mount.
func TestManagerHidesAnExitedPluginFromAnotherScope(t *testing.T) {
	dir := buildPlugins(t)
	buildFixture(t, dir, "platform-ui", "./testdata/platform-ui")
	manager, _ := startManager(t, dir, time.Hour)
	killPlugin(t, manager, "platform-ui")
	if _, err := manager.UITarget(t.Context(), "platform-ui", pluginsdk.ScopeTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UITarget(tenant) of an exited platform plugin = %v, want ErrNotFound", err)
	}
	if _, err := manager.UITarget(t.Context(), "platform-ui", pluginsdk.ScopePlatform); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget(platform) during the cooldown = %v, want ErrUnavailable", err)
	}
}

func TestStartStopsLaunchedPluginsWhenTheDirectoryCheckFails(t *testing.T) {
	dir := buildPlugins(t)
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "chmod-dir"), "./testdata/chmod-dir")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build chmod-dir: %v\n%s", err, output)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	if err := manager.Start(t.Context()); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("Start error = %v, want the directory refusal\n%s", err, logs.String())
	}
	manager.mu.Lock()
	launched := manager.entries["chmod-dir"]
	manager.mu.Unlock()
	if launched == nil {
		t.Fatalf("chmod-dir was not launched before the failure\n%s", logs.String())
	}
	if _, client, _ := launched.state(); !client.Exited() {
		t.Fatal("a plugin launched before the failure still runs")
	}
}

func TestManagerRestartsADeadPluginAfterTheCooldown(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), 3*time.Second)
	before, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant)
	if err != nil {
		t.Fatal(err)
	}
	oldPID := killPlugin(t, manager, "ui-plugin")

	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget during the cooldown error = %v, want ErrUnavailable", err)
	}
	var after Target
	deadline := time.Now().Add(10 * time.Second)
	for {
		if after, err = manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); err == nil {
			break
		}
		if !errors.Is(err, ErrUnavailable) || time.Now().After(deadline) {
			t.Fatalf("UITarget after the cooldown error = %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if after.Token == before.Token || after.Token == "" {
		t.Fatal("the UI token was not regenerated on restart")
	}
	if currentPID(manager, "ui-plugin") == oldPID {
		t.Fatal("the plugin was not restarted")
	}
}

func TestManagerRefusesARestartFromADirectoryOthersCanWrite(t *testing.T) {
	dir := buildPlugins(t)
	manager, logs := startManager(t, dir, time.Second)
	killPlugin(t, manager, "ui-plugin")
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	time.Sleep(time.Second)
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget error = %v, want ErrUnavailable", err)
	}
	if !bytes.Contains(logs.Bytes(), []byte("writable by group or others")) {
		t.Fatalf("no refusal logged:\n%s", logs)
	}
}

func TestManagerKeepsTheCooldownForACancelledRequest(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), time.Second)
	killPlugin(t, manager, "ui-plugin")
	time.Sleep(time.Second)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manager.UITarget(cancelled, "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled UITarget error = %v, want ErrUnavailable", err)
	}
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); err != nil {
		t.Fatalf("a cancelled request used up the cooldown: %v", err)
	}
}

// The request that starts a restart may go away during the handshake: the
// restart still completes for the requests waiting on it.
func TestManagerFinishesARestartWhoseRequestIsCancelled(t *testing.T) {
	manager, logs := startManager(t, buildPlugins(t), time.Second)
	oldPID := killPlugin(t, manager, "ui-plugin")
	time.Sleep(time.Second)
	first, cancel := context.WithCancel(t.Context())
	var started sync.WaitGroup
	started.Go(func() { _, _ = manager.UITarget(first, "ui-plugin", pluginsdk.ScopeTenant) })
	time.Sleep(20 * time.Millisecond)
	cancel()
	target, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant)
	started.Wait()
	if err != nil || target.Port == 0 {
		t.Fatalf("waiting request = %+v, %v\n%s", target, err, logs)
	}
	if currentPID(manager, "ui-plugin") == oldPID {
		t.Fatal("plugin was not restarted")
	}
}

func TestManagerTargetReachesThePluginUIWithItsTokenOnly(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), time.Second)
	target, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant)
	if err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/settings", target.Port)
	for token, want := range map[string]int{"": http.StatusForbidden, "wrong": http.StatusForbidden, target.Token: http.StatusOK} {
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if token != "" {
			request.Header.Set(pluginsdk.HeaderToken, token)
		}
		request.Header.Set(pluginsdk.HeaderTenantID, "tenant-1")
		request.Header.Set(pluginsdk.HeaderBasePath, "/plugins/ui-plugin/")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("token %q: status %d, want %d", token, response.StatusCode, want)
		}
		if want == http.StatusOK && string(body) != "ui-plugin /settings tenant=tenant-1 base=/plugins/ui-plugin/" {
			t.Fatalf("body = %q", body)
		}
	}
}

func TestManagerRestartsOnceForConcurrentRequests(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), time.Second)
	killPlugin(t, manager, "ui-plugin")
	time.Sleep(time.Second)

	tokens := make([]string, 8)
	var requests sync.WaitGroup
	for index := range tokens {
		requests.Go(func() {
			if target, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); err == nil {
				tokens[index] = target.Token
			}
		})
	}
	requests.Wait()
	for _, token := range tokens {
		if token == "" || token != tokens[0] {
			t.Fatalf("tokens = %v, want one restart shared by every request", tokens)
		}
	}
}

func TestShutdownRefusesLaterRestarts(t *testing.T) {
	manager, _ := startManager(t, buildPlugins(t), time.Second)
	manager.Shutdown()
	time.Sleep(time.Second)
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("UITarget after Shutdown error = %v, want ErrUnavailable", err)
	}
}

// recordingGrants records each seed, fails those of fail and blocks those of
// block until their context ends.
type recordingGrants struct {
	mu       sync.Mutex
	calls    map[string][]map[string][]string
	fail     string
	block    string
	failures int
}

func (g *recordingGrants) Seed(ctx context.Context, plugin string, defaults map[string][]string) error {
	if plugin == g.block {
		<-ctx.Done()
		return ctx.Err()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if plugin == g.fail {
		g.failures++
		return errors.New("database down")
	}
	if g.calls == nil {
		g.calls = map[string][]map[string][]string{}
	}
	g.calls[plugin] = append(g.calls[plugin], defaults)
	return nil
}

func (g *recordingGrants) seeded(plugin string) []map[string][]string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls[plugin])
}

func TestManagerSeedsGrantsBeforeServingAPlugin(t *testing.T) {
	dir := buildPlugins(t)
	grants := &recordingGrants{}
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	manager.options.Grants, manager.options.RestartCooldown = grants, time.Millisecond
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	want := map[string][]string{"ui-plugin.manage": {"tenant:owner"}, "ui-plugin.use": {"organization:member", "organization:admin"}}
	if got := grants.seeded("ui-plugin"); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("ui-plugin seeds = %v", got)
	}
	if got := grants.seeded("example"); len(got) != 1 || !reflect.DeepEqual(got[0], map[string][]string{"example.manage": {"tenant:owner"}}) {
		t.Fatalf("example seeds = %v", got)
	}
	target, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant)
	if err != nil || len(target.Permissions) != 2 || target.Permissions[1].Key != "ui-plugin.use" || !slices.Equal(target.Permissions[1].DefaultRoles, []string{"organization:member", "organization:admin"}) {
		t.Fatalf("target = %+v, %v", target, err)
	}

	// Every start of the plugin seeds the declaration of its process.
	restart := func(scope pluginsdk.Scope) {
		t.Helper()
		killPlugin(t, manager, "ui-plugin")
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := manager.UITarget(t.Context(), "ui-plugin", scope); err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no restart:\n%s", logs.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	restart(pluginsdk.ScopeTenant)
	buildFixture(t, dir, "ui-plugin", "./testdata/platform-ui")
	restart(pluginsdk.ScopePlatform)
	if got := grants.seeded("ui-plugin"); len(got) != 3 || !reflect.DeepEqual(got[2], map[string][]string{"ui-plugin.manage": {"admin:platform"}}) {
		t.Fatalf("seeds after two restarts = %v", got)
	}
}

// A plugin whose grants cannot be written is not served; the others are.
func TestManagerSkipsAPluginWhoseGrantsFail(t *testing.T) {
	dir := buildPlugins(t)
	grants := &recordingGrants{fail: "ui-plugin"}
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	manager.options.Grants = grants
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	plugins := manager.Plugins()
	if len(plugins) != 1 || plugins[0].Name != "example" || !strings.Contains(logs.String(), "grants: database down") {
		t.Fatalf("plugins = %+v\n%s", plugins, logs.String())
	}
	if _, err := manager.UITarget(t.Context(), "example", pluginsdk.ScopeTenant); err != nil {
		t.Fatalf("example target: %v", err)
	}
	if _, err := manager.UITarget(t.Context(), "ui-plugin", pluginsdk.ScopeTenant); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ui-plugin target: %v", err)
	}
}

// A seed that hangs ends with the start timeout and skips its plugin only.
func TestManagerBoundsTheGrantsSeed(t *testing.T) {
	dir := buildPlugins(t)
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	manager.options.Grants, manager.options.StartTimeout = &recordingGrants{block: "ui-plugin"}, 2*time.Second
	started := time.Now()
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	if elapsed := time.Since(started); elapsed > 10*time.Second {
		t.Fatalf("Start took %v", elapsed)
	}
	if plugins := manager.Plugins(); len(plugins) != 1 || plugins[0].Name != "example" || !strings.Contains(logs.String(), "grants: context deadline exceeded") {
		t.Fatalf("plugins = %+v\n%s", plugins, logs.String())
	}
}

// A route under an undeclared permission refuses the plugin before it is
// initialized, and no grant is written for it.
func TestManagerRefusesAnUndeclaredRoutePermission(t *testing.T) {
	dir := buildPlugins(t)
	buildFixture(t, dir, "invalid-manifest", "./testdata/invalid-manifest")
	grants := &recordingGrants{}
	var logs bytes.Buffer
	manager := newTestManager(t, dir, &logs)
	manager.options.Grants = grants
	manager.options.Env = map[string]map[string]string{"invalid-manifest": {"INVALID_PERMISSION": "1"}}
	if err := manager.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Shutdown)
	if len(manager.Plugins()) != 2 || !strings.Contains(logs.String(), `manifest: routes[0].permission: \"invalid-manifest.missing\" is not declared`) {
		t.Fatalf("plugins = %+v\n%s", manager.Plugins(), logs.String())
	}
	if got := grants.seeded("invalid-manifest"); len(got) != 0 {
		t.Fatalf("grants written for a refused plugin: %v", got)
	}
}

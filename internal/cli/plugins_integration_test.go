//go:build integration && linux

package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func buildBinary(t *testing.T, output, pkg string) {
	t.Helper()
	build := exec.Command("go", "build", "-trimpath", "-o", output, pkg)
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", pkg, err, out)
	}
}

// serveLogs collects the stderr of serve while a test reads it.
type serveLogs struct {
	mu    sync.Mutex
	lines bytes.Buffer
	done  chan struct{}
}

func (l *serveLogs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lines.String()
}

// startServe runs serve with the example plugin and returns it once the
// plugin is loaded, with the PID of the plugin process.
func startServe(t *testing.T, binary, pluginsDir, databaseURL string, extraEnv ...string) (*exec.Cmd, int, *serveLogs) {
	t.Helper()
	serve := exec.Command(binary, "serve")
	serve.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"CONSOLE_ENVIRONMENT=development",
		"CONSOLE_HTTP_ADDRESS=127.0.0.1:0",
		"CONSOLE_DATABASE_AUTO_MIGRATE=true",
		"CONSOLE_DATABASE_URL=" + databaseURL,
		"CONSOLE_DATABASE_MIGRATION_URL=" + databaseURL,
		"CONSOLE_PROVISIONING_DATABASE_URL=" + databaseURL,
		"CONSOLE_WEBHOOK_DATABASE_URL=" + databaseURL,
		"CONSOLE_PLUGINS_DIR=" + pluginsDir,
	}
	serve.Env = append(serve.Env, extraEnv...)
	stderr, err := serve.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if serve.ProcessState == nil {
			_ = serve.Process.Kill()
			_ = serve.Wait()
		}
	})

	logs := &serveLogs{done: make(chan struct{})}
	loaded := make(chan struct{})
	go func() {
		defer close(logs.done)
		scanner := bufio.NewScanner(stderr)
		signaled := false
		for scanner.Scan() {
			logs.mu.Lock()
			logs.lines.WriteString(scanner.Text() + "\n")
			logs.mu.Unlock()
			if !signaled && strings.Contains(scanner.Text(), `msg="plugin loaded" plugin=example`) {
				signaled = true
				close(loaded)
			}
		}
	}()
	select {
	case <-loaded:
	case <-time.After(30 * time.Second):
		t.Fatalf("plugin not loaded:\n%s", logs.String())
	}
	child := childOf(t, serve.Process.Pid)
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	return serve, child, logs
}

func childOf(t *testing.T, parent int) int {
	t.Helper()
	stats, err := filepath.Glob("/proc/[0-9]*/stat")
	if err != nil {
		t.Fatal(err)
	}
	for _, stat := range stats {
		data, err := os.ReadFile(stat)
		if err != nil {
			continue
		}
		// The command name may contain spaces; the fields follow its ")".
		fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:]))
		if len(fields) > 1 && fields[1] == strconv.Itoa(parent) {
			pid, _ := strconv.Atoi(filepath.Base(filepath.Dir(stat)))
			return pid
		}
	}
	t.Fatalf("no child process of %d", parent)
	return 0
}

// waitGone waits until pid has exited; a zombie awaiting its reaper counts.
func waitGone(t *testing.T, pid int, logs *serveLogs) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return
		}
		if fields := strings.Fields(string(data[bytes.LastIndexByte(data, ')')+1:])); len(fields) > 0 && fields[0] == "Z" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("plugin process %d still runs:\n%s", pid, logs.String())
}

// ownDatabase creates a database for this test only, which serve migrates on
// start: the migration tests of other packages, run meanwhile on the shared
// one, step it down and up, and serve writes the plugin grants on load.
func ownDatabase(t *testing.T, databaseURL string) string {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	name := "cli_plugins_" + strings.ToLower(rand.Text())
	if _, err := conn.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), databaseURL)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		_, _ = conn.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Path = "/" + name
	return parsed.String()
}

func TestServeRunsPluginsWithoutTheHostEnvironment(t *testing.T) {
	databaseURL := os.Getenv("CONSOLE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("CONSOLE_TEST_DATABASE_URL is not set")
	}
	databaseURL = ownDatabase(t, databaseURL)
	dir := t.TempDir()
	pluginsDir := filepath.Join(dir, "plugins")
	binary := filepath.Join(dir, "console")
	buildBinary(t, binary, "../../cmd/console")
	buildBinary(t, filepath.Join(pluginsDir, "example"), "../../plugins/example")

	t.Run("environment and SIGTERM", func(t *testing.T) {
		serve, child, logs := startServe(t, binary, pluginsDir, databaseURL,
			"CONSOLE_PLUGIN_EXAMPLE__API_TOKEN=example-token",
			"CONSOLE_PLUGIN_OTHER__API_TOKEN=other-token")
		environ, err := os.ReadFile("/proc/" + strconv.Itoa(child) + "/environ")
		if err != nil {
			t.Fatal(err)
		}
		variables := map[string]bool{}
		for _, variable := range bytes.Split(environ, []byte{0}) {
			variables[string(variable)] = true
		}
		// Never print the environment: it would hold the database URL.
		if bytes.Contains(environ, []byte("CONSOLE_")) || bytes.Contains(environ, []byte(databaseURL)) {
			t.Fatal("the plugin inherited a host variable")
		}
		if !variables["API_TOKEN=example-token"] || bytes.Contains(environ, []byte("other-token")) {
			t.Fatal("the plugin did not receive its own variable only")
		}
		if !strings.Contains(logs.String(), `msg="plugin variables ignored, no plugin has their name" plugin=other`) {
			t.Fatalf("unclaimed variable not reported:\n%s", logs.String())
		}
		if !bytes.Contains(environ, []byte("PLUGIN_LOG_LEVEL=INFO")) {
			t.Fatal("the plugin did not receive PLUGIN_LOG_LEVEL")
		}
		if err := serve.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		<-logs.done
		if err := serve.Wait(); err != nil {
			t.Fatalf("serve exit: %v\n%s", err, logs.String())
		}
		if !strings.Contains(logs.String(), `msg="plugins stopped" count=1`) {
			t.Fatalf("plugins not stopped by Shutdown:\n%s", logs.String())
		}
		waitGone(t, child, logs)
	})

	t.Run("SIGKILL of the host", func(t *testing.T) {
		serve, child, logs := startServe(t, binary, pluginsDir, databaseURL)
		if err := serve.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		waitGone(t, child, logs)
	})

	// The serves above migrated the database. Offer starts the plugin alone
	// and replaces its offer from the current revision; uninstall starts it
	// alone, whose OnUninstall the example leaves to the SDK, then deletes
	// what the console keeps for it.
	commandEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"CONSOLE_ENVIRONMENT=development",
		"CONSOLE_DATABASE_URL=" + databaseURL,
		"CONSOLE_DATABASE_MIGRATION_URL=" + databaseURL,
		"CONSOLE_PROVISIONING_DATABASE_URL=" + databaseURL,
		"CONSOLE_WEBHOOK_DATABASE_URL=" + databaseURL,
		"CONSOLE_PLUGINS_DIR=" + pluginsDir,
	}
	t.Run("offer and uninstall", func(t *testing.T) {
		conn, err := pgx.Connect(t.Context(), databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		for revision, audience := range []string{"all", "none"} {
			offer := exec.Command(binary, "plugins", "offer", "example", "--"+audience)
			offer.Env = commandEnv
			if out, err := offer.CombinedOutput(); err != nil || !strings.Contains(string(out), "Offer of plugin example saved") {
				t.Fatalf("offer --%s: %v\n%s", audience, err, out)
			}
			var stored string
			var storedRevision int
			if err := conn.QueryRow(t.Context(), `SELECT audience, revision FROM plugin_offers WHERE plugin_name = 'example'`).Scan(&stored, &storedRevision); err != nil || stored != audience || storedRevision != revision+1 {
				t.Fatalf("offer after --%s = %s %d, %v", audience, stored, storedRevision, err)
			}
		}
		unknown := exec.Command(binary, "plugins", "offer", "missing", "--all")
		unknown.Env = commandEnv
		if out, err := unknown.CombinedOutput(); err == nil {
			t.Fatalf("offer of an unknown plugin succeeded:\n%s", out)
		}
		// An unknown name is refused, with no offer stored; an offered plugin
		// that no longer starts can still be withdrawn from every tenant,
		// untold.
		withdraw := exec.Command(binary, "plugins", "offer", "missing", "--none")
		withdraw.Env = commandEnv
		if out, err := withdraw.CombinedOutput(); err == nil {
			t.Fatalf("withdrawal of an unknown plugin succeeded:\n%s", out)
		}
		var stray int
		if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM plugin_offers WHERE plugin_name = 'missing'`).Scan(&stray); err != nil || stray != 0 {
			t.Fatalf("stray offers = %d, %v", stray, err)
		}
		if _, err := conn.Exec(t.Context(), `INSERT INTO plugin_offers (plugin_name, audience, revision) VALUES ('missing', 'all', 1)`); err != nil {
			t.Fatal(err)
		}
		withdraw = exec.Command(binary, "plugins", "offer", "missing", "--none")
		withdraw.Env = commandEnv
		if out, err := withdraw.CombinedOutput(); err != nil || !strings.Contains(string(out), "plugin not started") {
			t.Fatalf("withdrawal of an offered plugin that does not start: %v\n%s", err, out)
		}
		if _, err := conn.Exec(t.Context(), `DELETE FROM plugin_offers WHERE plugin_name = 'missing'`); err != nil {
			t.Fatal(err)
		}
		uninstall := exec.Command(binary, "plugins", "uninstall", "example")
		uninstall.Env = commandEnv
		if out, err := uninstall.CombinedOutput(); err != nil || !strings.Contains(string(out), "Plugin example uninstalled") {
			t.Fatalf("uninstall: %v\n%s", err, out)
		}
		var offers int
		if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM plugin_offers WHERE plugin_name = 'example'`).Scan(&offers); err != nil || offers != 0 {
			t.Fatalf("offers after uninstall = %d, %v", offers, err)
		}
		missing := exec.Command(binary, "plugins", "uninstall", "missing")
		missing.Env = uninstall.Env
		if out, err := missing.CombinedOutput(); err == nil {
			t.Fatalf("uninstall of an unknown plugin succeeded:\n%s", out)
		}
	})
}

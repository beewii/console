//go:build integration

package cli

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/config"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenancydomain "github.com/beewii/console/internal/core/tenancy/domain"
	tenancyservice "github.com/beewii/console/internal/core/tenancy/service"
)

// localeApplication is a draft.3 App Covenant application: every unit has an
// ETag, a PUT honors If-Match and keeps the ETag of an identical write, and
// every effective change publishes an event carrying the member key and the
// resulting ETag. A person can also choose a language in it (choose).
type localeApplication struct {
	mu          sync.Mutex
	units       map[string]map[string]string
	versions    map[string]int
	events      []map[string]any
	memberPuts  map[string]int
	sequenceTag string
}

func newLocaleApplication(tag string) *localeApplication {
	return &localeApplication{units: map[string]map[string]string{}, versions: map[string]int{}, memberPuts: map[string]int{}, sequenceTag: tag}
}

func (a *localeApplication) etag(path string) string {
	return `W/"` + a.sequenceTag + "-" + strconv.Itoa(a.versions[path]) + `"`
}

func (a *localeApplication) unit(path string) (map[string]string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	body, ok := a.units[path]
	return maps.Clone(body), ok
}

func (a *localeApplication) puts(path string) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.memberPuts[path]
}

// apply stores a change and publishes its event; the caller holds the lock.
func (a *localeApplication) apply(path string, body map[string]string, requestID string) {
	previous, existed := a.units[path]
	if existed && maps.Equal(previous, body) {
		return
	}
	a.units[path] = body
	a.versions[path]++
	segments := strings.Split(strings.TrimPrefix(path, "/v1/"), "/")
	family := map[string]string{"tenants": "tenant", "domains": "tenant_domain", "organizations": "organization", "members": "member", "teams": "team"}[segments[len(segments)-2]]
	key := map[string]string{"tenant_id": segments[1]}
	if family == "member" && strings.Contains(path, "/organizations/") {
		family = "organization_membership"
	} else if family == "member" {
		key["member_id"] = segments[3]
	}
	verb := "updated"
	if !existed {
		verb = "created"
	}
	a.events = append(a.events, map[string]any{
		"type": family + "." + verb + ".v1", "time": time.Now().UTC().Format(time.RFC3339Nano), "requestid": requestID,
		"sequence": strconv.Itoa(len(a.events) + 1), "data": map[string]any{"resource_type": family, "key": key, "etag": a.etag(path)},
	})
}

// choose is the person choosing a language in the application: it writes
// only the locale and publishes member.updated.v1 with its own request ID.
func (a *localeApplication) choose(path, locale string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	body := maps.Clone(a.units[path])
	body["locale"] = locale
	a.apply(path, body, "abcdefabcdefabcdefabcdefabcdef01")
}

func (a *localeApplication) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	write := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/manifest":
		write(http.StatusOK, map[string]string{"name": "locale", "version": "1", "contract_version": "0.1.0-draft.3"})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/events/cursor":
		write(http.StatusOK, map[string]string{"cursor": strconv.Itoa(len(a.events))})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/events":
		after, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		items := append([]map[string]any{}, a.events[min(after, len(a.events)):]...)
		write(http.StatusOK, map[string]any{"items": items, "next_cursor": strconv.Itoa(len(a.events)), "has_more": false})
	case r.Method == http.MethodPut:
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			write(http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_json"}})
			return
		}
		if strings.Count(r.URL.Path, "/") == 5 && strings.Contains(r.URL.Path, "/members/") {
			a.memberPuts[r.URL.Path]++
		}
		_, exists := a.units[r.URL.Path]
		if condition := r.Header.Get("If-Match"); condition != "" && (!exists || condition != a.etag(r.URL.Path)) {
			write(http.StatusPreconditionFailed, map[string]any{"error": map[string]string{"code": "precondition_failed"}})
			return
		}
		a.apply(r.URL.Path, body, r.Header.Get("X-Request-ID"))
		w.Header().Set("ETag", a.etag(r.URL.Path))
		write(http.StatusOK, body)
	case r.Method == http.MethodGet:
		if body, ok := a.units[r.URL.Path]; ok {
			w.Header().Set("ETag", a.etag(r.URL.Path))
			write(http.StatusOK, body)
			return
		}
		keyField := map[string]string{"members": "member_id", "organizations": "organization_id", "teams": "team_id"}[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]]
		if keyField == "" {
			write(http.StatusNotFound, map[string]any{"error": map[string]string{"code": "not_found"}})
			return
		}
		items := []map[string]any{}
		for path, body := range a.units {
			id, child := strings.CutPrefix(path, r.URL.Path+"/")
			if child && !strings.Contains(id, "/") {
				items = append(items, map[string]any{"key": map[string]string{keyField: id}, "representation": body, "etag": a.etag(path)})
			}
		}
		write(http.StatusOK, map[string]any{"items": items, "next_cursor": nil})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// TestLocaleChosenInOneApplicationReachesTheConsoleAndTheOthers runs the
// synchronization model end to end with two draft.3 applications: a language
// chosen in one is adopted by the console and written to the other, never
// back to the first, and a language chosen in the console reaches both.
func TestLocaleChosenInOneApplicationReachesTheConsoleAndTheOthers(t *testing.T) {
	databaseURL := os.Getenv("CONSOLE_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("CONSOLE_TEST_DATABASE_URL is not set")
	}
	ctx := t.Context()
	if _, err := persistence.Migrate(ctx, databaseURL, persistence.MigrationUp); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	owner, err := persistence.Open(ctx, databaseURL, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, statement := range []string{`DELETE FROM app_member_sync`, `DELETE FROM team_memberships`, `DELETE FROM teams`, `DELETE FROM tenancy_events`, `DELETE FROM organization_memberships`, `DELETE FROM organizations`, `DELETE FROM users`, `DELETE FROM tenant_domains`, `DELETE FROM tenants`, `DELETE FROM app_sync_cursors`, `DELETE FROM app_event_cursors`} {
			if _, err := owner.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
		owner.Close()
		if _, err := persistence.Migrate(context.Background(), databaseURL, persistence.MigrationDownAll); err != nil {
			t.Errorf("migrate down: %v", err)
		}
	})
	provisioner, err := persistence.Open(ctx, roleURL(t, databaseURL, "console_provisioner"), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provisioner.Close)
	consoleApp, err := persistence.Open(ctx, roleURL(t, databaseURL, "console_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consoleApp.Close)

	serverTLS, certFile, keyFile, caFile := certificates(t)
	chat, xolo := newLocaleApplication("c"), newLocaleApplication("x")
	var applications []config.Application
	for id, application := range map[string]*localeApplication{"chat": chat, "xolo": xolo} {
		server := httptest.NewUnstartedServer(application)
		server.TLS = serverTLS
		server.StartTLS()
		t.Cleanup(server.Close)
		applications = append(applications, config.Application{ID: id, Name: id, ProvisioningURL: server.URL, PublicURL: "https://" + id + ".example.com", LaunchPath: "/"})
	}
	cfg := config.Config{
		ProvisioningDatabaseURL: roleURL(t, databaseURL, "console_provisioner"), DatabaseMaxConns: 4, Applications: applications,
		AppSyncClientCertFile: certFile, AppSyncClientKeyFile: keyFile, AppSyncCAFile: caFile,
		AppSyncTimeout: time.Second, AppSyncPollInterval: 100 * time.Millisecond, AppSyncFullInterval: time.Hour,
	}

	const (
		tenantID   = "97000000-0000-0000-0000-000000000001"
		ownerID    = "97000000-0000-0000-0000-000000000003"
		otherID    = "97000000-0000-0000-0000-000000000004"
		memberPath = "/v1/tenants/" + tenantID + "/members/" + ownerID
		otherPath  = "/v1/tenants/" + tenantID + "/members/" + otherID
	)
	actor := tenancydomain.ProvisioningActor{URI: "spiffe://locale/control-plane", RequestID: "0123456789abcdef0123456789abcdef"}
	tenancy, users := persistence.NewTenancyStore(provisioner), persistence.NewUserStore(provisioner)
	if _, err := tenancy.EnsureTenant(ctx, actor, tenancydomain.Tenant{ID: tenantID, Slug: "polyglot", Name: "Polyglot", Status: tenancydomain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	for id, account := range map[string]authdomain.AccountProvisioning{
		ownerID: {TenantID: tenantID, UserID: ownerID, Email: "owner@polyglot.test", TenantRole: "owner", Status: authdomain.AccountActive},
		otherID: {TenantID: tenantID, UserID: otherID, Email: "other@polyglot.test", Locale: "de", TenantRole: "member", Status: authdomain.AccountActive},
	} {
		if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(actor), account, nil); err != nil {
			t.Fatalf("member %s: %v", id, err)
		}
	}
	consoleLocale := func(id string) string {
		var locale string
		if err := owner.QueryRow(ctx, `SELECT locale FROM users WHERE id = $1`, id).Scan(&locale); err != nil {
			t.Fatal(err)
		}
		return locale
	}
	locale := func(application *localeApplication, path string) string {
		body, _ := application.unit(path)
		return body["locale"]
	}

	startWorker(t, cfg)
	eventually(t, "both applications hold the members", func() bool {
		return locale(chat, otherPath) == "de" && locale(xolo, otherPath) == "de" && chat.puts(memberPath) > 0 && xolo.puts(memberPath) > 0
	})
	if _, sent := chat.unit(memberPath); !sent {
		t.Fatal("owner missing")
	}

	// Spanish chosen in Chat reaches the console and Xolo, not back to Chat.
	chatPuts := chat.puts(memberPath)
	chat.choose(memberPath, "es")
	eventually(t, "the choice made in Chat is adopted and propagated", func() bool {
		return consoleLocale(ownerID) == "es" && locale(xolo, memberPath) == "es"
	})
	var auditActor string
	if err := owner.QueryRow(ctx, `SELECT actor_uri FROM tenancy_events WHERE subject_id = $1 AND action = 'account.updated' ORDER BY sequence DESC LIMIT 1`, ownerID).Scan(&auditActor); err != nil || auditActor != "urn:console:app:chat" {
		t.Fatalf("audit actor=%q err=%v", auditActor, err)
	}
	time.Sleep(500 * time.Millisecond)
	if got := chat.puts(memberPath); got != chatPuts || locale(chat, memberPath) != "es" {
		t.Fatalf("the choice was written back to Chat: puts %d -> %d, locale %q", chatPuts, got, locale(chat, memberPath))
	}

	// French chosen in the console reaches both applications.
	if err := tenancyservice.New(persistence.NewTenancyStore(consoleApp)).SetOwnLocale(ctx, tenancydomain.Actor{TenantID: tenantID, UserID: ownerID}, "fr"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the console's choice reaches both applications", func() bool {
		return locale(chat, memberPath) == "fr" && locale(xolo, memberPath) == "fr"
	})
	// The other member kept their own language throughout.
	if consoleLocale(otherID) != "de" || locale(chat, otherPath) != "de" || locale(xolo, otherPath) != "de" {
		t.Fatalf("the other member's language changed")
	}
}

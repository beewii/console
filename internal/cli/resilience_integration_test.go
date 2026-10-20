//go:build integration

package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/beewii/console/internal/adapter/driven/persistence"
	"github.com/beewii/console/internal/config"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	tenancydomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// coveredApplication is a controlled App Covenant application: it stores
// what the console writes, lists it back and publishes an event, stamped with
// the writer's request ID, for every effective change. It never calls the
// console, which is the out-of-band property under test.
type coveredApplication struct {
	mu     sync.Mutex
	units  map[string]map[string]string
	events []map[string]any
}

func newCoveredApplication() *coveredApplication {
	return &coveredApplication{units: map[string]map[string]string{}}
}

func (a *coveredApplication) unit(path string) (map[string]string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	body, ok := a.units[path]
	return maps.Clone(body), ok
}

// change applies a write and publishes its event when it changes something.
func (a *coveredApplication) change(path string, body map[string]string, requestID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	previous, existed := a.units[path]
	if existed && equalBodies(previous, body) {
		return
	}
	a.units[path] = body
	segments := strings.Split(strings.TrimPrefix(path, "/v1/"), "/")
	family := map[string]string{"tenants": "tenant", "domains": "tenant_domain", "organizations": "organization", "members": "member", "teams": "team"}[segments[len(segments)-2]]
	if family == "member" && strings.Contains(path, "/organizations/") {
		family = "organization_membership"
	}
	verb := "updated"
	if !existed {
		verb = "created"
	}
	a.events = append(a.events, map[string]any{
		"type": family + "." + verb + ".v1", "time": time.Now().UTC().Format(time.RFC3339Nano), "requestid": requestID,
		"sequence": strconv.Itoa(len(a.events) + 1), "data": map[string]any{"resource_type": family, "key": map[string]string{"tenant_id": segments[1]}},
	})
}

func equalBodies(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func (a *coveredApplication) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	write := func(status int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/manifest":
		write(http.StatusOK, map[string]string{"name": "covered", "version": "1", "contract_version": "0.1.0-draft.2"})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/events/cursor":
		a.mu.Lock()
		cursor := strconv.Itoa(len(a.events))
		a.mu.Unlock()
		write(http.StatusOK, map[string]string{"cursor": cursor})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/events":
		after, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		a.mu.Lock()
		items := append([]map[string]any{}, a.events[min(after, len(a.events)):]...)
		next := strconv.Itoa(len(a.events))
		a.mu.Unlock()
		write(http.StatusOK, map[string]any{"items": items, "next_cursor": next, "has_more": false})
	case r.Method == http.MethodPut:
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			write(http.StatusBadRequest, map[string]any{"error": map[string]string{"code": "invalid_json"}})
			return
		}
		a.change(r.URL.Path, body, r.Header.Get("X-Request-ID"))
		write(http.StatusOK, body)
	case r.Method == http.MethodGet:
		a.mu.Lock()
		defer a.mu.Unlock()
		if body, ok := a.units[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		keyField := map[string]string{"members": "member_id", "organizations": "organization_id", "teams": "team_id"}[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]]
		if keyField == "" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
			return
		}
		items := []map[string]any{}
		for path, body := range a.units {
			id, child := strings.CutPrefix(path, r.URL.Path+"/")
			if child && !strings.Contains(id, "/") {
				items = append(items, map[string]any{"key": map[string]string{keyField: id}, "representation": body})
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "next_cursor": nil})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// certificates issues a CA, a server certificate for 127.0.0.1 and a console
// client certificate, and writes the files the worker loads.
func certificates(t *testing.T) (serverTLS *tls.Config, certFile, keyFile, caFile string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "resilience CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	issue := func(serial int64, template *x509.Certificate) (tls.Certificate, []byte, []byte) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template.SerialNumber = big.NewInt(serial)
		template.NotBefore, template.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
		der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	}
	server, _, _ := issue(2, &x509.Certificate{IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	console, _ := url.Parse("spiffe://resilience/console")
	_, clientPEM, clientKeyPEM := issue(3, &x509.Certificate{URIs: []*url.URL{console}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	dir := t.TempDir()
	certFile, keyFile, caFile = filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key"), filepath.Join(dir, "ca.crt")
	for path, content := range map[string][]byte{certFile: clientPEM, keyFile: clientKeyPEM, caFile: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})} {
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &tls.Config{Certificates: []tls.Certificate{server}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, MinVersion: tls.VersionTLS13}, certFile, keyFile, caFile
}

func roleURL(t *testing.T, databaseURL, role string) string {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(role, role)
	return parsed.String()
}

func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// startWorker runs the application sync worker of the console until the
// returned function, also registered as a cleanup, stops it and waits for it
// to return.
func startWorker(t *testing.T, cfg config.Config) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- appSyncWorker(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil))) }()
	stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("worker returned %v", err)
		}
	})
	t.Cleanup(stop)
	return stop
}

// TestApplicationsKeepServingWhileTheConsoleIsDown proves the out-of-band
// argument end to end: the worker provisions a tenant, the application keeps
// its state while the worker is stopped and a member added meanwhile stays
// pending, and the restart's full pass delivers that member. A later change reaches
// the application through the change feed alone, the console's own writes are
// never taken for drift, and a change made in the application is.
func TestApplicationsKeepServingWhileTheConsoleIsDown(t *testing.T) {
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
	// Rolling back migration 000004 is refused once tenants exist.
	t.Cleanup(func() {
		for _, statement := range []string{`DELETE FROM team_memberships`, `DELETE FROM teams`, `DELETE FROM tenancy_events`, `DELETE FROM organization_memberships`, `DELETE FROM organizations`, `DELETE FROM users`, `DELETE FROM tenant_domains`, `DELETE FROM tenants`, `DELETE FROM app_sync_cursors`, `DELETE FROM app_event_cursors`} {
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

	application := newCoveredApplication()
	server := httptest.NewUnstartedServer(application)
	serverTLS, certFile, keyFile, caFile := certificates(t)
	server.TLS = serverTLS
	server.StartTLS()
	t.Cleanup(server.Close)
	cfg := config.Config{
		ProvisioningDatabaseURL: roleURL(t, databaseURL, "console_provisioner"), DatabaseMaxConns: 4,
		Applications:          []config.Application{{ID: "covered", Name: "Covered", ProvisioningURL: server.URL, PublicURL: "https://covered.example.com", LaunchPath: "/"}},
		AppSyncClientCertFile: certFile, AppSyncClientKeyFile: keyFile, AppSyncCAFile: caFile,
		AppSyncTimeout: time.Second, AppSyncPollInterval: 100 * time.Millisecond, AppSyncFullInterval: time.Hour,
	}

	const (
		tenantID   = "96000000-0000-0000-0000-000000000001"
		orgID      = "96000000-0000-0000-0000-000000000002"
		ownerID    = "96000000-0000-0000-0000-000000000003"
		pendingID  = "96000000-0000-0000-0000-000000000004"
		laterID    = "96000000-0000-0000-0000-000000000005"
		tenantPath = "/v1/tenants/" + tenantID
	)
	actor := tenancydomain.ProvisioningActor{URI: "spiffe://resilience/control-plane", RequestID: "0123456789abcdef0123456789abcdef"}
	tenancy, users := persistence.NewTenancyStore(provisioner), persistence.NewUserStore(provisioner)
	addMember := func(id, email string) {
		t.Helper()
		if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(actor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: id, Email: email, TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tenancy.EnsureTenant(ctx, actor, tenancydomain.Tenant{ID: tenantID, Slug: "resilient", Name: "Resilient", Status: tenancydomain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.EnsureOrganization(ctx, actor, tenancydomain.Organization{TenantID: tenantID, ID: orgID, Slug: "home", Name: "Home", Status: tenancydomain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := users.EnsureUser(ctx, authdomain.ProvisioningActor(actor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: ownerID, Email: "owner@resilient.test", TenantRole: "owner", Status: authdomain.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.EnsureOrganizationMembership(ctx, actor, tenancydomain.OrganizationMembership{TenantID: tenantID, OrganizationID: orgID, UserID: ownerID, Role: tenancydomain.OrganizationRoleOwner, Status: tenancydomain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}

	// observed reports whether the observer has read past the tenant's last
	// sync, completed after since and after the last observation restart.
	observed := func(since time.Time) bool {
		var ready bool
		err := provisioner.QueryRow(ctx, `SELECT coalesce(s.completed_at > greatest(c.restarted_at, $2) AND c.observed_until > s.completed_at, false)
			FROM app_tenant_sync s JOIN app_event_cursors c USING (app_id) WHERE s.app_id = 'covered' AND s.tenant_id = $1`, tenantID, since).Scan(&ready)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read observation progress: %v", err)
		}
		return ready
	}
	external := func() *time.Time {
		var at *time.Time
		err := provisioner.QueryRow(ctx, `SELECT external_at FROM app_tenant_observation WHERE app_id = 'covered' AND tenant_id = $1`, tenantID).Scan(&at)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read observation: %v", err)
		}
		return at
	}
	databaseNow := func() time.Time {
		var now time.Time
		if err := provisioner.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			t.Fatal(err)
		}
		return now
	}

	// The worker provisions the tenant.
	stop := startWorker(t, cfg)
	eventually(t, "the application holds the tenant and its owner", func() bool {
		_, member := application.unit(tenantPath + "/members/" + ownerID)
		_, membership := application.unit(tenantPath + "/organizations/" + orgID + "/members/" + ownerID)
		return member && membership
	})
	// Stopping before the observer has read the events of these writes would
	// leave them to a restart that no longer knows their request IDs.
	eventually(t, "the console observes its sync", func() bool { return observed(time.Time{}) })
	stop()

	// With the console's worker down, a member added in the console stays
	// pending, and the application keeps serving the state it already has.
	// stop has returned, so no write of the console can still be in flight.
	addMember(pendingID, "pending@resilient.test")
	if _, provisioned := application.unit(tenantPath + "/members/" + pendingID); provisioned {
		t.Fatal("a member reached the application while the worker was stopped")
	}
	if tenant, ok := application.unit(tenantPath); !ok || tenant["status"] != "active" {
		t.Fatalf("the application lost its tenant while the console was down: %v", tenant)
	}

	// After a restart the pending member arrives, through the full pass every
	// new lease starts with.
	// A restart keeps the stored event cursor, so only a sync completed after
	// it tells the restart's pass from the first run's.
	restarted := databaseNow()
	startWorker(t, cfg)
	eventually(t, "the pending member reaches the application", func() bool {
		member, ok := application.unit(tenantPath + "/members/" + pendingID)
		return ok && member["email"] == "pending@resilient.test" && member["status"] == "active"
	})
	eventually(t, "the console observes the restart's sync", func() bool { return observed(restarted) })

	// With the restart's full pass done, a later member can only arrive
	// through the change feed, the full interval being an hour.
	before := databaseNow()
	addMember(laterID, "later@resilient.test")
	eventually(t, "a later member arrives through the change feed", func() bool {
		_, ok := application.unit(tenantPath + "/members/" + laterID)
		return ok
	})

	// The console observed its own writes without taking them for drift.
	eventually(t, "the console observes the later member's sync", func() bool { return observed(before) })
	if at := external(); at != nil {
		t.Fatalf("the console's own writes were taken for drift at %v", at)
	}

	// A change made in the application is taken for drift and reconciled.
	application.change(tenantPath+"/members/"+laterID, map[string]string{"email": "changed@elsewhere.test", "tenant_role": "member", "status": "active"}, "fedcba9876543210fedcba9876543210")
	eventually(t, "the external change is flagged and reconciled", func() bool {
		member, _ := application.unit(tenantPath + "/members/" + laterID)
		return external() != nil && member["email"] == "later@resilient.test"
	})
}

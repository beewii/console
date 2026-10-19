package appcovenant

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
	"github.com/beewii/console/internal/core/appsync/port/driven"
)

var _ driven.AppReader = (*Client)(nil)

type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return authority{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (a authority) issue(t *testing.T, serial int64, template *x509.Certificate) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	template.SerialNumber = big.NewInt(serial)
	template.NotBefore, template.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func writeFiles(t *testing.T, ca authority, client tls.Certificate) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	keyDER, _ := x509.MarshalPKCS8PrivateKey(client.PrivateKey)
	files := map[string][]byte{
		"client.crt": pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: client.Certificate[0]}),
		"client.key": pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
		"ca.crt":     ca.pem,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "client.crt"), filepath.Join(dir, "client.key"), filepath.Join(dir, "ca.crt")
}

// fixture starts an mTLS server trusting ca and returns a client holding a
// certificate from clientCA.
func fixture(t *testing.T, handler http.Handler, clientCA authority) (*Client, domain.App) {
	t.Helper()
	ca := newAuthority(t)
	server := httptest.NewUnstartedServer(handler)
	serverCert := ca.issue(t, 2, &x509.Certificate{DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	clientPool := x509.NewCertPool()
	clientPool.AddCert(ca.cert)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clientPool, MinVersion: tls.VersionTLS13}
	server.StartTLS()
	t.Cleanup(server.Close)
	if clientCA.cert == nil {
		clientCA = ca
	}
	spiffe, _ := url.Parse("spiffe://test/console")
	clientCert := clientCA.issue(t, 3, &x509.Certificate{URIs: []*url.URL{spiffe}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	certFile, keyFile, _ := writeFiles(t, ca, clientCert)
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(caFile, ca.pem, 0o600); err != nil {
		t.Fatal(err)
	}
	client, err := New(certFile, keyFile, caFile, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client, domain.App{ID: "app", ProvisioningURL: server.URL + "/", HealthPath: "/health", OwnershipPath: "/ownership?profile=x"}
}

func code(err error) string { return domain.CodeOf(err) }

func TestManifestOverMutualTLS(t *testing.T) {
	requestIDs := make(chan string, 1)
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/manifest" || len(r.TLS.PeerCertificates) == 0 || r.TLS.Version != tls.VersionTLS13 {
			http.Error(w, "unexpected request", http.StatusTeapot)
			return
		}
		requestIDs <- r.Header.Get("X-Request-ID")
		_, _ = w.Write([]byte(`{"name":"Xolo","version":"1.2","contract_version":"0.1.0-draft.2","capabilities":["events","ownership"]}`))
	}), authority{})
	manifest, err := client.Manifest(context.Background(), app)
	if err != nil {
		t.Fatalf("Manifest() error = %v", err)
	}
	if manifest.Name != "Xolo" || manifest.ContractVersion != "0.1.0-draft.2" || strings.Join(manifest.Capabilities, ",") != "events,ownership" {
		t.Fatalf("manifest = %+v", manifest)
	}
	if id := <-requestIDs; !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
		t.Errorf("X-Request-ID = %q", id)
	}
}

func TestManifestRejectsIncompleteDocument(t *testing.T) {
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"name":"x"}`))
	}), authority{})
	if _, err := client.Manifest(context.Background(), app); code(err) != "invalid_response" {
		t.Fatalf("error = %v", err)
	}
}

func TestOwnershipDocuments(t *testing.T) {
	for name, body := range map[string]string{
		"families":  `{"families":{"tenant":"control_plane","quota":"shared"}}`,
		"resources": `{"name":"chat","resources":[{"type":"tenant","ownership":"control_plane"},{"type":"quota","ownership":"shared"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/ownership" || r.URL.RawQuery != "profile=x" {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write([]byte(body))
			}), authority{})
			ownership, err := client.Ownership(context.Background(), app)
			if err != nil || len(ownership) != 2 || ownership["tenant"] != "control_plane" || ownership["quota"] != "shared" {
				t.Fatalf("ownership = %v, error = %v", ownership, err)
			}
		})
	}
}

func TestOwnershipRejectsInvalidDocuments(t *testing.T) {
	for name, body := range map[string]string{
		"empty owner":   `{"families":{"tenant":""}}`,
		"both shapes":   `{"families":{"tenant":"control_plane"},"resources":[{"type":"tenant","ownership":"local"}]}`,
		"repeated type": `{"resources":[{"type":"tenant","ownership":"control_plane"},{"type":"tenant","ownership":"local"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}), authority{})
			if _, err := client.Ownership(context.Background(), app); code(err) != "invalid_response" {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestManifestAcceptsTheStrictContractDocument(t *testing.T) {
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"name":"console","version":"1.0.0","contract_version":"0.1.0-draft.2"}`))
	}), authority{})
	manifest, err := client.Manifest(context.Background(), app)
	if err != nil || manifest.ContractVersion != "0.1.0-draft.2" || manifest.Capabilities != nil {
		t.Fatalf("manifest = %+v, error = %v", manifest, err)
	}
}

func TestFailureCodes(t *testing.T) {
	tests := map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"error envelope": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"client_certificate_rejected","message":"no"}}`))
		}, "client_certificate_rejected"},
		"hostile envelope": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"<script>alert(1)</script>"}}`))
		}, "http_502"},
		"plain status": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}, "http_503"},
		"redirect not followed": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.com/", http.StatusFound)
		}, "http_302"},
		"invalid JSON": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`not json`))
		}, "invalid_response"},
		"oversized body": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"name":"` + strings.Repeat("x", maxResponseBytes) + `"}`))
		}, "response_too_large"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			client, app := fixture(t, tt.handler, authority{})
			if _, err := client.Manifest(context.Background(), app); code(err) != tt.want {
				t.Fatalf("code = %q (%v), want %q", code(err), err, tt.want)
			}
		})
	}
}

func TestHealth(t *testing.T) {
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}), authority{})
	if err := client.Health(context.Background(), app); err != nil {
		t.Fatalf("Health() error = %v", err)
	}
	app.HealthPath = "/other"
	if err := client.Health(context.Background(), app); code(err) != "http_503" {
		t.Fatalf("Health() error = %v", err)
	}
}

func TestUntrustedClientCertificateFailsTLS(t *testing.T) {
	client, app := fixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), newAuthority(t))
	if _, err := client.Manifest(context.Background(), app); code(err) != "tls_failed" {
		t.Fatalf("code = %q (%v)", code(err), err)
	}
}

func TestTimeoutAndConnectionFailure(t *testing.T) {
	release := make(chan struct{})
	client, app := fixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }), authority{})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := client.Manifest(ctx, app); code(err) != "timeout" {
		t.Fatalf("code = %q (%v)", code(err), err)
	}
	listener, _ := net.Listen("tcp", "127.0.0.1:0")
	closed := "https://" + listener.Addr().String()
	_ = listener.Close()
	if _, err := client.Manifest(context.Background(), domain.App{ProvisioningURL: closed}); code(err) != "connection_failed" {
		t.Fatalf("code = %q (%v)", code(err), err)
	}
	if _, err := client.Manifest(context.Background(), domain.App{ProvisioningURL: "http://localhost:1"}); code(err) != "invalid_destination" {
		t.Fatalf("code = %q (%v)", code(err), err)
	}
}

func TestNewRejectsUnusableFiles(t *testing.T) {
	ca := newAuthority(t)
	certFile, keyFile, caFile := writeFiles(t, ca, ca.issue(t, 9, &x509.Certificate{ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}))
	if _, err := New(certFile, keyFile, filepath.Join(t.TempDir(), "missing"), time.Second); err == nil {
		t.Error("missing CA file accepted")
	}
	if err := os.WriteFile(caFile, []byte("not PEM"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(certFile, keyFile, caFile, time.Second); err == nil {
		t.Error("CA file without certificate accepted")
	}
	if _, err := New(keyFile, keyFile, caFile, time.Second); err == nil {
		t.Error("invalid client certificate accepted")
	}
}

var _ driven.AppWriter = (*Client)(nil)

func TestPutSendsJSONAndReportsStatus(t *testing.T) {
	type seen struct {
		method, path, contentType, body string
	}
	requests := make(chan seen, 2)
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		requests <- seen{r.Method, r.URL.Path, r.Header.Get("Content-Type"), string(raw)}
		if strings.HasSuffix(r.URL.Path, "/busy") {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":"rate_limited"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"slug":"acme"}`))
	}), authority{})
	if err := client.Put(context.Background(), app, domain.Write{Path: "/v1/tenants/t1", Body: map[string]string{"slug": "acme", "status": "active"}}); err != nil {
		t.Fatalf("Put() error = %v", err)
	}
	got := <-requests
	if got.method != http.MethodPut || got.path != "/v1/tenants/t1" || got.contentType != "application/json" || got.body != `{"slug":"acme","status":"active"}` {
		t.Fatalf("request = %+v", got)
	}
	err := client.Put(context.Background(), app, domain.Write{Path: "/v1/busy", Body: map[string]string{}})
	var requestErr *domain.RequestError
	if !errors.As(err, &requestErr) || requestErr.Code != "rate_limited" || requestErr.Status != http.StatusTooManyRequests || requestErr.RetryAfter != 7*time.Second {
		t.Fatalf("error = %#v", err)
	}
}

func TestRetryAfter(t *testing.T) {
	for value, want := range map[string]time.Duration{"": 0, "3": 3 * time.Second, "-1": 0, "Wed, 21 Oct 2015 07:28:00 GMT": 0, "99999": time.Hour} {
		if got := retryAfter(value); got != want {
			t.Errorf("retryAfter(%q) = %s, want %s", value, got, want)
		}
	}
}

const (
	memberA = "00000000-0000-0000-0000-00000000000a"
	memberB = "00000000-0000-0000-0000-00000000000b"
)

func TestListFollowsCursorsAndKeepsContractFields(t *testing.T) {
	queries := make(chan string, 4)
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.RawQuery
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"items":[{"key":{"tenant_id":"t","organization_id":"o","member_id":"` + memberA + `"},"representation":{"role":"owner","status":"active","x_extension":"kept out"},"etag":"W/\"1\""}],"next_cursor":"page2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"key":{"member_id":"` + memberB + `"},"representation":{"role":"member","status":"suspended"},"etag":"W/\"2\""}],"next_cursor":null}`))
	}), authority{})
	collection := domain.MembershipCollection("t", "o")
	resources, err := client.List(context.Background(), app, collection)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if first, second := <-queries, <-queries; first != "limit=100" || second != "cursor=page2&limit=100" {
		t.Fatalf("queries = %q, %q", first, second)
	}
	if len(resources) != 2 || resources[0].Path != collection.Path+"/"+memberA || resources[0].ID != memberA || resources[1].Representation["status"] != "suspended" {
		t.Fatalf("resources = %+v", resources)
	}
	if _, ok := resources[0].Representation["x_extension"]; ok || len(resources[0].Representation) != 2 {
		t.Fatalf("representation = %v, want contract fields only", resources[0].Representation)
	}
}

func TestListRejectsInvalidPages(t *testing.T) {
	for name, body := range map[string]string{
		"path in key":       `{"items":[{"key":{"member_id":"../../tenants/x"},"representation":{"role":"owner","status":"active"}}],"next_cursor":null}`,
		"uppercase key":     `{"items":[{"key":{"member_id":"00000000-0000-0000-0000-00000000000A"},"representation":{"role":"owner","status":"active"}}],"next_cursor":null}`,
		"missing field":     `{"items":[{"key":{"member_id":"` + memberA + `"},"representation":{"status":"active"}}],"next_cursor":null}`,
		"non-string field":  `{"items":[{"key":{"member_id":"` + memberA + `"},"representation":{"role":1,"status":"active"}}],"next_cursor":null}`,
		"empty next cursor": `{"items":[],"next_cursor":""}`,
		"empty object":      `{}`,
		"null body":         `null`,
		"null items":        `{"items":null,"next_cursor":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			}), authority{})
			if _, err := client.List(context.Background(), app, domain.MembershipCollection("t", "o")); code(err) != "invalid_response" {
				t.Fatalf("code = %q (%v)", code(err), err)
			}
		})
	}
}

func TestListStopsAnEndlessTraversal(t *testing.T) {
	var page atomic.Int64
	full := func(w http.ResponseWriter, _ *http.Request) {
		items := make([]string, listPageSize)
		for i := range items {
			items[i] = fmt.Sprintf(`{"key":{"member_id":"00000000-0000-0000-0000-%012x"},"representation":{"role":"member","status":"active"}}`, i)
		}
		_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `],"next_cursor":"page` + strconv.FormatInt(page.Add(1), 10) + `"}`))
	}
	empty := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[],"next_cursor":"page` + strconv.FormatInt(page.Add(1), 10) + `"}`))
	}
	repeated := func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[],"next_cursor":"same"}`))
	}
	for name, tt := range map[string]struct {
		handler http.HandlerFunc
		want    string
	}{
		"too many items":  {full, "response_too_large"},
		"empty pages":     {empty, "response_too_large"},
		"repeated cursor": {repeated, "invalid_response"},
	} {
		t.Run(name, func(t *testing.T) {
			page.Store(0)
			client, app := fixture(t, tt.handler, authority{})
			if _, err := client.List(context.Background(), app, domain.MembershipCollection("t", "o")); code(err) != tt.want {
				t.Fatalf("code = %q (%v)", code(err), err)
			}
			if page.Load() > maxListPages+1 {
				t.Fatalf("served %d pages", page.Load())
			}
		})
	}
}

func TestStatusReadsAUnitAndTreatsMissingAsAbsent(t *testing.T) {
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/tenants/t/domains/held.example.com":
			_, _ = w.Write([]byte(`{"status":"suspended"}`))
		case "/v1/tenants/t/domains/missing.example.com":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
		case "/v1/tenants/t/domains/forbidden.example.com":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"client_certificate_rejected"}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}), authority{})
	if status, found, err := client.Status(context.Background(), app, "/v1/tenants/t/domains/held.example.com"); err != nil || !found || status != "suspended" {
		t.Fatalf("held = %q %v %v", status, found, err)
	}
	if _, found, err := client.Status(context.Background(), app, "/v1/tenants/t/domains/missing.example.com"); err != nil || found {
		t.Fatalf("missing found=%v err=%v", found, err)
	}
	if _, _, err := client.Status(context.Background(), app, "/v1/tenants/t/domains/forbidden.example.com"); code(err) != "client_certificate_rejected" {
		t.Fatalf("forbidden error = %v", err)
	}
	if _, _, err := client.Status(context.Background(), app, "/v1/tenants/t/domains/empty.example.com"); code(err) != "invalid_response" {
		t.Fatalf("empty error = %v", err)
	}
}

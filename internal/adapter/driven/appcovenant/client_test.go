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
	"strings"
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
	if _, err := client.Put(context.Background(), app, domain.Write{Path: "/v1/tenants/t1", Body: map[string]string{"slug": "acme", "status": "active"}}); err != nil {
		t.Fatalf("Put() error = %v", err)
	}
	got := <-requests
	if got.method != http.MethodPut || got.path != "/v1/tenants/t1" || got.contentType != "application/json" || got.body != `{"slug":"acme","status":"active"}` {
		t.Fatalf("request = %+v", got)
	}
	_, err := client.Put(context.Background(), app, domain.Write{Path: "/v1/busy", Body: map[string]string{}})
	var requestErr *domain.RequestError
	if !errors.As(err, &requestErr) || requestErr.Code != "rate_limited" || requestErr.Status != http.StatusTooManyRequests || requestErr.RetryAfter != 7*time.Second {
		t.Fatalf("error = %#v", err)
	}
}

func TestPutSendsTheConditionAndReturnsTheETag(t *testing.T) {
	conditions := make(chan string, 2)
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conditions <- r.Header.Get("If-Match")
		if r.Header.Get("If-Match") == `W/"stale"` {
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte(`{"error":{"code":"precondition_failed"}}`))
			return
		}
		w.Header().Set("ETag", `W/"u-2"`)
		_, _ = w.Write([]byte(`{}`))
	}), authority{})
	etag, err := client.Put(context.Background(), app, domain.Write{Path: "/v1/tenants/t/members/m", Body: map[string]string{}, IfMatch: `W/"u-1"`})
	if err != nil || etag != `W/"u-2"` || <-conditions != `W/"u-1"` {
		t.Fatalf("etag=%q err=%v", etag, err)
	}
	_, err = client.Put(context.Background(), app, domain.Write{Path: "/v1/tenants/t/members/m", Body: map[string]string{}, IfMatch: `W/"stale"`})
	var requestErr *domain.RequestError
	if <-conditions != `W/"stale"` || !errors.As(err, &requestErr) || requestErr.Status != http.StatusPreconditionFailed || requestErr.Code != "precondition_failed" {
		t.Fatalf("error = %#v", err)
	}
}

func TestMemberReadsTheContractFieldsAndETag(t *testing.T) {
	bodies := map[string]string{
		"/v1/tenants/t/members/ok":      `{"email":"ada@example.test","locale":"fr","tenant_role":"owner","status":"active","identity":{"issuer":"https://idp","subject":"s"}}`,
		"/v1/tenants/t/members/bad":     `{"email":"ada@example.test","locale":7,"tenant_role":"owner","status":"active"}`,
		"/v1/tenants/t/members/no-etag": `{"email":"ada@example.test","tenant_role":"owner","status":"active"}`,
	}
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := bodies[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
			return
		}
		if !strings.HasSuffix(r.URL.Path, "no-etag") {
			w.Header().Set("ETag", `W/"u-7"`)
		}
		_, _ = w.Write([]byte(body))
	}), authority{})
	member, found, err := client.Member(context.Background(), app, "t", "ok")
	want := map[string]string{"email": "ada@example.test", "locale": "fr", "tenant_role": "owner", "status": "active"}
	if err != nil || !found || member.ETag != `W/"u-7"` || fmt.Sprint(member.Representation) != fmt.Sprint(want) {
		t.Fatalf("member=%+v found=%t err=%v", member, found, err)
	}
	if _, found, err := client.Member(context.Background(), app, "t", "missing"); found || err != nil {
		t.Fatalf("missing: found=%t err=%v", found, err)
	}
	for _, id := range []string{"bad", "no-etag"} {
		var requestErr *domain.RequestError
		if _, _, err := client.Member(context.Background(), app, "t", id); !errors.As(err, &requestErr) || requestErr.Code != "invalid_response" {
			t.Fatalf("%s: %v", id, err)
		}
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

func TestListPageSendsTheCursorAndKeepsContractFields(t *testing.T) {
	queries := make(chan string, 2)
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.RawQuery
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"items":[{"key":{"tenant_id":"t","organization_id":"o","member_id":"` + memberA + `"},"representation":{"role":"owner","status":"active","x_extension":"kept out"},"etag":"W/\"1\""}],"next_cursor":"page2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"key":{"member_id":"` + memberB + `"},"representation":{"role":"member","status":"suspended"},"etag":"W/\"2\""}],"next_cursor":null}`))
	}), authority{})
	collection := domain.MembershipCollection("t", "o")
	first, err := client.ListPage(context.Background(), app, collection, "")
	if err != nil || first.Next != "page2" || len(first.Resources) != 1 {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	if got := first.Resources[0]; got.Path != collection.Path+"/"+memberA || got.ID != memberA || len(got.Representation) != 2 || got.Representation["role"] != "owner" {
		t.Fatalf("resource = %+v, want contract fields only", got)
	}
	last, err := client.ListPage(context.Background(), app, collection, first.Next)
	if err != nil || last.Next != "" || len(last.Resources) != 1 || last.Resources[0].Representation["status"] != "suspended" {
		t.Fatalf("last page = %+v, %v", last, err)
	}
	if first, second := <-queries, <-queries; first != "limit=100" || second != "cursor=page2&limit=100" {
		t.Fatalf("queries = %q, %q", first, second)
	}
}

func TestListPageRejectsInvalidPages(t *testing.T) {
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
			if _, err := client.ListPage(context.Background(), app, domain.MembershipCollection("t", "o"), ""); code(err) != "invalid_response" {
				t.Fatalf("code = %q (%v)", code(err), err)
			}
		})
	}
}

func TestListPageAcceptsApplicationKeysInANamedCollectionOnly(t *testing.T) {
	const page = `{"items":[{"key":{"tenant_id":"t","service_id":"xolo"},"representation":{"endpoint":"https://acme.xolo.example/api/v1","audience":"xolo","status":"active"}}],"next_cursor":null}`
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(page))
	}), authority{})
	collection := domain.BindingCollection("t")
	got, err := client.ListPage(context.Background(), app, collection, "")
	if err != nil || len(got.Resources) != 1 || got.Resources[0].Path != collection.Path+"/xolo" || got.Resources[0].Representation["endpoint"] != "https://acme.xolo.example/api/v1" {
		t.Fatalf("page = %+v, %v", got, err)
	}
	// Any other collection still requires a UUID.
	unnamed := collection
	unnamed.NamedKey = false
	if _, err := client.ListPage(context.Background(), app, unnamed, ""); code(err) != "invalid_response" {
		t.Fatalf("UUID collection code = %q (%v)", code(err), err)
	}
	for name, key := range map[string]string{"uppercase": "Xolo", "path": "../xolo", "too long": "x0123456789abcdef", "uuid": memberA} {
		t.Run(name, func(t *testing.T) {
			client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(strings.Replace(page, `"service_id":"xolo"`, `"service_id":"`+key+`"`, 1)))
			}), authority{})
			if _, err := client.ListPage(context.Background(), app, collection, ""); code(err) != "invalid_response" {
				t.Fatalf("code = %q (%v)", code(err), err)
			}
		})
	}
}

func TestListPageKeepsPresentOptionalFields(t *testing.T) {
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[` +
			`{"key":{"member_id":"` + memberA + `"},"representation":{"email":"a@x.test","display_name":"A","tenant_role":"owner","status":"active"}},` +
			`{"key":{"member_id":"` + memberB + `"},"representation":{"email":"b@x.test","tenant_role":"member","status":"active"}}` +
			`],"next_cursor":null}`))
	}), authority{})
	page, err := client.ListPage(context.Background(), app, domain.MemberCollection("t"), "")
	if err != nil || len(page.Resources) != 2 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	if page.Resources[0].Representation["display_name"] != "A" || len(page.Resources[0].Representation) != 4 {
		t.Fatalf("first = %v", page.Resources[0].Representation)
	}
	if _, present := page.Resources[1].Representation["display_name"]; present || len(page.Resources[1].Representation) != 3 {
		t.Fatalf("second = %v", page.Resources[1].Representation)
	}
}

func TestPutSendsTheCallersRequestID(t *testing.T) {
	ids := make(chan string, 2)
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids <- r.Header.Get("X-Request-ID")
		_, _ = w.Write([]byte(`{}`))
	}), authority{})
	const ours = "0123456789abcdef0123456789abcdef"
	for _, id := range []string{ours, "Not-Hex"} {
		if _, err := client.Put(context.Background(), app, domain.Write{Path: "/v1/tenants/t", Body: map[string]string{}, RequestID: id}); err != nil {
			t.Fatal(err)
		}
	}
	if first, second := <-ids, <-ids; first != ours || second == "Not-Hex" || !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(second) {
		t.Fatalf("request IDs = %q, %q", first, second)
	}
}

func TestEventCursorAndPages(t *testing.T) {
	queries := make(chan string, 1)
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/events/cursor":
			_, _ = w.Write([]byte(`{"cursor":"c0"}`))
		case "/v1/events":
			queries <- r.URL.RawQuery
			_, _ = w.Write([]byte(`{"items":[` +
				`{"specversion":"1.0","id":"e1","source":"https://x.test","type":"member.updated.v1","time":"2026-10-20T10:00:00.123456Z","sequence":"7","requestid":"0123456789abcdef0123456789abcdef","data":{"resource_type":"member","key":{"tenant_id":"` + memberA + `","member_id":"` + memberB + `"},"etag":"W/\"1\""}},` +
				`{"type":"tenant.updated.v1","time":"2026-10-20T10:00:01Z","requestid":"x","data":{"key":{"tenant_id":"../x"}}},` +
				`{"type":"tenant.updated.v1","time":"yesterday","data":{"key":{"tenant_id":"` + memberA + `"}}},` +
				`{"type":"tenant.updated.v1","time":"2026-10-20T10:00:02Z","data":{"key":{"tenant_id":7}}},` +
				`{"type":"tenant.updated.v1","data":{"key":{"tenant_id":"` + memberA + `"}}}` +
				`],"next_cursor":"c1","has_more":true}`))
		}
	}), authority{})
	cursor, err := client.EventCursor(context.Background(), app)
	if err != nil || cursor != "c0" {
		t.Fatalf("cursor = %q, %v", cursor, err)
	}
	page, err := client.Events(context.Background(), app, cursor)
	// The event with an undecodable time is skipped; a non-string tenant
	// keeps no tenant.
	if err != nil || page.Next != "c1" || !page.HasMore || len(page.Events) != 3 || page.Events[2].TenantID != "" || page.Skipped != 2 {
		t.Fatalf("page = %+v, %v", page, err)
	}
	if query := <-queries; query != "cursor=c0&limit=100" {
		t.Fatalf("query = %q", query)
	}
	first := page.Events[0]
	if first.Type != "member.updated.v1" || first.TenantID != memberA || first.MemberID != memberB || first.ETag != `W/"1"` || first.RequestID != "0123456789abcdef0123456789abcdef" || !first.Time.Equal(time.Date(2026, 10, 20, 10, 0, 0, 123456000, time.UTC)) {
		t.Fatalf("first event = %+v", first)
	}
	if page.Events[1].TenantID != "" || page.Events[1].MemberID != "" || page.Events[1].ETag != "" {
		t.Fatalf("an invalid tenant key was kept: %+v", page.Events[1])
	}
}

func TestEventFailures(t *testing.T) {
	for name, tt := range map[string]struct {
		status int
		body   string
		check  func(error) bool
	}{
		"expired cursor":     {http.StatusGone, `{"error":{"code":"cursor_expired"}}`, func(err error) bool { return errors.Is(err, domain.ErrCursorExpired) }},
		"missing items":      {http.StatusOK, `{"next_cursor":"c1","has_more":false}`, func(err error) bool { return code(err) == "invalid_response" }},
		"empty cursor":       {http.StatusOK, `{"items":[],"next_cursor":"","has_more":false}`, func(err error) bool { return code(err) == "invalid_response" }},
		"spaced cursor":      {http.StatusOK, `{"items":[],"next_cursor":"a b","has_more":false}`, func(err error) bool { return code(err) == "invalid_response" }},
		"stuck cursor":       {http.StatusOK, `{"items":[],"next_cursor":"c0","has_more":true}`, func(err error) bool { return code(err) == "invalid_response" }},
		"caught up in place": {http.StatusOK, `{"items":[],"next_cursor":"c0","has_more":false}`, func(err error) bool { return err == nil }},
	} {
		t.Run(name, func(t *testing.T) {
			client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}), authority{})
			if _, err := client.Events(context.Background(), app, "c0"); !tt.check(err) {
				t.Fatalf("error = %v", err)
			}
		})
	}
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"cursor":""}`))
	}), authority{})
	if _, err := client.EventCursor(context.Background(), app); code(err) != "invalid_response" {
		t.Fatalf("empty captured cursor: %v", err)
	}
}

var _ driven.AppReader = (*Client)(nil)

func TestTenantKeepsOnlySlugNameAndStatus(t *testing.T) {
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/tenants/"+memberA {
			_, _ = w.Write([]byte(`{"slug":"acme","name":"Acme\u0007 Corp","status":"active","secret_note":"never shown"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
	}), authority{})
	tenant, found, err := client.Tenant(context.Background(), app, memberA)
	if err != nil || !found || tenant != (domain.RemoteTenant{Slug: "acme", Name: "Acme Corp", Status: "active"}) {
		t.Fatalf("tenant = %+v %v %v", tenant, found, err)
	}
	if _, found, err := client.Tenant(context.Background(), app, memberB); err != nil || found {
		t.Fatalf("missing tenant found=%v err=%v", found, err)
	}
}

func TestSettingsShowOnlyNamedScalarFields(t *testing.T) {
	queries := make(chan string, 2)
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries <- r.URL.RawQuery
		if r.URL.Query().Get("cursor") == "" {
			_, _ = w.Write([]byte(`{"items":[{"key":{},"representation":{"scope":"tenant","monthly_budget":120.5,"daily_budget":null,"cascade":true,"rules":{"a":1},"description":"private note"}}],"next_cursor":"p2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"representation":{"scope":"` + strings.Repeat("x", 200) + `"}}],"next_cursor":null}`))
	}), authority{})
	rows, err := client.Settings(context.Background(), app, "/v1/xolo/tenants/t/quotas?view=all", []string{"scope", "monthly_budget", "daily_budget", "cascade", "rules", "missing"})
	if err != nil || len(rows.Rows) != 2 || rows.Truncated {
		t.Fatalf("rows = %+v %v", rows, err)
	}
	first := rows.Rows[0]
	want := []domain.Field{{Name: "scope", Value: "tenant"}, {Name: "monthly_budget", Value: "120.5"}, {Name: "daily_budget", Value: "none"}, {Name: "cascade", Value: "true"}, {Name: "rules", Value: "(structured)"}, {Name: "missing", Value: ""}}
	for i := range want {
		if first[i] != want[i] {
			t.Errorf("field %d = %+v, want %+v", i, first[i], want[i])
		}
	}
	for _, field := range first {
		if strings.Contains(field.Value, "private note") {
			t.Fatal("an unnamed field was shown")
		}
	}
	if long := rows.Rows[1][0].Value; len(long) != maxDisplayRunes+3 || !strings.HasSuffix(long, "...") {
		t.Fatalf("long value = %d characters", len(long))
	}
	if first, second := <-queries, <-queries; first != "view=all&limit=100" || second != "view=all&cursor=p2&limit=100" {
		t.Fatalf("queries = %q, %q", first, second)
	}
}

func TestSettingsBounds(t *testing.T) {
	client, app := fixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		items := make([]string, listPageSize)
		for i := range items {
			items[i] = `{"representation":{"scope":"tenant"}}`
		}
		_, _ = w.Write([]byte(`{"items":[` + strings.Join(items, ",") + `],"next_cursor":"p` + r.URL.Query().Get("cursor") + `x"}`))
	}), authority{})
	rows, err := client.Settings(context.Background(), app, "/v1/xolo/tenants/t/quotas", []string{"scope"})
	if err != nil || !rows.Truncated || len(rows.Rows) != maxSettingRows {
		t.Fatalf("rows = %d truncated=%v %v", len(rows.Rows), rows.Truncated, err)
	}
}

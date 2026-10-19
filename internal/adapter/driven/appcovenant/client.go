package appcovenant

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
)

const (
	maxResponseBytes = 1 << 20
	listPageSize     = 100
	// maxListItems and maxListPages bound one collection traversal, so an
	// application cannot keep the syncer paging forever, even with empty pages.
	maxListItems = 10000
	maxListPages = maxListItems / listPageSize
)

// canonicalUUID is the only key syntax the contract accepts: lowercase, no
// braces, no whitespace.
var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Client struct {
	http *http.Client
}

// New loads the console client certificate and the CA that signs the
// applications' server certificates.
func New(certFile, keyFile, caFile string, timeout time.Duration) (*Client, error) {
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("load application sync client certificate: %w", err)
	}
	caPEM, err := os.ReadFile(caFile)
	if err != nil {
		return nil, fmt.Errorf("read application sync CA file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("application sync CA file contains no PEM certificate")
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            (&net.Dialer{Timeout: timeout}).DialContext,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{certificate}},
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 16384,
		MaxIdleConns:           16,
		IdleConnTimeout:        time.Minute,
		ForceAttemptHTTP2:      true,
	}
	return &Client{http: &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

// Manifest reads the minimal manifest. Capabilities is not one of its three
// contract fields; it is read when an application adds it, as Xolo does.
// Profiles such as the console's ?profile=console-v1 are application
// extensions that other applications reject with 400 invalid_parameter, so
// the client never asks for one.
func (c *Client) Manifest(ctx context.Context, app domain.App) (domain.Manifest, error) {
	var body struct {
		Name            string   `json:"name"`
		Version         string   `json:"version"`
		ContractVersion string   `json:"contract_version"`
		Capabilities    []string `json:"capabilities"`
	}
	if err := c.get(ctx, app, "/v1/manifest", &body); err != nil {
		return domain.Manifest{}, err
	}
	if body.Name == "" || body.ContractVersion == "" {
		return domain.Manifest{}, &domain.RequestError{Code: "invalid_response"}
	}
	return domain.Manifest{Name: body.Name, Version: body.Version, ContractVersion: body.ContractVersion, Capabilities: body.Capabilities}, nil
}

func (c *Client) Health(ctx context.Context, app domain.App) error {
	return c.get(ctx, app, app.HealthPath, nil)
}

func (c *Client) Ownership(ctx context.Context, app domain.App) (map[string]string, error) {
	var body struct {
		Families  map[string]string `json:"families"`
		Resources []struct {
			Type      string `json:"type"`
			Ownership string `json:"ownership"`
		} `json:"resources"`
	}
	if err := c.get(ctx, app, app.OwnershipPath, &body); err != nil {
		return nil, err
	}
	// A document mixing both shapes has no defined precedence.
	if len(body.Families) > 0 && len(body.Resources) > 0 {
		return nil, &domain.RequestError{Code: "invalid_response"}
	}
	ownership := make(map[string]string, len(body.Families)+len(body.Resources))
	for family, owner := range body.Families {
		ownership[family] = owner
	}
	for _, resource := range body.Resources {
		if _, repeated := ownership[resource.Type]; repeated {
			return nil, &domain.RequestError{Code: "invalid_response"}
		}
		ownership[resource.Type] = resource.Ownership
	}
	if len(ownership) == 0 {
		return nil, &domain.RequestError{Code: "invalid_response"}
	}
	for family, owner := range ownership {
		if family == "" || owner == "" {
			return nil, &domain.RequestError{Code: "invalid_response"}
		}
	}
	return ownership, nil
}

// Put sends one idempotent write. The application's response body is read and
// discarded.
func (c *Client) Put(ctx context.Context, app domain.App, write domain.Write) error {
	body, err := json.Marshal(write.Body)
	if err != nil {
		return &domain.RequestError{Code: "invalid_request"}
	}
	return c.do(ctx, http.MethodPut, app, write.Path, body, nil)
}

// List follows a collection's cursors to its end. Each item must carry a
// canonical UUID under the collection's key field and a string value for each
// of its fields; anything else is invalid_response.
func (c *Client) List(ctx context.Context, app domain.App, collection domain.Collection) ([]domain.Resource, error) {
	var resources []domain.Resource
	query := url.Values{"limit": {strconv.Itoa(listPageSize)}}
	seen := make(map[string]struct{})
	for range maxListPages {
		var page struct {
			Items *[]struct {
				Key            map[string]string `json:"key"`
				Representation map[string]any    `json:"representation"`
			} `json:"items"`
			NextCursor *string `json:"next_cursor"`
		}
		if err := c.get(ctx, app, collection.Path+"?"+query.Encode(), &page); err != nil {
			return nil, err
		}
		// A page without items, such as {} or null, would read as a complete
		// empty collection and hide every stale suspension.
		if page.Items == nil {
			return nil, &domain.RequestError{Code: "invalid_response"}
		}
		for _, item := range *page.Items {
			id := item.Key[collection.KeyField]
			if !canonicalUUID.MatchString(id) {
				return nil, &domain.RequestError{Code: "invalid_response"}
			}
			representation := make(map[string]string, len(collection.Fields))
			for _, field := range collection.Fields {
				value, ok := item.Representation[field].(string)
				if !ok {
					return nil, &domain.RequestError{Code: "invalid_response"}
				}
				representation[field] = value
			}
			resources = append(resources, domain.Resource{Path: collection.Path + "/" + id, ID: id, Representation: representation})
		}
		if len(resources) > maxListItems {
			return nil, &domain.RequestError{Code: "response_too_large"}
		}
		if page.NextCursor == nil {
			return resources, nil
		}
		if _, repeated := seen[*page.NextCursor]; repeated || *page.NextCursor == "" {
			return nil, &domain.RequestError{Code: "invalid_response"}
		}
		seen[*page.NextCursor] = struct{}{}
		query.Set("cursor", *page.NextCursor)
	}
	return nil, &domain.RequestError{Code: "response_too_large"}
}

// Status reads a unit's status. A missing unit or parent is reported as not
// found, not as an error.
func (c *Client) Status(ctx context.Context, app domain.App, path string) (string, bool, error) {
	var body struct {
		Status string `json:"status"`
	}
	err := c.get(ctx, app, path, &body)
	var requestErr *domain.RequestError
	if errors.As(err, &requestErr) && requestErr.Status == http.StatusNotFound && (requestErr.Code == "not_found" || requestErr.Code == "parent_not_found") {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if body.Status == "" {
		return "", false, &domain.RequestError{Code: "invalid_response"}
	}
	return body.Status, true, nil
}

func (c *Client) get(ctx context.Context, app domain.App, path string, out any) error {
	return c.do(ctx, http.MethodGet, app, path, nil, out)
}

// do sends a request below the application's provisioning origin and decodes
// the response into out, or discards it when out is nil.
func (c *Client) do(ctx context.Context, method string, app domain.App, path string, payload []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(app.ProvisioningURL, "/")+path, bytes.NewReader(payload))
	if err != nil || req.URL.Scheme != "https" {
		return &domain.RequestError{Code: "invalid_destination"}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Request-ID", requestID())
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.Body, req.ContentLength = http.NoBody, 0
	}
	res, err := c.http.Do(req)
	if err != nil {
		return &domain.RequestError{Code: transportCode(err)}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return &domain.RequestError{Code: transportCode(err)}
	}
	if len(body) > maxResponseBytes {
		return &domain.RequestError{Code: "response_too_large"}
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return &domain.RequestError{Code: statusCode(res.StatusCode, body), Status: res.StatusCode, RetryAfter: retryAfter(res.Header.Get("Retry-After"))}
	}
	if out != nil && json.Unmarshal(body, out) != nil {
		return &domain.RequestError{Code: "invalid_response"}
	}
	return nil
}

// statusCode prefers the application's error code when it is a plain
// identifier, so that a hostile body cannot inject arbitrary text.
func statusCode(status int, body []byte) string {
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &envelope) == nil && isIdentifier(envelope.Error.Code) {
		return envelope.Error.Code
	}
	return "http_" + strconv.Itoa(status)
}

// retryAfter reads a delay in seconds; an HTTP date or garbage gives zero.
func retryAfter(value string) time.Duration {
	seconds, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || seconds < 0 {
		return 0
	}
	return time.Duration(min(seconds, 3600)) * time.Second
}

func isIdentifier(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}

func transportCode(err error) string {
	var netErr net.Error
	var opErr *net.OpError
	var certErr *tls.CertificateVerificationError
	var recordErr tls.RecordHeaderError
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	// crypto/tls reports a TLS alert, such as a rejected client certificate,
	// as a net.OpError with one of these operations around an unexported type.
	case errors.As(err, &opErr) && (opErr.Op == "remote error" || opErr.Op == "local error"),
		errors.As(err, &certErr), errors.As(err, &recordErr):
		return "tls_failed"
	default:
		return "connection_failed"
	}
}

func requestID() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

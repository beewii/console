package appcovenant

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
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
	"unicode"

	"github.com/beewii/console/internal/core/appsync/domain"
)

const (
	maxResponseBytes = 1 << 20
	listPageSize     = 100
)

// canonicalUUID is the key syntax of the draft's resources: lowercase, no
// braces, no whitespace.
var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// applicationID is the key syntax of a collection keyed by application, such
// as the service bindings extension.
var applicationID = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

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

// Put sends one idempotent write, with If-Match when the write carries a
// condition, and returns the ETag of the result. The application's response
// body is read and discarded.
func (c *Client) Put(ctx context.Context, app domain.App, write domain.Write) (string, error) {
	body, err := json.Marshal(write.Body)
	if err != nil {
		return "", &domain.RequestError{Code: "invalid_request"}
	}
	header, err := c.do(ctx, http.MethodPut, app, write.Path, write.RequestID, write.IfMatch, body, nil)
	if err != nil {
		return "", err
	}
	return entityTag(header), nil
}

// memberFields are the string fields of the contract's member
// representation; an extension such as the console's identity is not read.
var memberFields = []string{"email", "display_name", "locale", "tenant_role", "status"}

// Member reads one member and its ETag. A field of another type, or a member
// without an ETag, is invalid_response; a missing member is not found.
func (c *Client) Member(ctx context.Context, app domain.App, tenantID, memberID string) (domain.RemoteMember, bool, error) {
	var body map[string]any
	header, err := c.do(ctx, http.MethodGet, app, domain.MemberPath(url.PathEscape(tenantID), url.PathEscape(memberID)), "", "", nil, &body)
	var requestErr *domain.RequestError
	if errors.As(err, &requestErr) && requestErr.Status == http.StatusNotFound {
		return domain.RemoteMember{}, false, nil
	}
	if err != nil {
		return domain.RemoteMember{}, false, err
	}
	member := domain.RemoteMember{Representation: map[string]string{}, ETag: entityTag(header)}
	for _, field := range memberFields {
		raw, present := body[field]
		if !present {
			continue
		}
		value, ok := raw.(string)
		if !ok {
			return domain.RemoteMember{}, false, &domain.RequestError{Code: "invalid_response"}
		}
		member.Representation[field] = value
	}
	if member.ETag == "" || member.Representation["status"] == "" {
		return domain.RemoteMember{}, false, &domain.RequestError{Code: "invalid_response"}
	}
	return member, true, nil
}

// entityTag returns a response's ETag when it is a bounded printable value,
// as the console stores it; anything else counts as none.
func entityTag(header http.Header) string {
	etag := header.Get("ETag")
	if len(etag) > 256 || !validCursor(etag) {
		return ""
	}
	return etag
}

// EventCursor captures the current end of the application's event feed.
func (c *Client) EventCursor(ctx context.Context, app domain.App) (string, error) {
	var body struct {
		Cursor string `json:"cursor"`
	}
	if err := c.get(ctx, app, "/v1/events/cursor", &body); err != nil {
		return "", err
	}
	if !validCursor(body.Cursor) {
		return "", &domain.RequestError{Code: "invalid_response"}
	}
	return body.Cursor, nil
}

// Events reads one page of the event feed after cursor at the contract's
// default size. It keeps each event's type, time, request ID and tenant, and,
// for a member event, its member key and ETag; it drops the rest of the key
// and the source. Each event is decoded on
// its own: one that cannot be decoded, or has no time, is skipped rather than
// holding back the whole feed, and one whose tenant is not a canonical UUID
// keeps no tenant. A page with more to read that does not move the cursor is
// invalid_response.
// 410 cursor_expired is domain.ErrCursorExpired.
func (c *Client) Events(ctx context.Context, app domain.App, cursor string) (domain.EventPage, error) {
	query := url.Values{"cursor": {cursor}, "limit": {strconv.Itoa(listPageSize)}}
	var body struct {
		Items      *[]json.RawMessage `json:"items"`
		NextCursor string             `json:"next_cursor"`
		HasMore    bool               `json:"has_more"`
	}
	err := c.get(ctx, app, "/v1/events?"+query.Encode(), &body)
	var requestErr *domain.RequestError
	if errors.As(err, &requestErr) && requestErr.Status == http.StatusGone {
		return domain.EventPage{}, domain.ErrCursorExpired
	}
	if err != nil {
		return domain.EventPage{}, err
	}
	// A page with more to read must move the cursor, or the observer would
	// read the same page forever; a caught-up page may keep it.
	if body.Items == nil || !validCursor(body.NextCursor) || (body.HasMore && body.NextCursor == cursor) {
		return domain.EventPage{}, &domain.RequestError{Code: "invalid_response"}
	}
	page := domain.EventPage{Next: body.NextCursor, HasMore: body.HasMore, Events: make([]domain.Event, 0, len(*body.Items))}
	for _, raw := range *body.Items {
		var item struct {
			Type      string    `json:"type"`
			Time      time.Time `json:"time"`
			RequestID string    `json:"requestid"`
			Data      struct {
				ResourceType string         `json:"resource_type"`
				Key          map[string]any `json:"key"`
				ETag         string         `json:"etag"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &item) != nil || item.Time.IsZero() {
			page.Skipped++
			continue
		}
		event := domain.Event{Type: item.Type, Time: item.Time, RequestID: item.RequestID}
		if tenantID, _ := item.Data.Key["tenant_id"].(string); canonicalUUID.MatchString(tenantID) {
			event.TenantID = tenantID
		}
		if memberID, _ := item.Data.Key["member_id"].(string); item.Data.ResourceType == "member" && canonicalUUID.MatchString(memberID) && event.TenantID != "" {
			event.MemberID = memberID
			if len(item.Data.ETag) <= 256 && validCursor(item.Data.ETag) {
				event.ETag = item.Data.ETag
			}
		}
		page.Events = append(page.Events, event)
	}
	return page, nil
}

// Tenant reads the application's representation of a tenant and keeps its
// slug, name and status only. A missing tenant is reported as not found.
func (c *Client) Tenant(ctx context.Context, app domain.App, tenantID string) (domain.RemoteTenant, bool, error) {
	var body struct {
		Slug   string `json:"slug"`
		Name   string `json:"name"`
		Status string `json:"status"`
	}
	err := c.get(ctx, app, "/v1/tenants/"+url.PathEscape(tenantID), &body)
	var requestErr *domain.RequestError
	if errors.As(err, &requestErr) && requestErr.Status == http.StatusNotFound {
		return domain.RemoteTenant{}, false, nil
	}
	if err != nil {
		return domain.RemoteTenant{}, false, err
	}
	if body.Status == "" {
		return domain.RemoteTenant{}, false, &domain.RequestError{Code: "invalid_response"}
	}
	return domain.RemoteTenant{Slug: displayValue(body.Slug), Name: displayValue(body.Name), Status: displayValue(body.Status)}, true, nil
}

const (
	// maxSettingRows and maxSettingPages bound what one support read shows.
	maxSettingRows  = 200
	maxSettingPages = 5
	// maxDisplayRunes bounds one shown value.
	maxDisplayRunes = 120
)

// Settings reads a support read's collection, following its cursors within
// bounds, and keeps the named fields of each item's representation only.
// Strings are cleaned of control characters and shortened, numbers and
// booleans are shown as written, null as "none", and an object or array as
// "(structured)", never its content. A missing field is empty.
func (c *Client) Settings(ctx context.Context, app domain.App, path string, fields []string) (domain.SettingRows, error) {
	var result domain.SettingRows
	cursor := ""
	for range maxSettingPages {
		target := path
		query := url.Values{"limit": {strconv.Itoa(listPageSize)}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		var body struct {
			Items *[]struct {
				Representation map[string]json.RawMessage `json:"representation"`
			} `json:"items"`
			NextCursor *string `json:"next_cursor"`
		}
		if err := c.get(ctx, app, target+separator+query.Encode(), &body); err != nil {
			return domain.SettingRows{}, err
		}
		if body.Items == nil {
			return domain.SettingRows{}, &domain.RequestError{Code: "invalid_response"}
		}
		for _, item := range *body.Items {
			if len(result.Rows) == maxSettingRows {
				result.Truncated = true
				return result, nil
			}
			row := make([]domain.Field, len(fields))
			for i, field := range fields {
				row[i] = domain.Field{Name: field, Value: scalarValue(item.Representation[field])}
			}
			result.Rows = append(result.Rows, row)
		}
		if body.NextCursor == nil {
			return result, nil
		}
		if *body.NextCursor == "" || *body.NextCursor == cursor {
			return domain.SettingRows{}, &domain.RequestError{Code: "invalid_response"}
		}
		cursor = *body.NextCursor
	}
	result.Truncated = true
	return result, nil
}

// scalarValue renders one JSON value of a representation for display.
func scalarValue(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	switch {
	case trimmed == "":
		return ""
	case trimmed == "null":
		return "none"
	case trimmed[0] == '{' || trimmed[0] == '[':
		return "(structured)"
	case trimmed[0] == '"':
		var value string
		if json.Unmarshal(raw, &value) != nil {
			return ""
		}
		return displayValue(value)
	default:
		var value json.Number
		if trimmed == "true" || trimmed == "false" {
			return trimmed
		}
		if json.Unmarshal(raw, &value) != nil {
			return ""
		}
		return value.String()
	}
}

// displayValue drops control characters and shortens a value an application
// returned before it is shown.
func displayValue(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, value)
	if runes := []rune(value); len(runes) > maxDisplayRunes {
		return string(runes[:maxDisplayRunes]) + "..."
	}
	return value
}

// validCursor bounds an opaque cursor before it is stored and sent back.
func validCursor(cursor string) bool {
	if cursor == "" || len(cursor) > 2048 {
		return false
	}
	for _, r := range cursor {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

// ListPage reads one page of a collection at the contract's default size.
// Each item must carry a canonical UUID, or an application ID for a NamedKey
// collection, under the collection's key field and a string value for each of
// its fields; anything else is invalid_response.
func (c *Client) ListPage(ctx context.Context, app domain.App, collection domain.Collection, cursor string) (domain.ListPage, error) {
	query := url.Values{"limit": {strconv.Itoa(listPageSize)}}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	var body struct {
		Items *[]struct {
			Key            map[string]string `json:"key"`
			Representation map[string]any    `json:"representation"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	if err := c.get(ctx, app, collection.Path+"?"+query.Encode(), &body); err != nil {
		return domain.ListPage{}, err
	}
	// A page without items, such as {} or null, would read as a complete
	// empty collection and hide every stale suspension. An empty cursor would
	// read as the last page.
	if body.Items == nil || (body.NextCursor != nil && *body.NextCursor == "") {
		return domain.ListPage{}, &domain.RequestError{Code: "invalid_response"}
	}
	page := domain.ListPage{Resources: make([]domain.Resource, 0, len(*body.Items))}
	for _, item := range *body.Items {
		id := item.Key[collection.KeyField]
		keySyntax := canonicalUUID
		if collection.NamedKey {
			keySyntax = applicationID
		}
		if !keySyntax.MatchString(id) {
			return domain.ListPage{}, &domain.RequestError{Code: "invalid_response"}
		}
		representation := make(map[string]string, len(collection.Fields)+len(collection.Optional))
		for _, field := range collection.Fields {
			value, ok := item.Representation[field].(string)
			if !ok {
				return domain.ListPage{}, &domain.RequestError{Code: "invalid_response"}
			}
			representation[field] = value
		}
		for _, field := range collection.Optional {
			raw, present := item.Representation[field]
			if !present {
				continue
			}
			value, ok := raw.(string)
			if !ok {
				return domain.ListPage{}, &domain.RequestError{Code: "invalid_response"}
			}
			representation[field] = value
		}
		page.Resources = append(page.Resources, domain.Resource{Path: collection.Path + "/" + id, ID: id, Representation: representation})
	}
	if body.NextCursor != nil {
		page.Next = *body.NextCursor
	}
	return page, nil
}

func (c *Client) get(ctx context.Context, app domain.App, path string, out any) error {
	_, err := c.do(ctx, http.MethodGet, app, path, "", "", nil, out)
	return err
}

// do sends a request below the application's provisioning origin, with
// If-Match when ifMatch is set, decodes the response into out, or discards it
// when out is nil, and returns the response headers.
func (c *Client) do(ctx context.Context, method string, app domain.App, path, id, ifMatch string, payload []byte, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(app.ProvisioningURL, "/")+path, bytes.NewReader(payload))
	if err != nil || req.URL.Scheme != "https" {
		return nil, &domain.RequestError{Code: "invalid_destination"}
	}
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	req.Header.Set("Accept", "application/json")
	// A caller's ID that does not have the contract's syntax is replaced.
	if !domain.ValidRequestID(id) {
		id = domain.NewRequestID()
	}
	req.Header.Set("X-Request-ID", id)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	} else {
		req.Body, req.ContentLength = http.NoBody, 0
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, &domain.RequestError{Code: transportCode(err)}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return nil, &domain.RequestError{Code: transportCode(err)}
	}
	if len(body) > maxResponseBytes {
		return nil, &domain.RequestError{Code: "response_too_large"}
	}
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return nil, &domain.RequestError{Code: statusCode(res.StatusCode, body), Status: res.StatusCode, RetryAfter: retryAfter(res.Header.Get("Retry-After"))}
	}
	if out != nil && json.Unmarshal(body, out) != nil {
		return nil, &domain.RequestError{Code: "invalid_response"}
	}
	return res.Header, nil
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

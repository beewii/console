package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/auth/domain"
	"github.com/beewii/console/internal/core/auth/port/driven"
)

const (
	testTenant  = "00000000-0000-0000-0000-000000000101"
	otherTenant = "00000000-0000-0000-0000-000000000201"
	testUser    = "00000000-0000-0000-0000-000000000103"
)

var testNow = time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)

type fakeProvider struct {
	claims      domain.Claims
	exchangeErr error
}

func (fakeProvider) ID() string                  { return "oidc" }
func (fakeProvider) DisplayName() string         { return "Example" }
func (fakeProvider) FormActionOrigins() []string { return []string{"https://idp.example"} }
func (fakeProvider) AuthCodeURL(state, nonce, verifier string) string {
	return "https://idp.example/auth?state=" + url.QueryEscape(state) + "&nonce=" + url.QueryEscape(nonce) + "&verifier=" + url.QueryEscape(verifier)
}
func (p fakeProvider) Exchange(context.Context, string, string, string) (domain.Claims, error) {
	return p.claims, p.exchangeErr
}
func (fakeProvider) EndSessionURL(destination string) string {
	return "https://idp.example/logout?return=" + url.QueryEscape(destination)
}

type fakeUsers struct {
	byIdentity  domain.User
	identityErr error
	byEmail     domain.User
	emailErr    error
	linked      bool
	ensured     domain.User
}

func (f *fakeUsers) ResolvePrincipal(_ context.Context, claims domain.Claims, _ domain.PlatformSources, _ bool, _ time.Time) (domain.Principal, []domain.TenantAccess, error) {
	user := f.byIdentity
	if f.identityErr != nil {
		if !claims.EmailVerified || f.emailErr != nil {
			return domain.Principal{}, nil, domain.ErrNotFound
		}
		user = f.byEmail
		f.linked = true
	}
	if user.Disabled {
		return domain.Principal{}, nil, domain.ErrNotFound
	}
	return domain.Principal{ID: user.ID}, []domain.TenantAccess{{TenantID: user.TenantID, UserID: user.ID}}, nil
}
func (f *fakeUsers) RecordPrincipalSignIn(context.Context, string, string, string, time.Time) error {
	return nil
}
func (f *fakeUsers) ListPrincipalTenants(context.Context, string) ([]domain.TenantAccess, error) {
	return nil, nil
}
func (f *fakeUsers) EnsureUser(_ context.Context, actor domain.ProvisioningActor, account domain.AccountProvisioning, condition *domain.WriteCondition) (domain.User, error) {
	f.ensured = domain.User{
		ProvisionedIdentity: account.Identity,
		ID:                  account.UserID,
		TenantID:            account.TenantID,
		Email:               account.Email,
		DisplayName:         account.DisplayName,
		TenantRole:          account.TenantRole,
		Disabled:            account.Status == domain.AccountSuspended,
	}
	return f.ensured, nil
}

type fakeRequestStore struct {
	request                        domain.AuthRequest
	startHash, stateHash, oidcHash []byte
	expires                        time.Time
	continued, consumed            bool
}

func (f *fakeRequestStore) CreateStart(_ context.Context, tenantID, hostname string, startHash, binding []byte, provider string, expires time.Time) error {
	f.request = domain.AuthRequest{TenantID: tenantID, TenantHostname: hostname, ProviderID: provider, TenantBindingHash: append([]byte(nil), binding...)}
	f.startHash = append([]byte(nil), startHash...)
	f.expires = expires
	return nil
}
func (f *fakeRequestStore) Continue(_ context.Context, tenantID string, startHash, stateHash, oidcHash []byte, nonce, verifier string, now time.Time) (domain.AuthRequest, error) {
	if tenantID != f.request.TenantID || !bytes.Equal(startHash, f.startHash) || f.continued || !now.Before(f.expires) {
		return domain.AuthRequest{}, domain.ErrNotFound
	}
	f.continued = true
	f.stateHash = append([]byte(nil), stateHash...)
	f.oidcHash = append([]byte(nil), oidcHash...)
	f.request.Nonce = nonce
	f.request.CodeVerifier = verifier
	return f.request, nil
}
func (f *fakeRequestStore) ConsumeProvider(_ context.Context, tenantID string, stateHash, oidcHash []byte, now time.Time) (domain.AuthRequest, error) {
	if !f.continued || f.consumed || tenantID != f.request.TenantID || !bytes.Equal(stateHash, f.stateHash) || !bytes.Equal(oidcHash, f.oidcHash) || !now.Before(f.expires) {
		return domain.AuthRequest{}, domain.ErrNotFound
	}
	f.consumed = true
	return f.request, nil
}

type fakeHandoffs struct {
	sessions                               *fakeSessions
	tenantID, hostname, userID, providerID string
	tokenHash, bindingHash                 []byte
	expires                                time.Time
	consumed                               bool
}

func (f *fakeHandoffs) Create(_ context.Context, tenantID, hostname, userID, provider string, tokenHash, bindingHash []byte, expires, _ time.Time) error {
	f.tenantID, f.hostname, f.userID, f.providerID = tenantID, hostname, userID, provider
	f.tokenHash = append([]byte(nil), tokenHash...)
	f.bindingHash = append([]byte(nil), bindingHash...)
	f.expires = expires
	return nil
}
func (f *fakeHandoffs) Complete(ctx context.Context, in domain.HandoffCompletion) error {
	tenantID, hostname, tokenHash, bindingHash, now := in.TenantID, in.Hostname, in.CodeHash, in.BindingHash, in.Now
	if f.consumed || tenantID != f.tenantID || hostname != f.hostname || !bytes.Equal(tokenHash, f.tokenHash) || !bytes.Equal(bindingHash, f.bindingHash) || !now.Before(f.expires) {
		return domain.ErrNotFound
	}
	f.consumed = true
	return f.sessions.RotateForHost(ctx, f.userID, hostname, tenantID, f.providerID, in.TokenHash, in.PreviousTokenHash, in.Now, in.ExpiresAt)
}

type fakeSessions struct {
	tenantID, userID, providerID string
	hash                         []byte
	identity                     domain.Identity
	deleted                      bool
}

func (f *fakeSessions) RotateForHost(_ context.Context, userID, hostname, tenantID, provider string, hash, _ []byte, _, _ time.Time) error {
	f.tenantID, f.userID, f.providerID = tenantID, userID, provider
	f.hash = append([]byte(nil), hash...)
	return nil
}
func (f *fakeSessions) IdentityByHostTokenHash(_ context.Context, hostname, tenantID string, hash []byte, _ time.Time) (domain.Identity, error) {
	if f.deleted || tenantID != f.tenantID || !bytes.Equal(hash, f.hash) {
		return domain.Identity{}, domain.ErrNotFound
	}
	return f.identity, nil
}
func (f *fakeSessions) DeleteForHost(_ context.Context, hostname string, hash []byte) (string, error) {
	if f.deleted || !bytes.Equal(hash, f.hash) {
		return "", domain.ErrNotFound
	}
	f.deleted = true
	return f.providerID, nil
}

type fixture struct {
	service  *Service
	users    *fakeUsers
	requests *fakeRequestStore
	handoffs *fakeHandoffs
	sessions *fakeSessions
}

func newFixture(t *testing.T, claims domain.Claims) *fixture {
	t.Helper()
	users := &fakeUsers{identityErr: domain.ErrNotFound, emailErr: domain.ErrNotFound}
	requests := &fakeRequestStore{}
	handoffs := &fakeHandoffs{}
	sessions := &fakeSessions{identity: domain.Identity{ID: testUser, TenantID: testTenant, Email: "ada@example.com", DisplayName: "Ada"}}
	handoffs.sessions = sessions
	service, err := New(Dependencies{Users: users, Sessions: sessions, AuthRequests: requests, Handoffs: handoffs, Providers: []driven.IdentityProvider{fakeProvider{claims: claims}}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}, time.Hour, 10*time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return testNow }
	return &fixture{service: service, users: users, requests: requests, handoffs: handoffs, sessions: sessions}
}

func validClaims() domain.Claims {
	return domain.Claims{Issuer: "https://idp.example", Subject: "subject", Email: "Ada@Example.com", EmailVerified: true, DisplayName: "Ada"}
}

type fakeGlobalUsers struct {
	*fakeUsers
	principal  domain.Principal
	accesses   []domain.TenantAccess
	sources    domain.PlatformSources
	standalone bool
}

func (f *fakeGlobalUsers) ResolvePrincipal(_ context.Context, _ domain.Claims, sources domain.PlatformSources, standalone bool, _ time.Time) (domain.Principal, []domain.TenantAccess, error) {
	f.sources, f.standalone = sources, standalone
	held := sources.Config || sources.IdP != ""
	if len(f.accesses) == 0 && (!standalone || !held) {
		return domain.Principal{}, nil, domain.ErrNotFound
	}
	return f.principal, append([]domain.TenantAccess(nil), f.accesses...), nil
}
func (f *fakeGlobalUsers) RecordPrincipalSignIn(context.Context, string, string, string, time.Time) error {
	return nil
}
func (f *fakeGlobalUsers) ListPrincipalTenants(context.Context, string) ([]domain.TenantAccess, error) {
	return append([]domain.TenantAccess(nil), f.accesses...), nil
}

func TestGlobalCallbackAutoSelectsOneTenantAndSynchronizesPlatformRole(t *testing.T) {
	users := &fakeGlobalUsers{fakeUsers: &fakeUsers{}, principal: domain.Principal{ID: "00000000-0000-0000-0000-000000000301", Email: "ada@example.com"}, accesses: []domain.TenantAccess{{TenantID: testTenant, UserID: testUser}}}
	requests := &fakeRequestStore{}
	handoffs := &fakeHandoffs{}
	sessions := &fakeSessions{}
	claims := validClaims()
	claims.PlatformPermissions = []string{"member", "admin:platform"}
	handoffs.sessions = sessions
	service, err := New(Dependencies{Users: users, Sessions: sessions, AuthRequests: requests, Handoffs: handoffs, Providers: []driven.IdentityProvider{fakeProvider{claims: claims}}, Standalone: true}, time.Hour, 10*time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	service.now = func() time.Time { return testNow }
	start, _, err := service.StartTenantSignIn(context.Background(), "", "app.example.com", "oidc")
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := service.ContinueSignIn(context.Background(), start)
	if err != nil {
		t.Fatal(err)
	}
	state, _ := url.Parse(redirect.URL)
	handoff, err := service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state.Query().Get("state"), BrowserBinding: redirect.BrowserBinding, Code: "code"})
	if err != nil {
		t.Fatal(err)
	}
	if handoff.TenantID != testTenant || users.sources != (domain.PlatformSources{IdP: "admin:platform"}) || !users.standalone {
		t.Fatalf("handoff=%+v sources=%+v standalone=%v", handoff, users.sources, users.standalone)
	}
}

func TestPlatformRoleForClaims(t *testing.T) {
	tests := []struct {
		claim []string
		want  string
	}{
		{nil, ""},
		{[]string{"member", "admin"}, ""},
		{[]string{"admin:platform"}, "admin:platform"},
		{[]string{"operator:platform"}, "operator:platform"},
		{[]string{"operator:platform", "operator:platform"}, "operator:platform"},
		{[]string{"operator:platform", "admin:platform"}, "admin:platform"},
		{[]string{"admin:platform", "operator:platform"}, "admin:platform"},
		{[]string{"Admin:Platform", "owner:platform"}, ""},
	}
	for _, test := range tests {
		if got := platformRoleForClaims(domain.Claims{PlatformPermissions: test.claim}); got != test.want {
			t.Errorf("claim %q: role=%q, want %q", test.claim, got, test.want)
		}
	}
}

func TestConfiguredAdminSourceNeedsVerifiedListedEmail(t *testing.T) {
	tests := []struct {
		name     string
		email    string
		verified bool
		want     bool
	}{
		{"listed and verified", "ada@example.com", true, true},
		{"listed with other case", "Ada@Example.com", true, true},
		{"listed but unverified", "ada@example.com", false, false},
		{"not listed", "grace@example.com", true, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			users := &fakeGlobalUsers{fakeUsers: &fakeUsers{}, principal: domain.Principal{ID: "00000000-0000-0000-0000-000000000301"}, accesses: []domain.TenantAccess{{TenantID: testTenant, UserID: testUser}}}
			sessions := &fakeSessions{}
			handoffs := &fakeHandoffs{sessions: sessions}
			claims := validClaims()
			claims.Email, claims.EmailVerified = test.email, test.verified
			service, err := New(Dependencies{Users: users, Sessions: sessions, AuthRequests: &fakeRequestStore{}, Handoffs: handoffs, Providers: []driven.IdentityProvider{fakeProvider{claims: claims}}, PlatformAdminEmails: []string{"ada@example.com"}}, time.Hour, 10*time.Minute, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			service.now = func() time.Time { return testNow }
			start, _, err := service.StartTenantSignIn(context.Background(), "", "app.example.com", "oidc")
			if err != nil {
				t.Fatal(err)
			}
			redirect, err := service.ContinueSignIn(context.Background(), start)
			if err != nil {
				t.Fatal(err)
			}
			state, _ := url.Parse(redirect.URL)
			if _, err := service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state.Query().Get("state"), BrowserBinding: redirect.BrowserBinding, Code: "code"}); err != nil {
				t.Fatal(err)
			}
			if users.sources.Config != test.want || users.standalone {
				t.Fatalf("sources=%+v standalone=%v", users.sources, users.standalone)
			}
		})
	}
}

func startAndContinue(t *testing.T, f *fixture) (state, oidcBinding, tenantBinding string) {
	t.Helper()
	start, tenantBinding, err := f.service.StartTenantSignIn(context.Background(), testTenant, "demo.localhost", "oidc")
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := f.service.ContinueSignIn(context.Background(), start)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(redirect.URL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Query().Get("state"), redirect.BrowserBinding, tenantBinding
}

func TestContinueSignInConsumesStartOnce(t *testing.T) {
	f := newFixture(t, validClaims())
	start, _, err := f.service.StartTenantSignIn(
		context.Background(),
		testTenant,
		"demo.localhost",
		"oidc",
	)
	if err != nil {
		t.Fatal(err)
	}
	redirect, err := f.service.ContinueSignIn(context.Background(), start)
	if err != nil {
		t.Fatal(err)
	}
	if redirect.URL == "" || redirect.BrowserBinding == "" {
		t.Fatalf("redirect=%+v", redirect)
	}
	if _, err := f.service.ContinueSignIn(context.Background(), start); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("replay error=%v", err)
	}
}

func TestContinueSignInRejectsUnknownStoredProvider(t *testing.T) {
	f := newFixture(t, validClaims())
	start, _, err := f.service.StartTenantSignIn(
		context.Background(),
		testTenant,
		"demo.localhost",
		"oidc",
	)
	if err != nil {
		t.Fatal(err)
	}
	f.requests.request.ProviderID = "unknown"
	redirect, err := f.service.ContinueSignIn(context.Background(), start)
	if !errors.Is(err, ErrUnknownProvider) || redirect != (domain.ProviderRedirect{}) {
		t.Fatalf("redirect=%+v error=%v", redirect, err)
	}
}

func TestTenantSignInLinksProvisionedAccountAndCompletesHostLocalHandoff(t *testing.T) {
	f := newFixture(t, validClaims())
	f.users.byEmail = domain.User{ID: testUser, TenantID: testTenant, Email: "ada@example.com", DisplayName: "Ada"}
	f.users.emailErr = nil
	state, oidcBinding, tenantBinding := startAndContinue(t, f)
	handoff, err := f.service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state, BrowserBinding: oidcBinding, Code: "code"})
	if err != nil {
		t.Fatal(err)
	}
	if !f.users.linked {
		t.Fatal("verified identity was not linked")
	}
	token, err := f.service.CompleteSessionHandoff(context.Background(), domain.SessionHandoffRequest{TenantID: testTenant, Hostname: "demo.localhost", Code: handoff.Code, TenantBinding: tenantBinding})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := f.service.ResolveHostSession(context.Background(), "demo.localhost", testTenant, token)
	if err != nil {
		t.Fatal(err)
	}
	if identity.TenantID != testTenant || f.sessions.tenantID != testTenant {
		t.Fatalf("tenant context lost: identity=%+v session=%s", identity, f.sessions.tenantID)
	}
	if _, err := f.service.CompleteSessionHandoff(context.Background(), domain.SessionHandoffRequest{TenantID: testTenant, Hostname: "demo.localhost", Code: handoff.Code, TenantBinding: tenantBinding}); !errors.Is(err, ErrInvalidHandoff) {
		t.Fatalf("replay error=%v", err)
	}
}

func TestSignInRejectsUnprovisionedAndSuspendedAccounts(t *testing.T) {
	t.Run("unprovisioned", func(t *testing.T) {
		f := newFixture(t, validClaims())
		state, oidcBinding, _ := startAndContinue(t, f)
		_, err := f.service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state, BrowserBinding: oidcBinding, Code: "code"})
		if !errors.Is(err, ErrAccountNotProvisioned) {
			t.Fatalf("error=%v", err)
		}
	})
	t.Run("suspended", func(t *testing.T) {
		f := newFixture(t, validClaims())
		f.users.byIdentity = domain.User{ID: testUser, TenantID: testTenant, Disabled: true}
		f.users.identityErr = nil
		state, oidcBinding, _ := startAndContinue(t, f)
		_, err := f.service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state, BrowserBinding: oidcBinding, Code: "code"})
		if !errors.Is(err, ErrAccountNotProvisioned) {
			t.Fatalf("error=%v", err)
		}
	})
	t.Run("unverified email", func(t *testing.T) {
		claims := validClaims()
		claims.EmailVerified = false
		f := newFixture(t, claims)
		state, oidcBinding, _ := startAndContinue(t, f)
		_, err := f.service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state, BrowserBinding: oidcBinding, Code: "code"})
		if !errors.Is(err, ErrAccountNotProvisioned) {
			t.Fatalf("error=%v", err)
		}
	})
	t.Run("tenant mismatch", func(t *testing.T) {
		f := newFixture(t, validClaims())
		f.users.byIdentity = domain.User{ID: testUser, TenantID: otherTenant}
		f.users.identityErr = nil
		state, oidcBinding, _ := startAndContinue(t, f)
		_, err := f.service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state, BrowserBinding: oidcBinding, Code: "code"})
		if !errors.Is(err, ErrAccountNotProvisioned) {
			t.Fatalf("error=%v", err)
		}
	})
}

func TestBrowserTenantAndExpiryBindingsAreEnforced(t *testing.T) {
	f := newFixture(t, validClaims())
	f.users.byEmail = domain.User{ID: testUser, TenantID: testTenant, Email: "ada@example.com"}
	f.users.emailErr = nil
	state, _, _ := startAndContinue(t, f)
	if _, err := f.service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state, BrowserBinding: "wrong", Code: "code"}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("wrong OIDC browser error=%v", err)
	}
	f = newFixture(t, validClaims())
	f.users.byEmail = domain.User{ID: testUser, TenantID: testTenant, Email: "ada@example.com"}
	f.users.emailErr = nil
	state, oidcBinding, tenantBinding := startAndContinue(t, f)
	handoff, err := f.service.CompleteProviderSignIn(context.Background(), domain.ProviderCallback{ProviderID: "oidc", State: state, BrowserBinding: oidcBinding, Code: "code"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteSessionHandoff(context.Background(), domain.SessionHandoffRequest{TenantID: otherTenant, Hostname: "demo.localhost", Code: handoff.Code, TenantBinding: tenantBinding}); !errors.Is(err, ErrInvalidHandoff) {
		t.Fatalf("wrong tenant error=%v", err)
	}
	f.service.now = func() time.Time { return testNow.Add(2 * time.Minute) }
	if _, err := f.service.CompleteSessionHandoff(context.Background(), domain.SessionHandoffRequest{TenantID: testTenant, Hostname: "demo.localhost", Code: handoff.Code, TenantBinding: tenantBinding}); !errors.Is(err, ErrInvalidHandoff) {
		t.Fatalf("expired error=%v", err)
	}
}

func TestResolveSessionRejectsCrossTenantAndSignOutIsIdempotent(t *testing.T) {
	f := newFixture(t, validClaims())
	raw, hash, err := newToken()
	if err != nil {
		t.Fatal(err)
	}
	f.sessions.tenantID = testTenant
	f.sessions.providerID = "oidc"
	f.sessions.hash = hash
	if _, err := f.service.ResolveHostSession(context.Background(), "demo.localhost", otherTenant, raw); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("cross tenant error=%v", err)
	}
	destination, err := f.service.SignOutHost(context.Background(), "demo.localhost", raw, "https://demo.localhost/sign-in")
	if err != nil || destination == "" {
		t.Fatalf("signout destination=%q error=%v", destination, err)
	}
	if destination, err := f.service.SignOutHost(context.Background(), "demo.localhost", raw, "https://demo.localhost/sign-in"); err != nil || destination != "" {
		t.Fatalf("repeat destination=%q error=%v", destination, err)
	}
}

func TestEnsureUserNormalizesEmailAndValidatesRepresentation(t *testing.T) {
	f := newFixture(t, validClaims())
	user, err := f.service.EnsureUser(context.Background(), domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.AccountProvisioning{TenantID: testTenant, UserID: testUser, Email: " ADA@Example.COM ", DisplayName: " Ada ", Status: domain.AccountActive}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if user.Email != "ada@example.com" || user.DisplayName != "Ada" {
		t.Fatalf("user=%+v", user)
	}
	if _, err := f.service.EnsureUser(context.Background(), domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.AccountProvisioning{TenantID: testTenant, UserID: testUser, Email: "bad", DisplayName: "Ada", Status: domain.AccountActive}, nil); !errors.Is(err, ErrInvalidAccount) {
		t.Fatalf("error=%v", err)
	}
	if _, err := f.service.EnsureUser(context.Background(), domain.ProvisioningActor{URI: "spiffe://control.example/provisioner", RequestID: "0123456789abcdef0123456789abcdef"}, domain.AccountProvisioning{TenantID: testTenant, UserID: testUser, Email: "ada@example.com\r\nBcc:x@example.com", DisplayName: "Ada", Status: domain.AccountActive}, nil); !errors.Is(err, ErrInvalidAccount) {
		t.Fatalf("header injection error=%v", err)
	}
}

func (fakeProvider) VerifyLogoutToken(context.Context, string) (domain.LogoutClaims, error) {
	return domain.LogoutClaims{}, domain.ErrInvalidLogout
}
func (f *fakeSessions) RevokePrincipalSessions(context.Context, domain.LogoutClaims) error {
	return nil
}
func (f *fakeSessions) SelectTenant(context.Context, string, []byte, string, time.Time) (domain.Identity, error) {
	return f.identity, nil
}

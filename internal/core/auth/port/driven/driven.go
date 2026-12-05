// Package driven declares the ports the auth service needs from adapters.
package driven

import (
	"context"
	"time"

	"github.com/beewii/console/internal/core/auth/domain"
)

type UserStore interface {
	PrincipalStore
	EnsureUser(context.Context, domain.ProvisioningActor, domain.AccountProvisioning, *domain.WriteCondition) (domain.User, error)
}

// PrincipalStore resolves global provider identities and their active accounts.
// ResolvePrincipal rewrites the config and idp platform role sources from
// PlatformSources and admits a principal without an account in standalone
// mode only while it holds a platform role from any source.
type PrincipalStore interface {
	ResolvePrincipal(ctx context.Context, claims domain.Claims, sources domain.PlatformSources, standalone bool, at time.Time) (domain.Principal, []domain.TenantAccess, error)
	RecordPrincipalSignIn(context.Context, string, string, string, time.Time) error
	ListPrincipalTenants(context.Context, string) ([]domain.TenantAccess, error)
}

type HostSessionStore interface {
	RevokePrincipalSessions(context.Context, domain.LogoutClaims) error
	IdentityByHostTokenHash(context.Context, string, string, []byte, time.Time) (domain.Identity, error)
	SelectTenant(context.Context, string, []byte, string, time.Time) (domain.Identity, error)
	DeleteForHost(context.Context, string, []byte) (string, error)
}

type AuthRequestStore interface {
	CreateStart(context.Context, string, string, []byte, []byte, string, time.Time) error
	Continue(context.Context, string, []byte, []byte, []byte, string, string, time.Time) (domain.AuthRequest, error)
	ConsumeProvider(context.Context, string, []byte, []byte, time.Time) (domain.AuthRequest, error)
}

type HandoffStore interface {
	Create(context.Context, string, string, string, string, []byte, []byte, time.Time, time.Time) error
	Complete(context.Context, domain.HandoffCompletion) error
}

type IdentityProvider interface {
	ID() string
	DisplayName() string
	FormActionOrigins() []string
	AuthCodeURL(state, nonce, codeVerifier string) string
	Exchange(context.Context, string, string, string) (domain.Claims, error)
	EndSessionURL(string) string
	VerifyLogoutToken(context.Context, string) (domain.LogoutClaims, error)
}

package cli

import (
	"context"
	"errors"
	"fmt"

	appsyncdomain "github.com/beewii/console/internal/core/appsync/domain"
	tenancydomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// applicationActorPrefix names an application in the audit trail when the
// console adopts a language chosen there. The urn:console: namespace is
// reserved for the console's own actors and never authorized by TLS.
const applicationActorPrefix = "urn:console:app:"

type memberLocaleWriter interface {
	AdoptMemberLocale(ctx context.Context, app tenancydomain.ProvisioningActor, tenantID, memberID, locale string) error
}

// localeAdopter lets the application syncer adopt a member's locale through
// the tenancy context, which owns the account.
type localeAdopter struct{ tenancy memberLocaleWriter }

func (a localeAdopter) AdoptMemberLocale(ctx context.Context, appID, tenantID, memberID, locale string) error {
	actor := tenancydomain.ProvisioningActor{URI: applicationActorPrefix + appID, RequestID: appsyncdomain.NewRequestID()}
	err := a.tenancy.AdoptMemberLocale(ctx, actor, tenantID, memberID, locale)
	var validation *tenancydomain.ValidationError
	if errors.Is(err, tenancydomain.ErrNotFound) || errors.Is(err, tenancydomain.ErrDeleted) || errors.As(err, &validation) {
		return fmt.Errorf("%w: %w", appsyncdomain.ErrLocaleRefused, err)
	}
	return err
}

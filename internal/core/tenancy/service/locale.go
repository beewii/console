package service

import (
	"context"
	"fmt"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

// SetOwnLocale stores the signed-in person's interface language on their
// account. It needs no permission: a person always chooses their own
// language, even while the control plane owns the member family, as the
// contract allows. Empty clears the choice; the same value changes nothing.
func (s *Service) SetOwnLocale(ctx context.Context, actor domain.Actor, locale string) error {
	tenantID, userID, err := normalizeSubject(actor.TenantID, actor.UserID)
	if err != nil {
		return domain.ErrForbidden
	}
	if locale, err = domain.NormalizeLocale(locale); err != nil {
		return err
	}
	if _, err := s.store.SetAccountLocale(ctx, domain.LocaleChange{TenantID: tenantID, UserID: userID, Locale: locale, ActorUserID: userID, RequestID: actor.RequestID}); err != nil {
		return fmt.Errorf("set own locale: %w", err)
	}
	return nil
}

// AdoptMemberLocale records the language a person chose in an application as
// their account's locale, audited under the application's URI. It is the only
// path an application takes into an account, and it writes nothing else.
func (s *Service) AdoptMemberLocale(ctx context.Context, app domain.ProvisioningActor, tenantID, memberID, locale string) error {
	if err := app.Validate(); err != nil {
		return err
	}
	var err error
	if tenantID, err = domain.NormalizeID("tenant_id", tenantID); err != nil {
		return err
	}
	if memberID, err = domain.NormalizeID("member_id", memberID); err != nil {
		return err
	}
	if locale, err = domain.NormalizeLocale(locale); err != nil {
		return err
	}
	if _, err := s.store.SetAccountLocale(ctx, domain.LocaleChange{TenantID: tenantID, UserID: memberID, Locale: locale, ActorURI: app.URI, RequestID: app.RequestID}); err != nil {
		return fmt.Errorf("adopt member locale: %w", err)
	}
	return nil
}

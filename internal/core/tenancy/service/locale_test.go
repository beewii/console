package service

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/console/internal/core/tenancy/domain"
)

const testRequestID = "0123456789abcdef0123456789abcdef"

func TestSetOwnLocaleWritesTheTrimmedTagAsThePerson(t *testing.T) {
	store := &recordingStore{}
	// Any member chooses their own language; no tenant permission is needed.
	actor := tenantMember()
	actor.RequestID = testRequestID
	if err := New(store).SetOwnLocale(context.Background(), actor, " pt-BR "); err != nil {
		t.Fatal(err)
	}
	want := domain.LocaleChange{TenantID: testTenant, UserID: testUser, Locale: "pt-BR", ActorUserID: testUser, RequestID: testRequestID}
	if store.calls != 1 || store.locale != want {
		t.Fatalf("calls=%d change=%+v", store.calls, store.locale)
	}
	if err := New(store).SetOwnLocale(context.Background(), actor, ""); err != nil || store.locale.Locale != "" {
		t.Fatalf("clear: err=%v change=%+v", err, store.locale)
	}
}

func TestAdoptMemberLocaleWritesAsTheApplication(t *testing.T) {
	store := &recordingStore{}
	app := domain.ProvisioningActor{URI: "urn:console:app:chat", RequestID: testRequestID}
	if err := New(store).AdoptMemberLocale(context.Background(), app, testTenant, testUser, "zh-Hant-TW"); err != nil {
		t.Fatal(err)
	}
	want := domain.LocaleChange{TenantID: testTenant, UserID: testUser, Locale: "zh-Hant-TW", ActorURI: app.URI, RequestID: testRequestID}
	if store.calls != 1 || store.locale != want {
		t.Fatalf("calls=%d change=%+v", store.calls, store.locale)
	}
}

func TestLocaleWritesRefuseInvalidInputBeforeTheStore(t *testing.T) {
	ctx := context.Background()
	app := domain.ProvisioningActor{URI: "urn:console:app:chat", RequestID: testRequestID}
	for _, locale := range []string{"FR", "fr-fr", "fr_FR", "en-us", "english", "e", "fr-Latn-fr", "en-US-x-test", "zh-hant-TW", "de-CH-1996", "abc-Abcd-123x"} {
		store := &recordingStore{}
		var validation *domain.ValidationError
		if err := New(store).SetOwnLocale(ctx, tenantMember(), locale); !errors.As(err, &validation) || validation.Field != "locale" {
			t.Fatalf("own %q: %v", locale, err)
		}
		if err := New(store).AdoptMemberLocale(ctx, app, testTenant, testUser, locale); !errors.As(err, &validation) {
			t.Fatalf("adopt %q: %v", locale, err)
		}
		if store.calls != 0 {
			t.Fatalf("%q reached the store", locale)
		}
	}
	store := &recordingStore{}
	if err := New(store).SetOwnLocale(ctx, domain.Actor{TenantID: "bad", UserID: testUser}, "fr"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("bad subject: %v", err)
	}
	if err := New(store).AdoptMemberLocale(ctx, domain.ProvisioningActor{URI: "urn:console:app:chat"}, testTenant, testUser, "fr"); err == nil {
		t.Fatal("missing request ID accepted")
	}
	if err := New(store).AdoptMemberLocale(ctx, app, testTenant, "not-a-uuid", "fr"); err == nil {
		t.Fatal("invalid member accepted")
	}
	if store.calls != 0 {
		t.Fatal("invalid input reached the store")
	}
}

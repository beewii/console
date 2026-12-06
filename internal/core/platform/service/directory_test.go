package service

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/console/internal/core/platform/domain"
)

const platformTenant = "00000000-0000-0000-0000-000000000002"

func TestPlatformDirectoryRequiresThePlatformRole(t *testing.T) {
	ctx, store := context.Background(), &platformStore{}
	service, actor := New(store, nil), domain.Actor{PrincipalID: platformPrincipal, Permissions: nil}
	for name, call := range map[string]func() error{
		"domains": func() error { _, err := service.TenantDomains(ctx, actor, platformTenant); return err },
		"events":  func() error { _, err := service.TenantEvents(ctx, actor, platformTenant); return err },
		"address": func() error { _, err := service.AddressAvailable(ctx, actor, "acme"); return err },
	} {
		if err := call(); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s: error=%v, want forbidden", name, err)
		}
	}
	if store.read != "" || store.slug != "" {
		t.Fatalf("store reached: read=%q slug=%q", store.read, store.slug)
	}
}

// The check covers the slug and the default hostname CreateTenant derives
// from it, so the form can warn about either before submission.
func TestAddressAvailableChecksSlugAndDefaultHostname(t *testing.T) {
	store := &platformStore{taken: true}
	actor := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	available, err := New(store, nil, "Console.Example.COM.").AddressAvailable(context.Background(), actor, " Acme ")
	if err != nil || available {
		t.Fatalf("available=%v err=%v", available, err)
	}
	if store.slug != "acme" || store.hostname != "acme.console.example.com" {
		t.Fatalf("slug=%q hostname=%q", store.slug, store.hostname)
	}
	var validation *domain.ValidationError
	if _, err := New(store, nil).AddressAvailable(context.Background(), actor, "-bad-"); !errors.As(err, &validation) {
		t.Fatalf("invalid slug error=%v", err)
	}
}

func TestTenantEventsAreBounded(t *testing.T) {
	store := &platformStore{}
	actor := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	if _, err := New(store, nil).TenantEvents(context.Background(), actor, platformTenant); err != nil {
		t.Fatal(err)
	}
	if store.read != platformTenant || store.limit != maxTenantEvents {
		t.Fatalf("read=%q limit=%d", store.read, store.limit)
	}
}

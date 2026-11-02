package service

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/console/internal/core/platform/domain"
)

const correctionTenant = "00000000-0000-0000-0000-000000000101"

func TestCorrectionsRequireThePlatformRoleAndACanonicalID(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store)
	admin := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	if err := service.RenameTenant(ctx, domain.Actor{PrincipalID: platformPrincipal}, correctionTenant, "Renamed"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("rename without role: %v", err)
	}
	if err := service.CorrectInitialOwner(ctx, domain.Actor{PrincipalID: platformPrincipal}, correctionTenant, "o@example.com"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("correct without role: %v", err)
	}
	var validation *domain.ValidationError
	if err := service.RenameTenant(ctx, admin, "NOT-CANONICAL", "Renamed"); !errors.As(err, &validation) || validation.Field != "tenant_id" {
		t.Fatalf("rename bad id: %v", err)
	}
	if err := service.CorrectInitialOwner(ctx, admin, "NOT-CANONICAL", "o@example.com"); !errors.As(err, &validation) || validation.Field != "tenant_id" {
		t.Fatalf("correct bad id: %v", err)
	}
	if store.read != "" {
		t.Fatalf("a refused correction reached the store: %q", store.read)
	}
}

func TestCorrectionsNormalizeBeforeTheStore(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store)
	admin := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	if err := service.RenameTenant(ctx, admin, correctionTenant, "  Renamed  "); err != nil || store.name != "Renamed" {
		t.Fatalf("name=%q err=%v", store.name, err)
	}
	if err := service.CorrectInitialOwner(ctx, admin, correctionTenant, " OWNER@Example.COM "); err != nil || store.email != "owner@example.com" {
		t.Fatalf("email=%q err=%v", store.email, err)
	}
	var validation *domain.ValidationError
	if err := service.RenameTenant(ctx, admin, correctionTenant, " "); !errors.As(err, &validation) || validation.Field != "name" {
		t.Fatalf("blank name: %v", err)
	}
	if err := service.CorrectInitialOwner(ctx, admin, correctionTenant, "not-an-address"); !errors.As(err, &validation) || validation.Field != "owner_email" {
		t.Fatalf("bad address: %v", err)
	}
	store.err = domain.ErrConflict
	if err := service.CorrectInitialOwner(ctx, admin, correctionTenant, "owner@example.com"); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("store conflict lost: %v", err)
	}
}

// A creation is refused while an application still reserves the slug, not only
// by the live check, or the tenant would end in Error conflict.
func TestCreateTenantRefusesATakenAddress(t *testing.T) {
	store := &platformStore{taken: true}
	service := New(store, "app.example.com")
	admin := domain.Actor{PrincipalID: platformPrincipal, PlatformRole: "admin:platform"}
	_, err := service.CreateTenant(context.Background(), admin, domain.CreateTenant{Slug: "former", Name: "Former", OwnerEmail: "o@example.com"})
	if !errors.Is(err, domain.ErrConflict) || store.creates != 0 {
		t.Fatalf("err=%v creates=%d", err, store.creates)
	}
	if store.slug != "former" || store.hostname != "former.app.example.com" {
		t.Fatalf("checked slug=%q hostname=%q", store.slug, store.hostname)
	}
}

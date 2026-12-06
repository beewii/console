package service

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/console/internal/core/platform/domain"
)

const recordTenant = "00000000-0000-0000-0000-000000000101"

func TestRecordRequiresThePlatformRoleAndACanonicalID(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, nil)
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	stranger := domain.Actor{PrincipalID: platformPrincipal}
	if err := service.UpdateRecord(ctx, stranger, recordTenant, domain.Record{Name: "Renamed"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("update without role: %v", err)
	}
	if _, err := service.TenantRecord(ctx, stranger, recordTenant); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("read without role: %v", err)
	}
	var validation *domain.ValidationError
	if err := service.UpdateRecord(ctx, admin, "NOT-CANONICAL", domain.Record{Name: "Renamed"}); !errors.As(err, &validation) || validation.Field != "tenant_id" {
		t.Fatalf("update bad id: %v", err)
	}
	if _, err := service.TenantRecord(ctx, admin, "NOT-CANONICAL"); !errors.As(err, &validation) || validation.Field != "tenant_id" {
		t.Fatalf("read bad id: %v", err)
	}
	if store.read != "" {
		t.Fatalf("a refused act reached the store: %q", store.read)
	}
}

func TestRecordNormalizesBeforeTheStore(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, nil)
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	if err := service.UpdateRecord(ctx, admin, recordTenant, domain.Record{Name: "  Renamed  ", Country: "fr"}); err != nil || store.record.Name != "Renamed" || store.record.Country != "FR" {
		t.Fatalf("record=%+v err=%v", store.record, err)
	}
	if got, err := service.TenantRecord(ctx, admin, recordTenant); err != nil || got != store.record {
		t.Fatalf("read=%+v err=%v", got, err)
	}
	store.read = ""
	var validation *domain.ValidationError
	if err := service.UpdateRecord(ctx, admin, recordTenant, domain.Record{Name: " "}); !errors.As(err, &validation) || validation.Field != "name" {
		t.Fatalf("blank name: %v", err)
	}
	if store.read != "" {
		t.Fatal("an invalid record reached the store")
	}
	store.err = domain.ErrRefused
	if err := service.UpdateRecord(ctx, admin, recordTenant, domain.Record{Name: "Renamed"}); !errors.Is(err, domain.ErrRefused) {
		t.Fatalf("store refusal lost: %v", err)
	}
	if _, err := service.TenantRecord(ctx, admin, recordTenant); !errors.Is(err, domain.ErrRefused) {
		t.Fatalf("store error lost: %v", err)
	}
}

// A creation is refused while an application still reserves the slug, not only
// by the live check, or the tenant would end in Error conflict.
func TestCreateTenantRefusesATakenAddress(t *testing.T) {
	store := &platformStore{taken: true}
	service := New(store, nil, "app.example.com")
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	_, err := service.CreateTenant(context.Background(), admin, domain.CreateTenant{Slug: "former", Name: "Former", OwnerEmail: "o@example.com"})
	if !errors.Is(err, domain.ErrConflict) || store.creates != 0 {
		t.Fatalf("err=%v creates=%d", err, store.creates)
	}
	if store.slug != "former" || store.hostname != "former.app.example.com" {
		t.Fatalf("checked slug=%q hostname=%q", store.slug, store.hostname)
	}
}

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/platform/domain"
)

func TestTenantDeletionRequiresThePlatformRoleAndACanonicalID(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, nil)
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	stranger := domain.Actor{PrincipalID: platformPrincipal}
	if err := service.ScheduleTenantDeletion(ctx, stranger, recordTenant, time.Hour); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("schedule without role: %v", err)
	}
	if err := service.CancelTenantDeletion(ctx, stranger, recordTenant); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("cancel without role: %v", err)
	}
	if _, err := service.TenantDeletion(ctx, stranger, recordTenant); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("read without role: %v", err)
	}
	var validation *domain.ValidationError
	if err := service.ScheduleTenantDeletion(ctx, admin, "NOT-CANONICAL", time.Hour); !errors.As(err, &validation) {
		t.Fatalf("schedule bad id: %v", err)
	}
	if err := service.CancelTenantDeletion(ctx, admin, "NOT-CANONICAL"); !errors.As(err, &validation) {
		t.Fatalf("cancel bad id: %v", err)
	}
	if _, err := service.TenantDeletion(ctx, admin, "NOT-CANONICAL"); !errors.As(err, &validation) {
		t.Fatalf("read bad id: %v", err)
	}
	if store.target != "" || store.cancelled != "" || store.read != "" {
		t.Fatalf("a refused act reached the store: %+v", store)
	}
}

func TestScheduleTenantDeletionBoundsTheGracePeriod(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, nil)
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	for _, retention := range []time.Duration{0, time.Millisecond, 3651 * 24 * time.Hour} {
		if err := service.ScheduleTenantDeletion(ctx, admin, recordTenant, retention); err == nil {
			t.Errorf("retention %s accepted", retention)
		}
	}
	if store.target != "" {
		t.Fatal("a refused grace period reached the store")
	}
	if err := service.ScheduleTenantDeletion(ctx, admin, recordTenant, 720*time.Hour); err != nil || store.target != recordTenant || store.retention != 720*time.Hour {
		t.Fatalf("schedule: %v %+v", err, store)
	}
	if err := service.CancelTenantDeletion(ctx, admin, recordTenant); err != nil || store.cancelled != recordTenant {
		t.Fatalf("cancel: %v %+v", err, store)
	}
	store.deletion = domain.Deletion{ExportSHA256: "digest"}
	if deletion, err := service.TenantDeletion(ctx, admin, recordTenant); err != nil || deletion.ExportSHA256 != "digest" {
		t.Fatalf("read: %v %+v", err, deletion)
	}
}

func TestTenantDeletionWrapsStoreErrors(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{err: domain.ErrNotFound}
	service := New(store, nil)
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	if err := service.ScheduleTenantDeletion(ctx, admin, recordTenant, time.Hour); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("schedule: %v", err)
	}
	if err := service.CancelTenantDeletion(ctx, admin, recordTenant); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := service.TenantDeletion(ctx, admin, recordTenant); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("read: %v", err)
	}
}

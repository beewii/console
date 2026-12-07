package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/platform/domain"
)

func TestPluginCommandsRefuseAnyActorButAPlugin(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, nil, "apps.example.com")
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	for name, actor := range map[string]domain.Actor{
		"administrator":        admin,
		"plugin and principal": {PrincipalID: platformPrincipal, Plugin: "billing"},
		"invalid plugin name":  domain.PluginActor("Billing", ""),
		"no plugin":            {},
	} {
		if _, err := service.PluginCreateTenant(ctx, actor, "acme", "Acme", "", "owner@example.com"); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s create: %v", name, err)
		}
		if err := service.PluginSetTenantStatus(ctx, actor, recordTenant, domain.StatusSuspended); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s status: %v", name, err)
		}
		if err := service.PluginScheduleTenantDeletion(ctx, actor, recordTenant, time.Hour); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s schedule: %v", name, err)
		}
		if err := service.PluginCancelTenantDeletion(ctx, actor, recordTenant); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s cancel: %v", name, err)
		}
		if err := service.PluginSetTenantLimits(ctx, actor, recordTenant, 5); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s limits: %v", name, err)
		}
	}
	if store.creates != 0 || store.target != "" || store.cancelled != "" {
		t.Fatalf("a refused command reached the store: %+v", store)
	}
}

func TestAPluginActorHoldsNoAdministratorPermission(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, nil)
	plugin := domain.PluginActor("billing", "")
	if _, err := service.CreateTenant(ctx, plugin, domain.CreateTenant{Slug: "acme", Name: "Acme", OwnerEmail: "owner@example.com"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("create through the administrator method: %v", err)
	}
	if err := service.ScheduleTenantDeletion(ctx, plugin, recordTenant, time.Hour); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("schedule through the administrator method: %v", err)
	}
	if store.creates != 0 || store.target != "" {
		t.Fatalf("the store was reached: %+v", store)
	}
}

func TestPluginCreateTenantKeepsTheAdministratorChecks(t *testing.T) {
	ctx := context.Background()
	plugin := domain.PluginActor("billing", "0123456789abcdef0123456789abcdef")
	store := &platformStore{}
	service := New(store, nil, "apps.example.com")
	tenant, err := service.PluginCreateTenant(ctx, plugin, " Acme ", "Acme", "", "Owner@Example.com")
	if err != nil || tenant.ID != "tenant" {
		t.Fatalf("create: %+v %v", tenant, err)
	}
	if store.input.Slug != "acme" || store.input.Domain != "acme.apps.example.com" || store.input.OwnerEmail != "owner@example.com" || len(store.input.Contacts) != 0 {
		t.Fatalf("input: %+v", store.input)
	}
	if store.actor.URI() != "urn:console:actor:plugin:billing" || store.actor.PrincipalID != "" || store.actor.RequestID != plugin.RequestID {
		t.Fatalf("actor: %+v", store.actor)
	}

	var validation *domain.ValidationError
	if _, err := New(&platformStore{}, nil).PluginCreateTenant(ctx, plugin, "acme", "Acme", "", "not an address"); !errors.As(err, &validation) {
		t.Fatalf("invalid owner: %v", err)
	}
	if _, err := service.PluginCreateTenant(ctx, plugin, "acme", "Acme", "apps.example.com", "owner@example.com"); !errors.As(err, &validation) {
		t.Fatalf("reserved hostname: %v", err)
	}
	taken := &platformStore{taken: true}
	if _, err := New(taken, nil).PluginCreateTenant(ctx, plugin, "acme", "Acme", "", "owner@example.com"); !errors.Is(err, domain.ErrConflict) || taken.creates != 0 {
		t.Fatalf("taken address: %v %d", err, taken.creates)
	}
}

func TestPluginTenantActsReachTheStoreUnderThePlugin(t *testing.T) {
	ctx := context.Background()
	plugin := domain.PluginActor("billing", "")
	store := &platformStore{}
	service := New(store, nil)
	var validation *domain.ValidationError
	if err := service.PluginSetTenantStatus(ctx, plugin, recordTenant, "deleted"); !errors.As(err, &validation) {
		t.Fatalf("invalid status: %v", err)
	}
	if err := service.PluginSetTenantLimits(ctx, plugin, "NOT-CANONICAL", 5); !errors.As(err, &validation) {
		t.Fatalf("invalid tenant: %v", err)
	}
	if err := service.PluginScheduleTenantDeletion(ctx, plugin, recordTenant, 0); err == nil {
		t.Fatal("a zero retention was accepted")
	}
	if store.target != "" {
		t.Fatalf("a refused act reached the store: %+v", store)
	}

	if err := service.PluginSetTenantStatus(ctx, plugin, recordTenant, domain.StatusSuspended); err != nil || store.target != recordTenant || store.actor.Plugin != "billing" {
		t.Fatalf("status: %v %+v", err, store)
	}
	if err := service.PluginScheduleTenantDeletion(ctx, plugin, recordTenant, 720*time.Hour); err != nil || store.retention != 720*time.Hour {
		t.Fatalf("schedule: %v %+v", err, store)
	}
	if err := service.PluginCancelTenantDeletion(ctx, plugin, recordTenant); err != nil || store.cancelled != recordTenant {
		t.Fatalf("cancel: %v %+v", err, store)
	}
	if err := service.PluginSetTenantLimits(ctx, plugin, recordTenant, 4294967295); err != nil || store.limits != 4294967295 {
		t.Fatalf("limits: %v %+v", err, store)
	}
	store.err = domain.ErrRefused
	if err := service.PluginSetTenantLimits(ctx, plugin, recordTenant, 0); !errors.Is(err, domain.ErrRefused) {
		t.Fatalf("refused limits: %v", err)
	}
}

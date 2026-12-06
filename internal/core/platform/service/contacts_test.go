package service

import (
	"context"
	"errors"
	"testing"

	"github.com/beewii/console/internal/core/platform/domain"
)

const contactUser = "00000000-0000-0000-0000-000000000202"

func TestContactActsRequireThePlatformRoleAndCanonicalIDs(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, nil)
	for name, act := range map[string]func(domain.Actor, string, string) error{
		"read": func(a domain.Actor, tenant, _ string) error { _, err := service.Contacts(ctx, a, tenant); return err },
		"add": func(a domain.Actor, tenant, _ string) error {
			return service.AddContact(ctx, a, tenant, domain.NewContact{Email: "a@example.test", Functions: []string{domain.ContactPrivacy}})
		},
		"owner": func(a domain.Actor, tenant, _ string) error {
			return service.AddOwner(ctx, a, tenant, domain.NewContact{Email: "a@example.test"})
		},
		"functions": func(a domain.Actor, tenant, user string) error {
			return service.SetContactFunctions(ctx, a, tenant, user, nil)
		},
		"correct": func(a domain.Actor, tenant, user string) error {
			return service.CorrectContact(ctx, a, tenant, user, "a@example.test", "")
		},
		"status": func(a domain.Actor, tenant, user string) error {
			return service.SetContactStatus(ctx, a, tenant, user, domain.StatusSuspended)
		},
		"resend": func(a domain.Actor, tenant, user string) error {
			return service.RequeueContactEmail(ctx, a, tenant, user)
		},
	} {
		if err := act(domain.Actor{PrincipalID: platformPrincipal}, recordTenant, contactUser); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s without role: %v", name, err)
		}
		admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
		var validation *domain.ValidationError
		if err := act(admin, "NOT-CANONICAL", contactUser); !errors.As(err, &validation) || validation.Field != "tenant_id" {
			t.Errorf("%s bad tenant: %v", name, err)
		}
	}
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	var validation *domain.ValidationError
	if err := service.SetContactFunctions(ctx, admin, recordTenant, "NOT-CANONICAL", nil); !errors.As(err, &validation) || validation.Field != "user_id" {
		t.Fatalf("bad user: %v", err)
	}
	if store.read != "" {
		t.Fatalf("a refused act reached the store: %q", store.read)
	}
}

func TestContactActsNormalizeBeforeTheStore(t *testing.T) {
	ctx := context.Background()
	store := &platformStore{}
	service := New(store, nil)
	admin := domain.Actor{PrincipalID: platformPrincipal, Permissions: domain.Permissions()}
	if err := service.AddContact(ctx, admin, recordTenant, domain.NewContact{Email: " DPO@Example.TEST ", DisplayName: " Ada ", Functions: []string{domain.ContactPrivacy}}); err != nil {
		t.Fatal(err)
	}
	if store.contact.Email != "dpo@example.test" || store.contact.DisplayName != "Ada" {
		t.Fatalf("contact=%+v", store.contact)
	}
	store.read = ""
	var validation *domain.ValidationError
	if err := service.AddContact(ctx, admin, recordTenant, domain.NewContact{Email: "a@example.test"}); !errors.As(err, &validation) || validation.Field != "functions" {
		t.Fatalf("a designation needs a function: %v", err)
	}
	if err := service.SetContactFunctions(ctx, admin, recordTenant, contactUser, []string{"billing"}); !errors.As(err, &validation) || validation.Field != "functions" {
		t.Fatalf("unknown function: %v", err)
	}
	if err := service.CorrectContact(ctx, admin, recordTenant, contactUser, "nope", ""); !errors.As(err, &validation) || validation.Field != "email" {
		t.Fatalf("bad address: %v", err)
	}
	if err := service.SetContactStatus(ctx, admin, recordTenant, contactUser, domain.Status("gone")); !errors.As(err, &validation) || validation.Field != "status" {
		t.Fatalf("bad status: %v", err)
	}
	if store.read != "" {
		t.Fatal("an invalid act reached the store")
	}
	// An owner needs no function, and no function withdraws a designation.
	if err := service.AddOwner(ctx, admin, recordTenant, domain.NewContact{Email: "owner@example.test"}); err != nil {
		t.Fatal(err)
	}
	if err := service.SetContactFunctions(ctx, admin, recordTenant, contactUser, nil); err != nil || store.target != contactUser {
		t.Fatalf("withdraw: target=%q %v", store.target, err)
	}
	store.err = domain.ErrLastOwner
	if err := service.SetContactStatus(ctx, admin, recordTenant, contactUser, domain.StatusSuspended); !errors.Is(err, domain.ErrLastOwner) {
		t.Fatalf("store refusal lost: %v", err)
	}
}

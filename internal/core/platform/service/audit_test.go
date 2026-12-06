package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/platform/domain"
)

// auditCall is what the store received from the last journal read.
type auditCall struct {
	filter        domain.AuditFilter
	offset, limit int
}

func (s *platformStore) AuditEvents(_ context.Context, filter domain.AuditFilter, offset, limit int) ([]domain.AuditEvent, error) {
	s.audit = auditCall{filter: filter, offset: offset, limit: limit}
	if s.err != nil {
		return nil, s.err
	}
	return s.auditEvents[:min(len(s.auditEvents), limit)], nil
}

func (s *platformStore) AuditActors(context.Context) ([]domain.AuditActor, error) {
	return []domain.AuditActor{{PrincipalID: platformPrincipal, Email: "admin@example.test"}}, s.err
}

func auditor(extra ...domain.Permission) domain.Actor {
	return domain.Actor{PrincipalID: platformPrincipal, Permissions: append([]domain.Permission{domain.PermissionAuditRead}, extra...)}
}

func journal(n int) []domain.AuditEvent {
	events := make([]domain.AuditEvent, n)
	for i := range events {
		events[i] = domain.AuditEvent{Action: "tenant.updated", SubjectType: domain.SubjectTenant, SubjectID: recordTenant}
	}
	return events
}

func TestAuditEventsReadsOnePageAndLooksAhead(t *testing.T) {
	store := &platformStore{auditEvents: journal(domain.AuditPageSize + 1)}
	filter := domain.AuditFilter{Action: "tenant.updated"}
	page, err := New(store, heldRoles{}).AuditEvents(context.Background(), auditor(), filter, 3)
	if err != nil {
		t.Fatal(err)
	}
	if store.audit.offset != 2*domain.AuditPageSize || store.audit.limit != domain.AuditPageSize+1 || store.audit.filter != filter {
		t.Fatalf("store call = %+v", store.audit)
	}
	if len(page.Events) != domain.AuditPageSize || !page.More || page.Page != 3 {
		t.Fatalf("page = %d events, more %v, page %d", len(page.Events), page.More, page.Page)
	}
	store.auditEvents = journal(domain.AuditPageSize)
	if page, err = New(store, heldRoles{}).AuditEvents(context.Background(), auditor(), filter, 1); err != nil || page.More {
		t.Fatalf("a full last page: more %v, %v", page.More, err)
	}
}

func TestAuditEventsClampsThePage(t *testing.T) {
	store := &platformStore{}
	service := New(store, heldRoles{})
	for _, page := range []int{-4, 0} {
		got, err := service.AuditEvents(context.Background(), auditor(), domain.AuditFilter{}, page)
		if err != nil || got.Page != 1 || store.audit.offset != 0 {
			t.Fatalf("page %d: %+v offset %d, %v", page, got, store.audit.offset, err)
		}
	}
	got, err := service.AuditEvents(context.Background(), auditor(), domain.AuditFilter{}, int(^uint(0)>>1))
	if err != nil || store.audit.offset < 0 || store.audit.offset != (got.Page-1)*domain.AuditPageSize {
		t.Fatalf("huge page: %+v offset %d, %v", got, store.audit.offset, err)
	}
}

func TestAuditRefusesAnInvalidFilterBeforeTheStore(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for name, filter := range map[string]domain.AuditFilter{
		"actor":    {ActorPrincipalID: "not-an-id"},
		"inverted": {From: day, To: day.AddDate(0, 0, -1)},
		"empty":    {From: day, To: day},
	} {
		t.Run(name, func(t *testing.T) {
			service := New(refusingStore{}, heldRoles{})
			var validation *domain.ValidationError
			if _, err := service.AuditEvents(context.Background(), auditor(), filter, 1); !errors.As(err, &validation) {
				t.Fatalf("AuditEvents: %v", err)
			}
			if _, err := service.AuditExport(context.Background(), auditor(), filter); !errors.As(err, &validation) {
				t.Fatalf("AuditExport: %v", err)
			}
		})
	}
}

func TestAuditExportIsNeverCutShort(t *testing.T) {
	store := &platformStore{auditEvents: journal(domain.MaxAuditExport)}
	events, err := New(store, heldRoles{}).AuditExport(context.Background(), auditor(), domain.AuditFilter{})
	if err != nil || len(events) != domain.MaxAuditExport || store.audit.offset != 0 || store.audit.limit != domain.MaxAuditExport+1 {
		t.Fatalf("export at the limit: %d events, call %+v, %v", len(events), store.audit, err)
	}
	store.auditEvents = journal(domain.MaxAuditExport + 1)
	if _, err := New(store, heldRoles{}).AuditExport(context.Background(), auditor(), domain.AuditFilter{}); !errors.Is(err, domain.ErrExportTooLarge) {
		t.Fatalf("export past the limit: %v", err)
	}
}

func TestAuditHidesMemberAddressesWithoutTeamRead(t *testing.T) {
	member := domain.AuditEvent{Action: domain.ActionMemberGranted, SubjectType: domain.SubjectPlatformMember, SubjectID: teamMember, Actor: "admin@example.test", SubjectName: "member@example.test"}
	tenant := domain.AuditEvent{Action: "tenant.updated", SubjectType: domain.SubjectTenant, SubjectID: recordTenant, SubjectName: "Acme"}
	for _, tc := range []struct {
		actor domain.Actor
		want  string
	}{
		{auditor(), ""},
		{auditor(domain.PermissionTeamRead), "member@example.test"},
	} {
		store := &platformStore{auditEvents: []domain.AuditEvent{member, tenant}}
		page, err := New(store, heldRoles{}).AuditEvents(context.Background(), tc.actor, domain.AuditFilter{}, 1)
		if err != nil {
			t.Fatal(err)
		}
		if page.Events[0].SubjectName != tc.want || page.Events[0].Actor != "admin@example.test" || page.Events[1].SubjectName != "Acme" {
			t.Fatalf("permissions %v: %+v", tc.actor.Permissions, page.Events)
		}
		store.auditEvents = []domain.AuditEvent{member}
		events, err := New(store, heldRoles{}).AuditExport(context.Background(), tc.actor, domain.AuditFilter{})
		if err != nil || events[0].SubjectName != tc.want {
			t.Fatalf("export with %v: %+v, %v", tc.actor.Permissions, events, err)
		}
	}
}

func TestAuditWrapsStoreErrors(t *testing.T) {
	failure := errors.New("database down")
	service := New(&platformStore{err: failure}, heldRoles{})
	if _, err := service.AuditEvents(context.Background(), auditor(), domain.AuditFilter{}, 1); !errors.Is(err, failure) {
		t.Fatalf("AuditEvents: %v", err)
	}
	if _, err := service.AuditExport(context.Background(), auditor(), domain.AuditFilter{}); !errors.Is(err, failure) {
		t.Fatalf("AuditExport: %v", err)
	}
	if _, err := service.AuditActors(context.Background(), auditor()); !errors.Is(err, failure) {
		t.Fatalf("AuditActors: %v", err)
	}
}

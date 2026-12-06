package domain

import (
	"errors"
	"testing"
	"time"
)

func TestAuditEventReadsItsSubject(t *testing.T) {
	const tenant = "00000000-0000-0000-0000-000000000001"
	for _, tc := range []struct {
		event          AuditEvent
		tenant, detail string
	}{
		{AuditEvent{SubjectType: SubjectTenant, SubjectID: tenant}, tenant, ""},
		{AuditEvent{SubjectType: SubjectTenantDomain, SubjectID: tenant + ":acme.example.test"}, tenant, "acme.example.test"},
		{AuditEvent{SubjectType: SubjectPlatformRole, SubjectID: tenant + ":audit.read"}, "", "audit.read"},
		{AuditEvent{SubjectType: SubjectPlatformMember, SubjectID: tenant}, "", ""},
	} {
		if got := tc.event.TenantID(); got != tc.tenant {
			t.Fatalf("%+v: TenantID = %q", tc.event, got)
		}
		if got := tc.event.Detail(); got != tc.detail {
			t.Fatalf("%+v: Detail = %q", tc.event, got)
		}
	}
}

func TestAuditFilterValidate(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	valid := []AuditFilter{
		{},
		{ActorPrincipalID: "00000000-0000-0000-0000-000000000001", Action: "tenant.updated"},
		{From: day},
		{To: day},
		{From: day, To: day.AddDate(0, 0, 1)},
	}
	for _, filter := range valid {
		if err := filter.Validate(); err != nil {
			t.Fatalf("%+v: %v", filter, err)
		}
	}
	invalid := map[string]AuditFilter{
		"actor":  {ActorPrincipalID: "00000000-0000-0000-0000-00000000000G"},
		"period": {From: day, To: day},
	}
	for field, filter := range invalid {
		var validation *ValidationError
		if err := filter.Validate(); !errors.As(err, &validation) || validation.Field != field {
			t.Fatalf("%+v: %v", filter, err)
		}
	}
}

func TestClampAuditPage(t *testing.T) {
	for page, want := range map[int]int{-1: 1, 0: 1, 1: 1, 7: 7, maxAuditPage + 1: maxAuditPage} {
		if got := ClampAuditPage(page); got != want {
			t.Fatalf("ClampAuditPage(%d) = %d", page, got)
		}
	}
}

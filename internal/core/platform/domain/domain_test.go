package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestOwnerNeedsAttention(t *testing.T) {
	for _, test := range []struct {
		state OwnerState
		email string
		want  bool
	}{
		{OwnerActive, "failed", false},
		{OwnerActive, "not_queued", false},
		{OwnerNeverSignedIn, "pending", false},
		{OwnerNeverSignedIn, "processing", false},
		{OwnerNeverSignedIn, "sent", false},
		{OwnerNeverSignedIn, "failed", true},
		// The outbox row of a sent or failed email is gone after its retention:
		// the owner still never came, and nothing is on its way.
		{OwnerNeverSignedIn, "not_queued", true},
		{OwnerMissing, "sent", true},
	} {
		if got := (Tenant{OwnerState: test.state, InitialEmailStatus: test.email}).OwnerNeedsAttention(); got != test.want {
			t.Errorf("state=%s email=%s got=%t", test.state, test.email, got)
		}
	}
}

func TestInitialEmailCanCorrect(t *testing.T) {
	correctable := InitialEmail{Owner: true, AccountActive: true, Status: "sent"}
	for _, status := range []string{"not_queued", "pending", "sent", "failed"} {
		email := correctable
		email.Status = status
		if !email.CanCorrect() {
			t.Errorf("status=%s refused", status)
		}
	}
	for name, email := range map[string]InitialEmail{
		"signed in":          {Owner: true, AccountActive: true, SignedIn: true, Status: "sent"},
		"suspended account":  {Owner: true, Status: "sent"},
		"not an owner":       {AccountActive: true, Status: "sent"},
		"delivery under way": {Owner: true, AccountActive: true, Status: "processing"},
	} {
		if email.CanCorrect() {
			t.Errorf("%s allowed", name)
		}
	}
}

func TestNormalizeCreateKeepsItsRulesAfterExtraction(t *testing.T) {
	input, err := NormalizeCreate(CreateTenant{Slug: " Demo ", Name: " Demo tenant ", OwnerEmail: " OWNER@Example.COM "})
	if err != nil || input.Slug != "demo" || input.Name != "Demo tenant" || input.OwnerEmail != "owner@example.com" {
		t.Fatalf("input=%+v err=%v", input, err)
	}
	for field, value := range map[string]CreateTenant{
		"name":        {Slug: "demo", Name: strings.Repeat("a", 201), OwnerEmail: "o@example.com"},
		"owner_email": {Slug: "demo", Name: "Demo", OwnerEmail: "not-an-address"},
	} {
		var validation *ValidationError
		if _, err := NormalizeCreate(value); !errors.As(err, &validation) || validation.Field != field {
			t.Errorf("field=%s err=%v", field, err)
		}
	}
}

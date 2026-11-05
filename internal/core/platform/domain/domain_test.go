package domain

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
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
		if got := (Tenant{OwnerState: test.state, OwnerEmailStatus: test.email}).OwnerNeedsAttention(); got != test.want {
			t.Errorf("state=%s email=%s got=%t", test.state, test.email, got)
		}
	}
}

func TestNormalizeRecord(t *testing.T) {
	got, err := NormalizeRecord(Record{Reference: "BW-2026-00001", Name: "  Acme  ", LegalName: " Acme SAS ", Country: " fr ", RegistrationNumber: " 123 456 789 ", ExternalReference: " CRM-1 "})
	if err != nil {
		t.Fatal(err)
	}
	if want := (Record{Reference: "BW-2026-00001", Name: "Acme", LegalName: "Acme SAS", Country: "FR", RegistrationNumber: "123 456 789", ExternalReference: "CRM-1"}); got != want {
		t.Fatalf("got=%+v want=%+v", got, want)
	}
	if got, err := NormalizeRecord(Record{Name: "Acme", LegalName: "  ", Country: " "}); err != nil || got != (Record{Name: "Acme"}) {
		t.Fatalf("only the name is required: %+v %v", got, err)
	}
	for _, test := range []struct {
		field string
		input Record
	}{
		{"name", Record{}},
		{"name", Record{Name: strings.Repeat("a", 201)}},
		{"legal_name", Record{Name: "A", LegalName: strings.Repeat("a", 201)}},
		{"legal_name", Record{Name: "A", LegalName: "bad\x00name"}},
		{"legal_name", Record{Name: "A", LegalName: "\xff"}},
		{"country", Record{Name: "A", Country: "FRA"}},
		{"country", Record{Name: "A", Country: "F"}},
		{"country", Record{Name: "A", Country: "1R"}},
		{"country", Record{Name: "A", Country: "F1"}},
		{"registration_number", Record{Name: "A", RegistrationNumber: strings.Repeat("1", 65)}},
		{"registration_number", Record{Name: "A", RegistrationNumber: "1\n2"}},
		{"external_reference", Record{Name: "A", ExternalReference: strings.Repeat("x", 65)}},
	} {
		var validation *ValidationError
		if _, err := NormalizeRecord(test.input); !errors.As(err, &validation) || validation.Field != test.field {
			t.Errorf("input=%+v error=%v want field %s", test.input, err, test.field)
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

// Each step of the creation form validates what the last one checks again.
func TestNormalizeCreateSteps(t *testing.T) {
	functions := []string{ContactTechnical}
	valid := CreateTenant{Slug: "demo", Name: "Demo", OwnerEmail: "owner@example.com"}
	with := func(change func(*CreateTenant)) CreateTenant {
		input := valid
		change(&input)
		return input
	}
	tests := []struct {
		name  string
		step  func(CreateTenant) (CreateTenant, error)
		input CreateTenant
		field string
	}{
		{"slug", NormalizeCreateIdentity, with(func(i *CreateTenant) { i.Slug = "-" }), "slug"},
		{"name", NormalizeCreateIdentity, with(func(i *CreateTenant) { i.Name = " " }), "name"},
		{"record", NormalizeCreateIdentity, with(func(i *CreateTenant) { i.Record.Country = "france" }), "country"},
		{"owner address", NormalizeCreateOwner, with(func(i *CreateTenant) { i.OwnerEmail = "nope" }), "owner_email"},
		{"owner name", NormalizeCreateOwner, with(func(i *CreateTenant) { i.OwnerName = strings.Repeat("a", 201) }), "owner_name"},
		{"contact address", NormalizeCreateOwner, with(func(i *CreateTenant) { i.Contacts = []NewContact{{Email: "nope", Functions: functions}} }), "email"},
		{"contact function", NormalizeCreateOwner, with(func(i *CreateTenant) {
			i.Contacts = []NewContact{{Email: "a@example.com", Functions: []string{"sales"}}}
		}), "functions"},
		{"contact without function", NormalizeCreateOwner, with(func(i *CreateTenant) { i.Contacts = []NewContact{{Email: "a@example.com"}} }), "functions"},
		{"repeated address", NormalizeCreateOwner, with(func(i *CreateTenant) {
			i.Contacts = []NewContact{{Email: "a@example.com", Functions: functions}, {Email: " A@Example.COM ", Functions: functions}}
		}), "contacts"},
		{"domain", NormalizeCreateDomain, with(func(i *CreateTenant) { i.Domain = "not a host" }), "domain"},
	}
	for _, test := range tests {
		var validation *ValidationError
		if _, err := test.step(test.input); !errors.As(err, &validation) || validation.Field != test.field {
			t.Errorf("%s: err=%v want field %s", test.name, err, test.field)
		}
		// The complete check refuses what each step refuses.
		if _, err := NormalizeCreate(test.input); !errors.As(err, &validation) || validation.Field != test.field {
			t.Errorf("%s: NormalizeCreate err=%v want field %s", test.name, err, test.field)
		}
	}
	input, err := NormalizeCreate(CreateTenant{
		Slug: " Demo ", Name: " Demo tenant ", Domain: " Demo.Example.COM ", OwnerEmail: "owner@example.com",
		Record:   Record{Name: "ignored", LegalName: " Demo SAS ", Country: "fr"},
		Contacts: []NewContact{{Email: " Tech@Example.COM ", DisplayName: " Tech ", Functions: []string{ContactSecurity, ContactTechnical, ContactSecurity}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if input.Domain != "demo.example.com" || input.Record.Name != "Demo tenant" || input.Record.LegalName != "Demo SAS" || input.Record.Country != "FR" {
		t.Fatalf("input=%+v", input)
	}
	if contact := input.Contacts[0]; contact.Email != "tech@example.com" || contact.DisplayName != "Tech" || !slices.Equal(contact.Functions, []string{ContactTechnical, ContactSecurity}) {
		t.Fatalf("contact=%+v", contact)
	}
	// The first owner's address may come back as a contact: that names their functions.
	if _, err := NormalizeCreateOwner(with(func(i *CreateTenant) { i.Contacts = []NewContact{{Email: "owner@example.com", Functions: functions}} })); err != nil {
		t.Fatal(err)
	}
	// A hostname on its own needs nothing else to be checked.
	if hostname, err := NormalizeHostname(" Demo.Example.COM "); err != nil || hostname != "demo.example.com" {
		t.Fatalf("hostname=%q err=%v", hostname, err)
	}
}

func TestContactActsFollowItsState(t *testing.T) {
	for _, test := range []struct {
		contact        Contact
		correct, again bool
	}{
		{Contact{Status: StatusActive, AccessEmail: "failed"}, true, true},
		{Contact{Status: StatusActive, AccessEmail: "sent"}, true, true},
		{Contact{Status: StatusActive, AccessEmail: "not_queued"}, true, true},
		{Contact{Status: StatusActive, AccessEmail: "pending"}, true, false},
		{Contact{Status: StatusActive, AccessEmail: "processing"}, false, false},
		{Contact{Status: StatusActive, AccessEmail: "failed", SignedIn: true}, false, false},
		{Contact{Status: StatusSuspended, AccessEmail: "failed"}, false, false},
	} {
		if got := test.contact.CanCorrect(); got != test.correct {
			t.Errorf("%+v CanCorrect=%t", test.contact, got)
		}
		if got := test.contact.CanResend(); got != test.again {
			t.Errorf("%+v CanResend=%t", test.contact, got)
		}
	}
}

func TestNormalizeContactFunctions(t *testing.T) {
	got, err := NormalizeContactFunctions([]string{ContactPrivacy, ContactAdministrative, ContactPrivacy})
	if err != nil || len(got) != 2 || got[0] != ContactAdministrative || got[1] != ContactPrivacy {
		t.Fatalf("got=%v err=%v", got, err)
	}
	if got, err := NormalizeContactFunctions(nil); err != nil || len(got) != 0 {
		t.Fatalf("none: got=%v err=%v", got, err)
	}
	var validation *ValidationError
	if _, err := NormalizeContactFunctions([]string{"billing"}); !errors.As(err, &validation) || validation.Field != "functions" {
		t.Fatalf("unknown function: %v", err)
	}
}

func TestNormalizeContactAddress(t *testing.T) {
	email, name, err := NormalizeContactAddress(" Ada@Example.COM ", " Ada ")
	if err != nil || email != "ada@example.com" || name != "Ada" {
		t.Fatalf("email=%q name=%q err=%v", email, name, err)
	}
	var validation *ValidationError
	if _, _, err := NormalizeContactAddress("not-an-address", ""); !errors.As(err, &validation) || validation.Field != "email" {
		t.Fatalf("bad address: %v", err)
	}
	if _, _, err := NormalizeContactAddress("a@example.com", strings.Repeat("a", 201)); !errors.As(err, &validation) || validation.Field != "display_name" {
		t.Fatalf("long name: %v", err)
	}
}

func TestDeletionHeldBack(t *testing.T) {
	now := time.Date(2026, 11, 5, 12, 0, 0, 0, time.UTC)
	past, future := now.Add(-time.Hour), now.Add(time.Hour)
	for _, test := range []struct {
		name     string
		deletion Deletion
		want     []PurgeHold
	}{
		{"just scheduled", Deletion{PurgeAfter: future}, []PurgeHold{HoldExport, HoldGrace}},
		{"export confirmed early", Deletion{PurgeAfter: future, ConfirmedAt: past}, []PurgeHold{HoldGrace}},
		{"grace ended without an export", Deletion{PurgeAfter: past}, []PurgeHold{HoldExport}},
		{"only applications left", Deletion{PurgeAfter: past, ConfirmedAt: past, AwaitsApplications: true}, []PurgeHold{HoldApplications}},
		{"everything at once", Deletion{PurgeAfter: future, AwaitsApplications: true}, []PurgeHold{HoldExport, HoldGrace, HoldApplications}},
		{"nothing left", Deletion{PurgeAfter: past, ConfirmedAt: past}, nil},
		{"due this instant", Deletion{PurgeAfter: now, ConfirmedAt: past}, nil},
	} {
		if got := test.deletion.HeldBack(now); !slices.Equal(got, test.want) {
			t.Errorf("%s: held back by %v, want %v", test.name, got, test.want)
		}
	}
}

//go:build integration

package persistence

import (
	"slices"
	"testing"
	"time"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// auditJournal is the platform journal one test seeds: a tenant and its
// domain, a contacts read, a custom role and one of its permissions, all
// written now through the store, then older records written directly.
type auditJournal struct {
	tenantID, roleID, otherID, goneID string
	old                               time.Time
}

func seedAuditJournal(t *testing.T, f platformStoreFixture) auditJournal {
	t.Helper()
	ctx := t.Context()
	actor := adminActor(f.actor.ID)
	tenant, err := f.store.CreateTenant(ctx, actor, platformdomain.CreateTenant{Slug: "acme", Name: "Acme", Domain: "acme.localhost", OwnerEmail: "owner@acme.example"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Contacts(ctx, actor, tenant.ID); err != nil {
		t.Fatal(err)
	}
	role, err := f.store.CreateRole(ctx, actor, "Support", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetRolePermission(ctx, actor, role.ID, role.Version, platformdomain.PermissionAuditRead, true); err != nil {
		t.Fatal(err)
	}
	journal := auditJournal{tenantID: tenant.ID, roleID: role.ID, old: time.Date(2025, 3, 10, 12, 0, 0, 0, time.UTC)}
	for email, id := range map[string]*string{"other@example.com": &journal.otherID, "gone@example.com": &journal.goneID} {
		if err := f.owner.QueryRow(`INSERT INTO principals (email) VALUES ($1) RETURNING id`, email).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	// Three records share one instant, so their order rests on the ID.
	for _, record := range []struct {
		actor          any
		action, target string
		at             time.Time
	}{
		{journal.otherID, "tenant.updated", tenant.ID, journal.old},
		{journal.otherID, "tenant.record_updated", tenant.ID, journal.old},
		{journal.goneID, "tenant.status_changed", tenant.ID, journal.old},
		{nil, "platform_member.configured", journal.otherID, journal.old.AddDate(0, 0, -1)},
	} {
		subject := "tenant"
		if record.action == "platform_member.configured" {
			subject = "platform_member"
		}
		if _, err := f.owner.Exec(`INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, occurred_at) VALUES ($1, $2, $3, $4, $5)`,
			record.actor, record.action, subject, record.target, record.at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.owner.Exec(`DELETE FROM principals WHERE id = $1`, journal.goneID); err != nil {
		t.Fatal(err)
	}
	return journal
}

func readAudit(t *testing.T, f platformStoreFixture, filter platformdomain.AuditFilter, offset, limit int) []platformdomain.AuditEvent {
	t.Helper()
	events, err := f.store.AuditEvents(t.Context(), filter, offset, limit)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func actions(events []platformdomain.AuditEvent) []string {
	var result []string
	for _, event := range events {
		result = append(result, event.Action)
	}
	return result
}

func platformEventCount(t *testing.T, f platformStoreFixture) int {
	t.Helper()
	var count int
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestPlatformAuditReadsTheWholeJournalNewestFirst(t *testing.T) {
	f := newPlatformStoreFixture(t)
	journal := seedAuditJournal(t, f)
	before := platformEventCount(t, f)
	events := readAudit(t, f, platformdomain.AuditFilter{}, 0, 100)
	if len(events) != before {
		t.Fatalf("read %d of %d records: %v", len(events), before, actions(events))
	}
	for i := 1; i < len(events); i++ {
		if events[i].OccurredAt.After(events[i-1].OccurredAt) {
			t.Fatalf("record %d is newer than record %d: %v", i, i-1, actions(events))
		}
	}
	byAction := map[string]platformdomain.AuditEvent{}
	for _, event := range events {
		byAction[event.Action] = event
	}
	for action, want := range map[string]struct {
		subject, actor string
		gone, none     bool
	}{
		"tenant.created":                           {subject: "Acme", actor: "platform@example.com"},
		"tenant_domain.created":                    {subject: "Acme", actor: "platform@example.com"},
		"tenant.contacts_read":                     {subject: "Acme", actor: "platform@example.com"},
		platformdomain.ActionRoleCreated:           {subject: "Support", actor: "platform@example.com"},
		platformdomain.ActionRolePermissionGranted: {subject: "Support", actor: "platform@example.com"},
		"tenant.updated":                           {subject: "Acme", actor: "other@example.com"},
		"tenant.status_changed":                    {subject: "Acme", none: true},
		"platform_member.configured":               {subject: "other@example.com", none: true},
	} {
		event, ok := byAction[action]
		if !ok {
			t.Fatalf("%s is missing: %v", action, actions(events))
		}
		if event.SubjectName != want.subject || event.SubjectGone != want.gone || event.Actor != want.actor || event.Unattributed != want.none {
			t.Fatalf("%s = %+v", action, event)
		}
	}
	if domain := byAction["tenant_domain.created"]; domain.TenantID() != journal.tenantID || domain.Detail() != "acme.localhost" {
		t.Fatalf("domain record = %+v", domain)
	}
	if permission := byAction[platformdomain.ActionRolePermissionGranted]; permission.Detail() != string(platformdomain.PermissionAuditRead) {
		t.Fatalf("role permission record = %+v", permission)
	}
	if after := platformEventCount(t, f); after != before {
		t.Fatalf("reading changed the journal from %d to %d records", before, after)
	}
}

func TestPlatformAuditFilters(t *testing.T) {
	f := newPlatformStoreFixture(t)
	journal := seedAuditJournal(t, f)
	day := time.Date(journal.old.Year(), journal.old.Month(), journal.old.Day(), 0, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		filter platformdomain.AuditFilter
		want   []string
	}{
		"actor":            {platformdomain.AuditFilter{ActorPrincipalID: journal.otherID}, []string{"tenant.record_updated", "tenant.updated"}},
		"action":           {platformdomain.AuditFilter{Action: "tenant.contacts_read"}, []string{"tenant.contacts_read"}},
		"actor and action": {platformdomain.AuditFilter{ActorPrincipalID: journal.otherID, Action: "tenant.updated"}, []string{"tenant.updated"}},
		"from":             {platformdomain.AuditFilter{From: day, To: day.AddDate(0, 0, 1)}, []string{"tenant.record_updated", "tenant.status_changed", "tenant.updated"}},
		"to is excluded":   {platformdomain.AuditFilter{To: day}, []string{"platform_member.configured"}},
		"no match":         {platformdomain.AuditFilter{ActorPrincipalID: journal.otherID, From: day.AddDate(0, 0, 1), To: day.AddDate(0, 0, 2)}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got := actions(readAudit(t, f, tc.filter, 0, 100))
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPlatformAuditPagesWithoutGapOrDuplicate(t *testing.T) {
	f := newPlatformStoreFixture(t)
	seedAuditJournal(t, f)
	all := readAudit(t, f, platformdomain.AuditFilter{}, 0, 100)
	// A page of two splits the three records that share one instant.
	var paged []platformdomain.AuditEvent
	for offset := 0; offset < len(all)+2; offset += 2 {
		paged = append(paged, readAudit(t, f, platformdomain.AuditFilter{}, offset, 2)...)
	}
	if !slices.EqualFunc(all, paged, func(a, b platformdomain.AuditEvent) bool {
		return a.Action == b.Action && a.SubjectID == b.SubjectID && a.OccurredAt.Equal(b.OccurredAt)
	}) {
		t.Fatalf("pages %v differ from the journal %v", actions(paged), actions(all))
	}
}

func TestPlatformAuditReadsCurrentNames(t *testing.T) {
	f := newPlatformStoreFixture(t)
	journal := seedAuditJournal(t, f)
	ctx := t.Context()
	if _, err := f.owner.Exec(`UPDATE principals SET email = 'renamed@example.com' WHERE id = $1`, journal.otherID); err != nil {
		t.Fatal(err)
	}
	role, err := f.store.CustomRole(ctx, journal.roleID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeleteRole(ctx, adminActor(f.actor.ID), journal.roleID, role.Version); err != nil {
		t.Fatal(err)
	}
	events := readAudit(t, f, platformdomain.AuditFilter{ActorPrincipalID: journal.otherID}, 0, 100)
	if len(events) != 2 || events[0].Actor != "renamed@example.com" {
		t.Fatalf("after an address change: %+v", events)
	}
	member := readAudit(t, f, platformdomain.AuditFilter{Action: "platform_member.configured"}, 0, 1)
	if member[0].SubjectName != "renamed@example.com" {
		t.Fatalf("member subject after an address change: %+v", member)
	}
	for _, event := range readAudit(t, f, platformdomain.AuditFilter{}, 0, 100) {
		if event.SubjectType == platformdomain.SubjectPlatformRole && (!event.SubjectGone || event.SubjectName != "") {
			t.Fatalf("a deleted role's record: %+v", event)
		}
	}
}

func TestPlatformAuditActorsAreThoseWhoActed(t *testing.T) {
	f := newPlatformStoreFixture(t)
	journal := seedAuditJournal(t, f)
	actors, err := f.store.AuditActors(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []platformdomain.AuditActor{{PrincipalID: journal.otherID, Email: "other@example.com"}, {PrincipalID: f.actor.ID, Email: "platform@example.com"}}
	if !slices.Equal(actors, want) {
		t.Fatalf("actors = %+v, want %+v", actors, want)
	}
}

// A record written between two page reads pushes the older ones down: the
// next page repeats a row, and none is skipped. A record removed meanwhile
// would pull them up instead, which the documentation states.
func TestPlatformAuditOffsetPagingRepeatsARowWrittenMeanwhile(t *testing.T) {
	f := newPlatformStoreFixture(t)
	journal := seedAuditJournal(t, f)
	before := readAudit(t, f, platformdomain.AuditFilter{}, 0, 100)
	first := readAudit(t, f, platformdomain.AuditFilter{}, 0, 2)
	if _, err := f.owner.Exec(`INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id) VALUES ($1, 'tenant.updated', 'tenant', $2)`, f.actor.ID, journal.tenantID); err != nil {
		t.Fatal(err)
	}
	second := readAudit(t, f, platformdomain.AuditFilter{}, 2, 100)
	if len(second) == 0 || second[0] != first[1] {
		t.Fatalf("the next page starts with %+v, want the repeated %+v", second, first[1])
	}
	seen := slices.Concat(first, second)
	for _, event := range before {
		if !slices.Contains(seen, event) {
			t.Fatalf("%+v was skipped", event)
		}
	}
}

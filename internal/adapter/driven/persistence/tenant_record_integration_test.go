//go:build integration

package persistence

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

type recordFixture struct {
	platformStoreFixture
	admin platformdomain.Actor
}

func newRecordFixture(t *testing.T) recordFixture {
	t.Helper()
	f := newPlatformStoreFixture(t)
	return recordFixture{f, platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()}}
}

func (f recordFixture) tenant(t *testing.T, slug, ownerEmail string) (tenantID, userID string) {
	t.Helper()
	created, err := f.store.CreateTenant(t.Context(), f.admin, platformdomain.CreateTenant{Slug: slug, Name: "Original", Domain: slug + ".console.test", OwnerEmail: ownerEmail})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT id FROM users WHERE tenant_id = $1`, created.ID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	return created.ID, userID
}

func (f recordFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.owner.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f recordFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.owner.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f recordFixture) facts(t *testing.T, tenantID, eventType string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND event_type = $2`, tenantID, eventType)
}

func (f recordFixture) version(t *testing.T, tenantID string) time.Time {
	t.Helper()
	var version time.Time
	if err := f.owner.QueryRow(`SELECT updated_at FROM tenants WHERE id = $1`, tenantID).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

func deleteTenant(t *testing.T, f platformStoreFixture, tenantID string) {
	t.Helper()
	life := NewLifecycleStore(journalPool(t, f, "console_provisioner"))
	if _, err := life.ScheduleDeletion(t.Context(), journalActor, "tenant", tenantID, tenantID, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
}

var referencePattern = regexp.MustCompile(`^BW-[0-9]{4}-[0-9]{5,}$`)

func TestPlatformRenamePublishesTheChangeOnce(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "renamed", "owner@renamed.test")
	before := f.version(t, tenantID)
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, platformdomain.Record{Name: "Renamed"}); err != nil {
		t.Fatal(err)
	}
	tenant, err := f.store.Tenant(ctx, tenantID)
	if err != nil || tenant.Name != "Renamed" {
		t.Fatalf("tenant=%+v %v", tenant, err)
	}
	if !f.version(t, tenantID).After(before) {
		t.Fatal("a rename did not move the version applications compare")
	}
	if got := f.facts(t, tenantID, "tenant.updated.v1"); got != 1 {
		t.Fatalf("tenant.updated facts=%d", got)
	}
	// The operator keeps who did it, and the customer sees that the platform did.
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE action = 'tenant.updated' AND subject_id = $1 AND actor_principal_id = $2`, tenantID, f.actor.ID); got != 1 {
		t.Fatalf("platform audit rows=%d", got)
	}
	events, err := NewTenancyStore(f.store.pool).ListEvents(ctx, tenantID, 1)
	if err != nil || len(events) != 1 || events[0].Action != tenantdomain.EventTenantUpdated || events[0].ActorURI != "urn:console:actor:platform" || events[0].ActorUserID != "" {
		t.Fatalf("tenant journal=%+v %v", events, err)
	}
	// An unchanged name writes nothing.
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, platformdomain.Record{Name: "Renamed"}); err != nil {
		t.Fatal(err)
	}
	if got := f.facts(t, tenantID, "tenant.updated.v1"); got != 1 {
		t.Fatalf("no-op published: facts=%d", got)
	}
	if err := f.store.UpdateRecord(ctx, f.admin, "99999999-0000-0000-0000-000000000000", platformdomain.Record{Name: "Renamed"}); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}
	deleteTenant(t, f.platformStoreFixture, tenantID)
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, platformdomain.Record{Name: "Too late"}); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("deleted tenant: %v", err)
	}
}

// The rest of the record is the console's own business: no application learns of
// it, and the version applications compare does not move.
func TestRecordEditLeavesTheVersionAndTheFeedAlone(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "profile", "owner@profile.test")
	before := f.version(t, tenantID)
	published := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1`, tenantID)
	journal := func() int {
		return f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND action = 'tenant.record_updated' AND actor_uri = 'urn:console:actor:platform'`, tenantID)
	}
	audit := func() int {
		return f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id = $1 AND action = 'tenant.record_updated' AND actor_principal_id = $2`, tenantID, f.actor.ID)
	}

	record := platformdomain.Record{Name: "Original", LegalName: "Acme SAS", Country: "FR", RegistrationNumber: "123"}
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, record); err != nil {
		t.Fatal(err)
	}
	if journal() != 1 || audit() != 1 {
		t.Fatalf("after a shared field: journal=%d audit=%d", journal(), audit())
	}
	// The customer cannot see an external reference, so it stays out of their journal.
	record.ExternalReference = "CRM-1"
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, record); err != nil {
		t.Fatal(err)
	}
	if journal() != 1 || audit() != 2 {
		t.Fatalf("after an external reference: journal=%d audit=%d", journal(), audit())
	}
	// The same record writes nothing, and an emptied field is cleared.
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, record); err != nil {
		t.Fatal(err)
	}
	if journal() != 1 || audit() != 2 {
		t.Fatalf("after a no-op: journal=%d audit=%d", journal(), audit())
	}
	got, err := f.store.TenantRecord(ctx, tenantID)
	if err != nil || got.LegalName != "Acme SAS" || got.Country != "FR" || got.RegistrationNumber != "123" || got.ExternalReference != "CRM-1" || got.Name != "Original" || !referencePattern.MatchString(got.Reference) {
		t.Fatalf("record=%+v %v", got, err)
	}
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, platformdomain.Record{Name: "Original"}); err != nil {
		t.Fatal(err)
	}
	if got, err = f.store.TenantRecord(ctx, tenantID); err != nil || got.LegalName != "" || got.ExternalReference != "" {
		t.Fatalf("cleared record=%+v %v", got, err)
	}
	if !f.version(t, tenantID).Equal(before) {
		t.Fatal("a record edit moved the version applications compare")
	}
	if now := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1`, tenantID); now != published {
		t.Fatalf("a record edit reached the feed: %d facts, was %d", now, published)
	}
	events, err := f.store.TenantEvents(ctx, tenantID, 1)
	if err != nil || len(events) != 1 || events[0].Action != "tenant.record_updated" {
		t.Fatalf("platform events=%+v %v", events, err)
	}
	if _, err := f.store.TenantRecord(ctx, "99999999-0000-0000-0000-000000000000"); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}
}

// The tenant shell writes as console_app, like the platform shell, but audits
// under the owner's account in the tenant journal.
func TestOwnerRecordIsAuditedUnderTheOwner(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, userID := f.tenant(t, "owned", "owner@owned.test")
	store := NewTenancyStore(f.store.pool)
	actor := tenantdomain.Actor{TenantID: tenantID, UserID: userID, TenantRole: tenantdomain.TenantRoleOwner}
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, platformdomain.Record{Name: "Original", ExternalReference: "CRM-1"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateTenantRecord(ctx, actor, tenantdomain.Record{Name: "Owned", LegalName: "Owned SAS", Country: "FR"}); err != nil {
		t.Fatal(err)
	}
	record, err := store.TenantRecord(ctx, tenantID)
	if err != nil || record.Name != "Owned" || record.LegalName != "Owned SAS" || record.Country != "FR" || !referencePattern.MatchString(record.Reference) {
		t.Fatalf("record=%+v %v", record, err)
	}
	if got := f.facts(t, tenantID, "tenant.updated.v1"); got != 1 {
		t.Fatalf("tenant.updated facts=%d", got)
	}
	// The owner's edit keeps the operator's reference, which it cannot read.
	platformRecord, err := f.store.TenantRecord(ctx, tenantID)
	if err != nil || platformRecord.ExternalReference != "CRM-1" {
		t.Fatalf("external reference lost: %+v %v", platformRecord, err)
	}
	events, err := store.ListEvents(ctx, tenantID, 2)
	if err != nil || len(events) != 2 || events[0].ActorUserID != userID || events[1].ActorUserID != userID {
		t.Fatalf("events=%+v %v", events, err)
	}
	// One transaction gives both facts the same time, so their order is not defined.
	if got := []tenantdomain.EventAction{events[0].Action, events[1].Action}; !slices.Contains(got, tenantdomain.EventTenantRecordUpdated) || !slices.Contains(got, tenantdomain.EventTenantUpdated) {
		t.Fatalf("events=%+v", events)
	}
	// Changing nothing writes nothing, and a name alone leaves the record's fact out.
	if err := store.UpdateTenantRecord(ctx, actor, tenantdomain.Record{Name: "Owned", LegalName: "Owned SAS", Country: "FR"}); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND action IN ('tenant.updated', 'tenant.record_updated') AND actor_user_id = $2`, tenantID, userID); got != 2 {
		t.Fatalf("no-op wrote facts: %d", got)
	}
	domains, err := store.ListTenantDomains(ctx, tenantID)
	if err != nil || len(domains) != 1 || domains[0].Hostname != "owned.console.test" || domains[0].Status != tenantdomain.StatusActive {
		t.Fatalf("domains=%+v %v", domains, err)
	}
	deleteTenant(t, f.platformStoreFixture, tenantID)
	if err := store.UpdateTenantRecord(ctx, actor, tenantdomain.Record{Name: "Too late"}); !errors.Is(err, tenantdomain.ErrDeleted) {
		t.Fatalf("deleted tenant: %v", err)
	}
}

// The new owner did not create their own tenant.
func TestCreationJournalNamesThePlatformAndStillPublishes(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, userID := f.tenant(t, "created", "owner@created.test")
	events, err := NewTenancyStore(f.store.pool).ListEvents(ctx, tenantID, 10)
	if err != nil || len(events) != 3 {
		t.Fatalf("events=%+v %v", events, err)
	}
	for _, event := range events {
		if event.ActorURI != "urn:console:actor:platform" || event.ActorUserID != "" {
			t.Fatalf("journal names %q %q", event.ActorURI, event.ActorUserID)
		}
	}
	for _, eventType := range []string{"tenant.created.v1", "member.created.v1", "organization.created.v1", "organization_membership.granted.v1"} {
		if got := f.facts(t, tenantID, eventType); got != 1 {
			t.Errorf("%s facts=%d", eventType, got)
		}
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND resource_key::text LIKE '%@%'`, tenantID); got != 0 {
		t.Fatal("an address reached the publication")
	}
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND actor_user_id = $2`, tenantID, userID); got != 0 {
		t.Fatalf("the new owner authored %d facts", got)
	}
}

func TestEveryTenantGetsAnImmutableReference(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	first, _ := f.tenant(t, "first", "owner@first.test")
	second, _ := f.tenant(t, "second", "owner@second.test")
	// A tenant the control plane creates has a record too.
	provisioned, err := NewTenancyStore(journalPool(t, f.platformStoreFixture, "console_provisioner")).EnsureTenant(ctx, journalActor, tenantdomain.Tenant{ID: "22222222-0000-4000-8000-000000000001", Slug: "provisioned", Name: "Provisioned", Status: tenantdomain.StatusActive}, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, id := range []string{first, second, provisioned.ID} {
		tenant, err := f.store.Tenant(ctx, id)
		if err != nil || !referencePattern.MatchString(tenant.Reference) || seen[tenant.Reference] {
			t.Fatalf("tenant=%+v %v", tenant, err)
		}
		seen[tenant.Reference] = true
	}
	listed, err := f.store.ListTenants(ctx)
	if err != nil || len(listed) != 3 || !seen[listed[0].Reference] {
		t.Fatalf("listed=%+v %v", listed, err)
	}
	// The role behind both shells can change neither the reference nor the rows.
	for name, statement := range map[string]string{
		"reference": `UPDATE tenant_profiles SET reference = 'BW-2000-00001' WHERE tenant_id = $1`,
		"insert":    `INSERT INTO tenant_profiles (tenant_id, reference) VALUES ($1, 'BW-2000-00002')`,
		"delete":    `DELETE FROM tenant_profiles WHERE tenant_id = $1`,
	} {
		err := withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, statement, first)
			return err
		})
		if !pgCode(err, "42501") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRecordsStayInsideTheirTenant(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	first, _ := f.tenant(t, "first", "owner@first.test")
	second, _ := f.tenant(t, "second", "owner@second.test")
	if err := f.store.UpdateRecord(ctx, f.admin, second, platformdomain.Record{Name: "Original", LegalName: "Second SAS"}); err != nil {
		t.Fatal(err)
	}
	var visible int
	if err := f.store.pool.QueryRow(ctx, `SELECT count(*) FROM tenant_profiles`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("console_app without a scope sees %d records: %v", visible, err)
	}
	err := withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM tenant_profiles`).Scan(&visible); err != nil {
			return err
		}
		if visible != 1 {
			t.Errorf("scoped to one tenant, console_app sees %d records", visible)
		}
		tag, err := tx.Exec(ctx, `UPDATE tenant_profiles SET legal_name = 'Stolen' WHERE tenant_id = $1`, second)
		if err == nil && tag.RowsAffected() != 0 {
			t.Errorf("wrote %d records of another tenant", tag.RowsAffected())
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewTenancyStore(f.store.pool).TenantRecord(ctx, "99999999-0000-0000-0000-000000000000"); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}
}

// A purge removes the record with its tenant, through the foreign key.
func TestPurgeRemovesTheRecord(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "purged", "owner@purged.test")
	if err := f.store.UpdateRecord(ctx, f.admin, tenantID, platformdomain.Record{Name: "Original", LegalName: "Purged SAS", ExternalReference: "CRM-1"}); err != nil {
		t.Fatal(err)
	}
	worker := journalPool(t, f.platformStoreFixture, "console_provisioner")
	life := NewLifecycleStore(worker)
	deletion, err := life.ScheduleDeletion(ctx, journalActor, "tenant", tenantID, tenantID, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ConfirmExport(ctx, journalActor, "tenant", tenantID, tenantID, &tenantdomain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour' WHERE resource_id = $1`, tenantID)
	purged, _, err := NewLifecycleStore(journalPool(t, f.platformStoreFixture, "console_webhook")).PurgeDue(ctx)
	if err != nil || purged != 1 {
		t.Fatalf("purged=%d %v", purged, err)
	}
	if got := f.count(t, `SELECT count(*) FROM tenant_profiles WHERE tenant_id = $1`, tenantID); got != 0 {
		t.Fatalf("records left=%d", got)
	}
}

func TestOwnerStateFollowsSignInsAndSurvivesEmailRetention(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, userID := f.tenant(t, "signal", "owner@signal.test")
	assertSignal := func(state platformdomain.OwnerState, email string) {
		t.Helper()
		tenant, err := f.store.Tenant(ctx, tenantID)
		if err != nil || tenant.OwnerState != state || tenant.OwnerEmailStatus != email {
			t.Fatalf("tenant=%+v %v, want state=%s email=%s", tenant, err, state, email)
		}
		listed, err := f.store.ListTenants(ctx)
		if err != nil || len(listed) != 1 || listed[0].OwnerState != state || listed[0].OwnerEmailStatus != email {
			t.Fatalf("listed=%+v %v", listed, err)
		}
	}
	assertSignal(platformdomain.OwnerNeverSignedIn, "pending")
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent', sent_at = now() WHERE user_id = $1`, userID)
	assertSignal(platformdomain.OwnerNeverSignedIn, "sent")

	// A member's message says nothing about the owners, even once the owner's row
	// has been retired.
	actor := tenantdomain.Actor{TenantID: tenantID, UserID: userID, TenantRole: tenantdomain.TenantRoleOwner}
	store := NewTenancyStore(f.store.pool)
	member, err := store.CreateAccount(ctx, actor, tenantdomain.AccountCreation{TenantID: tenantID, Email: "member@signal.test", TenantRole: tenantdomain.TenantRoleMember})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `DELETE FROM access_email_outbox WHERE user_id = $1`, userID)
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent', sent_at = now() WHERE user_id = $1`, member.UserID)
	assertSignal(platformdomain.OwnerNeverSignedIn, "not_queued")
	tenant, err := f.store.Tenant(ctx, tenantID)
	if err != nil || !tenant.OwnerNeedsAttention() {
		t.Fatalf("retired email hides the owner who never came: %+v %v", tenant, err)
	}

	// The best state among active owners wins: one failure does not hide that
	// another owner's email went out, and a suspended owner's does not count.
	second, err := store.CreateAccount(ctx, actor, tenantdomain.AccountCreation{TenantID: tenantID, Email: "second@signal.test", TenantRole: tenantdomain.TenantRoleOwner})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO access_email_outbox (message_type, tenant_id, user_id, status) VALUES ('access_email.send.v1', $1, $2, 'failed')`, tenantID, userID)
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent', sent_at = now() WHERE user_id = $1`, second.UserID)
	assertSignal(platformdomain.OwnerNeverSignedIn, "sent")
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, second.UserID)
	assertSignal(platformdomain.OwnerNeverSignedIn, "failed")

	f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, userID)
	assertSignal(platformdomain.OwnerActive, "failed")
	if tenant, err = f.store.Tenant(ctx, tenantID); err != nil || tenant.OwnerNeedsAttention() {
		t.Fatalf("active owner flagged: %+v %v", tenant, err)
	}
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, userID)
	assertSignal(platformdomain.OwnerMissing, "not_queued")
}

// restrictedFunctionOwner hands functions to a NOSUPERUSER NOBYPASSRLS role, the
// documented production posture, which the bootstrap superuser of the test cluster
// cannot adopt itself. Row security applies to that role as it does to a restricted
// table owner under FORCE.
func restrictedFunctionOwner(t *testing.T, f recordFixture, functions ...string) {
	t.Helper()
	const role = "console_restricted_probe"
	f.exec(t, `DROP ROLE IF EXISTS `+role)
	f.exec(t, `CREATE ROLE `+role+` NOLOGIN NOSUPERUSER NOBYPASSRLS`)
	t.Cleanup(func() {
		for _, statement := range []string{`REASSIGN OWNED BY ` + role + ` TO console`, `DROP OWNED BY ` + role, `DROP ROLE ` + role} {
			if _, err := f.owner.Exec(statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	for _, statement := range []string{
		`GRANT USAGE ON SCHEMA public TO ` + role,
		`GRANT SELECT ON users, tenants, tenant_profiles, organizations, access_email_outbox TO ` + role,
		`GRANT INSERT ON tenant_profiles, tenancy_events TO ` + role,
		`GRANT USAGE ON SEQUENCE tenant_reference_sequence TO ` + role,
		`GRANT EXECUTE ON FUNCTION next_tenant_reference(timestamptz) TO ` + role,
	} {
		f.exec(t, statement)
	}
	for _, function := range functions {
		f.exec(t, `ALTER FUNCTION `+function+` OWNER TO `+role)
	}
}

// Under a restricted owner these functions must scope themselves or refuse. The
// negative control shows that the harness sees an unscoped function fail.
func TestRecordFunctionsWorkUnderARestrictedOwner(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	first, _ := f.tenant(t, "first", "owner@first.test")
	second, _ := f.tenant(t, "second", "owner@second.test")
	restrictedFunctionOwner(t, f, "tenant_follow_up(uuid)", "record_platform_tenancy_event(uuid, text, text, text, text)", "create_tenant_profile()", "list_active_principal_tenants(uuid)")
	var principal string
	if err := f.owner.QueryRow(`INSERT INTO principals (email) VALUES ('restricted@example.test') RETURNING id`).Scan(&principal); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE users SET principal_id = $1 WHERE tenant_id = $2`, principal, first)
	var unscoped int
	if err := f.store.pool.QueryRow(ctx, `SELECT count(*) FROM list_active_principal_tenants($1)`, principal).Scan(&unscoped); err != nil {
		t.Fatal(err)
	}
	if unscoped != 0 {
		t.Fatalf("negative control: an unscoped function saw %d rows, so this harness proves nothing", unscoped)
	}

	assertFollowUp := func(q interface {
		QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	}, scope string) {
		t.Helper()
		var reference, state, email string
		var active, never, organizations int
		if err := q.QueryRow(ctx, `SELECT reference, owner_state, owner_email_status, active_users, never_signed_in_users, organization_count FROM tenant_follow_up($1)`, scope).Scan(&reference, &state, &email, &active, &never, &organizations); err != nil {
			t.Fatal(err)
		}
		if !referencePattern.MatchString(reference) || state != "never_signed_in" || email != "pending" {
			t.Fatalf("reference=%q state=%q email=%q", reference, state, email)
		}
		if active != 1 || never != 1 || organizations != 1 {
			t.Fatalf("active=%d never=%d organizations=%d", active, never, organizations)
		}
	}
	// With no scope, then with another tenant's scope, which it leaves as found.
	assertFollowUp(f.store.pool, first)
	err := withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error {
		assertFollowUp(tx, second)
		var scope string
		if err := tx.QueryRow(ctx, `SELECT current_setting('app.tenant_id')`).Scan(&scope); err != nil {
			return err
		}
		if scope != first {
			t.Errorf("scope=%s want=%s", scope, first)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The journal function writes inside the caller's scope and nowhere else.
	record := func(tx pgx.Tx, tenantID, action string) error {
		_, err := tx.Exec(ctx, `SELECT record_platform_tenancy_event($1, $2, 'tenant', $3, '')`, tenantID, action, tenantID)
		return err
	}
	if err := withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error { return record(tx, first, "tenant.record_updated") }); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND action = 'tenant.record_updated' AND actor_uri = 'urn:console:actor:platform'`, first); got != 1 {
		t.Fatalf("journal rows=%d", got)
	}
	if err := withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error { return record(tx, second, "tenant.record_updated") }); !pgCode(err, "42501") {
		t.Fatalf("another tenant's scope: %v", err)
	}
	if _, err := f.store.pool.Exec(ctx, `SELECT record_platform_tenancy_event($1, 'tenant.record_updated', 'tenant', $2, '')`, first, first); !pgCode(err, "42501") {
		t.Fatalf("no scope: %v", err)
	}
	if err := withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error { return record(tx, first, "tenant.status_changed") }); !pgCode(err, "22023") {
		t.Fatalf("an act off the list: %v", err)
	}

	// The creation trigger scopes itself, or a new tenant could not get its record.
	created, _ := f.tenant(t, "created", "owner@created.test")
	tenant, err := f.store.Tenant(ctx, created)
	if err != nil || !referencePattern.MatchString(tenant.Reference) {
		t.Fatalf("tenant=%+v %v", tenant, err)
	}
}

func TestTenantRecordMigrationBackfillsAndRollsBack(t *testing.T) {
	f := newRecordFixture(t)
	engine, db, err := newMigrationEngine(t.Context(), f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	migrateToVersion(t, engine, 22)
	// The rollback restores what 000022 left, for a binary of that version.
	if got := f.count(t, `SELECT count(*) FROM pg_proc WHERE proname IN ('tenant_owner_signal', 'record_platform_account_update')`); got != 2 {
		t.Fatalf("restored functions=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM pg_proc WHERE proname IN ('tenant_follow_up', 'record_platform_tenancy_event')`); got != 0 {
		t.Fatalf("functions left=%d", got)
	}
	f.exec(t, `INSERT INTO tenants (id, slug, name, created_at) VALUES ('11111111-0000-4000-8000-000000000001', 'older', 'Older', '2019-06-01T00:00:00Z'), ('11111111-0000-4000-8000-000000000002', 'newer', 'Newer', '2024-06-01T00:00:00Z')`)
	if err := engine.Up(); err != nil {
		t.Fatalf("apply 000023 and later: %v", err)
	}
	var older, newer string
	if err := f.owner.QueryRow(`SELECT reference FROM tenant_profiles WHERE tenant_id = '11111111-0000-4000-8000-000000000001'`).Scan(&older); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT reference FROM tenant_profiles WHERE tenant_id = '11111111-0000-4000-8000-000000000002'`).Scan(&newer); err != nil {
		t.Fatal(err)
	}
	if older != "BW-2019-00001" || newer != "BW-2024-00002" {
		t.Fatalf("older=%s newer=%s", older, newer)
	}
	// A sixth digit is kept rather than truncated.
	f.exec(t, `SELECT setval('tenant_reference_sequence', 99999)`)
	var wide string
	if err := f.owner.QueryRow(`SELECT next_tenant_reference('2026-01-01T00:00:00Z')`).Scan(&wide); err != nil || wide != "BW-2026-100000" {
		t.Fatalf("wide=%s %v", wide, err)
	}
	f.exec(t, `DELETE FROM tenants WHERE id IN ('11111111-0000-4000-8000-000000000001', '11111111-0000-4000-8000-000000000002')`)
}

func assertFollowUp(t *testing.T, got platformdomain.Tenant, active, suspended, never, organizations int, lastSignIn time.Time) {
	t.Helper()
	f := got.FollowUp
	if f.ActiveUsers != active || f.SuspendedUsers != suspended || f.NeverSignedInUsers != never || f.Organizations != organizations || !f.LastSignInAt.Equal(lastSignIn) {
		t.Fatalf("%s: follow-up=%+v, want active=%d suspended=%d never=%d organizations=%d last=%v", got.Slug, f, active, suspended, never, organizations, lastSignIn)
	}
}

func TestFollowUpCountsWithoutMixingTenants(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "adopted", "owner@adopted.test")
	other, _ := f.tenant(t, "other", "owner@other.test")
	read := func(id string) platformdomain.Tenant {
		t.Helper()
		tenant, err := f.store.Tenant(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return tenant
	}
	listed := func(id string) platformdomain.Tenant {
		t.Helper()
		tenants, err := f.store.ListTenants(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tenant := range tenants {
			if tenant.ID == id {
				return tenant
			}
		}
		t.Fatalf("tenant %s is not listed", id)
		return platformdomain.Tenant{}
	}
	// A new tenant has one owner who never came, its Home organization, and no sign-in.
	assertFollowUp(t, read(tenantID), 1, 0, 1, 1, time.Time{})

	signedIn := time.Date(2026, 3, 2, 10, 30, 0, 0, time.UTC)
	f.exec(t, `UPDATE users SET first_login_at = $1, last_login_at = $1 WHERE id = $2`, signedIn, ownerID)
	f.member(t, tenantID, ownerID, "never@adopted.test")
	// A suspended account counts only as suspended, even if it never signed in.
	suspended := f.member(t, tenantID, ownerID, "suspended@adopted.test")
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, suspended)
	// A member pending deletion counts nowhere, and neither does their later sign-in.
	gone := f.member(t, tenantID, ownerID, "gone@adopted.test")
	f.exec(t, `UPDATE users SET first_login_at = $1, last_login_at = $1 WHERE id = $2`, signedIn.Add(time.Hour), gone)
	life := NewLifecycleStore(journalPool(t, f.platformStoreFixture, "console_provisioner"))
	if _, err := life.ScheduleDeletion(ctx, journalActor, "member", tenantID, gone, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	store := NewTenancyStore(f.store.pool)
	actor := tenantdomain.Actor{TenantID: tenantID, UserID: ownerID, TenantRole: tenantdomain.TenantRoleOwner}
	if _, err := store.CreateOrganization(ctx, actor, tenantdomain.Organization{Slug: "kept", Name: "Kept"}); err != nil {
		t.Fatal(err)
	}
	dropped, err := store.CreateOrganization(ctx, actor, tenantdomain.Organization{Slug: "dropped", Name: "Dropped"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := life.ScheduleDeletion(ctx, journalActor, "organization", tenantID, dropped.ID, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, tenant := range []platformdomain.Tenant{read(tenantID), listed(tenantID)} {
		assertFollowUp(t, tenant, 2, 1, 1, 2, signedIn)
	}
	for _, tenant := range []platformdomain.Tenant{read(other), listed(other)} {
		assertFollowUp(t, tenant, 1, 0, 1, 1, time.Time{})
	}
	// Dates per person belong to contacts, and only once they signed in.
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "dpo@adopted.test", Functions: []string{platformdomain.ContactPrivacy}}); err != nil {
		t.Fatal(err)
	}
	contacts, err := f.store.Contacts(ctx, f.admin, tenantID)
	if err != nil || len(contacts) != 2 {
		t.Fatalf("contacts=%+v %v", contacts, err)
	}
	if owner := contacts[0]; !owner.FirstSignInAt.Equal(signedIn) || !owner.LastSignInAt.Equal(signedIn) {
		t.Fatalf("owner=%+v", owner)
	}
	if contact := contacts[1]; contact.SignedIn || !contact.FirstSignInAt.IsZero() || !contact.LastSignInAt.IsZero() {
		t.Fatalf("contact=%+v", contact)
	}
}

func TestTenantVolumesMigrationRollsBack(t *testing.T) {
	f := newRecordFixture(t)
	tenantID, _ := f.tenant(t, "volumes", "owner@volumes.test")
	engine, db, err := newMigrationEngine(t.Context(), f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	migrateToVersion(t, engine, 25)
	var reference string
	if err := f.owner.QueryRow(`SELECT reference FROM tenant_follow_up($1)`, tenantID).Scan(&reference); err != nil || !referencePattern.MatchString(reference) {
		t.Fatalf("reference=%q %v", reference, err)
	}
	if _, err := f.owner.Exec(`SELECT active_users FROM tenant_follow_up($1)`, tenantID); !pgCode(err, "42703") {
		t.Fatalf("the new column survived the rollback: %v", err)
	}
	if err := engine.Up(); err != nil {
		t.Fatalf("apply 000026 and later: %v", err)
	}
	tenant, err := f.store.Tenant(t.Context(), tenantID)
	if err != nil {
		t.Fatal(err)
	}
	assertFollowUp(t, tenant, 1, 0, 1, 1, time.Time{})
}

// console_app writes the fixed platform URI through the function, and no other.
func TestConsoleAppCannotWriteAnyOtherURIActor(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "boundary", "owner@boundary.test")
	err := withTenant(ctx, f.store.pool, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO tenancy_events (tenant_id, actor_uri, action, subject_type, subject_id) VALUES ($1, 'urn:forged', 'tenant.updated', 'tenant', $2)`, tenantID, tenantID)
		return err
	})
	if !pgCode(err, "42501") {
		t.Fatalf("direct URI actor write: %v", err)
	}
}

// An application keeps a slug reserved after a tenant moved away from it, so the
// address check and the creation both refuse it.
func TestAddressTakenHonorsWhatApplicationsStillReserve(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "current", "owner@current.test")
	f.exec(t, `INSERT INTO app_tenant_sync (app_id, tenant_id, attempted_at, hostnames) VALUES ('xolo', $1, now(), ARRAY['former.xolo.test', 'current.xolo.test'])`, tenantID)
	for slug, want := range map[string]bool{"former": true, "current": true, "form": false, "xolo": false, "fresh": false} {
		taken, err := f.store.AddressTaken(ctx, slug, slug+".console.test")
		if err != nil || taken != want {
			t.Errorf("slug=%s taken=%t err=%v want=%t", slug, taken, err, want)
		}
	}
}

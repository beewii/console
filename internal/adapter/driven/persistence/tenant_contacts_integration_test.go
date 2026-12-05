//go:build integration

package persistence

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	accessmaildomain "github.com/beewii/console/internal/core/accessmail/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// member adds an account that is not a contact.
func (f recordFixture) member(t *testing.T, tenantID, ownerID, email string) string {
	t.Helper()
	actor := tenantdomain.Actor{TenantID: tenantID, UserID: ownerID, TenantRole: tenantdomain.TenantRoleOwner}
	account, err := NewTenancyStore(f.store.pool).CreateAccount(t.Context(), actor, tenantdomain.AccountCreation{TenantID: tenantID, Email: email, TenantRole: tenantdomain.TenantRoleMember})
	if err != nil {
		t.Fatal(err)
	}
	return account.UserID
}

func (f recordFixture) contactEmails(t *testing.T, tenantID string) []string {
	t.Helper()
	contacts, err := f.store.Contacts(t.Context(), f.admin, tenantID)
	if err != nil {
		t.Fatal(err)
	}
	result := make([]string, 0, len(contacts))
	for _, contact := range contacts {
		result = append(result, contact.Email)
	}
	return result
}

func (f recordFixture) userID(t *testing.T, tenantID, email string) string {
	t.Helper()
	var id string
	if err := f.owner.QueryRow(`SELECT id FROM users WHERE tenant_id = $1 AND email = $2`, tenantID, email).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f recordFixture) journal(t *testing.T, tenantID, action, subjectID string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND action = $2 AND subject_id = $3 AND actor_uri = 'urn:console:actor:platform'`, tenantID, action, subjectID)
}

func (f recordFixture) audit(t *testing.T, tenantID, action string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id = $1 AND action = $2 AND actor_principal_id = $3`, tenantID, action, f.actor.ID)
}

func (f recordFixture) notices(t *testing.T, tenantID string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM access_email_outbox WHERE tenant_id = $1 AND message_type = 'tenant_notice.send.v1' AND status = 'pending'`, tenantID)
}

// A person who signs in to one tenant has not signed in to their others.
func TestSignInStampsOnlyTheTenantEntered(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	const email = "same@stamped.test"
	first, _ := f.tenant(t, "stamped-a", email)
	second, _ := f.tenant(t, "stamped-b", email)
	third, _ := f.tenant(t, "stamped-c", email)
	principal, accesses, err := f.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "same", Email: email, EmailVerified: true}, authdomain.PlatformSources{}, false, time.Now())
	if err != nil || len(accesses) != 3 {
		t.Fatalf("accesses=%+v %v", accesses, err)
	}
	signedIn := func(tenantID string) bool {
		t.Helper()
		var stamped bool
		if err := f.owner.QueryRow(`SELECT first_login_at IS NOT NULL AND last_login_at IS NOT NULL FROM users WHERE tenant_id = $1`, tenantID).Scan(&stamped); err != nil {
			t.Fatal(err)
		}
		return stamped
	}
	now := time.Now()
	if err := f.userStore.RecordPrincipalSignIn(ctx, principal.ID, "https://issuer.example", "same", now); err != nil {
		t.Fatal(err)
	}
	if signedIn(first) || signedIn(second) || signedIn(third) {
		t.Fatal("authenticating stamped an account before any tenant was entered")
	}
	handoffs, sessions := NewHandoffStore(f.store.pool), NewSessionStore(f.store.pool)
	complete := func(tenantID, hostname, code string) error {
		t.Helper()
		if err := handoffs.Create(ctx, tenantID, hostname, principal.ID, "oidc", []byte(code), []byte("binding"), now.Add(time.Minute), now); err != nil {
			t.Fatal(err)
		}
		return handoffs.Complete(ctx, authdomain.HandoffCompletion{TenantID: tenantID, Hostname: hostname, CodeHash: []byte(code), BindingHash: []byte("binding"), TokenHash: []byte("token-" + code), Now: now, ExpiresAt: now.Add(time.Hour)})
	}
	if err := complete(first, "stamped-a.console.test", "tenant-a"); err != nil {
		t.Fatal(err)
	}
	if !signedIn(first) || signedIn(second) || signedIn(third) {
		t.Fatal("entering one tenant did not stamp only that tenant")
	}
	// The shared origin enters no tenant until one is selected.
	if err := complete("", "app.console.test", "base"); err != nil {
		t.Fatal(err)
	}
	if signedIn(second) || signedIn(third) {
		t.Fatal("the shared origin stamped an account")
	}
	if _, err := sessions.SelectTenant(ctx, "app.console.test", []byte("token-base"), second, now); err != nil {
		t.Fatal(err)
	}
	if !signedIn(second) || signedIn(third) {
		t.Fatal("selecting one tenant did not stamp only that tenant")
	}
	// Nobody gets into a suspended account, so it stays unstamped.
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE tenant_id = $1`, third)
	if err := complete(third, "stamped-c.console.test", "suspended"); err != nil {
		t.Fatal(err)
	}
	if signedIn(third) {
		t.Fatal("a suspended account was stamped")
	}
	// Stamping is not a change an application should hear about.
	if got := f.facts(t, first, "member.updated.v1"); got != 0 {
		t.Fatalf("a sign-in published %d facts", got)
	}
}

func TestContactsNameOnlyOwnersAndDesignatedAccounts(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "named", "owner@named.test")
	f.member(t, tenantID, ownerID, "private@named.test")
	dpo := f.member(t, tenantID, ownerID, "dpo@named.test")
	if got := f.contactEmails(t, tenantID); !slices.Equal(got, []string{"owner@named.test"}) {
		t.Fatalf("contacts=%v", got)
	}
	if err := f.store.SetContactFunctions(ctx, f.admin, tenantID, dpo, []string{platformdomain.ContactPrivacy}); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("an act reached a person who is not a contact: %v", err)
	}
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "dpo@named.test", Functions: []string{platformdomain.ContactPrivacy, platformdomain.ContactSecurity}}); err != nil {
		t.Fatal(err)
	}
	contacts, err := f.store.Contacts(ctx, f.admin, tenantID)
	if err != nil || len(contacts) != 2 {
		t.Fatalf("contacts=%+v %v", contacts, err)
	}
	if owner := contacts[0]; !owner.Owner || owner.Email != "owner@named.test" || len(owner.Functions) != 0 || owner.Status != platformdomain.StatusActive || owner.SignedIn || owner.AccessEmail != "pending" {
		t.Fatalf("owner=%+v", owner)
	}
	if contact := contacts[1]; contact.Owner || contact.UserID != dpo || !slices.Equal(contact.Functions, []string{platformdomain.ContactPrivacy, platformdomain.ContactSecurity}) {
		t.Fatalf("contact=%+v", contact)
	}
	// Each read is recorded, under the administrator, and reaches no application.
	before := f.audit(t, tenantID, "tenant.contacts_read")
	f.contactEmails(t, tenantID)
	if got := f.audit(t, tenantID, "tenant.contacts_read"); got != before+1 {
		t.Fatalf("reads recorded=%d, was %d", got, before)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND event_type LIKE '%contact%'`, tenantID); got != 0 {
		t.Fatalf("published %d contact facts", got)
	}
	// No function withdraws a designation, while an owner stays a contact.
	if err := f.store.SetContactFunctions(ctx, f.admin, tenantID, dpo, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.journal(t, tenantID, "account.contact_withdrawn", dpo); got != 1 {
		t.Fatalf("withdrawal journal=%d", got)
	}
	if got := f.contactEmails(t, tenantID); !slices.Equal(got, []string{"owner@named.test"}) {
		t.Fatalf("contacts after withdrawal=%v", got)
	}
	if err := f.store.SetContactFunctions(ctx, f.admin, tenantID, ownerID, []string{platformdomain.ContactTechnical}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetContactFunctions(ctx, f.admin, tenantID, ownerID, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.contactEmails(t, tenantID); !slices.Equal(got, []string{"owner@named.test"}) {
		t.Fatalf("an owner stopped being a contact: %v", got)
	}
	if _, err := f.store.Contacts(ctx, f.admin, "99999999-0000-0000-0000-000000000000"); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}
}

// A read that cannot be recorded returns nothing.
func TestContactsReadFailsWhenItCannotBeRecorded(t *testing.T) {
	f := newRecordFixture(t)
	tenantID, _ := f.tenant(t, "audited", "owner@audited.test")
	f.exec(t, `REVOKE INSERT ON platform_events FROM console_app`)
	t.Cleanup(func() {
		if _, err := f.owner.Exec(`GRANT INSERT ON platform_events TO console_app`); err != nil {
			t.Error(err)
		}
	})
	contacts, err := f.store.Contacts(t.Context(), f.admin, tenantID)
	if !pgCode(err, "42501") || contacts != nil && len(contacts) != 0 {
		t.Fatalf("contacts=%+v err=%v", contacts, err)
	}
}

// One creation writes the record and the contacts with the tenant, journaled under the
// platform and published like any other account. Nobody is told: nobody has signed in.
func TestCreateTenantWritesTheRecordAndTheContacts(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	functions := []string{platformdomain.ContactSecurity, platformdomain.ContactTechnical}
	created, err := f.store.CreateTenant(ctx, f.admin, platformdomain.CreateTenant{
		Slug: "whole", Name: "Whole", OwnerEmail: "owner@whole.test", OwnerName: "First Owner",
		Record: platformdomain.Record{LegalName: "Whole SAS", Country: "FR", RegistrationNumber: "552120222", ExternalReference: "CRM-1"},
		Contacts: []platformdomain.NewContact{
			{Email: "tech@whole.test", DisplayName: "Tech Person", Functions: functions},
			{Email: "owner@whole.test", DisplayName: "Typed Over", Functions: []string{platformdomain.ContactPrivacy}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var legalName, country, registration, external, reference string
	if err := f.owner.QueryRow(`SELECT legal_name, country, registration_number, external_reference, reference FROM tenant_profiles WHERE tenant_id = $1`, created.ID).Scan(&legalName, &country, &registration, &external, &reference); err != nil {
		t.Fatal(err)
	}
	if legalName != "Whole SAS" || country != "FR" || registration != "552120222" || external != "CRM-1" || !strings.HasPrefix(reference, "BW-") {
		t.Fatalf("record=%q %q %q %q %q", legalName, country, registration, external, reference)
	}
	contacts, err := f.store.Contacts(ctx, f.admin, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	byEmail := map[string]platformdomain.Contact{}
	for _, contact := range contacts {
		byEmail[contact.Email] = contact
	}
	tech, owner := byEmail["tech@whole.test"], byEmail["owner@whole.test"]
	if tech.Owner || tech.DisplayName != "Tech Person" || !slices.Equal(tech.Functions, functions) {
		t.Fatalf("tech=%+v", tech)
	}
	// Naming the first owner as a contact gives them functions, and takes nothing away.
	if !owner.Owner || owner.DisplayName != "First Owner" || !slices.Equal(owner.Functions, []string{platformdomain.ContactPrivacy}) {
		t.Fatalf("owner=%+v", owner)
	}
	techID, ownerID := f.userID(t, created.ID, "tech@whole.test"), f.userID(t, created.ID, "owner@whole.test")
	if f.journal(t, created.ID, "account.created", techID) != 1 || f.journal(t, created.ID, "account.contact_designated", techID) != 1 || f.journal(t, created.ID, "account.contact_designated", ownerID) != 1 {
		t.Fatal("the journal does not name the platform for each contact")
	}
	if f.audit(t, created.ID, "tenant.contact_added") != 2 || f.audit(t, created.ID, "tenant.created") != 1 {
		t.Fatalf("audit contacts=%d created=%d", f.audit(t, created.ID, "tenant.contact_added"), f.audit(t, created.ID, "tenant.created"))
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE tenant_id = $1 AND message_type = 'access_email.send.v1' AND status = 'pending'`, created.ID); got != 2 {
		t.Fatalf("access emails=%d", got)
	}
	if f.notices(t, created.ID) != 0 {
		t.Fatalf("notices=%d", f.notices(t, created.ID))
	}
	if got := f.facts(t, created.ID, "member.created.v1"); got != 2 {
		t.Fatalf("member.created facts=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND resource_key::text LIKE '%@%'`, created.ID); got != 0 {
		t.Fatal("an address reached the publication")
	}
}

// A refused contact leaves nothing behind: no tenant, account, record, or audit line.
func TestCreateTenantRollsBackWithAContact(t *testing.T) {
	f := newRecordFixture(t)
	functions := []string{platformdomain.ContactTechnical}
	before := f.count(t, `SELECT count(*) FROM platform_events`)
	_, err := f.store.CreateTenant(t.Context(), f.admin, platformdomain.CreateTenant{
		Slug: "undone", Name: "Undone", Domain: "undone.console.test", OwnerEmail: "owner@undone.test",
		Record: platformdomain.Record{LegalName: "Undone SAS"},
		Contacts: []platformdomain.NewContact{
			{Email: "first@undone.test", Functions: functions},
			{Email: f.actor.Email, Functions: functions},
		},
	})
	if !errors.Is(err, platformdomain.ErrOwnAddress) {
		t.Fatalf("err=%v", err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM tenants WHERE slug = 'undone'`,
		`SELECT count(*) FROM tenant_domains WHERE hostname = 'undone.console.test'`,
		`SELECT count(*) FROM users WHERE email IN ('owner@undone.test', 'first@undone.test')`,
		`SELECT count(*) FROM tenant_profiles WHERE legal_name = 'Undone SAS'`,
	} {
		if got := f.count(t, query); got != 0 {
			t.Fatalf("%s: %d rows left", query, got)
		}
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events`); got != before {
		t.Fatalf("platform events went from %d to %d", before, got)
	}
	// The first owner may still be the administrator, as before.
	if _, err := f.store.CreateTenant(t.Context(), f.admin, platformdomain.CreateTenant{Slug: "self", Name: "Self", OwnerEmail: f.actor.Email}); err != nil {
		t.Fatal(err)
	}
}

// An owner hands a tenant over in two acts, and the last one cannot leave.
func TestOwnerHandsTheTenantOver(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, firstID := f.tenant(t, "handover", "first@handover.test")
	secondID := f.member(t, tenantID, firstID, "second@handover.test")
	console := NewTenancyStore(f.store.pool)
	first := tenantdomain.Actor{TenantID: tenantID, UserID: firstID, TenantRole: tenantdomain.TenantRoleOwner}
	if _, err := console.SetAccountTenantRole(ctx, first, firstID, tenantdomain.TenantRoleMember); !errors.Is(err, tenantdomain.ErrLastOwner) {
		t.Fatalf("the last owner left: %v", err)
	}
	if _, err := console.SetAccountTenantRole(ctx, first, secondID, tenantdomain.TenantRoleOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := console.SetAccountTenantRole(ctx, first, firstID, tenantdomain.TenantRoleMember); err != nil {
		t.Fatalf("an owner could not hand over: %v", err)
	}
	second := tenantdomain.Actor{TenantID: tenantID, UserID: secondID, TenantRole: tenantdomain.TenantRoleOwner}
	if _, err := console.SetAccountTenantRole(ctx, second, secondID, tenantdomain.TenantRoleMember); !errors.Is(err, tenantdomain.ErrLastOwner) {
		t.Fatalf("the new owner left: %v", err)
	}
	// Appointing someone who is not a member of an organization makes them its owner.
	var organizationID string
	if err := f.owner.QueryRow(`SELECT id FROM organizations WHERE tenant_id = $1`, tenantID).Scan(&organizationID); err != nil {
		t.Fatal(err)
	}
	appointment := tenantdomain.MembershipChange{ManageOwners: true, Membership: tenantdomain.OrganizationMembership{TenantID: tenantID, OrganizationID: organizationID, UserID: secondID, Role: tenantdomain.OrganizationRoleOwner, Status: tenantdomain.StatusActive}}
	if _, err := console.SetOrganizationMembership(ctx, second, appointment); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM organization_memberships WHERE tenant_id = $1 AND user_id = $2 AND role = 'owner' AND disabled_at IS NULL`, tenantID, secondID); got != 1 {
		t.Fatalf("memberships=%d", got)
	}
}

func TestAddContactCreatesOrDesignates(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "added", "owner@added.test")
	f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, ownerID)
	functions := []string{platformdomain.ContactTechnical}
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "new@added.test", DisplayName: "New Person", Functions: functions}); err != nil {
		t.Fatal(err)
	}
	created := f.userID(t, tenantID, "new@added.test")
	var role, name string
	if err := f.owner.QueryRow(`SELECT tenant_role, display_name FROM users WHERE id = $1`, created).Scan(&role, &name); err != nil || role != "member" || name != "New Person" {
		t.Fatalf("role=%q name=%q %v", role, name, err)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE user_id = $1 AND message_type = 'access_email.send.v1' AND status = 'pending'`, created); got != 1 {
		t.Fatalf("access emails=%d", got)
	}
	if f.journal(t, tenantID, "account.created", created) != 1 || f.journal(t, tenantID, "account.contact_designated", created) != 1 {
		t.Fatal("the journal does not name the platform for both facts")
	}
	if f.audit(t, tenantID, "tenant.contact_added") != 1 || f.notices(t, tenantID) != 1 {
		t.Fatalf("audit=%d notices=%d", f.audit(t, tenantID, "tenant.contact_added"), f.notices(t, tenantID))
	}
	// A new account reaches applications, a designation does not, and no address does.
	if got := f.facts(t, tenantID, "member.created.v1"); got != 2 {
		t.Fatalf("member.created facts=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND resource_key::text LIKE '%@%'`, tenantID); got != 0 {
		t.Fatal("an address reached the publication")
	}
	// An existing person is designated as they stand: their name stays, and they get
	// no new email.
	existing := f.member(t, tenantID, ownerID, "existing@added.test")
	f.exec(t, `UPDATE users SET display_name = 'Their Own Name' WHERE id = $1`, existing)
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent' WHERE user_id = $1`, existing)
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "existing@added.test", DisplayName: "Typed Name", Functions: functions}); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT display_name FROM users WHERE id = $1`, existing).Scan(&name); err != nil || name != "Their Own Name" {
		t.Fatalf("name=%q %v", name, err)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE user_id = $1 AND status = 'pending'`, existing); got != 0 {
		t.Fatal("designating an existing person sent an access email")
	}
	if got := f.facts(t, tenantID, "member.updated.v1"); got != 0 {
		t.Fatalf("a designation published %d facts", got)
	}
	// The same designation changes nothing and tells nobody again.
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent' WHERE tenant_id = $1 AND message_type = 'tenant_notice.send.v1'`, tenantID)
	audits := f.audit(t, tenantID, "tenant.contact_added")
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "existing@added.test", Functions: functions}); err != nil {
		t.Fatal(err)
	}
	if f.audit(t, tenantID, "tenant.contact_added") != audits || f.notices(t, tenantID) != 0 {
		t.Fatalf("a no-op wrote: audit=%d notices=%d", f.audit(t, tenantID, "tenant.contact_added"), f.notices(t, tenantID))
	}
}

func TestAddOwnerRecoversATenant(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "recovered", "gone@recovered.test")
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, ownerID)
	state := func() platformdomain.OwnerState {
		t.Helper()
		tenant, err := f.store.Tenant(ctx, tenantID)
		if err != nil {
			t.Fatal(err)
		}
		return tenant.OwnerState
	}
	if state() != platformdomain.OwnerMissing {
		t.Fatalf("state=%s", state())
	}
	if err := f.store.AddOwner(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "new@recovered.test", DisplayName: "New Owner"}); err != nil {
		t.Fatal(err)
	}
	if state() != platformdomain.OwnerNeverSignedIn {
		t.Fatalf("state=%s", state())
	}
	created := f.userID(t, tenantID, "new@recovered.test")
	if f.journal(t, tenantID, "account.created", created) != 1 || f.audit(t, tenantID, "tenant.owner_added") != 1 {
		t.Fatal("the recovery is not recorded")
	}
	// With no owner who has signed in, only the journal is left to tell.
	if got := f.notices(t, tenantID); got != 0 {
		t.Fatalf("notices=%d", got)
	}
	// A member is promoted, and a suspended account is reactivated.
	if err := f.store.AddOwner(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "gone@recovered.test"}); err != nil {
		t.Fatal(err)
	}
	if got := f.journal(t, tenantID, "account.status_changed", ownerID); got != 1 {
		t.Fatalf("reactivation journal=%d", got)
	}
	member := f.member(t, tenantID, ownerID, "member@recovered.test")
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, member)
	f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, ownerID)
	if err := f.store.AddOwner(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "member@recovered.test"}); err != nil {
		t.Fatal(err)
	}
	if f.journal(t, tenantID, "account.tenant_role_changed", member) != 1 || f.journal(t, tenantID, "account.status_changed", member) != 1 {
		t.Fatal("promotion and reactivation are not two facts")
	}
	if got := f.notices(t, tenantID); got != 1 {
		t.Fatalf("the owner who signed in was not told: %d", got)
	}
	var role string
	var disabled bool
	if err := f.owner.QueryRow(`SELECT tenant_role, disabled_at IS NOT NULL FROM users WHERE id = $1`, member).Scan(&role, &disabled); err != nil || role != "owner" || disabled {
		t.Fatalf("role=%q disabled=%t %v", role, disabled, err)
	}
	// An active owner stays as they are, and nothing is written.
	audits := f.audit(t, tenantID, "tenant.owner_added")
	if err := f.store.AddOwner(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "member@recovered.test"}); err != nil {
		t.Fatal(err)
	}
	if f.audit(t, tenantID, "tenant.owner_added") != audits {
		t.Fatal("a no-op was audited")
	}
}

func TestTheOperatorsOwnAddressIsRefused(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "own", "owner@own.test")
	own := f.actor.Email
	for name, err := range map[string]error{
		"add":     f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: own, Functions: []string{platformdomain.ContactPrivacy}}),
		"owner":   f.store.AddOwner(ctx, f.admin, tenantID, platformdomain.NewContact{Email: own}),
		"correct": f.store.CorrectContact(ctx, f.admin, tenantID, ownerID, own, ""),
	} {
		if !errors.Is(err, platformdomain.ErrOwnAddress) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND email = $2`, tenantID, own); got != 0 {
		t.Fatalf("accounts at the operator's address=%d", got)
	}
}

func TestCorrectContactReplacesTheAddressAndRevokesAccess(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	// Named with an address someone already signed in with, so the account is linked
	// and grants access until the correction.
	const wrong = "wrong@typo.test"
	principal, _, err := f.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "wrong", Email: wrong, EmailVerified: true}, authdomain.PlatformSources{IdP: "admin:platform"}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	tenantID, userID := f.tenant(t, "typo", wrong)
	if _, _, err := f.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "wrong", Email: wrong, EmailVerified: true}, authdomain.PlatformSources{IdP: "admin:platform"}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	accesses, err := f.userStore.ListPrincipalTenants(ctx, principal.ID)
	if err != nil || len(accesses) != 1 {
		t.Fatalf("accesses=%+v %v", accesses, err)
	}
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent', sent_at = now() WHERE user_id = $1`, userID)
	before := f.facts(t, tenantID, "member.updated.v1")
	if err := f.store.CorrectContact(ctx, f.admin, tenantID, userID, "right@typo.test", "Right Person"); err != nil {
		t.Fatal(err)
	}
	var email, name string
	var linked, stamped bool
	if err := f.owner.QueryRow(`SELECT email, display_name, principal_id IS NOT NULL, first_login_at IS NOT NULL OR last_login_at IS NOT NULL FROM users WHERE id = $1`, userID).Scan(&email, &name, &linked, &stamped); err != nil {
		t.Fatal(err)
	}
	if email != "right@typo.test" || name != "Right Person" || linked || stamped {
		t.Fatalf("email=%q name=%q linked=%t stamped=%t", email, name, linked, stamped)
	}
	if accesses, err := f.userStore.ListPrincipalTenants(ctx, principal.ID); err != nil || len(accesses) != 0 {
		t.Fatalf("access survived the correction: %+v %v", accesses, err)
	}
	if got := f.facts(t, tenantID, "member.updated.v1"); got != before+1 {
		t.Fatalf("member.updated facts=%d, was %d", got, before)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND resource_key::text LIKE '%@%'`, tenantID); got != 0 {
		t.Fatal("an address reached the publication")
	}
	if f.journal(t, tenantID, "account.updated", userID) != 1 || f.audit(t, tenantID, "tenant.contact_corrected") != 1 {
		t.Fatal("the correction is not recorded")
	}
	// The access email goes out again, to the new address.
	message, err := NewAccessEmailStore(f.store.pool).Claim(ctx, time.Now().Add(time.Minute), time.Minute, 5)
	if err != nil || message.UserID != userID || message.Recipient != "right@typo.test" || message.Type != accessmaildomain.MessageType {
		t.Fatalf("message=%+v %v", message, err)
	}
}

func TestCorrectContactRefusals(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	for _, test := range []struct {
		name    string
		address string
		arrange func(t *testing.T, tenantID, userID string)
		want    error
	}{
		{"another account holds the address", "taken@refused.test", func(t *testing.T, tenantID, userID string) {
			f.member(t, tenantID, userID, "taken@refused.test")
		}, platformdomain.ErrConflict},
		{"the person signed in", "right@refused.test", func(t *testing.T, _, userID string) {
			f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, userID)
		}, platformdomain.ErrRefused},
		{"the account is suspended", "right@refused.test", func(t *testing.T, _, userID string) {
			f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, userID)
		}, platformdomain.ErrRefused},
		{"a delivery is under way", "right@refused.test", func(t *testing.T, _, userID string) {
			f.exec(t, `UPDATE access_email_outbox SET status = 'processing', lease_expires_at = now() + interval '1 minute' WHERE user_id = $1`, userID)
		}, platformdomain.ErrRefused},
		{"the tenant is suspended", "right@refused.test", func(t *testing.T, tenantID, _ string) {
			if err := f.store.SetTenantStatus(ctx, f.admin, tenantID, platformdomain.StatusSuspended); err != nil {
				t.Fatal(err)
			}
		}, platformdomain.ErrRefused},
		{"the tenant is deleted", "right@refused.test", func(t *testing.T, tenantID, _ string) {
			deleteTenant(t, f.platformStoreFixture, tenantID)
		}, platformdomain.ErrRefused},
	} {
		t.Run(test.name, func(t *testing.T) {
			slug := strings.ReplaceAll(test.name, " ", "-")
			tenantID, userID := f.tenant(t, slug, "wrong@refused.test")
			test.arrange(t, tenantID, userID)
			before := f.facts(t, tenantID, "member.updated.v1")
			if err := f.store.CorrectContact(ctx, f.admin, tenantID, userID, test.address, ""); !errors.Is(err, test.want) {
				t.Fatalf("error=%v want=%v", err, test.want)
			}
			var email string
			if err := f.owner.QueryRow(`SELECT email FROM users WHERE id = $1`, userID).Scan(&email); err != nil || email != "wrong@refused.test" {
				t.Fatalf("email=%q %v", email, err)
			}
			if got := f.facts(t, tenantID, "member.updated.v1"); got != before {
				t.Fatalf("refusal published %d facts", got-before)
			}
		})
	}
	// Moving an owner's access to another address needs the permission that
	// adds owners, not only the one that manages contacts.
	guarded, guardedOwner := f.tenant(t, "owner-guard", "wrong@owner-guard.test")
	contactsOnly := f.admin
	contactsOnly.Permissions = []platformdomain.Permission{platformdomain.PermissionContactsRead, platformdomain.PermissionContactsManage}
	if err := f.store.CorrectContact(ctx, contactsOnly, guarded, guardedOwner, "right@owner-guard.test", ""); !errors.Is(err, platformdomain.ErrForbidden) {
		t.Fatalf("owner without owners.add: %v", err)
	}
	// A name alone moves no access: contacts.manage is enough.
	if err := f.store.CorrectContact(ctx, contactsOnly, guarded, guardedOwner, "wrong@owner-guard.test", "Right Name"); err != nil {
		t.Fatalf("owner name without owners.add: %v", err)
	}
	var guardedEmail, guardedName string
	if err := f.owner.QueryRow(`SELECT email, COALESCE(display_name, '') FROM users WHERE id = $1`, guardedOwner).Scan(&guardedEmail, &guardedName); err != nil || guardedEmail != "wrong@owner-guard.test" || guardedName != "Right Name" {
		t.Fatalf("email=%q name=%q %v", guardedEmail, guardedName, err)
	}
	// A person who is not a contact does not exist for this act.
	tenantID, ownerID := f.tenant(t, "private", "owner@private.test")
	member := f.member(t, tenantID, ownerID, "member@private.test")
	if err := f.store.CorrectContact(ctx, f.admin, tenantID, member, "right@private.test", ""); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("not a contact: %v", err)
	}
	// The same values change nothing.
	before := f.audit(t, tenantID, "tenant.contact_corrected")
	if err := f.store.CorrectContact(ctx, f.admin, tenantID, ownerID, "owner@private.test", ""); err != nil {
		t.Fatal(err)
	}
	if f.audit(t, tenantID, "tenant.contact_corrected") != before {
		t.Fatal("a no-op was audited")
	}
}

func TestSetContactStatusHonorsTheLastOwner(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "guarded", "owner@guarded.test")
	if err := f.store.SetContactStatus(ctx, f.admin, tenantID, ownerID, platformdomain.StatusSuspended); !errors.Is(err, platformdomain.ErrLastOwner) {
		t.Fatalf("last owner: %v", err)
	}
	if err := f.store.AddOwner(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "second@guarded.test"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetContactStatus(ctx, f.admin, tenantID, ownerID, platformdomain.StatusSuspended); err != nil {
		t.Fatal(err)
	}
	if f.journal(t, tenantID, "account.status_changed", ownerID) != 1 || f.audit(t, tenantID, "tenant.contact_status_changed") != 1 {
		t.Fatal("the suspension is not recorded")
	}
	if got := f.facts(t, tenantID, "member.status_changed.v1"); got != 1 {
		t.Fatalf("member.status_changed facts=%d", got)
	}
	// The same status writes nothing.
	if err := f.store.SetContactStatus(ctx, f.admin, tenantID, ownerID, platformdomain.StatusSuspended); err != nil {
		t.Fatal(err)
	}
	if got := f.journal(t, tenantID, "account.status_changed", ownerID); got != 1 {
		t.Fatalf("a no-op wrote: %d", got)
	}
	// An account that is not a contact is out of reach.
	second := f.userID(t, tenantID, "second@guarded.test")
	member := f.member(t, tenantID, second, "member@guarded.test")
	if err := f.store.SetContactStatus(ctx, f.admin, tenantID, member, platformdomain.StatusSuspended); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("not a contact: %v", err)
	}
	// A suspended tenant can still lose a contact, a deleted one cannot.
	if err := f.store.SetTenantStatus(ctx, f.admin, tenantID, platformdomain.StatusSuspended); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetContactStatus(ctx, f.admin, tenantID, ownerID, platformdomain.StatusActive); err != nil {
		t.Fatalf("reactivating on a suspended tenant: %v", err)
	}
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "late@guarded.test", Functions: []string{platformdomain.ContactPrivacy}}); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("an email on a suspended tenant: %v", err)
	}
	deleteTenant(t, f.platformStoreFixture, tenantID)
	if err := f.store.SetContactStatus(ctx, f.admin, tenantID, ownerID, platformdomain.StatusSuspended); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("deleted tenant: %v", err)
	}
}

func TestRequeueContactEmail(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "resent", "owner@resent.test")
	if err := f.store.RequeueContactEmail(ctx, f.admin, tenantID, ownerID); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("while pending: %v", err)
	}
	f.exec(t, `UPDATE access_email_outbox SET status = 'failed' WHERE user_id = $1`, ownerID)
	published := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1`, tenantID)
	journal := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1`, tenantID)
	if err := f.store.RequeueContactEmail(ctx, f.admin, tenantID, ownerID); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE user_id = $1 AND status = 'pending'`, ownerID); got != 1 {
		t.Fatalf("pending=%d", got)
	}
	// It changes nothing about the account: only the operator's audit keeps it.
	if f.audit(t, tenantID, "tenant.contact_email_resent") != 1 || f.notices(t, tenantID) != 0 {
		t.Fatal("the resend is not audited, or it told the owners")
	}
	if f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1`, tenantID) != published || f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1`, tenantID) != journal {
		t.Fatal("a resend reached the journal or the feed")
	}
	f.exec(t, `UPDATE access_email_outbox SET status = 'failed' WHERE user_id = $1`, ownerID)
	f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, ownerID)
	if err := f.store.RequeueContactEmail(ctx, f.admin, tenantID, ownerID); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("after sign-in: %v", err)
	}
	member := f.member(t, tenantID, ownerID, "member@resent.test")
	if err := f.store.RequeueContactEmail(ctx, f.admin, tenantID, member); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("not a contact: %v", err)
	}
}

// A notice goes to owners who have signed in, carries nothing, and is dropped when
// its recipient is no longer an active owner.
func TestNoticeReachesActiveOwnersWhoSignedIn(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "noticed", "owner@noticed.test")
	f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, ownerID)
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent' WHERE tenant_id = $1`, tenantID)
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "dpo@noticed.test", Functions: []string{platformdomain.ContactPrivacy}}); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent' WHERE message_type = 'access_email.send.v1' AND tenant_id = $1`, tenantID)
	if got := f.notices(t, tenantID); got != 1 {
		t.Fatalf("notices=%d", got)
	}
	store := NewAccessEmailStore(f.store.pool)
	message, err := store.Claim(ctx, time.Now().Add(time.Minute), time.Minute, 5)
	if err != nil || message.Type != accessmaildomain.NoticeType || message.Recipient != "owner@noticed.test" || message.TenantName != "Original" {
		t.Fatalf("message=%+v %v", message, err)
	}
	if err := store.Complete(ctx, message.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	// A later act tells them again.
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "dpo@noticed.test", Functions: []string{platformdomain.ContactSecurity}}); err != nil {
		t.Fatal(err)
	}
	if got := f.notices(t, tenantID); got != 1 {
		t.Fatalf("notices after a second act=%d", got)
	}
	// Someone who left since it was queued gets nothing.
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, ownerID)
	if _, err := store.Claim(ctx, time.Now().Add(time.Minute), time.Minute, 5); !errors.Is(err, accessmaildomain.ErrNotFound) {
		t.Fatalf("claim for a suspended owner: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE user_id = $1 AND message_type = 'tenant_notice.send.v1' AND status = 'failed'`, ownerID); got != 1 {
		t.Fatalf("failed notices=%d", got)
	}
	// The access email does not depend on it.
	f.exec(t, `UPDATE users SET disabled_at = NULL WHERE id = $1`, ownerID)
	contact := f.userID(t, tenantID, "dpo@noticed.test")
	if err := f.store.RequeueContactEmail(ctx, f.admin, tenantID, contact); err != nil {
		t.Fatal(err)
	}
	if message, err = store.Claim(ctx, time.Now().Add(time.Minute), time.Minute, 5); err != nil || message.Type != accessmaildomain.MessageType || message.Recipient != "dpo@noticed.test" {
		t.Fatalf("message=%+v %v", message, err)
	}
}

func TestTenantOwnerManagesContactsAndIdentities(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "managed", "owner@managed.test")
	store := NewTenancyStore(f.store.pool)
	actor := tenantdomain.Actor{TenantID: tenantID, UserID: ownerID, TenantRole: tenantdomain.TenantRoleOwner}
	if err := store.DesignateContact(ctx, actor, tenantdomain.NewContact{Email: "dpo@managed.test", DisplayName: "Ada", Functions: []string{tenantdomain.ContactPrivacy}}); err != nil {
		t.Fatal(err)
	}
	dpo := f.userID(t, tenantID, "dpo@managed.test")
	contacts, err := store.ListContacts(ctx, tenantID)
	if err != nil || len(contacts) != 2 || contacts[0].UserID != ownerID || contacts[1].UserID != dpo || !slices.Equal(contacts[1].Functions, []string{tenantdomain.ContactPrivacy}) {
		t.Fatalf("contacts=%+v %v", contacts, err)
	}
	// The owner's act is journaled under the owner, and tells nobody by email.
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND action = 'account.contact_designated' AND actor_user_id = $2 AND subject_id = $3`, tenantID, ownerID, dpo); got != 1 {
		t.Fatalf("journal=%d", got)
	}
	if got := f.notices(t, tenantID); got != 0 {
		t.Fatalf("notices=%d", got)
	}
	if err := store.SetContactFunctions(ctx, actor, dpo, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.SetContactFunctions(ctx, actor, dpo, []string{tenantdomain.ContactPrivacy}); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("no longer a contact: %v", err)
	}

	// A new name reaches applications, and the person keeps their access.
	principal, _, err := f.userStore.ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "dpo", Email: "dpo@managed.test", EmailVerified: true}, authdomain.PlatformSources{}, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE users SET first_login_at = now(), last_login_at = now() WHERE id = $1`, dpo)
	before := f.facts(t, tenantID, "member.updated.v1")
	if err := store.UpdateAccountIdentity(ctx, actor, dpo, tenantdomain.AccountIdentity{DisplayName: "Ada Lovelace", Email: "dpo@managed.test"}); err != nil {
		t.Fatal(err)
	}
	if got := f.facts(t, tenantID, "member.updated.v1"); got != before+1 {
		t.Fatalf("member.updated facts=%d, was %d", got, before)
	}
	if accesses, err := f.userStore.ListPrincipalTenants(ctx, principal.ID); err != nil || len(accesses) != 1 {
		t.Fatalf("a new name revoked access: %+v %v", accesses, err)
	}
	// A delivery under way refuses a new address, whoever asks.
	f.exec(t, `UPDATE access_email_outbox SET status = 'processing', lease_expires_at = now() + interval '1 minute' WHERE user_id = $1`, dpo)
	if err := store.UpdateAccountIdentity(ctx, actor, dpo, tenantdomain.AccountIdentity{DisplayName: "Ada Lovelace", Email: "new@managed.test"}); !errors.Is(err, tenantdomain.ErrRefused) {
		t.Fatalf("under way: %v", err)
	}
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent', lease_expires_at = NULL WHERE user_id = $1`, dpo)
	// A new address may be a new person: access goes, and the email goes there, even
	// for someone who signed in.
	if err := store.UpdateAccountIdentity(ctx, actor, dpo, tenantdomain.AccountIdentity{DisplayName: "Grace Hopper", Email: "new@managed.test"}); err != nil {
		t.Fatal(err)
	}
	if accesses, err := f.userStore.ListPrincipalTenants(ctx, principal.ID); err != nil || len(accesses) != 0 {
		t.Fatalf("access survived a new address: %+v %v", accesses, err)
	}
	var stamped bool
	if err := f.owner.QueryRow(`SELECT first_login_at IS NOT NULL FROM users WHERE id = $1`, dpo).Scan(&stamped); err != nil || stamped {
		t.Fatalf("stamped=%t %v", stamped, err)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE user_id = $1 AND status = 'pending'`, dpo); got != 1 {
		t.Fatalf("pending=%d", got)
	}
	// A suspended account takes the new address, but no email it could not use.
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent' WHERE user_id = $1`, dpo)
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, dpo)
	if err := store.UpdateAccountIdentity(ctx, actor, dpo, tenantdomain.AccountIdentity{DisplayName: "Grace Hopper", Email: "later@managed.test"}); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE user_id = $1 AND status = 'pending'`, dpo); got != 0 {
		t.Fatalf("a suspended account was sent an access email: %d", got)
	}
	f.exec(t, `UPDATE users SET disabled_at = NULL WHERE id = $1`, dpo)
	if err := store.UpdateAccountIdentity(ctx, actor, dpo, tenantdomain.AccountIdentity{Email: "owner@managed.test"}); !errors.Is(err, tenantdomain.ErrConflict) {
		t.Fatalf("taken: %v", err)
	}
	if err := store.UpdateAccountIdentity(ctx, actor, "99999999-0000-0000-0000-000000000000", tenantdomain.AccountIdentity{Email: "a@managed.test"}); !errors.Is(err, tenantdomain.ErrNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
	deleteTenant(t, f.platformStoreFixture, tenantID)
	if err := store.UpdateAccountIdentity(ctx, actor, dpo, tenantdomain.AccountIdentity{Email: "late@managed.test"}); !errors.Is(err, tenantdomain.ErrDeleted) {
		t.Fatalf("deleted tenant: %v", err)
	}
}

func TestDesignationsStayInsideTheirTenant(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	first, _ := f.tenant(t, "first", "owner@first.test")
	second, secondOwner := f.tenant(t, "second", "owner@second.test")
	if err := f.store.AddContact(ctx, f.admin, second, platformdomain.NewContact{Email: "dpo@second.test", Functions: []string{platformdomain.ContactPrivacy}}); err != nil {
		t.Fatal(err)
	}
	var visible int
	if err := f.store.pool.QueryRow(ctx, `SELECT count(*) FROM tenant_contacts`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("console_app without a scope sees %d designations: %v", visible, err)
	}
	err := withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM tenant_contacts`).Scan(&visible); err != nil {
			return err
		}
		if visible != 0 {
			t.Errorf("scoped to another tenant, console_app sees %d designations", visible)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO tenant_contacts (tenant_id, user_id, function) VALUES ($1, $2, 'privacy')`, second, secondOwner)
		return err
	})
	if !pgCode(err, "42501") {
		t.Fatalf("writing another tenant's designation: %v", err)
	}
	contacts, err := NewTenancyStore(f.store.pool).ListContacts(ctx, first)
	if err != nil || len(contacts) != 1 || contacts[0].Email != "owner@first.test" {
		t.Fatalf("contacts=%+v %v", contacts, err)
	}
}

// A designation is frozen with its account, and goes with it, whichever purge runs.
func TestPurgesRemoveDesignations(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "purged", "owner@purged.test")
	if err := f.store.AddContact(ctx, f.admin, tenantID, platformdomain.NewContact{Email: "dpo@purged.test", Functions: []string{platformdomain.ContactPrivacy}}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetContactFunctions(ctx, f.admin, tenantID, ownerID, []string{platformdomain.ContactTechnical}); err != nil {
		t.Fatal(err)
	}
	dpo := f.userID(t, tenantID, "dpo@purged.test")
	worker := NewLifecycleStore(journalPool(t, f.platformStoreFixture, "console_webhook"))
	life := NewLifecycleStore(journalPool(t, f.platformStoreFixture, "console_provisioner"))
	purge := func(kind, id string) {
		t.Helper()
		deletion, err := life.ReadDeletion(ctx, kind, tenantID, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := life.ConfirmExport(ctx, journalActor, kind, tenantID, id, &tenantdomain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("c", 64)); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour' WHERE resource_id = $1`, id)
		if purged, _, err := worker.PurgeDue(ctx); err != nil || purged != 1 {
			t.Fatalf("purged=%d %v", purged, err)
		}
	}
	if _, err := life.ScheduleDeletion(ctx, journalActor, "member", tenantID, dpo, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	// Pending deletion hides the person and freezes the row.
	if got := f.contactEmails(t, tenantID); !slices.Equal(got, []string{"owner@purged.test"}) {
		t.Fatalf("contacts=%v", got)
	}
	if err := f.store.SetContactFunctions(ctx, f.admin, tenantID, dpo, nil); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("a deleted contact: %v", err)
	}
	err := withTenant(ctx, f.store.pool, tenantID, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `DELETE FROM tenant_contacts WHERE user_id = $1`, dpo)
		return err
	})
	if !errors.Is(err, tenantdomain.ErrDeleted) {
		t.Fatalf("a frozen designation: %v", err)
	}
	purge("member", dpo)
	if got := f.count(t, `SELECT count(*) FROM tenant_contacts WHERE user_id = $1`, dpo); got != 0 {
		t.Fatalf("designations left by a member purge=%d", got)
	}
	// The purge erases journal facts about the person, designations included.
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE subject_id = $1`, dpo); got != 0 {
		t.Fatalf("journal facts left about the person=%d", got)
	}
	if _, err := life.ScheduleDeletion(ctx, journalActor, "tenant", tenantID, tenantID, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
	purge("tenant", tenantID)
	if got := f.count(t, `SELECT count(*) FROM tenant_contacts WHERE tenant_id = $1`, tenantID); got != 0 {
		t.Fatalf("designations left by a tenant purge=%d", got)
	}
}

func TestTenantContactsMigrationRollsBack(t *testing.T) {
	f := newRecordFixture(t)
	tenantID, ownerID := f.tenant(t, "rolled", "owner@rolled.test")
	f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, ownerID)
	if err := f.store.AddContact(t.Context(), f.admin, tenantID, platformdomain.NewContact{Email: "dpo@rolled.test", Functions: []string{platformdomain.ContactPrivacy}}); err != nil {
		t.Fatal(err)
	}
	engine, db, err := newMigrationEngine(t.Context(), f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	migrateToVersion(t, engine, 23)
	if got := f.count(t, `SELECT count(*) FROM pg_class WHERE relname = 'tenant_contacts'`); got != 0 {
		t.Fatalf("table left=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE message_type = 'tenant_notice.send.v1'`); got != 0 {
		t.Fatalf("notices left=%d", got)
	}
	// Audit written by this version stays, and the journal keeps working for the
	// previous version's acts.
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE action = 'account.contact_designated'`); got != 1 {
		t.Fatalf("journal rows=%d", got)
	}
	if err := engine.Up(); err != nil {
		t.Fatalf("apply 000024 and later: %v", err)
	}
	if got := f.contactEmails(t, tenantID); !slices.Equal(got, []string{"owner@rolled.test"}) {
		t.Fatalf("contacts=%v", got)
	}
}

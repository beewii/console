//go:build integration

package persistence

import (
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// These tests run the real migrations and stores against the documented production
// owner: `console` is neither a superuser nor BYPASSRLS. The rest of the suite cannot
// see this class of defect, because row security never applies to a superuser.
type restrictedFixture struct {
	databaseURL string
	// owner connects as `console`, super as the cluster's superuser. Only super
	// arranges and observes what no role of the application could.
	owner, super *sql.DB
	app          *pgxpool.Pool
	store        *PlatformStore
	users        *UserStore
	admin        platformdomain.Actor
}

func newRestrictedFixture(t *testing.T) restrictedFixture {
	t.Helper()
	databaseURL := os.Getenv("CONSOLE_TEST_RESTRICTED_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("CONSOLE_TEST_RESTRICTED_DATABASE_URL is not set")
	}
	ctx := t.Context()
	engine, owner, err := newMigrationEngine(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	var role string
	var superuser, bypass bool
	if err := owner.QueryRow(`SELECT rolname, rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&role, &superuser, &bypass); err != nil {
		t.Fatal(err)
	}
	if role != "console" || superuser || bypass {
		t.Fatalf("this cluster proves nothing: role=%s superuser=%t bypassrls=%t", role, superuser, bypass)
	}
	if err := engine.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		t.Fatalf("apply migrations: %v", err)
	}
	super, err := sql.Open("pgx", roleDatabaseURL(t, databaseURL, "postgres", "postgres"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = super.Close() })
	clear := func() {
		if _, err := super.Exec(`TRUNCATE tenants, principals, resource_deletions, resource_purge_events, change_publication CASCADE`); err != nil {
			t.Errorf("clear data: %v", err)
		}
	}
	clear()
	t.Cleanup(clear)
	app := restrictedPool(t, databaseURL, "console_app")
	users := NewUserStore(app)
	actor, _, err := users.ResolvePrincipal(ctx, authdomain.Claims{Issuer: "https://issuer.example", Subject: "platform-admin", Email: "platform@example.test", EmailVerified: true}, authdomain.PlatformSources{IdP: "admin:platform"}, true, time.Now().UTC())
	if err != nil {
		t.Fatalf("resolve platform actor: %v", err)
	}
	return restrictedFixture{databaseURL: databaseURL, owner: owner, super: super, app: app, store: NewPlatformStore(app), users: users, admin: platformdomain.Actor{PrincipalID: actor.ID, Permissions: platformdomain.Permissions()}}
}

func restrictedPool(t *testing.T, databaseURL, role string) *pgxpool.Pool {
	t.Helper()
	pool, err := Open(t.Context(), roleDatabaseURL(t, databaseURL, role, role), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func (f restrictedFixture) tenant(t *testing.T, slug, ownerEmail string) string {
	t.Helper()
	created, err := f.store.CreateTenant(t.Context(), f.admin, platformdomain.CreateTenant{Slug: slug, Name: slug, Domain: slug + ".console.test", OwnerEmail: ownerEmail})
	if err != nil {
		t.Fatalf("create tenant %s: %v", slug, err)
	}
	return created.ID
}

func (f restrictedFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.super.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f restrictedFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.super.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func restrictedClaims(subject, email string) authdomain.Claims {
	return authdomain.Claims{Issuer: "https://issuer.example", Subject: subject, Email: email, EmailVerified: true}
}

// A person signs in, sees each tenant they hold an account in, and enters one.
func TestRestrictedOwnerSignIn(t *testing.T) {
	f := newRestrictedFixture(t)
	ctx := t.Context()
	const email = "person@restricted.test"
	first, second := f.tenant(t, "restricted-a", email), f.tenant(t, "restricted-b", email)
	principal, accesses, err := f.users.ResolvePrincipal(ctx, restrictedClaims("person", email), authdomain.PlatformSources{}, false, time.Now())
	if err != nil {
		t.Fatalf("sign-in refused: %v", err)
	}
	if len(accesses) != 2 {
		t.Fatalf("accesses=%+v", accesses)
	}
	if listed, err := f.users.ListPrincipalTenants(ctx, principal.ID); err != nil || len(listed) != 2 {
		t.Fatalf("listed=%+v %v", listed, err)
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE principal_id = $1`, principal.ID); got != 2 {
		t.Fatalf("attached accounts=%d", got)
	}
	handoffs, sessions := NewHandoffStore(f.app), NewSessionStore(f.app)
	now := time.Now()
	complete := func(tenantID, hostname, code string) {
		t.Helper()
		if err := handoffs.Create(ctx, tenantID, hostname, principal.ID, "oidc", []byte(code), []byte("binding"), now.Add(time.Minute), now); err != nil {
			t.Fatal(err)
		}
		if err := handoffs.Complete(ctx, authdomain.HandoffCompletion{TenantID: tenantID, Hostname: hostname, CodeHash: []byte(code), BindingHash: []byte("binding"), TokenHash: []byte("token-" + code), Now: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	stamped := func(tenantID string) bool {
		t.Helper()
		return f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND first_login_at IS NOT NULL`, tenantID) == 1
	}
	complete(first, "restricted-a.console.test", "tenant")
	identity, err := sessions.IdentityByHostTokenHash(ctx, "restricted-a.console.test", first, []byte("token-tenant"), now)
	if err != nil || identity.TenantID != first || identity.ID == "" {
		t.Fatalf("identity=%+v %v", identity, err)
	}
	if !stamped(first) || stamped(second) {
		t.Fatal("entering one tenant did not stamp only that tenant")
	}
	complete("", "app.console.test", "base")
	selected, err := sessions.SelectTenant(ctx, "app.console.test", []byte("token-base"), second, now)
	if err != nil || selected.TenantID != second {
		t.Fatalf("selected=%+v %v", selected, err)
	}
	if !stamped(second) {
		t.Fatal("selecting a tenant did not stamp it")
	}
	// The follow-up scopes itself to each tenant it counts.
	tenants, err := f.store.ListTenants(ctx)
	if err != nil || len(tenants) != 2 {
		t.Fatalf("tenants=%+v %v", tenants, err)
	}
	for _, tenant := range tenants {
		if got := tenant.FollowUp; got.ActiveUsers != 1 || got.NeverSignedInUsers != 0 || got.Organizations != 1 || got.LastSignInAt.IsZero() {
			t.Fatalf("%s follow-up=%+v", tenant.Slug, got)
		}
	}
}

// Maintenance deletes a true orphan and nothing else, on both worker paths.
func TestRestrictedOwnerKeepsLinkedPrincipals(t *testing.T) {
	f := newRestrictedFixture(t)
	ctx := t.Context()
	first := f.tenant(t, "kept-a", "linked@restricted.test")
	f.tenant(t, "kept-b", "owner@restricted.test")
	linked, _, err := f.users.ResolvePrincipal(ctx, restrictedClaims("linked", "linked@restricted.test"), authdomain.PlatformSources{}, false, time.Now())
	if err != nil {
		t.Fatalf("sign-in refused: %v", err)
	}
	// A declared identity has no verified email to find its way back with.
	provisioner := NewUserStore(restrictedPool(t, f.databaseURL, "console_provisioner"))
	declared, err := provisioner.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: first, UserID: "95000000-0000-4000-8000-000000000001", Email: "declared@restricted.test", TenantRole: "member", Status: authdomain.AccountActive, Identity: &authdomain.ExternalIdentity{Issuer: "https://issuer.example", Subject: "declared"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	orphan := func(email string) {
		t.Helper()
		f.exec(t, `INSERT INTO principals (email) VALUES ($1)`, email)
	}
	age := func() {
		t.Helper()
		f.exec(t, `UPDATE principals SET updated_at = '2020-01-01' WHERE platform_role IS NULL`)
	}
	survivors := func(path string) {
		t.Helper()
		if got := f.count(t, `SELECT count(*) FROM principals WHERE email LIKE 'orphan%'`); got != 0 {
			t.Fatalf("%s left %d orphans", path, got)
		}
		if got := f.count(t, `SELECT count(*) FROM users WHERE id = $1 AND principal_id IS NOT NULL`, declared.ID); got != 1 {
			t.Fatalf("%s detached the declared account", path)
		}
		if got := f.count(t, `SELECT count(*) FROM users WHERE principal_id = $1`, linked.ID); got != 1 {
			t.Fatalf("%s detached the linked account", path)
		}
		if got := f.count(t, `SELECT count(*) FROM external_identities WHERE principal_id = $1`, linked.ID); got != 1 {
			t.Fatalf("%s removed the linked identity", path)
		}
	}
	orphan("orphan-a@restricted.test")
	age()
	now := time.Now()
	if err := NewAccessEmailStore(f.app).Purge(ctx, now, now); err != nil {
		t.Fatalf("access data purge: %v", err)
	}
	survivors("the access email worker")

	orphan("orphan-b@restricted.test")
	age()
	webhook := restrictedPool(t, f.databaseURL, "console_webhook")
	cutoff := now.Add(-time.Second)
	if _, err := webhook.Exec(ctx, `SELECT maintain_webhook_history($1, $2, $3, $4)`, cutoff, cutoff, now, cutoff); err != nil {
		t.Fatalf("webhook maintenance: %v", err)
	}
	survivors("the webhook worker")
}

// Under forced row security the fold still sees a suspended account, and a
// principal held by a platform role alone survives the workers' purge.
func TestRestrictedOwnerPlatformRoleAssignments(t *testing.T) {
	f := newRestrictedFixture(t)
	ctx := t.Context()
	const email = "suspended@restricted.test"
	tenant := f.tenant(t, "suspended", "owner@restricted.test")
	provisioner := NewUserStore(restrictedPool(t, f.databaseURL, "console_provisioner"))
	account, err := provisioner.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenant, UserID: "95000000-0000-4000-8000-000000000011", Email: email, TenantRole: "member", Status: authdomain.AccountSuspended}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.users.SyncConfiguredAdmins(ctx, []string{email}, time.Now()); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE users SET principal_id = (SELECT id FROM principals WHERE email = $1) WHERE id = $2`, email, account.ID)
	known, _, err := f.users.ResolvePrincipal(ctx, restrictedClaims("known", "known@restricted.test"), authdomain.PlatformSources{IdP: authdomain.PlatformOperator}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.users.ResolvePrincipal(ctx, restrictedClaims("known", email), authdomain.PlatformSources{}, true, time.Now()); !errors.Is(err, authdomain.ErrAlreadyExists) {
		t.Fatalf("a principal with a suspended account was folded: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE id = $1 AND principal_id IS NOT NULL`, account.ID); got != 1 {
		t.Fatal("the refused fold detached the suspended account")
	}

	f.exec(t, `INSERT INTO principals (email) VALUES ('console-only@restricted.test'), ('orphan-c@restricted.test')`)
	f.exec(t, `INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_by, granted_at) SELECT id, 'console', 'operator:platform', $1::uuid, now() FROM principals WHERE email = 'console-only@restricted.test'`, known.ID)
	f.exec(t, `UPDATE principals SET updated_at = '2020-01-01' WHERE platform_role IS NULL`)
	now := time.Now()
	if err := NewAccessEmailStore(f.app).Purge(ctx, now, now); err != nil {
		t.Fatalf("access data purge: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM principals WHERE email = 'orphan-c@restricted.test'`); got != 0 {
		t.Fatal("the unassigned control survived")
	}
	if got := f.count(t, `SELECT count(*) FROM principals WHERE email = 'console-only@restricted.test'`); got != 1 {
		t.Fatal("a console grant did not keep its principal")
	}
}

// What the defect left behind repairs itself: the account keeps its address, so the
// person's next verified sign-in finds it again.
func TestRestrictedOwnerReattachesAnAccountTheDefectDetached(t *testing.T) {
	f := newRestrictedFixture(t)
	ctx := t.Context()
	const email = "detached@restricted.test"
	tenantID := f.tenant(t, "detached", email)
	before, _, err := f.users.ResolvePrincipal(ctx, restrictedClaims("detached", email), authdomain.PlatformSources{}, false, time.Now())
	if err != nil {
		t.Fatalf("sign-in refused: %v", err)
	}
	f.exec(t, `UPDATE users SET first_login_at = '2024-01-01' WHERE tenant_id = $1`, tenantID)
	f.exec(t, `DELETE FROM principals WHERE id = $1`, before.ID)
	if got := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND principal_id IS NULL`, tenantID); got != 1 {
		t.Fatalf("detached accounts=%d", got)
	}
	after, accesses, err := f.users.ResolvePrincipal(ctx, restrictedClaims("detached", email), authdomain.PlatformSources{}, false, time.Now())
	if err != nil || len(accesses) != 1 || accesses[0].TenantID != tenantID {
		t.Fatalf("accesses=%+v %v", accesses, err)
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE principal_id = $1 AND first_login_at = '2024-01-01'`, after.ID); got != 1 {
		t.Fatalf("reattached accounts keeping their history=%d", got)
	}
}

// Provisioning publishes, and the lifecycle purges, under the same owner.
// Creation writes the record and the contacts through the same functions and policies.
func TestRestrictedOwnerCreatesATenantWithItsContacts(t *testing.T) {
	f := newRestrictedFixture(t)
	created, err := f.store.CreateTenant(t.Context(), f.admin, platformdomain.CreateTenant{
		Slug: "contacts", Name: "Contacts", OwnerEmail: "owner@contacts.test",
		Record:   platformdomain.Record{LegalName: "Contacts SAS", Country: "FR", ExternalReference: "CRM-2"},
		Contacts: []platformdomain.NewContact{{Email: "tech@contacts.test", Functions: []string{platformdomain.ContactTechnical}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM tenant_profiles WHERE tenant_id = $1 AND legal_name = 'Contacts SAS' AND external_reference = 'CRM-2'`, created.ID); got != 1 {
		t.Fatalf("records=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1`, created.ID); got != 2 {
		t.Fatalf("accounts=%d", got)
	}
}

func TestRestrictedOwnerProvisioningAndLifecycle(t *testing.T) {
	f := newRestrictedFixture(t)
	ctx := t.Context()
	tenantID := f.tenant(t, "lifecycle", "owner@restricted.test")
	const memberID = "95000000-0000-4000-8000-000000000002"
	provisioner := restrictedPool(t, f.databaseURL, "console_provisioner")
	if _, err := NewUserStore(provisioner).EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: memberID, Email: "member@restricted.test", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND event_type = 'member.created.v1' AND resource_key->>'member_id' = $2`, tenantID, memberID); got != 1 {
		t.Fatalf("published member facts=%d", got)
	}
	life, worker := NewLifecycleStore(provisioner), NewLifecycleStore(restrictedPool(t, f.databaseURL, "console_webhook"))
	purge := func(kind, id string) {
		t.Helper()
		deletion, err := life.ScheduleDeletion(ctx, journalActor, kind, tenantID, id, nil, time.Hour)
		if err != nil {
			t.Fatalf("schedule %s deletion: %v", kind, err)
		}
		if _, err := life.ConfirmExport(ctx, journalActor, kind, tenantID, id, &tenantdomain.WriteCondition{UpdatedAtMicros: []int64{deletion.DeletedAt.UnixMicro()}}, strings.Repeat("c", 64)); err != nil {
			t.Fatalf("confirm %s export: %v", kind, err)
		}
		f.exec(t, `UPDATE resource_deletions SET deleted_at = clock_timestamp() - interval '2 hours', purge_after = clock_timestamp() - interval '1 hour' WHERE resource_id = $1`, id)
		if purged, _, err := worker.PurgeDue(ctx); err != nil || purged != 1 {
			t.Fatalf("purged %s=%d %v", kind, purged, err)
		}
	}
	purge("member", memberID)
	if got := f.count(t, `SELECT count(*) FROM users WHERE id = $1`, memberID); got != 0 {
		t.Fatalf("members left=%d", got)
	}
	purge("tenant", tenantID)
	for _, table := range []string{"tenants", "users", "tenant_profiles"} {
		column := "tenant_id"
		if table == "tenants" {
			column = "id"
		}
		if got := f.count(t, `SELECT count(*) FROM `+table+` WHERE `+column+` = $1`, tenantID); got != 0 {
			t.Fatalf("%s rows left=%d", table, got)
		}
	}
}

// The exception belongs to the owner, for reading and attaching only. Every role that
// serves traffic stays bound to its tenant.
func TestRestrictedOwnerExceptionStaysWithTheOwner(t *testing.T) {
	f := newRestrictedFixture(t)
	ctx := t.Context()
	first, second := f.tenant(t, "isolated-a", "owner@a.test"), f.tenant(t, "isolated-b", "owner@b.test")
	if got := f.count(t, `
		SELECT count(*) FROM pg_policy
		WHERE polrelid = 'users'::regclass AND polname IN ('users_owner_read', 'users_owner_attach')
		  AND polroles = ARRAY[(SELECT oid FROM pg_roles WHERE rolname = 'console')]::oid[]`); got != 2 {
		t.Fatalf("owner policies=%d", got)
	}
	for _, role := range []string{"console_app", "console_provisioner", "console_webhook"} {
		pool := restrictedPool(t, f.databaseURL, role)
		var visible int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&visible)
		if err != nil && !pgCode(err, "42501") {
			t.Fatalf("%s: %v", role, err)
		}
		if visible != 0 {
			t.Fatalf("%s sees %d accounts without a scope", role, visible)
		}
	}
	err := withTenant(ctx, f.app, first, func(tx pgx.Tx) error {
		var visible int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM users WHERE tenant_id = $1`, second).Scan(&visible); err != nil {
			return err
		}
		if visible != 0 {
			t.Errorf("console_app scoped to one tenant sees %d accounts of another", visible)
		}
		tag, err := tx.Exec(ctx, `UPDATE users SET display_name = 'Stolen' WHERE tenant_id = $1`, second)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 0 {
			t.Errorf("console_app wrote %d accounts of another tenant", tag.RowsAffected())
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inserting and deleting stay under the tenant's scope, even for the owner.
	result, err := f.owner.Exec(`DELETE FROM users WHERE tenant_id = $1`, first)
	if err != nil {
		t.Fatal(err)
	}
	if deleted, _ := result.RowsAffected(); deleted != 0 {
		t.Fatalf("the owner deleted %d accounts without a scope", deleted)
	}
	if _, err := f.owner.Exec(`INSERT INTO users (tenant_id, email) VALUES ($1, 'forged@a.test')`, first); !pgCode(err, "42501") {
		t.Fatalf("an owner insert without a scope: %v", err)
	}
}

// Without the exception this harness sees the defect, so its passing means something.
func TestRestrictedOwnerNegativeControl(t *testing.T) {
	f := newRestrictedFixture(t)
	const email = "control@restricted.test"
	f.tenant(t, "control", email)
	principal, _, err := f.users.ResolvePrincipal(t.Context(), restrictedClaims("control", email), authdomain.PlatformSources{}, false, time.Now())
	if err != nil {
		t.Fatalf("sign-in refused: %v", err)
	}
	listed := func(tx *sql.Tx) int {
		t.Helper()
		if _, err := tx.Exec(`SET LOCAL ROLE console_app`); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := tx.QueryRow(`SELECT count(*) FROM list_active_principal_tenants($1)`, principal.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	with, err := f.super.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = with.Rollback() }()
	if got := listed(with); got != 1 {
		t.Fatalf("with the exception, listed=%d", got)
	}
	if err := with.Rollback(); err != nil {
		t.Fatal(err)
	}
	without, err := f.super.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = without.Rollback() }()
	for _, policy := range []string{"users_owner_read", "users_owner_attach"} {
		if _, err := without.Exec(`DROP POLICY ` + policy + ` ON users`); err != nil {
			t.Fatal(err)
		}
	}
	if got := listed(without); got != 0 {
		t.Fatalf("negative control: without the exception, listed=%d, so this harness proves nothing", got)
	}
}

func TestRestrictedOwnerMigrationRollsBack(t *testing.T) {
	f := newRestrictedFixture(t)
	const email = "rollback@restricted.test"
	f.tenant(t, "rollback", email)
	engine, db, err := newMigrationEngine(t.Context(), f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	policies := `SELECT count(*) FROM pg_policy WHERE polrelid = 'users'::regclass AND polname IN ('users_owner_read', 'users_owner_attach')`
	migrateToVersion(t, engine, 24)
	if got := f.count(t, policies); got != 0 {
		t.Fatalf("policies left=%d", got)
	}
	if err := engine.Up(); err != nil {
		t.Fatalf("apply 000025 and later: %v", err)
	}
	if got := f.count(t, policies); got != 2 {
		t.Fatalf("policies=%d", got)
	}
	if _, accesses, err := f.users.ResolvePrincipal(t.Context(), restrictedClaims("rollback", email), authdomain.PlatformSources{}, false, time.Now()); err != nil || len(accesses) != 1 {
		t.Fatalf("accesses=%+v %v", accesses, err)
	}
}

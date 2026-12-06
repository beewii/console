//go:build integration

package persistence

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/jackc/pgx/v5/pgconn"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	"github.com/beewii/console/internal/core/tenancy/domain"
)

func grantsOf(t *testing.T, f platformStoreFixture, principalID string) map[string]string {
	t.Helper()
	// Read through jsonb, so it also runs on a schema before custom roles.
	rows, err := f.owner.Query(`SELECT a.source, COALESCE(to_jsonb(a)->>'builtin_role', 'custom:' || (to_jsonb(a)->>'custom_role_id')) FROM platform_role_assignments a WHERE a.principal_id = $1`, principalID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	grants := map[string]string{}
	for rows.Next() {
		var source, role string
		if err := rows.Scan(&source, &role); err != nil {
			t.Fatal(err)
		}
		grants[source] = role
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return grants
}

func memberEvents(t *testing.T, f platformStoreFixture, principalID, action string) int {
	t.Helper()
	var count int
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_events WHERE subject_type = 'platform_member' AND subject_id = $1 AND action = $2`, principalID, action).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func legacyRole(t *testing.T, f platformStoreFixture, principalID string) string {
	t.Helper()
	var role *string
	if err := f.owner.QueryRow(`SELECT platform_role FROM principals WHERE id = $1`, principalID).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if role == nil {
		return ""
	}
	return *role
}

func memberClaims(subject, email string) authdomain.Claims {
	return authdomain.Claims{Issuer: "https://issuer.example", Subject: subject, Email: email, EmailVerified: true}
}

// Migration 000031 copies every administrator as an identity provider grant,
// and its down migration keeps them administrators.
func TestPlatformRoleAssignmentsMigration(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := context.Background()
	engine, _, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := engine.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			t.Errorf("restore migrations: %v", err)
		}
		_, _ = engine.Close()
	})
	// The legacy column exists up to version 34.
	if err := migrateTestTo(engine, 34); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO principals (email) VALUES ('member@example.com')`); err != nil {
		t.Fatal(err)
	}
	var memberID string
	if err := f.owner.QueryRow(`SELECT id FROM principals WHERE email = 'member@example.com'`).Scan(&memberID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ($1, 'console', 'operator:platform', now())`, memberID); err != nil {
		t.Fatal(err)
	}
	// An administrator by a console grant alone has no legacy role yet.
	var consoleAdminID string
	if err := f.owner.QueryRow(`INSERT INTO principals (email) VALUES ('console-admin@example.com') RETURNING id`).Scan(&consoleAdminID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ($1, 'console', 'admin:platform', now())`, consoleAdminID); err != nil {
		t.Fatal(err)
	}
	if got := legacyRole(t, f, consoleAdminID); got != "" {
		t.Fatalf("fixture legacy role=%q", got)
	}
	if err := migrateTestTo(engine, 30); err != nil {
		t.Fatal(err)
	}
	if got := legacyRole(t, f, f.actor.ID); got != "admin:platform" {
		t.Fatalf("down: administrator role=%q", got)
	}
	if got := legacyRole(t, f, memberID); got != "" {
		t.Fatalf("down: an operator became %q", got)
	}
	if got := legacyRole(t, f, consoleAdminID); got != "admin:platform" {
		t.Fatalf("down: a console administrator became %q", got)
	}
	var table *string
	if err := f.owner.QueryRow(`SELECT to_regclass('public.platform_role_assignments')::text`).Scan(&table); err != nil || table != nil {
		t.Fatalf("down: table=%v err=%v", table, err)
	}
	if err := engine.Steps(1); err != nil {
		t.Fatal(err)
	}
	if got := grantsOf(t, f, f.actor.ID); len(got) != 1 || got["idp"] != "admin:platform" {
		t.Fatalf("up: administrator grants=%v", got)
	}
	if got := grantsOf(t, f, memberID); len(got) != 0 {
		t.Fatalf("up: member grants=%v", got)
	}
	if legacyRole(t, f, f.actor.ID) != "admin:platform" {
		t.Fatal("up changed the legacy column")
	}
	for _, statement := range []string{
		`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ('` + memberID + `', 'config', 'operator:platform', now())`,
		`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ('` + memberID + `', 'team', 'admin:platform', now())`,
		`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ('` + memberID + `', 'console', 'owner:platform', now())`,
		`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ('` + f.actor.ID + `', 'idp', 'operator:platform', now())`,
	} {
		if _, err := f.owner.Exec(statement); err == nil {
			t.Fatalf("accepted %s", statement)
		}
	}
}

// A sign-in rewrites the identity provider grant and never a console grant.
func TestSignInKeepsConsoleGrants(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	claims := memberClaims("operator", "operator@example.com")
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{}, true, time.Now()); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("a principal without role or account was admitted: %v", err)
	}
	principal, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{IdP: authdomain.PlatformAdmin}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_by, granted_at) VALUES ($1, 'console', 'operator:platform', $2, now())`, principal.ID, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	resolved, accesses, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{}, true, time.Now())
	if err != nil {
		t.Fatalf("a console operator without account was refused in standalone mode: %v", err)
	}
	if len(accesses) != 0 || !slices.Equal(resolved.PlatformRoles, []string{authdomain.PlatformOperator}) {
		t.Fatalf("roles=%v accesses=%v", resolved.PlatformRoles, accesses)
	}
	if got := grantsOf(t, f, principal.ID); len(got) != 1 || got["console"] != authdomain.PlatformOperator {
		t.Fatalf("grants=%v", got)
	}
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{}, false, time.Now()); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("a principal without account was admitted outside standalone mode: %v", err)
	}
	if memberEvents(t, f, principal.ID, "platform_member.idp_granted") != 1 || memberEvents(t, f, principal.ID, "platform_member.idp_revoked") != 1 {
		t.Fatal("identity provider transitions not audited once each")
	}
}

// A refused sign-in still commits the identity provider revocation, which a
// session opened earlier sees on its next request.
func TestRefusedSignInCommitsIdentityProviderRevocation(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	claims := memberClaims("platform-admin", "platform@example.com")
	sessions := NewSessionStore(f.store.pool)
	token := []byte("revoked-admin-session-token")
	now := time.Now()
	if err := sessions.RotateForHost(ctx, f.actor.ID, "app.localhost", "", "oidc", token, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	identity, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", "", token, now)
	if err != nil || !slices.Equal(identity.PlatformRoles, []string{authdomain.PlatformAdmin}) {
		t.Fatalf("identity=%+v err=%v", identity, err)
	}
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{}, true, now); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("revoked administrator without account admitted: %v", err)
	}
	if got := grantsOf(t, f, f.actor.ID); len(got) != 0 {
		t.Fatalf("grants=%v", got)
	}
	identity, err = sessions.IdentityByHostTokenHash(ctx, "app.localhost", "", token, now)
	if err != nil || len(identity.PlatformRoles) != 0 {
		t.Fatalf("existing session kept %v (err=%v)", identity.PlatformRoles, err)
	}
	if memberEvents(t, f, f.actor.ID, "platform_member.idp_revoked") != 1 {
		t.Fatal("revocation not audited")
	}
	// A role change is a revocation, then a grant.
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{IdP: authdomain.PlatformOperator}, true, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{IdP: authdomain.PlatformAdmin}, true, now); err != nil {
		t.Fatal(err)
	}
	if got := grantsOf(t, f, f.actor.ID); got["idp"] != authdomain.PlatformAdmin {
		t.Fatalf("grants=%v", got)
	}
	if memberEvents(t, f, f.actor.ID, "platform_member.idp_revoked") != 2 || memberEvents(t, f, f.actor.ID, "platform_member.idp_granted") != 2 {
		t.Fatal("role change not audited as a revocation and a grant")
	}
}

// The configured list reaches a principal at sign-in and at startup, with one
// event per real change and a stable grant time.
func TestConfiguredAdminsAtSignInAndStartup(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	claims := memberClaims("configured", "configured@example.com")
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{IdP: authdomain.PlatformOperator}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	principal, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{Config: true, IdP: authdomain.PlatformOperator}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(principal.PlatformRoles, []string{authdomain.PlatformAdmin, authdomain.PlatformOperator}) {
		t.Fatalf("roles=%v", principal.PlatformRoles)
	}
	var granted time.Time
	if err := f.owner.QueryRow(`SELECT granted_at FROM platform_role_assignments WHERE principal_id = $1 AND source = 'config'`, principal.ID).Scan(&granted); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{Config: true, IdP: authdomain.PlatformOperator}, true, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"configured@example.com"}, time.Now().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var again time.Time
	if err := f.owner.QueryRow(`SELECT granted_at FROM platform_role_assignments WHERE principal_id = $1 AND source = 'config'`, principal.ID).Scan(&again); err != nil {
		t.Fatal(err)
	}
	if !again.Equal(granted) || memberEvents(t, f, principal.ID, "platform_member.configured") != 1 {
		t.Fatalf("an unchanged grant was rewritten: %v then %v", granted, again)
	}
	// An unverified address is no information about the list.
	unverified := claims
	unverified.EmailVerified = false
	if _, _, err := f.userStore.ResolvePrincipal(ctx, unverified, authdomain.PlatformSources{IdP: authdomain.PlatformOperator}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := grantsOf(t, f, principal.ID); got["config"] != authdomain.PlatformAdmin || memberEvents(t, f, principal.ID, "platform_member.unconfigured") != 0 {
		t.Fatalf("an unverified sign-in changed the config grant: %v", got)
	}
	// The address leaves the list: startup drops the grant, the claim stays.
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"other@example.com"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := grantsOf(t, f, principal.ID); len(got) != 1 || got["idp"] != authdomain.PlatformOperator {
		t.Fatalf("grants=%v", got)
	}
	if memberEvents(t, f, principal.ID, "platform_member.unconfigured") != 1 {
		t.Fatal("removal not applied or not audited")
	}
	// And back at sign-in alone, then out at sign-in alone.
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{Config: true}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := grantsOf(t, f, principal.ID); len(got) != 1 || got["config"] != authdomain.PlatformAdmin {
		t.Fatalf("grants=%v", got)
	}
	if _, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{}, true, time.Now()); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("unconfigured principal admitted: %v", err)
	}
	if got := grantsOf(t, f, principal.ID); len(got) != 0 {
		t.Fatalf("grants=%v", got)
	}
	// An empty list removes every config grant.
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"configured@example.com"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.userStore.SyncConfiguredAdmins(ctx, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	var configRows int
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_role_assignments WHERE source = 'config'`).Scan(&configRows); err != nil || configRows != 0 {
		t.Fatalf("config rows=%d err=%v", configRows, err)
	}
	var withEmail int
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_events WHERE subject_type = 'platform_member' AND subject_id LIKE '%@%'`).Scan(&withEmail); err != nil || withEmail != 0 {
		t.Fatalf("events naming an address=%d err=%v", withEmail, err)
	}
}

// Replicas starting together create one pending principal and one grant.
func TestConcurrentStartupSynchronization(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	emails := []string{"pending@example.com", "platform@example.com"}
	var wait sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wait.Go(func() { errs <- f.userStore.SyncConfiguredAdmins(ctx, emails, time.Now()) })
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var principals, configured int
	if err := f.owner.QueryRow(`SELECT count(*) FROM principals WHERE email = 'pending@example.com'`).Scan(&principals); err != nil {
		t.Fatal(err)
	}
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_events WHERE action = 'platform_member.configured' AND actor_principal_id IS NULL`).Scan(&configured); err != nil {
		t.Fatal(err)
	}
	if principals != 1 || configured != 2 {
		t.Fatalf("pending principals=%d configured events=%d", principals, configured)
	}
	if got := grantsOf(t, f, f.actor.ID); got["config"] != authdomain.PlatformAdmin || got["idp"] != authdomain.PlatformAdmin {
		t.Fatalf("existing administrator grants=%v", got)
	}
}

// A pending principal is linked by a verified address only, and keeps its ID.
func TestPendingPrincipalLinkedByVerifiedEmailOnly(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"pending@example.com"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var pendingID string
	if err := f.owner.QueryRow(`SELECT id FROM principals WHERE email = 'pending@example.com'`).Scan(&pendingID); err != nil {
		t.Fatal(err)
	}
	unverified := memberClaims("pending", "Pending@Example.com")
	unverified.EmailVerified = false
	if _, _, err := f.userStore.ResolvePrincipal(ctx, unverified, authdomain.PlatformSources{}, true, time.Now()); !errors.Is(err, authdomain.ErrNotFound) {
		t.Fatalf("unverified address linked: %v", err)
	}
	var identities int
	if err := f.owner.QueryRow(`SELECT count(*) FROM external_identities WHERE principal_id = $1`, pendingID).Scan(&identities); err != nil || identities != 0 {
		t.Fatalf("identities=%d err=%v", identities, err)
	}
	principal, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("pending", "Pending@Example.com"), authdomain.PlatformSources{Config: true}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if principal.ID != pendingID || !slices.Equal(principal.PlatformRoles, []string{authdomain.PlatformAdmin}) {
		t.Fatalf("principal=%+v, want pending %s", principal, pendingID)
	}
	if memberEvents(t, f, pendingID, "platform_member.configured") != 1 {
		t.Fatal("linking re-audited the grant")
	}
}

// A provider identity whose verified address now belongs to a pending
// principal takes it, with its grants; any other holder keeps it.
func TestFoldPendingPrincipal(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	known, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("known", "old@example.com"), authdomain.PlatformSources{IdP: authdomain.PlatformOperator}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"new@example.com"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	var pendingID string
	if err := f.owner.QueryRow(`SELECT id FROM principals WHERE email = 'new@example.com'`).Scan(&pendingID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_by, granted_at) VALUES ($1, 'console', 'operator:platform', $2, '2026-01-01')`, pendingID, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	folded, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("known", "new@example.com"), authdomain.PlatformSources{Config: true, IdP: authdomain.PlatformOperator}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if folded.ID != known.ID || folded.Email != "new@example.com" {
		t.Fatalf("folded=%+v, want %s", folded, known.ID)
	}
	var pending int
	if err := f.owner.QueryRow(`SELECT count(*) FROM principals WHERE id = $1`, pendingID).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending principal kept: %d %v", pending, err)
	}
	grants := grantsOf(t, f, known.ID)
	if len(grants) != 3 || grants["console"] != authdomain.PlatformOperator || grants["config"] != authdomain.PlatformAdmin {
		t.Fatalf("grants=%v", grants)
	}
	var grantedBy string
	if err := f.owner.QueryRow(`SELECT granted_by FROM platform_role_assignments WHERE principal_id = $1 AND source = 'console'`, known.ID).Scan(&grantedBy); err != nil || grantedBy != f.actor.ID {
		t.Fatalf("console grant lost its grantor: %q %v", grantedBy, err)
	}
	var foldedBy string
	if err := f.owner.QueryRow(`SELECT actor_principal_id FROM platform_events WHERE action = 'platform_member.folded' AND subject_id = $1`, pendingID).Scan(&foldedBy); err != nil || foldedBy != known.ID {
		t.Fatalf("fold audit actor=%q err=%v", foldedBy, err)
	}

	// An established principal keeps its address. The refused sign-in still
	// commits its provider revocation, which an open session sees, and grants
	// nothing from the address it could not take.
	intruder, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("intruder", "intruder@example.com"), authdomain.PlatformSources{IdP: authdomain.PlatformOperator}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sessions := NewSessionStore(f.store.pool)
	token := []byte("intruder-session-token-for-fold")
	now := time.Now()
	if err := sessions.RotateForHost(ctx, intruder.ID, "app.localhost", "", "oidc", token, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("intruder", "new@example.com"), authdomain.PlatformSources{Config: true}, true, now); !errors.Is(err, authdomain.ErrAlreadyExists) {
		t.Fatalf("an established principal was folded: %v", err)
	}
	if got := grantsOf(t, f, intruder.ID); len(got) != 0 {
		t.Fatalf("refused sign-in left grants=%v", got)
	}
	if identity, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", "", token, now); err != nil || len(identity.PlatformRoles) != 0 {
		t.Fatalf("session kept %v after a refused sign-in (err=%v)", identity.PlatformRoles, err)
	}
	var intruderEmail string
	if err := f.owner.QueryRow(`SELECT email FROM principals WHERE id = $1`, intruder.ID).Scan(&intruderEmail); err != nil || intruderEmail != "intruder@example.com" {
		t.Fatalf("refused sign-in changed the address to %q (err=%v)", intruderEmail, err)
	}
	// Two console grants are a conflict.
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"second@example.com"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) SELECT id, 'console', 'admin:platform', now() FROM principals WHERE email = 'second@example.com'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("known", "second@example.com"), authdomain.PlatformSources{}, true, time.Now()); !errors.Is(err, authdomain.ErrAlreadyExists) {
		t.Fatalf("conflicting console grants folded: %v", err)
	}
	if got := grantsOf(t, f, known.ID); got["console"] != authdomain.PlatformOperator {
		t.Fatalf("refused fold changed grants: %v", got)
	}
}

// A platform role keeps a principal without account from the orphan purge.
func TestOrphanPurgeKeepsAssignedPrincipals(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	app := journalPool(t, f, "console_app")
	for _, statement := range []string{
		`INSERT INTO principals (email) VALUES ('config@example.com'), ('idp@example.com'), ('console@example.com'), ('control@example.com')`,
		`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) SELECT id, 'config', 'admin:platform', now() FROM principals WHERE email = 'config@example.com'`,
		`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) SELECT id, 'idp', 'operator:platform', now() FROM principals WHERE email = 'idp@example.com'`,
		`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) SELECT id, 'console', 'operator:platform', now() FROM principals WHERE email = 'console@example.com'`,
		`UPDATE principals SET updated_at = '2020-01-01' WHERE email LIKE '%@example.com' AND email <> 'platform@example.com'`,
	} {
		if _, err := f.owner.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	purge := func() []string {
		t.Helper()
		if _, err := app.Exec(ctx, `SELECT delete_orphan_principals($1)`, time.Now()); err != nil {
			t.Fatal(err)
		}
		rows, err := f.owner.Query(`SELECT email FROM principals WHERE email IN ('config@example.com', 'idp@example.com', 'console@example.com', 'control@example.com') ORDER BY email`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var kept []string
		for rows.Next() {
			var email string
			if err := rows.Scan(&email); err != nil {
				t.Fatal(err)
			}
			kept = append(kept, email)
		}
		return kept
	}
	if got := purge(); !slices.Equal(got, []string{"config@example.com", "console@example.com", "idp@example.com"}) {
		t.Fatalf("kept=%v", got)
	}
	if _, err := f.owner.Exec(`DELETE FROM platform_role_assignments WHERE principal_id IN (SELECT id FROM principals WHERE email LIKE '%@example.com' AND email <> 'platform@example.com')`); err != nil {
		t.Fatal(err)
	}
	if got := purge(); len(got) != 0 {
		t.Fatalf("kept without assignment=%v", got)
	}
}

// Detach needs an administrator who has signed in: a configured address that
// never signed in, or a signed-in operator, is not one.
func TestDetachNeedsASignedInAdministrator(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	owner := journalPool(t, f, "console")
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"pending@example.com"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	operator, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("operator", "operator@example.com"), authdomain.PlatformSources{IdP: authdomain.PlatformOperator}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.userStore.RecordPrincipalSignIn(ctx, operator.ID, "https://issuer.example", "operator", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `INSERT INTO webhook_subscriptions(id,url,status,secrets,last_sequence) VALUES(gen_random_uuid(),'https://receiver.test','active',ARRAY['private'],0)`); err != nil {
		t.Fatal(err)
	}
	if err := DetachWebhooks(ctx, owner); err == nil || !strings.Contains(err.Error(), "who has signed in") {
		t.Fatalf("detach without a signed-in administrator: %v", err)
	}
	var subscriptions int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM webhook_subscriptions`).Scan(&subscriptions); err != nil || subscriptions != 1 {
		t.Fatalf("refused detach removed subscriptions: %d %v", subscriptions, err)
	}
	if err := f.userStore.RecordPrincipalSignIn(ctx, f.actor.ID, "https://issuer.example", "platform-admin", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := DetachWebhooks(ctx, owner); err != nil {
		t.Fatal(err)
	}
}

// The session reads the assignments on every request, also after a tenant is
// selected.
func TestSessionReadsAssignmentsOnEveryRequest(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	provisioner := journalPool(t, f, "console_provisioner")
	const tenantID = "96000000-0000-0000-0000-000000000001"
	if _, err := NewTenancyStore(provisioner).EnsureTenant(ctx, journalActor, domain.Tenant{ID: tenantID, Slug: "roles", Name: "Roles", Status: domain.StatusActive}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := NewUserStore(provisioner).EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{TenantID: tenantID, UserID: "96000000-0000-0000-0000-000000000002", Email: "member@example.com", TenantRole: "member", Status: authdomain.AccountActive}, nil); err != nil {
		t.Fatal(err)
	}
	member, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("member", "member@example.com"), authdomain.PlatformSources{}, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sessions := NewSessionStore(f.store.pool)
	token := []byte("member-session-token-for-roles")
	now := time.Now()
	if err := sessions.RotateForHost(ctx, member.ID, "app.localhost", tenantID, "oidc", token, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	roles := func() []string {
		t.Helper()
		identity, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", "", token, now)
		if err != nil {
			t.Fatal(err)
		}
		selected, err := sessions.SelectTenant(ctx, "app.localhost", token, tenantID, now)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(identity.PlatformRoles, selected.PlatformRoles) || !maps.EqualFunc(identity.PlatformRoleGrants, selected.PlatformRoleGrants, slices.Equal) {
			t.Fatalf("session=%v %v selected=%v %v", identity.PlatformRoles, identity.PlatformRoleGrants, selected.PlatformRoles, selected.PlatformRoleGrants)
		}
		for ref := range identity.PlatformRoleGrants {
			if !slices.Contains(identity.PlatformRoles, ref) {
				t.Fatalf("grants of a role not held: %v", identity.PlatformRoleGrants)
			}
		}
		return identity.PlatformRoles
	}
	if got := roles(); len(got) != 0 {
		t.Fatalf("roles=%v", got)
	}
	const customRole = "96000000-0000-0000-0000-000000000003"
	if _, err := f.owner.Exec(`INSERT INTO access_roles (id, scope, name) VALUES ($1, 'platform', 'Readers')`, customRole); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		statement string
		want      []string
	}{
		{`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ($1, 'console', 'admin:platform', now())`, []string{authdomain.PlatformAdmin}},
		{`UPDATE platform_role_assignments SET builtin_role = 'operator:platform' WHERE principal_id = $1`, []string{authdomain.PlatformOperator}},
		{`UPDATE platform_role_assignments SET builtin_role = NULL, custom_role_id = '` + customRole + `' WHERE principal_id = $1`, []string{"custom:" + customRole}},
		{`INSERT INTO access_role_permissions (role_id, permission) SELECT custom_role_id, 'team.read' FROM platform_role_assignments WHERE principal_id = $1`, []string{"custom:" + customRole}},
		{`DELETE FROM platform_role_assignments WHERE principal_id = $1`, nil},
	} {
		if _, err := f.owner.Exec(step.statement, member.ID); err != nil {
			t.Fatal(err)
		}
		if got := roles(); !slices.Equal(got, step.want) {
			t.Fatalf("after %q roles=%v, want %v", step.statement, got, step.want)
		}
	}
}

// A configured administrator whose sign-in is refused, because another
// principal keeps the address the provider returned, keeps the config grant
// that startup gives by the stored address: no flip, no audit.
func TestRefusedSignInKeepsTheConfigGrantOfTheStoredAddress(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	claims := memberClaims("configured", "configured@example.com")
	configured, _, err := f.userStore.ResolvePrincipal(ctx, claims, authdomain.PlatformSources{Config: true}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	sessions := NewSessionStore(f.store.pool)
	token := []byte("configured-session-token-refused")
	now := time.Now()
	if err := sessions.RotateForHost(ctx, configured.ID, "app.localhost", "", "oidc", token, nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	moved := memberClaims("configured", "platform@example.com")
	if _, _, err := f.userStore.ResolvePrincipal(ctx, moved, authdomain.PlatformSources{}, true, now); !errors.Is(err, authdomain.ErrAlreadyExists) {
		t.Fatalf("sign-in with an address another principal keeps: %v", err)
	}
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"configured@example.com"}, now); err != nil {
		t.Fatal(err)
	}
	if got := grantsOf(t, f, configured.ID); len(got) != 1 || got["config"] != authdomain.PlatformAdmin {
		t.Fatalf("grants=%v", got)
	}
	if memberEvents(t, f, configured.ID, "platform_member.unconfigured") != 0 || memberEvents(t, f, configured.ID, "platform_member.configured") != 1 {
		t.Fatal("the config grant flipped")
	}
	if identity, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", "", token, now); err != nil || !slices.Equal(identity.PlatformRoles, []string{authdomain.PlatformAdmin}) {
		t.Fatalf("session roles=%v err=%v", identity.PlatformRoles, err)
	}
}

// A purge running while a sign-in gives an aged principal its first
// operator grant skips that principal, whatever its stamp and the cutoff, and
// still deletes it once nothing holds it.
func TestOrphanPurgeSkipsAPrincipalBeingGranted(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	app := journalPool(t, f, "console_app")
	var principalID string
	if err := f.owner.QueryRow(`INSERT INTO principals (email, updated_at) VALUES ('first-grant@example.com', '2020-01-01') RETURNING id`).Scan(&principalID); err != nil {
		t.Fatal(err)
	}
	// A cutoff later than any stamp: only the lock protects the principal.
	cutoff := time.Now().Add(time.Hour)
	// A purge that blocked would wait on this test's own transaction, which
	// PostgreSQL cannot see as a deadlock: fail it on a deadline instead.
	purge := func() {
		t.Helper()
		deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := app.Exec(deadline, `SELECT delete_orphan_principals($1)`, cutoff); err != nil {
			t.Fatalf("purge: %v", err)
		}
	}
	tx, err := app.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT 1 FROM principals WHERE id = $1 FOR UPDATE`, principalID); err != nil {
		t.Fatal(err)
	}
	purge()
	now := time.Now().Add(-2 * time.Hour)
	if err := setPlatformGrant(ctx, tx, principalID, sourceIdP, authdomain.PlatformOperator, principalID, now); err != nil {
		t.Fatal(err)
	}
	// Started after the stamp, before the commit.
	purge()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := grantsOf(t, f, principalID); got["idp"] != authdomain.PlatformOperator {
		t.Fatalf("the purge deleted a principal being granted: grants=%v", got)
	}
	purge()
	if got := grantsOf(t, f, principalID); got["idp"] != authdomain.PlatformOperator {
		t.Fatalf("the purge deleted an assigned principal: grants=%v", got)
	}
	if _, err := f.owner.Exec(`DELETE FROM platform_role_assignments WHERE principal_id = $1`, principalID); err != nil {
		t.Fatal(err)
	}
	purge()
	var left int
	if err := f.owner.QueryRow(`SELECT count(*) FROM principals WHERE id = $1`, principalID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("an unassigned aged principal survived: %d %v", left, err)
	}
}

// assignmentRows lists every platform role assignment with its provenance.
func assignmentRows(t *testing.T, f platformStoreFixture) []string {
	t.Helper()
	rows, err := f.owner.Query(`SELECT concat_ws('|', principal_id, source, COALESCE(builtin_role, 'custom:' || custom_role_id), granted_by, granted_at) FROM platform_role_assignments ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var assignments []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		assignments = append(assignments, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return assignments
}

// Migration 000035 drops the legacy column, and its down migration rebuilds
// it from the assignments of every source, which both directions keep.
func TestDropPrincipalsPlatformRoleMigration(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	engine, _, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := engine.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
			t.Errorf("restore migrations: %v", err)
		}
		_, _ = engine.Close()
	})
	app := journalPool(t, f, "console_app")
	column := func() bool {
		t.Helper()
		var exists bool
		if err := f.owner.QueryRow(`SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name = 'principals' AND column_name = 'platform_role')`).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		return exists
	}
	if column() {
		t.Fatal("principals.platform_role survived the up migration")
	}
	role, err := f.store.CreateRole(ctx, platformTeamActor(f), "Support", "")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, name := range []string{"config", "idp", "console", "overlap", "operator", "custom", "revoked", "control"} {
		var id string
		if err := f.owner.QueryRow(`INSERT INTO principals (email, updated_at) VALUES ($1, '2020-01-01') RETURNING id`, name+"@example.com").Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[name] = id
	}
	for _, grant := range []struct{ principal, source, builtin, custom string }{
		{"config", "config", "admin:platform", ""},
		{"idp", "idp", "admin:platform", ""},
		{"console", "console", "admin:platform", ""},
		{"overlap", "idp", "operator:platform", ""},
		{"overlap", "config", "admin:platform", ""},
		{"operator", "console", "operator:platform", ""},
		{"custom", "console", "", role.ID},
		{"revoked", "idp", "admin:platform", ""},
	} {
		if _, err := f.owner.Exec(`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, custom_role_id, granted_by, granted_at) VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, '')::uuid, $5, '2024-05-01')`,
			ids[grant.principal], grant.source, grant.builtin, grant.custom, f.actor.ID); err != nil {
			t.Fatal(err)
		}
	}
	// A grant removed while the column is gone: the down migration reads
	// the assignments as they are, not as they were.
	if _, err := f.owner.Exec(`DELETE FROM platform_role_assignments WHERE principal_id = $1`, ids["revoked"]); err != nil {
		t.Fatal(err)
	}
	assignments := assignmentRows(t, f)
	purge := func() {
		t.Helper()
		if _, err := app.Exec(ctx, `SELECT delete_orphan_principals($1)`, time.Now()); err != nil {
			t.Fatalf("purge: %v", err)
		}
	}
	kept := func(names ...string) []string {
		t.Helper()
		var left []string
		for _, name := range names {
			var n int
			if err := f.owner.QueryRow(`SELECT count(*) FROM principals WHERE email = $1`, name+"@example.com").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == 1 {
				left = append(left, name)
			}
		}
		return left
	}

	if err := migrateTestTo(engine, 34); err != nil {
		t.Fatal(err)
	}
	if !column() {
		t.Fatal("down did not restore principals.platform_role")
	}
	for name, want := range map[string]string{"config": "admin:platform", "idp": "admin:platform", "console": "admin:platform", "overlap": "admin:platform", "operator": "", "custom": "", "revoked": "", "control": ""} {
		if got := legacyRole(t, f, ids[name]); got != want {
			t.Fatalf("down: %s became %q, want %q", name, got, want)
		}
	}
	if got := legacyRole(t, f, f.actor.ID); got != "admin:platform" {
		t.Fatalf("down: the fixture administrator became %q", got)
	}
	_, err = f.owner.Exec(`UPDATE principals SET platform_role = 'operator:platform' WHERE id = $1`, ids["operator"])
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "principals_platform_role_check" {
		t.Fatalf("down: an operator copy was accepted: %v", err)
	}
	if got := assignmentRows(t, f); !slices.Equal(got, assignments) {
		t.Fatalf("down changed the assignments: %v, want %v", got, assignments)
	}
	// The restored purge keeps a principal its legacy copy alone protects.
	var legacy string
	if err := f.owner.QueryRow(`INSERT INTO principals (email, platform_role, updated_at) VALUES ('legacy@example.com', 'admin:platform', '2020-01-01') RETURNING id`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	purge()
	everyone := []string{"config", "idp", "console", "overlap", "operator", "custom", "revoked", "control", "legacy"}
	if got := kept(everyone...); !slices.Equal(got, []string{"config", "idp", "console", "overlap", "operator", "custom", "legacy"}) {
		t.Fatalf("version 34 purge kept %v", got)
	}

	if err := engine.Steps(1); err != nil {
		t.Fatal(err)
	}
	if column() {
		t.Fatal("up again kept principals.platform_role")
	}
	if got := assignmentRows(t, f); !slices.Equal(got, assignments) {
		t.Fatalf("up changed the assignments: %v, want %v", got, assignments)
	}
	// Only an assignment protects now, whatever role it holds.
	purge()
	if got := kept(everyone...); !slices.Equal(got, []string{"config", "idp", "console", "overlap", "operator", "custom"}) {
		t.Fatalf("version 35 purge kept %v", got)
	}
}

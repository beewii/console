//go:build integration

package persistence

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/beewii/console/internal/adapter/driven/persistence/migrations"
	httpadapter "github.com/beewii/console/internal/adapter/driving/http"
	"github.com/beewii/console/internal/core/access"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	authservice "github.com/beewii/console/internal/core/auth/service"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	platformservice "github.com/beewii/console/internal/core/platform/service"
	tenantservice "github.com/beewii/console/internal/core/tenancy/service"
)

// roleEvents counts the platform_role records of action about subject.
func roleEvents(t *testing.T, f platformStoreFixture, action, subject string) int {
	t.Helper()
	var n int
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_events WHERE subject_type = 'platform_role' AND action = $1 AND subject_id = $2`, action, subject).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func reloadRole(t *testing.T, f platformStoreFixture, id string) platformdomain.CustomRole {
	t.Helper()
	role, err := f.store.CustomRole(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return role
}

func TestCustomRoleActs(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	role, err := f.store.CreateRole(ctx, actor, "Support desk", "Edits records.")
	if err != nil {
		t.Fatal(err)
	}
	if role.Version != 1 || roleEvents(t, f, platformdomain.ActionRoleCreated, role.ID) != 1 {
		t.Fatalf("created %+v", role)
	}
	// Names are unique within the scope, whatever their case.
	if _, err := f.store.CreateRole(ctx, actor, "SUPPORT DESK", ""); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("a taken name: %v", err)
	}
	other, err := f.store.CreateRole(ctx, actor, "Readers", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateRole(ctx, actor, other.ID, other.Version, "support Desk", ""); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("a rename to a taken name: %v", err)
	}

	// A permission set twice is recorded once; each change moves the version.
	for range 2 {
		current := reloadRole(t, f, role.ID)
		if err := f.store.SetRolePermission(ctx, actor, role.ID, current.Version, platformdomain.PermissionTenantsEdit, true); err != nil {
			t.Fatal(err)
		}
	}
	subject := role.ID + ":" + string(platformdomain.PermissionTenantsEdit)
	if got := reloadRole(t, f, role.ID); got.Version != 2 || !slices.Equal(got.Permissions, []platformdomain.Permission{platformdomain.PermissionTenantsEdit}) || roleEvents(t, f, platformdomain.ActionRolePermissionGranted, subject) != 1 {
		t.Fatalf("after two grants %+v", got)
	}
	// An act decided on an older definition changes nothing.
	if err := f.store.SetRolePermission(ctx, actor, role.ID, 1, platformdomain.PermissionTenantsEdit, false); !errors.Is(err, platformdomain.ErrStale) {
		t.Fatalf("a stale revocation: %v", err)
	}
	if err := f.store.UpdateRole(ctx, actor, role.ID, 1, "Support", ""); !errors.Is(err, platformdomain.ErrStale) {
		t.Fatalf("a stale rename: %v", err)
	}
	// An unchanged definition records nothing and keeps its version.
	if err := f.store.UpdateRole(ctx, actor, role.ID, 2, "Support desk", "Edits records."); err != nil || reloadRole(t, f, role.ID).Version != 2 || roleEvents(t, f, platformdomain.ActionRoleUpdated, role.ID) != 0 {
		t.Fatalf("a no-op update: %v", err)
	}
	if err := f.store.UpdateRole(ctx, actor, role.ID, 2, "Support", ""); err != nil || roleEvents(t, f, platformdomain.ActionRoleUpdated, role.ID) != 1 {
		t.Fatalf("a rename: %v", err)
	}

	// A grant names the role by ID, so a rename keeps it, and it restricts the
	// deletion.
	assignable := append(slices.Clone(bothRoles), platformdomain.AssignableRole{Ref: role.Ref(), Version: 3})
	if err := f.store.AddMember(ctx, actor, "support@example.com", role.Ref(), assignable[:2]); !errors.Is(err, platformdomain.ErrForbidden) {
		t.Fatalf("a role the actor may not assign: %v", err)
	}
	stale := append(slices.Clone(bothRoles), platformdomain.AssignableRole{Ref: role.Ref(), Version: 2})
	if err := f.store.AddMember(ctx, actor, "support@example.com", role.Ref(), stale); !errors.Is(err, platformdomain.ErrStale) {
		t.Fatalf("a role changed since the guard: %v", err)
	}
	if err := f.store.AddMember(ctx, actor, "support@example.com", role.Ref(), assignable); err != nil {
		t.Fatal(err)
	}
	member := principalByEmail(t, f, "support@example.com")
	if got := grantsOf(t, f, member); got["console"] != role.Ref() || legacyRole(t, f, member) != "" {
		t.Fatalf("grants=%v legacy=%q", got, legacyRole(t, f, member))
	}
	team, err := f.store.Team(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range team {
		if m.PrincipalID == member && (len(m.Grants) != 1 || m.Grants[0].Role != role.Ref() || m.Grants[0].RoleName != "Support") {
			t.Fatalf("member %+v", m)
		}
	}
	if got := reloadRole(t, f, role.ID); got.Members != 1 {
		t.Fatalf("members=%d", got.Members)
	}
	if err := f.store.DeleteRole(ctx, actor, role.ID, 3); !errors.Is(err, platformdomain.ErrRoleInUse) {
		t.Fatalf("delete a role in use: %v", err)
	}
	// Changing the member's role checks the stored role as well.
	if err := f.store.ChangeMemberRole(ctx, actor, member, platformdomain.RoleOperator, bothRoles); !errors.Is(err, platformdomain.ErrForbidden) {
		t.Fatalf("change from a role beyond the actor: %v", err)
	}
	if err := f.store.ChangeMemberRole(ctx, actor, member, platformdomain.RoleOperator, assignable); err != nil {
		t.Fatal(err)
	}
	if err := f.store.DeleteRole(ctx, actor, role.ID, 3); err != nil || roleEvents(t, f, platformdomain.ActionRoleDeleted, role.ID) != 1 {
		t.Fatalf("delete: %v", err)
	}
	if err := f.store.DeleteRole(ctx, actor, role.ID, 3); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("delete again: %v", err)
	}
	// The team journal keeps to its members.
	events, err := f.store.TeamEvents(ctx, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if strings.HasPrefix(event.Action, "platform_role.") {
			t.Fatalf("the team journal lists %s", event.Action)
		}
	}
}

// An actor whose custom role lost a permission since the request read it is
// refused under the lock, like a demoted one.
func TestTeamActsRecheckTheActorsCustomGrants(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	admin := platformTeamActor(f)
	role, err := f.store.CreateRole(ctx, admin, "Managers", "")
	if err != nil {
		t.Fatal(err)
	}
	for i, permission := range []platformdomain.Permission{platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage} {
		if err := f.store.SetRolePermission(ctx, admin, role.ID, int64(i+1), permission, true); err != nil {
			t.Fatal(err)
		}
	}
	assignable := append(slices.Clone(bothRoles), platformdomain.AssignableRole{Ref: role.Ref(), Version: 3})
	if err := f.store.AddMember(ctx, admin, "manager@example.com", role.Ref(), assignable); err != nil {
		t.Fatal(err)
	}
	manager := principalByEmail(t, f, "manager@example.com")
	snapshot := platformdomain.Actor{
		PrincipalID: manager, Roles: []string{role.Ref()},
		RoleGrants:  map[string][]platformdomain.Permission{role.Ref(): {platformdomain.PermissionTeamManage, platformdomain.PermissionTeamRead}},
		Permissions: []platformdomain.Permission{platformdomain.PermissionTeamRead, platformdomain.PermissionTeamManage},
	}
	empty := []platformdomain.AssignableRole{{Ref: role.Ref(), Version: 3}}
	if err := f.store.AddMember(ctx, snapshot, "first@example.com", role.Ref(), empty); err != nil {
		t.Fatalf("an actor holding its grants: %v", err)
	}
	if err := f.store.SetRolePermission(ctx, admin, role.ID, 3, platformdomain.PermissionTeamManage, false); err != nil {
		t.Fatal(err)
	}
	empty[0].Version = 4
	if err := f.store.AddMember(ctx, snapshot, "second@example.com", role.Ref(), empty); !errors.Is(err, platformdomain.ErrForbidden) {
		t.Fatalf("an actor whose role lost a permission: %v", err)
	}
	// A role that only grew keeps the actor's permissions.
	if err := f.store.SetRolePermission(ctx, admin, role.ID, 4, platformdomain.PermissionTeamManage, true); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetRolePermission(ctx, admin, role.ID, 5, platformdomain.PermissionTenantsRead, true); err != nil {
		t.Fatal(err)
	}
	empty[0].Version = 6
	if err := f.store.AddMember(ctx, snapshot, "third@example.com", role.Ref(), empty); err != nil {
		t.Fatalf("an actor whose role grew: %v", err)
	}
}

// The schema keeps a grant to exactly one role, a custom role to console
// grants, and its own down migration to a database without custom roles.
func TestCustomPlatformRolesMigration(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	role, err := f.store.CreateRole(ctx, platformTeamActor(f), "Support", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ statement, constraint string }{
		{`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, custom_role_id, granted_at) VALUES ($1, 'console', 'operator:platform', '` + role.ID + `', now())`, "platform_role_assignments_one_role"},
		{`INSERT INTO platform_role_assignments (principal_id, source, granted_at) VALUES ($1, 'console', now())`, "platform_role_assignments_one_role"},
		{`INSERT INTO platform_role_assignments (principal_id, source, custom_role_id, granted_at) VALUES ($1, 'config', '` + role.ID + `', now())`, "platform_role_assignments_custom_console"},
		{`INSERT INTO platform_role_assignments (principal_id, source, custom_role_id, granted_at) VALUES ($1, 'idp', '` + role.ID + `', now())`, "platform_role_assignments_custom_console"},
		{`INSERT INTO access_roles (scope, name) SELECT 'tenant', 'Elsewhere' WHERE $1::uuid IS NOT NULL`, "access_roles_scope_check"},
		{`INSERT INTO access_roles (scope, name) SELECT 'platform', '' WHERE $1::uuid IS NOT NULL`, "access_roles_name_check"},
	} {
		_, err := f.owner.Exec(test.statement, f.actor.ID)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != test.constraint {
			t.Fatalf("%s: %v, want %s", test.statement, err, test.constraint)
		}
	}
	engine, _, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = engine.Close() })
	// The down migration refuses before changing anything, in one statement
	// batch: run as it is, it leaves the schema whole.
	down, err := migrations.Files.ReadFile("000034_custom_platform_roles.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(string(down)); err == nil || !strings.Contains(err.Error(), "custom platform roles exist") {
		t.Fatalf("down with a custom role: %v", err)
	}
	if _, err := f.store.CustomRole(ctx, role.ID); err != nil {
		t.Fatalf("a refused down changed the schema: %v", err)
	}
	if _, err := f.owner.Exec(`DELETE FROM access_roles`); err != nil {
		t.Fatal(err)
	}
	if err := migrateTestTo(engine, 33); err != nil {
		t.Fatal(err)
	}
	var nullable string
	if err := f.owner.QueryRow(`SELECT is_nullable FROM information_schema.columns WHERE table_name = 'platform_role_assignments' AND column_name = 'builtin_role'`).Scan(&nullable); err != nil || nullable != "NO" {
		t.Fatalf("down: builtin_role nullable=%q err=%v", nullable, err)
	}
	if err := engine.Steps(1); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateRole(ctx, platformTeamActor(f), "Support", ""); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// A role created while the down migration runs is never dropped with its
// table: the down migration waits for it, then refuses.
func TestCustomRolesDownWaitsForARoleBeingCreated(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	down, err := migrations.Files.ReadFile("000034_custom_platform_roles.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`INSERT INTO access_roles (scope, name) VALUES ('platform', 'Created meanwhile')`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.owner.Exec(string(down))
		done <- err
	}()
	waitForLockWaiters(t, f, 1)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "custom platform roles exist") {
		t.Fatalf("down while a role is created: %v", err)
	}
	var roles int
	if err := f.owner.QueryRow(`SELECT count(*) FROM access_roles`).Scan(&roles); err != nil || roles != 1 {
		t.Fatalf("roles=%d err=%v", roles, err)
	}
}

// A fold moves a pending custom grant to the principal that signs in.
func TestFoldMovesACustomGrant(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	known := knownPrincipal(t, f)
	role, err := f.store.CreateRole(ctx, platformTeamActor(f), "Support", "")
	if err != nil {
		t.Fatal(err)
	}
	assignable := append(slices.Clone(bothRoles), platformdomain.AssignableRole{Ref: role.Ref(), Version: 1})
	if err := f.store.AddMember(ctx, platformTeamActor(f), "new-address@example.com", role.Ref(), assignable); err != nil {
		t.Fatal(err)
	}
	foldPending(t, f)
	if got := grantsOf(t, f, known); got["console"] != role.Ref() || got["idp"] != platformdomain.RoleOperator {
		t.Fatalf("survivor grants=%v", got)
	}
}

// resolvingAccess resolves platform roles, custom ones included, through the
// access engine, as the server does.
type resolvingAccess struct{}

func (resolvingAccess) catalog(grants map[string][]string) access.Catalog {
	catalog := access.Catalog{Scope: "platform", Implications: map[string][]string{}}
	for _, permission := range platformdomain.Permissions() {
		catalog.Permissions = append(catalog.Permissions, string(permission))
	}
	for permission, implied := range platformdomain.Implications() {
		for _, key := range implied {
			catalog.Implications[string(permission)] = append(catalog.Implications[string(permission)], string(key))
		}
	}
	for _, role := range platformdomain.BuiltinRoles() {
		granted := access.Role{Name: role.Name}
		for _, permission := range role.Permissions {
			granted.Permissions = append(granted.Permissions, string(permission))
		}
		catalog.Roles = append(catalog.Roles, granted)
	}
	for ref, keys := range grants {
		catalog.Roles = append(catalog.Roles, access.Role{Name: ref, Permissions: keys})
	}
	return catalog
}

func toPermissions(keys []string) []platformdomain.Permission {
	var permissions []platformdomain.Permission
	for _, key := range keys {
		permissions = append(permissions, platformdomain.Permission(key))
	}
	return permissions
}

func toKeys(permissions []platformdomain.Permission) []string {
	var keys []string
	for _, permission := range permissions {
		keys = append(keys, string(permission))
	}
	return keys
}

func (a resolvingAccess) PlatformPermissions(roles []string, grants map[string][]string) []platformdomain.Permission {
	return toPermissions(access.Resolve(a.catalog(grants), roles).Keys())
}

func (a resolvingAccess) AssignableRoles(held []platformdomain.Permission, custom []platformdomain.CustomRole) []string {
	grants := map[string][]string{}
	for _, role := range custom {
		grants[role.Ref()] = toKeys(role.Permissions)
	}
	return access.Assignable(a.catalog(grants), toKeys(held))
}

func (a resolvingAccess) Closure(explicit []platformdomain.Permission) []platformdomain.Permission {
	return toPermissions(access.Close(a.catalog(nil), toKeys(explicit)).Keys())
}

func (a resolvingAccess) ImpliedBy(explicit []platformdomain.Permission, permission platformdomain.Permission) []platformdomain.Permission {
	return toPermissions(access.ImpliedBy(a.catalog(nil), toKeys(explicit), string(permission)))
}

// An open session follows its custom role: an edit applies at the next
// request, with the same cookie.
func TestSessionFollowsItsCustomRole(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	pool := f.store.pool
	sessions := NewSessionStore(pool)
	auth, err := authservice.New(authservice.Dependencies{
		Users: f.userStore, Sessions: sessions, AuthRequests: NewAuthRequestStore(pool), Handoffs: NewHandoffStore(pool), Standalone: true,
	}, time.Hour, 10*time.Minute, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	handler := httpadapter.NewHandler(httpadapter.Options{
		Auth: auth, Tenancy: tenantservice.New(NewTenancyStore(pool)), Platform: platformservice.New(f.store, resolvingAccess{}, "app.localhost"), PlatformAccess: resolvingAccess{},
		BaseURL: "http://app.localhost", Standalone: true, TenantConsoleWrites: true, Development: true,
	})
	admin := platformTeamActor(f)
	role, err := f.store.CreateRole(ctx, admin, "Readers", "")
	if err != nil {
		t.Fatal(err)
	}
	assignable := append(slices.Clone(bothRoles), platformdomain.AssignableRole{Ref: role.Ref(), Version: 1})
	if err := f.store.AddMember(ctx, admin, "reader@example.com", role.Ref(), assignable); err != nil {
		t.Fatal(err)
	}
	reader, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("reader", "reader@example.com"), authdomain.PlatformSources{}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reader.PlatformRoles, []string{role.Ref()}) {
		t.Fatalf("reader roles=%v", reader.PlatformRoles)
	}
	token := sha256.Sum256([]byte("reader-session"))
	hash := sha256.Sum256(token[:])
	now := time.Now().UTC()
	if err := sessions.RotateForHost(ctx, reader.ID, "app.localhost", "", "oidc", hash[:], nil, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	cookie := &http.Cookie{Name: "session", Value: base64.RawURLEncoding.EncodeToString(token[:])}
	status := func() int {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "http://app.localhost/platform/team", nil)
		request.AddCookie(cookie)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code
	}
	if got := status(); got != http.StatusForbidden {
		t.Fatalf("an empty role: %d", got)
	}
	if err := f.store.SetRolePermission(ctx, admin, role.ID, 1, platformdomain.PermissionTeamRead, true); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != http.StatusOK {
		t.Fatalf("after the grant: %d", got)
	}
	identity, err := sessions.IdentityByHostTokenHash(ctx, "app.localhost", "", hash[:], now)
	if err != nil || !slices.Equal(identity.PlatformRoleGrants[role.Ref()], []string{string(platformdomain.PermissionTeamRead)}) {
		t.Fatalf("session grants=%v err=%v", identity.PlatformRoleGrants, err)
	}
	if err := f.store.SetRolePermission(ctx, admin, role.ID, 2, platformdomain.PermissionTeamRead, false); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != http.StatusForbidden {
		t.Fatalf("after the revocation: %d", got)
	}
}

//go:build integration

package persistence

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	accessmaildomain "github.com/beewii/console/internal/core/accessmail/domain"
	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

var bothRoles = []string{platformdomain.RoleAdmin, platformdomain.RoleOperator}

func platformTeamActor(f platformStoreFixture) platformdomain.Actor {
	return adminActor(f.actor.ID)
}

func adminActor(principalID string) platformdomain.Actor {
	return platformdomain.Actor{PrincipalID: principalID, Roles: []string{platformdomain.RoleAdmin}, Permissions: platformdomain.Permissions()}
}

// waitForLockWaiters returns once n sessions of the test database wait on a
// lock, so that what the test commits next happens during that wait.
func waitForLockWaiters(t *testing.T, f platformStoreFixture, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := f.owner.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d sessions wait on a lock", waiting, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func principalByEmail(t *testing.T, f platformStoreFixture, email string) string {
	t.Helper()
	var id string
	if err := f.owner.QueryRow(`SELECT id FROM principals WHERE email = $1`, email).Scan(&id); err != nil {
		t.Fatalf("principal %s: %v", email, err)
	}
	return id
}

// platformNotice returns the status and attempts of a principal's platform
// access notice, and how many rows it has.
func platformNotice(t *testing.T, f platformStoreFixture, principalID string) (status string, attempts, rows int) {
	t.Helper()
	if err := f.owner.QueryRow(`SELECT count(*), COALESCE(max(status), ''), COALESCE(max(attempts), 0) FROM access_email_outbox WHERE message_type = 'platform_access.send.v1' AND principal_id = $1`, principalID).Scan(&rows, &status, &attempts); err != nil {
		t.Fatal(err)
	}
	return status, attempts, rows
}

func platformNoticeID(t *testing.T, f platformStoreFixture, principalID string) string {
	t.Helper()
	var id string
	if err := f.owner.QueryRow(`SELECT id FROM access_email_outbox WHERE message_type = 'platform_access.send.v1' AND principal_id = $1`, principalID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAddMemberCommitsGrantAuditAndNoticeTogether(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	if err := f.store.AddMember(ctx, actor, "new@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	member := principalByEmail(t, f, "new@example.com")
	if got := grantsOf(t, f, member); len(got) != 1 || got["console"] != platformdomain.RoleOperator {
		t.Fatalf("grants=%v", got)
	}
	var grantedBy string
	if err := f.owner.QueryRow(`SELECT granted_by FROM platform_role_assignments WHERE principal_id = $1`, member).Scan(&grantedBy); err != nil || grantedBy != f.actor.ID {
		t.Fatalf("granted_by=%q err=%v", grantedBy, err)
	}
	if memberEvents(t, f, member, platformdomain.ActionMemberGranted) != 1 {
		t.Fatal("the grant is not audited once")
	}
	var leaked int
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_events WHERE subject_type = 'platform_member' AND (subject_id LIKE '%@%' OR action LIKE '%@%')`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("an address reached the audit: %d %v", leaked, err)
	}
	if status, _, rows := platformNotice(t, f, member); rows != 1 || status != "pending" {
		t.Fatalf("notice status=%q rows=%d", status, rows)
	}
	if legacyRole(t, f, member) != "" {
		t.Fatal("an operator was copied as an administrator")
	}

	// A principal holds one console grant: adding it again is refused.
	for _, role := range bothRoles {
		if err := f.store.AddMember(ctx, actor, "new@example.com", role); !errors.Is(err, platformdomain.ErrConflict) {
			t.Fatalf("add %s again: %v", role, err)
		}
	}
	if memberEvents(t, f, member, platformdomain.ActionMemberGranted) != 1 {
		t.Fatal("a repeated grant was audited")
	}
	// A role change queues no notice and keeps the legacy copy in step.
	if _, err := f.owner.Exec(`UPDATE access_email_outbox SET status = 'sent' WHERE principal_id = $1`, member); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ChangeMemberRole(ctx, actor, member, platformdomain.RoleAdmin, bothRoles); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := platformNotice(t, f, member); status != "sent" {
		t.Fatalf("a role change queued the notice: %s", status)
	}
	if legacyRole(t, f, member) != platformdomain.RoleAdmin || memberEvents(t, f, member, platformdomain.ActionMemberRoleChanged) != 1 {
		t.Fatal("the role change is not synchronized and audited")
	}

	// After a revocation, a new first console grant queues the notice again.
	if err := f.store.RevokeMember(ctx, actor, member, "new@example.com", bothRoles); err != nil {
		t.Fatal(err)
	}
	if got := grantsOf(t, f, member); len(got) != 0 || legacyRole(t, f, member) != "" || memberEvents(t, f, member, platformdomain.ActionMemberRevoked) != 1 {
		t.Fatalf("revoke left grants=%v", got)
	}
	if _, err := f.owner.Exec(`UPDATE access_email_outbox SET attempts = 3 WHERE principal_id = $1`, member); err != nil {
		t.Fatal(err)
	}
	delivered := platformNoticeID(t, f, member)
	if err := f.store.AddMember(ctx, actor, "new@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	// The new notice needs its own Message-ID, which the sender takes from the id.
	if platformNoticeID(t, f, member) == delivered {
		t.Fatal("the re-grant notice reuses the delivered notice's id")
	}
	if status, attempts, rows := platformNotice(t, f, member); rows != 1 || status != "pending" || attempts != 0 {
		t.Fatalf("re-grant notice status=%q attempts=%d rows=%d", status, attempts, rows)
	}
	// A revocation withdraws the notice of its grant, queued or being sent, and
	// the next grant queues a fresh one.
	for _, live := range []string{"pending", "processing"} {
		if _, err := f.owner.Exec(`UPDATE access_email_outbox SET status = $2, attempts = 1 WHERE principal_id = $1`, member, live); err != nil {
			t.Fatal(err)
		}
		withdrawn := platformNoticeID(t, f, member)
		if err := f.store.RevokeMember(ctx, actor, member, "new@example.com", bothRoles); err != nil {
			t.Fatal(err)
		}
		if status, code := noticeOutcome(t, f, member); status != "failed" || code != "grant_revoked" {
			t.Fatalf("%s notice after revocation: %s %s", live, status, code)
		}
		if err := f.store.AddMember(ctx, actor, "new@example.com", platformdomain.RoleOperator); err != nil {
			t.Fatal(err)
		}
		if status, attempts, rows := platformNotice(t, f, member); rows != 1 || status != "pending" || attempts != 0 || platformNoticeID(t, f, member) == withdrawn {
			t.Fatalf("%s notice after re-grant: %s %d %d", live, status, attempts, rows)
		}
	}
}

// noticeOutcome returns the status and error code of a principal's platform
// access notice.
func noticeOutcome(t *testing.T, f platformStoreFixture, principalID string) (status, code string) {
	t.Helper()
	if err := f.owner.QueryRow(`SELECT status, COALESCE(last_error_code, '') FROM access_email_outbox WHERE message_type = 'platform_access.send.v1' AND principal_id = $1`, principalID).Scan(&status, &code); err != nil {
		t.Fatal(err)
	}
	return status, code
}

func TestAddMemberRollsBackWhenTheNoticeCannotBeQueued(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	if _, err := f.owner.Exec(`
		CREATE FUNCTION refuse_platform_notice() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$;
		CREATE TRIGGER refuse_platform_notice BEFORE INSERT ON access_email_outbox FOR EACH ROW EXECUTE FUNCTION refuse_platform_notice()`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.owner.Exec(`DROP TRIGGER refuse_platform_notice ON access_email_outbox; DROP FUNCTION refuse_platform_notice()`)
	})
	if err := f.store.AddMember(ctx, platformTeamActor(f), "rolled-back@example.com", platformdomain.RoleOperator); err == nil {
		t.Fatal("the grant committed without its notice")
	}
	var principals, events int
	if err := f.owner.QueryRow(`SELECT (SELECT count(*) FROM principals WHERE email = 'rolled-back@example.com'), (SELECT count(*) FROM platform_events WHERE action = 'platform_member.granted')`).Scan(&principals, &events); err != nil {
		t.Fatal(err)
	}
	if principals != 0 || events != 0 {
		t.Fatalf("a failed add left principals=%d events=%d", principals, events)
	}
}

func TestTeamActsGuardSourcesConfirmationAndEscalation(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	// The actor's own grant comes from the identity provider: read-only.
	if err := f.store.ChangeMemberRole(ctx, actor, f.actor.ID, platformdomain.RoleOperator, bothRoles); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("change an idp grant: %v", err)
	}
	if err := f.store.RevokeMember(ctx, actor, f.actor.ID, f.actor.Email, bothRoles); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("revoke an idp grant: %v", err)
	}
	if err := f.userStore.SyncConfiguredAdmins(ctx, []string{"root@example.com"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	root := principalByEmail(t, f, "root@example.com")
	if err := f.store.RevokeMember(ctx, actor, root, "root@example.com", bothRoles); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("revoke a config grant: %v", err)
	}
	if got := grantsOf(t, f, root); got["config"] != platformdomain.RoleAdmin {
		t.Fatalf("config grant=%v", got)
	}
	// A principal without any grant is not a member.
	if _, err := f.owner.Exec(`INSERT INTO principals (email) VALUES ('nobody@example.com')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{principalByEmail(t, f, "nobody@example.com"), "00000000-0000-0000-0000-000000000999"} {
		if err := f.store.ChangeMemberRole(ctx, actor, id, platformdomain.RoleOperator, bothRoles); !errors.Is(err, platformdomain.ErrNotFound) {
			t.Fatalf("change %s: %v", id, err)
		}
	}

	if err := f.store.AddMember(ctx, actor, "admin2@example.com", platformdomain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	admin2 := principalByEmail(t, f, "admin2@example.com")
	var validation *platformdomain.ValidationError
	if err := f.store.RevokeMember(ctx, actor, admin2, "someone-else@example.com", bothRoles); !errors.As(err, &validation) || validation.Field != "confirm" {
		t.Fatalf("wrong confirmation: %v", err)
	}
	// An actor who may touch operators only cannot change or revoke an admin.
	operatorOnly := []string{platformdomain.RoleOperator}
	if err := f.store.ChangeMemberRole(ctx, actor, admin2, platformdomain.RoleOperator, operatorOnly); !errors.Is(err, platformdomain.ErrForbidden) {
		t.Fatalf("change beyond the actor: %v", err)
	}
	if err := f.store.RevokeMember(ctx, actor, admin2, "admin2@example.com", operatorOnly); !errors.Is(err, platformdomain.ErrForbidden) {
		t.Fatalf("revoke beyond the actor: %v", err)
	}
	if got := grantsOf(t, f, admin2); got["console"] != platformdomain.RoleAdmin || memberEvents(t, f, admin2, platformdomain.ActionMemberRevoked) != 0 {
		t.Fatalf("a refused act changed grants=%v", got)
	}
	// An admin grant on another source keeps the instance administered.
	if err := f.store.RevokeMember(ctx, actor, admin2, "admin2@example.com", bothRoles); err != nil {
		t.Fatalf("revoke with other admins left: %v", err)
	}
}

func TestLastAdminSurvivesConcurrentTeamActs(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	for _, email := range []string{"a@example.com", "b@example.com"} {
		if err := f.store.AddMember(ctx, actor, email, platformdomain.RoleAdmin); err != nil {
			t.Fatal(err)
		}
	}
	// Only the two console admins remain, and each revokes their own grant.
	if _, err := f.owner.Exec(`DELETE FROM platform_role_assignments WHERE principal_id = $1`, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	a, b := principalByEmail(t, f, "a@example.com"), principalByEmail(t, f, "b@example.com")
	hold, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('platform-team', 0))`); err != nil {
		t.Fatal(err)
	}
	results := make([]error, 2)
	var wg sync.WaitGroup
	for i, target := range []struct{ id, email string }{{a, "a@example.com"}, {b, "b@example.com"}} {
		wg.Go(func() {
			results[i] = f.store.RevokeMember(ctx, adminActor(target.id), target.id, target.email, bothRoles)
		})
	}
	// Both acts wait on the team lock, each having read nothing yet.
	waitForLockWaiters(t, f, 2)
	if err := hold.Commit(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	committed, refused := 0, 0
	for _, err := range results {
		switch {
		case err == nil:
			committed++
		case errors.Is(err, platformdomain.ErrLastAdmin):
			refused++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if committed != 1 || refused != 1 {
		t.Fatalf("results=%v", results)
	}
	var admins int
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_role_assignments WHERE builtin_role = 'admin:platform'`).Scan(&admins); err != nil || admins != 1 {
		t.Fatalf("admins=%d err=%v", admins, err)
	}
	// The last one cannot demote themselves either.
	last := a
	if grantsOf(t, f, a)["console"] == "" {
		last = b
	}
	if err := f.store.ChangeMemberRole(ctx, adminActor(last), last, platformdomain.RoleOperator, bothRoles); !errors.Is(err, platformdomain.ErrLastAdmin) {
		t.Fatalf("downgrade the last admin: %v", err)
	}
}

// Under the team lock the actor must still hold the roles its permissions
// came from, so an act queued behind its own demotion is refused.
func TestTeamActsRecheckTheActorUnderTheLock(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	if err := f.store.AddMember(ctx, platformTeamActor(f), "manager@example.com", platformdomain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	manager := principalByEmail(t, f, "manager@example.com")
	stale := adminActor(manager)
	if err := f.store.ChangeMemberRole(ctx, platformTeamActor(f), manager, platformdomain.RoleOperator, bothRoles); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddMember(ctx, stale, "escalated@example.com", platformdomain.RoleAdmin); !errors.Is(err, platformdomain.ErrForbidden) {
		t.Fatalf("an act of a demoted actor: %v", err)
	}
	var principals int
	if err := f.owner.QueryRow(`SELECT count(*) FROM principals WHERE email = 'escalated@example.com'`).Scan(&principals); err != nil || principals != 0 {
		t.Fatalf("a refused act left principals=%d err=%v", principals, err)
	}
	for _, actor := range []platformdomain.Actor{{PrincipalID: manager, Permissions: platformdomain.Permissions()}, adminActor("00000000-0000-0000-0000-000000000999")} {
		if err := f.store.AddMember(ctx, actor, "escalated@example.com", platformdomain.RoleOperator); !errors.Is(err, platformdomain.ErrForbidden) {
			t.Fatalf("actor %+v: %v", actor, err)
		}
	}
	// An actor whose roles only grew keeps its permissions.
	grown := platformdomain.Actor{PrincipalID: f.actor.ID, Roles: []string{platformdomain.RoleAdmin}, Permissions: platformdomain.Permissions()}
	if err := f.store.AddMember(ctx, platformTeamActor(f), f.actor.Email, platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddMember(ctx, grown, "later@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatalf("an actor with more roles: %v", err)
	}
}

// A provisioned principal without an address may hold an identity provider
// grant: the team still reads, and its grant stays read-only.
func TestTeamListsAMemberWithoutAnAddress(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	var anonymous string
	if err := f.owner.QueryRow(`INSERT INTO principals (email) VALUES (NULL) RETURNING id`).Scan(&anonymous); err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO platform_role_assignments (principal_id, source, builtin_role, granted_at) VALUES ($1, 'idp', 'operator:platform', now())`, anonymous); err != nil {
		t.Fatal(err)
	}
	members, err := f.store.Team(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(members); n != 2 || members[n-1].PrincipalID != anonymous || members[n-1].Email != "" {
		t.Fatalf("members=%+v", members)
	}
	if err := f.store.ChangeMemberRole(ctx, platformTeamActor(f), anonymous, platformdomain.RoleAdmin, bothRoles); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("change: %v", err)
	}
}

func TestTeamReadsMembersSourcesAndJournal(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	if err := f.store.AddMember(ctx, actor, "late@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	members, err := f.store.Team(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byEmail := map[string]platformdomain.Member{}
	for _, member := range members {
		byEmail[member.Email] = member
	}
	late, admin := byEmail["late@example.com"], byEmail[f.actor.Email]
	if !late.Pending || len(late.Grants) != 1 || late.Grants[0].Source != platformdomain.SourceConsole || late.Grants[0].GrantedBy != f.actor.Email {
		t.Fatalf("late=%+v", late)
	}
	if admin.Pending || len(admin.Grants) != 1 || admin.Grants[0].Source != platformdomain.SourceIdP || admin.Grants[0].GrantedBy != "" {
		t.Fatalf("admin=%+v", admin)
	}
	// An unverified address does not reach the grant; a verified one does.
	unverified := memberClaims("late", "late@example.com")
	unverified.EmailVerified = false
	if _, _, err := f.userStore.ResolvePrincipal(ctx, unverified, authdomain.PlatformSources{}, true, time.Now()); err == nil {
		t.Fatal("an unverified address took the console grant")
	}
	resolved, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("late", "late@example.com"), authdomain.PlatformSources{}, true, time.Now())
	if err != nil || resolved.ID != late.PrincipalID || len(resolved.PlatformRoles) != 1 || resolved.PlatformRoles[0] != platformdomain.RoleOperator {
		t.Fatalf("verified sign-in: %+v %v", resolved, err)
	}
	if members, err = f.store.Team(ctx); err != nil {
		t.Fatal(err)
	}
	for _, member := range members {
		if member.Email == "late@example.com" && member.Pending {
			t.Fatal("a member who signed in is still pending")
		}
	}

	// The journal reads 100 membership records among other events, newest
	// first, with current addresses.
	if _, err := f.owner.Exec(`
		INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, occurred_at)
		SELECT $1, CASE WHEN n % 2 = 0 THEN 'platform_member.role_changed' ELSE 'tenant.record_updated' END,
			CASE WHEN n % 2 = 0 THEN 'platform_member' ELSE 'tenant' END,
			CASE WHEN n % 2 = 0 THEN $2 ELSE gen_random_uuid()::text END, now() - n * interval '1 minute'
		FROM generate_series(1, 240) n`, f.actor.ID, late.PrincipalID); err != nil {
		t.Fatal(err)
	}
	events, err := f.store.TeamEvents(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 100 || events[0].Action != platformdomain.ActionMemberGranted {
		t.Fatalf("events=%d first=%+v", len(events), events[0])
	}
	for _, event := range events {
		if !strings.HasPrefix(event.Action, "platform_member.") {
			t.Fatalf("journal holds %s", event.Action)
		}
	}
	if events[1].Actor != f.actor.Email || events[1].Subject != "late@example.com" {
		t.Fatalf("event=%+v", events[1])
	}
}

func TestClaimDeliversEveryMessageShape(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	tenant, err := f.store.CreateTenant(ctx, actor, platformdomain.CreateTenant{Slug: "claims", Name: "Claims", Domain: "claims.localhost", OwnerEmail: "owner@claims.test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.owner.Exec(`INSERT INTO access_email_outbox (message_type, tenant_id, user_id) SELECT 'tenant_notice.send.v1', tenant_id, user_id FROM access_email_outbox WHERE tenant_id = $1`, tenant.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddMember(ctx, actor, "staff@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	staff := principalByEmail(t, f, "staff@example.com")
	// A member who also holds an identity provider grant loses the console one
	// before the worker comes: the revocation withdrew the notice.
	gone, _, err := f.userStore.ResolvePrincipal(ctx, memberClaims("gone", "gone@example.com"), authdomain.PlatformSources{IdP: platformdomain.RoleOperator}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddMember(ctx, actor, "gone@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RevokeMember(ctx, actor, gone.ID, "gone@example.com", bothRoles); err != nil {
		t.Fatal(err)
	}
	// A member whose address is gone cannot be told: the notice fails.
	if err := f.store.AddMember(ctx, actor, "lost@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	lost := principalByEmail(t, f, "lost@example.com")
	if _, err := f.owner.Exec(`UPDATE principals SET email = NULL WHERE id = $1`, lost); err != nil {
		t.Fatal(err)
	}

	appPool, err := Open(ctx, roleDatabaseURL(t, f.databaseURL, "console_app", "console_app"), 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(appPool.Close)
	mail := NewAccessEmailStore(appPool)
	claimed := map[string]accessmaildomain.Message{}
	for range 10 {
		message, err := mail.Claim(ctx, time.Now(), time.Minute, 5)
		if errors.Is(err, accessmaildomain.ErrNotFound) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		claimed[message.Type] = message
		if err := mail.Complete(ctx, message.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if len(claimed) != 3 {
		t.Fatalf("claimed %d shapes: %+v", len(claimed), claimed)
	}
	platform := claimed[accessmaildomain.PlatformAccessType]
	if platform.Recipient != "staff@example.com" || platform.PrincipalID != staff || platform.TenantID != "" || platform.UserID != "" || platform.TenantName != "" {
		t.Fatalf("platform message=%+v", platform)
	}
	for _, messageType := range []string{accessmaildomain.MessageType, accessmaildomain.NoticeType} {
		message := claimed[messageType]
		if message.Recipient != "owner@claims.test" || message.TenantID != tenant.ID || message.UserID == "" || message.PrincipalID != "" || message.TenantName != "Claims" {
			t.Fatalf("%s message=%+v", messageType, message)
		}
	}
	if status, code := noticeOutcome(t, f, gone.ID); status != "failed" || code != "grant_revoked" {
		t.Fatalf("revoked notice status=%q code=%q", status, code)
	}
	if status, code := noticeOutcome(t, f, lost); status != "failed" || code != "account_missing" {
		t.Fatalf("unreachable notice status=%q code=%q", status, code)
	}
	if _, err := mail.Claim(ctx, time.Now().Add(time.Hour), time.Minute, 5); !errors.Is(err, accessmaildomain.ErrNotFound) {
		t.Fatalf("a finished notice came back: %v", err)
	}
}

// Migration 000032 adds the principal shape, refuses mixed shapes, and its
// down migration drops platform notices only.
func journalIndex(t *testing.T, f platformStoreFixture) int {
	t.Helper()
	var n int
	if err := f.owner.QueryRow(`SELECT count(*) FROM pg_indexes WHERE indexname = 'platform_events_member_idx'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPlatformAccessNoticeMigration(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := context.Background()
	tenant, err := f.store.CreateTenant(ctx, platformTeamActor(f), platformdomain.CreateTenant{Slug: "shapes", Name: "Shapes", Domain: "shapes.localhost", OwnerEmail: "owner@shapes.test"})
	if err != nil {
		t.Fatal(err)
	}
	var userID string
	if err := f.owner.QueryRow(`SELECT user_id FROM access_email_outbox WHERE tenant_id = $1`, tenant.ID).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO access_email_outbox (message_type, principal_id) VALUES ('platform_access.send.v1', '` + f.actor.ID + `')`,
		`INSERT INTO access_email_outbox (message_type, tenant_id, user_id) VALUES ('tenant_notice.send.v1', '` + tenant.ID + `', '` + userID + `')`,
	} {
		if _, err := f.owner.Exec(statement); err != nil {
			t.Fatalf("refused %s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`INSERT INTO access_email_outbox (message_type, principal_id) VALUES ('platform_access.send.v1', '` + f.actor.ID + `')`,
		`INSERT INTO access_email_outbox (message_type, tenant_id, user_id, principal_id) VALUES ('platform_access.send.v1', '` + tenant.ID + `', '` + userID + `', '` + f.actor.ID + `')`,
		`INSERT INTO access_email_outbox (message_type, principal_id) VALUES ('access_email.send.v1', '` + f.actor.ID + `')`,
		`INSERT INTO access_email_outbox (message_type, tenant_id, principal_id) VALUES ('tenant_notice.send.v1', '` + tenant.ID + `', '` + f.actor.ID + `')`,
		`INSERT INTO access_email_outbox (message_type) VALUES ('platform_access.send.v1')`,
		`INSERT INTO access_email_outbox (message_type, principal_id) VALUES ('platform_notice.send.v2', '` + f.actor.ID + `')`,
	} {
		if _, err := f.owner.Exec(statement); err == nil {
			t.Fatalf("accepted %s", statement)
		}
	}
	if journalIndex(t, f) != 1 {
		t.Fatal("up: no team journal index")
	}
	engine, _, err := newMigrationEngine(ctx, f.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = engine.Close() })
	if err := migrateTestTo(engine, 31); err != nil {
		t.Fatal(err)
	}
	var tenantRows, column int
	if err := f.owner.QueryRow(`SELECT (SELECT count(*) FROM access_email_outbox WHERE tenant_id = $1), (SELECT count(*) FROM information_schema.columns WHERE table_name = 'access_email_outbox' AND column_name = 'principal_id')`, tenant.ID).Scan(&tenantRows, &column); err != nil {
		t.Fatal(err)
	}
	if tenantRows != 2 || column != 0 || journalIndex(t, f) != 0 {
		t.Fatalf("down: tenant rows=%d principal column=%d", tenantRows, column)
	}
	// The outbox change and the journal index commit apart, so that neither
	// transaction locks the outbox and platform_events together.
	if err := engine.Steps(1); err != nil {
		t.Fatal(err)
	}
	if journalIndex(t, f) != 0 {
		t.Fatal("000032 builds the journal index")
	}
	if err := engine.Steps(1); err != nil {
		t.Fatal(err)
	}
	if journalIndex(t, f) != 1 {
		t.Fatal("000033 does not build the journal index")
	}
	if err := f.store.AddMember(ctx, platformTeamActor(f), "after@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// A re-grant racing the claim of a revoked notice is never lost: either the
// claim sees the new grant and delivers, or it finishes the row first and the
// grant queues it again.
// holdTeamLock takes the platform-team lock in a transaction of its own, so
// that what the test starts next waits for it.
func holdTeamLock(t *testing.T, f platformStoreFixture) *sql.Tx {
	t.Helper()
	hold, err := f.owner.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hold.Rollback() })
	if _, err := hold.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('platform-team', 0))`); err != nil {
		t.Fatal(err)
	}
	return hold
}

// A revocation and a re-grant at a new address, while a worker that claimed
// the notice waits to read its recipient, leave one notice for the new grant:
// the worker either sends the old one before the revocation, and cannot
// complete it, or finds it withdrawn.
func TestClaimOfARevokedNoticeRacingARegrant(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	if err := f.store.AddMember(ctx, actor, "again@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	member := principalByEmail(t, f, "again@example.com")
	mail := appMail(t, f)
	hold := holdTeamLock(t, f)
	var claimed accessmaildomain.Message
	var claimErr, teamErr error
	var wg sync.WaitGroup
	wg.Go(func() { claimed, claimErr = mail.Claim(ctx, time.Now(), time.Minute, 5) })
	waitForLockWaiters(t, f, 1)
	wg.Go(func() {
		if teamErr = f.store.RevokeMember(ctx, actor, member, "again@example.com", bothRoles); teamErr != nil {
			return
		}
		if _, teamErr = f.owner.Exec(`UPDATE principals SET email = 'moved@example.com' WHERE id = $1`, member); teamErr != nil {
			return
		}
		teamErr = f.store.AddMember(ctx, actor, "moved@example.com", platformdomain.RoleOperator)
	})
	waitForLockWaiters(t, f, 2)
	if err := hold.Commit(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if teamErr != nil {
		t.Fatal(teamErr)
	}
	switch {
	case claimErr == nil:
		if claimed.Recipient != "again@example.com" {
			t.Fatalf("the old notice went to %q", claimed.Recipient)
		}
		if err := mail.Complete(ctx, claimed.ID, time.Now()); !errors.Is(err, accessmaildomain.ErrNotFound) {
			t.Fatalf("the old notice completed the new one: %v", err)
		}
	case !errors.Is(claimErr, accessmaildomain.ErrNotFound):
		t.Fatal(claimErr)
	}
	if status, attempts, rows := platformNotice(t, f, member); rows != 1 || status != "pending" || attempts != 0 {
		t.Fatalf("the re-grant notice: %s %d %d", status, attempts, rows)
	}
	next, err := mail.Claim(ctx, time.Now(), time.Minute, 5)
	if err != nil || next.ID == claimed.ID || next.Recipient != "moved@example.com" {
		t.Fatalf("next=%+v err=%v", next, err)
	}
}

// A worker whose lease expired while it waited to read the recipient has lost
// the notice to the worker that claimed it again: one of them sends it.
func TestClaimThatLostItsLeaseSendsNothing(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	if err := f.store.AddMember(ctx, platformTeamActor(f), "lease@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	member := principalByEmail(t, f, "lease@example.com")
	mail := appMail(t, f)
	hold := holdTeamLock(t, f)
	now := time.Now()
	var first, second accessmaildomain.Message
	var firstErr, secondErr error
	var wg sync.WaitGroup
	wg.Go(func() { first, firstErr = mail.Claim(ctx, now, time.Minute, 5) })
	waitForLockWaiters(t, f, 1)
	wg.Go(func() { second, secondErr = mail.Claim(ctx, now.Add(2*time.Minute), time.Minute, 5) })
	waitForLockWaiters(t, f, 2)
	if err := hold.Commit(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if !errors.Is(firstErr, accessmaildomain.ErrNotFound) {
		t.Fatalf("the expired claim resolved: %+v %v", first, firstErr)
	}
	if secondErr != nil || second.Recipient != "lease@example.com" || second.Attempt != 2 {
		t.Fatalf("second=%+v err=%v", second, secondErr)
	}
	if status, attempts, _ := platformNotice(t, f, member); status != "processing" || attempts != 2 {
		t.Fatalf("the expired claim touched the row: %s %d", status, attempts)
	}
}

// A delivery failure reported after the revocation does not put the withdrawn
// notice back in the queue.
func TestRetryAfterARevocationKeepsTheNoticeWithdrawn(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	if err := f.store.AddMember(ctx, actor, "bounce@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	member := principalByEmail(t, f, "bounce@example.com")
	mail := appMail(t, f)
	claimed, err := mail.Claim(ctx, time.Now(), time.Minute, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RevokeMember(ctx, actor, member, "bounce@example.com", bothRoles); err != nil {
		t.Fatal(err)
	}
	if err := mail.Retry(ctx, claimed.ID, "smtp_delivery_failed", time.Now(), false); !errors.Is(err, accessmaildomain.ErrNotFound) {
		t.Fatalf("retry a withdrawn notice: %v", err)
	}
	if status, code := noticeOutcome(t, f, member); status != "failed" || code != "grant_revoked" {
		t.Fatalf("notice=%s %s", status, code)
	}
	if _, err := mail.Claim(ctx, time.Now().Add(time.Hour), time.Minute, 5); !errors.Is(err, accessmaildomain.ErrNotFound) {
		t.Fatalf("a withdrawn notice came back: %v", err)
	}
}

// A sign-in that revokes the actor's role while the team act waits on the
// actor's principal is seen: the act reads the roles after the lock.
func TestTeamActSeesARevocationCommittedWhileItWaits(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	signIn, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signIn.Exec(`SELECT 1 FROM principals WHERE id = $1 FOR UPDATE`, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := signIn.Exec(`DELETE FROM platform_role_assignments WHERE principal_id = $1`, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	var addErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		addErr = f.store.AddMember(ctx, platformTeamActor(f), "late-admin@example.com", platformdomain.RoleAdmin)
	})
	// The act holds the team lock and waits on the actor's principal.
	waitForLockWaiters(t, f, 1)
	if err := signIn.Commit(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if !errors.Is(addErr, platformdomain.ErrForbidden) {
		t.Fatalf("an act outlived its actor's revocation: %v", addErr)
	}
	var principals int
	if err := f.owner.QueryRow(`SELECT count(*) FROM principals WHERE email = 'late-admin@example.com'`).Scan(&principals); err != nil || principals != 0 {
		t.Fatalf("principals=%d err=%v", principals, err)
	}
}

// appMail is the outbox as the worker reads it.
func appMail(t *testing.T, f platformStoreFixture) *AccessEmailStore {
	t.Helper()
	pool, err := Open(t.Context(), roleDatabaseURL(t, f.databaseURL, "console_app", "console_app"), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return NewAccessEmailStore(pool)
}

// foldPending signs in, as known's identity, with the address a manager just
// added as a pending member: the pending principal folds into known.
func foldPending(t *testing.T, f platformStoreFixture) {
	t.Helper()
	if _, _, err := f.userStore.ResolvePrincipal(t.Context(), memberClaims("known", "new-address@example.com"), authdomain.PlatformSources{IdP: platformdomain.RoleOperator}, true, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func knownPrincipal(t *testing.T, f platformStoreFixture) string {
	t.Helper()
	known, _, err := f.userStore.ResolvePrincipal(t.Context(), memberClaims("known", "old@example.com"), authdomain.PlatformSources{IdP: platformdomain.RoleOperator}, true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return known.ID
}

// A fold, at the first sign-in of the person, moves the console grant and the
// notice the pending principal was owed to the survivor: the sign-in may still
// be refused, on a tenant host without an account.
func TestFoldMovesTheGrantAndItsNotice(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	known := knownPrincipal(t, f)
	// The survivor's own notice of an earlier grant was delivered.
	if _, err := f.owner.Exec(`INSERT INTO access_email_outbox (message_type, principal_id, status, sent_at) VALUES ('platform_access.send.v1', $1, 'sent', now())`, known); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddMember(ctx, platformTeamActor(f), "new-address@example.com", platformdomain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	owed := platformNoticeID(t, f, principalByEmail(t, f, "new-address@example.com"))
	foldPending(t, f)
	if got := grantsOf(t, f, known); got["console"] != platformdomain.RoleAdmin {
		t.Fatalf("survivor grants=%v", got)
	}
	var notices int
	if err := f.owner.QueryRow(`SELECT count(*) FROM access_email_outbox WHERE message_type = 'platform_access.send.v1'`).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("notices=%d err=%v", notices, err)
	}
	if status, _, _ := platformNotice(t, f, known); status != "pending" || platformNoticeID(t, f, known) != owed {
		t.Fatalf("survivor notice status=%q", status)
	}
	claimed, err := appMail(t, f).Claim(ctx, time.Now(), time.Minute, 5)
	if err != nil || claimed.ID != owed || claimed.PrincipalID != known || claimed.Recipient != "new-address@example.com" {
		t.Fatalf("claimed=%+v err=%v", claimed, err)
	}
}

// A notice a worker is sending when the fold runs moves as it is: the worker
// completes it, and nothing is queued to send it again.
func TestFoldOfANoticeBeingSentDeliversItOnce(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	known := knownPrincipal(t, f)
	if err := f.store.AddMember(ctx, platformTeamActor(f), "new-address@example.com", platformdomain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	mail := appMail(t, f)
	claimed, err := mail.Claim(ctx, time.Now(), time.Minute, 5)
	if err != nil || claimed.Recipient != "new-address@example.com" {
		t.Fatalf("claimed=%+v err=%v", claimed, err)
	}
	foldPending(t, f)
	if err := mail.Complete(ctx, claimed.ID, time.Now()); err != nil {
		t.Fatalf("complete the notice sent across the fold: %v", err)
	}
	if status, _, rows := platformNotice(t, f, known); rows != 1 || status != "sent" {
		t.Fatalf("survivor notice status=%q rows=%d", status, rows)
	}
	if again, err := mail.Claim(ctx, time.Now().Add(time.Hour), time.Minute, 5); !errors.Is(err, accessmaildomain.ErrNotFound) {
		t.Fatalf("a second delivery: %+v %v", again, err)
	}
}

// The survivor's notice of an earlier grant, being sent or waiting for a new
// attempt when that grant was revoked, left the queue with it: after the fold,
// only the notice of the new grant is sent, once, to the new address.
func TestFoldReplacesTheSurvivorsEarlierNotice(t *testing.T) {
	for name, smtpFailed := range map[string]bool{"being sent": false, "waiting for a new attempt": true} {
		t.Run(name, func(t *testing.T) {
			f := newPlatformStoreFixture(t)
			ctx := t.Context()
			actor := platformTeamActor(f)
			known := knownPrincipal(t, f)
			if err := f.store.AddMember(ctx, actor, "old@example.com", platformdomain.RoleOperator); err != nil {
				t.Fatal(err)
			}
			mail := appMail(t, f)
			earlier, err := mail.Claim(ctx, time.Now(), time.Minute, 5)
			if err != nil || earlier.Recipient != "old@example.com" {
				t.Fatalf("claimed=%+v err=%v", earlier, err)
			}
			if smtpFailed {
				if err := mail.Retry(ctx, earlier.ID, "smtp_delivery_failed", time.Now(), false); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.store.RevokeMember(ctx, actor, known, "old@example.com", bothRoles); err != nil {
				t.Fatal(err)
			}
			if err := f.store.AddMember(ctx, actor, "new-address@example.com", platformdomain.RoleAdmin); err != nil {
				t.Fatal(err)
			}
			owed := platformNoticeID(t, f, principalByEmail(t, f, "new-address@example.com"))
			foldPending(t, f)
			if !smtpFailed {
				if err := mail.Complete(ctx, earlier.ID, time.Now()); !errors.Is(err, accessmaildomain.ErrNotFound) {
					t.Fatalf("complete the replaced notice: %v", err)
				}
			}
			if status, _, rows := platformNotice(t, f, known); rows != 1 || status != "pending" || platformNoticeID(t, f, known) != owed {
				t.Fatalf("survivor notice=%s rows=%d", status, rows)
			}
			claimed, err := mail.Claim(ctx, time.Now().Add(time.Hour), time.Minute, 5)
			if err != nil || claimed.ID != owed || claimed.Recipient != "new-address@example.com" {
				t.Fatalf("claimed=%+v err=%v", claimed, err)
			}
			if err := mail.Complete(ctx, claimed.ID, time.Now()); err != nil {
				t.Fatal(err)
			}
			if again, err := mail.Claim(ctx, time.Now().Add(2*time.Hour), time.Minute, 5); !errors.Is(err, accessmaildomain.ErrNotFound) {
				t.Fatalf("a second delivery: %+v %v", again, err)
			}
		})
	}
}

// A notice delivered before the person's first sign-in moves to the survivor
// as delivered, and the survivor's notice of an earlier grant, waiting for a
// new attempt when that grant was revoked, stays out of the queue: the fold
// sends nothing again.
func TestFoldKeepsADeliveredNotice(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	actor := platformTeamActor(f)
	known := knownPrincipal(t, f)
	if err := f.store.AddMember(ctx, actor, "old@example.com", platformdomain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	mail := appMail(t, f)
	earlier, err := mail.Claim(ctx, time.Now(), time.Minute, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := mail.Retry(ctx, earlier.ID, "smtp_delivery_failed", time.Now().Add(time.Hour), false); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RevokeMember(ctx, actor, known, "old@example.com", bothRoles); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddMember(ctx, actor, "new-address@example.com", platformdomain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	delivered, err := mail.Claim(ctx, time.Now(), time.Minute, 5)
	if err != nil || delivered.Recipient != "new-address@example.com" {
		t.Fatalf("delivered=%+v err=%v", delivered, err)
	}
	if err := mail.Complete(ctx, delivered.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	foldPending(t, f)
	if status, _, rows := platformNotice(t, f, known); rows != 1 || status != "sent" || platformNoticeID(t, f, known) != delivered.ID {
		t.Fatalf("survivor notice=%s rows=%d", status, rows)
	}
	if again, err := mail.Claim(ctx, time.Now().Add(2*time.Hour), time.Minute, 5); !errors.Is(err, accessmaildomain.ErrNotFound) {
		t.Fatalf("a second delivery: %+v %v", again, err)
	}
}

// A fold between the claim of a notice and the read of its recipient sends it
// to the survivor, rather than finding the pending principal gone.
func TestNoticeMovedBetweenClaimAndRecipient(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	known := knownPrincipal(t, f)
	if err := f.store.AddMember(ctx, platformTeamActor(f), "new-address@example.com", platformdomain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	hold, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback() }()
	if _, err := hold.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('platform-team', 0))`); err != nil {
		t.Fatal(err)
	}
	var claimed accessmaildomain.Message
	var claimErr error
	var wg sync.WaitGroup
	wg.Go(func() { claimed, claimErr = appMail(t, f).Claim(ctx, time.Now(), time.Minute, 5) })
	// The claim has committed and waits to read the recipient.
	waitForLockWaiters(t, f, 1)
	foldPending(t, f)
	if err := hold.Commit(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if claimErr != nil || claimed.PrincipalID != known || claimed.Recipient != "new-address@example.com" {
		t.Fatalf("claimed=%+v err=%v", claimed, claimErr)
	}
}

// A sign-in removing the identity provider admin the guard counts on, while
// the guard waits for it, leaves that admin to the guard: the revocation of
// the other one is refused.
func TestLastAdminSurvivesASignInRemovingTheOtherAdmin(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	if err := f.store.AddMember(ctx, platformTeamActor(f), "console-admin@example.com", platformdomain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	admin := principalByEmail(t, f, "console-admin@example.com")
	signIn, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = signIn.Rollback() }()
	if _, err := signIn.Exec(`SELECT 1 FROM principals WHERE id = $1 FOR UPDATE`, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := signIn.Exec(`DELETE FROM platform_role_assignments WHERE principal_id = $1 AND source = 'idp'`, f.actor.ID); err != nil {
		t.Fatal(err)
	}
	var revokeErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		revokeErr = f.store.RevokeMember(ctx, adminActor(admin), admin, "console-admin@example.com", bothRoles)
	})
	// The revocation waits on the identity provider row the sign-in deletes.
	waitForLockWaiters(t, f, 1)
	if err := signIn.Commit(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if !errors.Is(revokeErr, platformdomain.ErrLastAdmin) {
		t.Fatalf("revoke the last admin during a sign-in: %v", revokeErr)
	}
	var admins int
	if err := f.owner.QueryRow(`SELECT count(*) FROM platform_role_assignments WHERE builtin_role = 'admin:platform'`).Scan(&admins); err != nil || admins != 1 {
		t.Fatalf("admins=%d err=%v", admins, err)
	}
}

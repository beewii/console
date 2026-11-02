//go:build integration

package persistence

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

type correctionFixture struct {
	platformStoreFixture
	admin platformdomain.Actor
}

func newCorrectionFixture(t *testing.T) correctionFixture {
	t.Helper()
	f := newPlatformStoreFixture(t)
	return correctionFixture{f, platformdomain.Actor{PrincipalID: f.actor.ID, PlatformRole: f.actor.PlatformRole}}
}

func (f correctionFixture) tenant(t *testing.T, slug, ownerEmail string) (tenantID, userID string) {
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

func (f correctionFixture) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := f.owner.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func (f correctionFixture) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var count int
	if err := f.owner.QueryRow(query, args...).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f correctionFixture) facts(t *testing.T, tenantID, eventType string) int {
	t.Helper()
	return f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND event_type = $2`, tenantID, eventType)
}

func (f correctionFixture) ownerEmail(t *testing.T, userID string) string {
	t.Helper()
	var email string
	if err := f.owner.QueryRow(`SELECT email FROM users WHERE id = $1`, userID).Scan(&email); err != nil {
		t.Fatal(err)
	}
	return email
}

func TestPlatformRenamePublishesTheChangeOnce(t *testing.T) {
	f := newCorrectionFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "renamed", "owner@renamed.test")
	if err := f.store.RenameTenant(ctx, f.admin, tenantID, "Renamed"); err != nil {
		t.Fatal(err)
	}
	tenant, err := f.store.Tenant(ctx, tenantID)
	if err != nil || tenant.Name != "Renamed" {
		t.Fatalf("tenant=%+v %v", tenant, err)
	}
	if got := f.facts(t, tenantID, "tenant.updated.v1"); got != 1 {
		t.Fatalf("tenant.updated facts=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE action = 'tenant.updated' AND subject_id = $1 AND actor_principal_id = $2`, tenantID, f.actor.ID); got != 1 {
		t.Fatalf("platform audit rows=%d", got)
	}
	// An unchanged name writes nothing.
	if err := f.store.RenameTenant(ctx, f.admin, tenantID, "Renamed"); err != nil {
		t.Fatal(err)
	}
	if got := f.facts(t, tenantID, "tenant.updated.v1"); got != 1 {
		t.Fatalf("no-op published: facts=%d", got)
	}
	if err := f.store.RenameTenant(ctx, f.admin, "99999999-0000-0000-0000-000000000000", "Renamed"); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}
	deleteTenant(t, f.platformStoreFixture, tenantID)
	if err := f.store.RenameTenant(ctx, f.admin, tenantID, "Too late"); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("deleted tenant: %v", err)
	}
}

func deleteTenant(t *testing.T, f platformStoreFixture, tenantID string) {
	t.Helper()
	life := NewLifecycleStore(journalPool(t, f, "console_provisioner"))
	if _, err := life.ScheduleDeletion(t.Context(), journalActor, "tenant", tenantID, tenantID, nil, time.Hour); err != nil {
		t.Fatal(err)
	}
}

// The tenant shell writes as console_app, like the platform shell, but audits
// under the owner's account in the tenant journal.
func TestOwnerRenameIsAuditedUnderTheOwner(t *testing.T) {
	f := newCorrectionFixture(t)
	ctx := t.Context()
	tenantID, userID := f.tenant(t, "owned", "owner@owned.test")
	store := NewTenancyStore(f.store.pool)
	actor := tenantdomain.Actor{TenantID: tenantID, UserID: userID, TenantRole: tenantdomain.TenantRoleOwner}
	if err := store.RenameTenant(ctx, actor, "Owned"); err != nil {
		t.Fatal(err)
	}
	tenant, err := store.Tenant(ctx, tenantID)
	if err != nil || tenant.Name != "Owned" || tenant.Slug != "owned" || tenant.Status != tenantdomain.StatusActive {
		t.Fatalf("tenant=%+v %v", tenant, err)
	}
	if got := f.facts(t, tenantID, "tenant.updated.v1"); got != 1 {
		t.Fatalf("tenant.updated facts=%d", got)
	}
	events, err := store.ListEvents(ctx, tenantID, 10)
	if err != nil || len(events) == 0 || events[0].Action != tenantdomain.EventTenantUpdated || events[0].ActorUserID != userID || events[0].SubjectID != tenantID {
		t.Fatalf("events=%+v %v", events, err)
	}
	if err := store.RenameTenant(ctx, actor, "Owned"); err != nil {
		t.Fatal(err)
	}
	if got := f.facts(t, tenantID, "tenant.updated.v1"); got != 1 {
		t.Fatalf("no-op published: facts=%d", got)
	}
	deleteTenant(t, f.platformStoreFixture, tenantID)
	if err := store.RenameTenant(ctx, actor, "Too late"); !errors.Is(err, tenantdomain.ErrDeleted) {
		t.Fatalf("deleted tenant: %v", err)
	}
}

func TestCorrectInitialOwnerReplacesTheAddressAndRevokesAccess(t *testing.T) {
	f := newCorrectionFixture(t)
	ctx := t.Context()
	// Named with the administrator's own address, so the account is linked and
	// grants them access until the correction.
	tenantID, userID := f.tenant(t, "typo", f.actor.Email)
	accesses, err := f.userStore.ListPrincipalTenants(ctx, f.actor.ID)
	if err != nil || len(accesses) != 1 {
		t.Fatalf("accesses=%+v %v", accesses, err)
	}
	f.exec(t, `UPDATE users SET display_name = 'Wrong person' WHERE id = $1`, userID)
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent', sent_at = now() WHERE user_id = $1`, userID)
	if err := f.store.CorrectInitialOwner(ctx, f.admin, tenantID, "right@typo.test"); err != nil {
		t.Fatal(err)
	}
	var email string
	var displayName, principal *string
	if err := f.owner.QueryRow(`SELECT email, display_name, principal_id::text FROM users WHERE id = $1`, userID).Scan(&email, &displayName, &principal); err != nil {
		t.Fatal(err)
	}
	if email != "right@typo.test" || displayName != nil || principal != nil {
		t.Fatalf("email=%q displayName=%v principal=%v", email, displayName, principal)
	}
	if accesses, err := f.userStore.ListPrincipalTenants(ctx, f.actor.ID); err != nil || len(accesses) != 0 {
		t.Fatalf("access survived the correction: %+v %v", accesses, err)
	}
	// The change reaches the applications once, as a member change.
	if got := f.facts(t, tenantID, "member.updated.v1"); got != 1 {
		t.Fatalf("member.updated facts=%d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE event_type LIKE '%owner_corrected%'`); got != 0 {
		t.Fatalf("the administrator's record was published %d times", got)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND resource_key::text LIKE '%@%'`, tenantID); got != 0 {
		t.Fatal("an address reached the publication")
	}
	// The customer sees the act, without the administrator.
	events, err := NewTenancyStore(f.store.pool).ListEvents(ctx, tenantID, 10)
	if err != nil || len(events) == 0 {
		t.Fatalf("events=%+v %v", events, err)
	}
	if got := events[0]; got.Action != tenantdomain.EventAccountUpdated || got.ActorURI != "urn:console:actor:platform" || got.ActorUserID != "" || got.SubjectID != userID {
		t.Fatalf("tenant journal=%+v", got)
	}
	// The operator keeps who did it.
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE action = 'tenant.owner_corrected' AND subject_id = $1 AND actor_principal_id = $2`, tenantID, f.actor.ID); got != 1 {
		t.Fatalf("platform audit rows=%d", got)
	}
	platformEvents, err := f.store.TenantEvents(ctx, tenantID, 10)
	if err != nil || len(platformEvents) == 0 || platformEvents[0].Action != "tenant.owner_corrected" {
		t.Fatalf("platform events=%+v %v", platformEvents, err)
	}
	// The access email goes out again, to the new address.
	message, err := NewAccessEmailStore(f.store.pool).Claim(ctx, time.Now().Add(time.Minute), time.Minute, 5)
	if err != nil || message.UserID != userID || message.Recipient != "right@typo.test" {
		t.Fatalf("message=%+v %v", message, err)
	}
}

// A message not yet delivered needs no reset: the worker reads the address only
// when it delivers.
func TestCorrectInitialOwnerKeepsAPendingMessage(t *testing.T) {
	f := newCorrectionFixture(t)
	ctx := t.Context()
	tenantID, userID := f.tenant(t, "pending", "wrong@pending.test")
	if err := f.store.CorrectInitialOwner(ctx, f.admin, tenantID, "right@pending.test"); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE user_id = $1 AND status = 'pending'`, userID); got != 1 {
		t.Fatalf("pending messages=%d", got)
	}
	message, err := NewAccessEmailStore(f.store.pool).Claim(ctx, time.Now().Add(time.Minute), time.Minute, 5)
	if err != nil || message.Recipient != "right@pending.test" {
		t.Fatalf("message=%+v %v", message, err)
	}
}

// Entering the current address behaves like any correction seen from the form,
// so the form cannot be used to confirm an address, and it writes no fact.
func TestCorrectInitialOwnerWithTheSameAddressOnlySendsAgain(t *testing.T) {
	f := newCorrectionFixture(t)
	ctx := t.Context()
	tenantID, userID := f.tenant(t, "same", "same@same.test")
	f.exec(t, `UPDATE access_email_outbox SET status = 'failed' WHERE user_id = $1`, userID)
	if err := f.store.CorrectInitialOwner(ctx, f.admin, tenantID, "same@same.test"); err != nil {
		t.Fatal(err)
	}
	if got := f.facts(t, tenantID, "member.updated.v1"); got != 0 {
		t.Fatalf("unchanged address published %d facts", got)
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE action = 'tenant.owner_corrected'`); got != 0 {
		t.Fatalf("unchanged address audited %d times", got)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE user_id = $1 AND status = 'pending'`, userID); got != 1 {
		t.Fatal("access email not queued again")
	}
}

func TestCorrectInitialOwnerRefusals(t *testing.T) {
	f := newCorrectionFixture(t)
	ctx := t.Context()
	for _, test := range []struct {
		name    string
		address string
		arrange func(t *testing.T, tenantID, userID string)
		want    error
	}{
		{"another account holds the address", "taken@refused.test", func(t *testing.T, tenantID, userID string) {
			actor := tenantdomain.Actor{TenantID: tenantID, UserID: userID, TenantRole: tenantdomain.TenantRoleOwner}
			if _, err := NewTenancyStore(f.store.pool).CreateAccount(ctx, actor, tenantdomain.AccountCreation{TenantID: tenantID, Email: "taken@refused.test", TenantRole: tenantdomain.TenantRoleMember}); err != nil {
				t.Fatal(err)
			}
		}, platformdomain.ErrConflict},
		{"the administrator's own address", f.actor.Email, func(*testing.T, string, string) {}, platformdomain.ErrConflict},
		{"the owner signed in", "right@refused.test", func(t *testing.T, _, userID string) {
			f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, userID)
		}, platformdomain.ErrConflict},
		{"the account is suspended", "right@refused.test", func(t *testing.T, _, userID string) {
			f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, userID)
		}, platformdomain.ErrConflict},
		{"the first account is no longer an owner", "right@refused.test", func(t *testing.T, _, userID string) {
			f.exec(t, `UPDATE users SET tenant_role = 'member' WHERE id = $1`, userID)
		}, platformdomain.ErrConflict},
		{"a delivery is under way", "right@refused.test", func(t *testing.T, _, userID string) {
			f.exec(t, `UPDATE access_email_outbox SET status = 'processing', lease_expires_at = now() + interval '1 minute' WHERE user_id = $1`, userID)
		}, platformdomain.ErrConflict},
		{"the tenant is suspended", "right@refused.test", func(t *testing.T, tenantID, _ string) {
			if err := f.store.SetTenantStatus(ctx, f.admin, tenantID, platformdomain.StatusSuspended); err != nil {
				t.Fatal(err)
			}
		}, platformdomain.ErrConflict},
		{"the tenant is deleted", "right@refused.test", func(t *testing.T, tenantID, _ string) {
			deleteTenant(t, f.platformStoreFixture, tenantID)
		}, platformdomain.ErrConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			slug := strings.ReplaceAll(strings.ReplaceAll(test.name, "'", ""), " ", "-")
			tenantID, userID := f.tenant(t, slug, "wrong@refused.test")
			test.arrange(t, tenantID, userID)
			if err := f.store.CorrectInitialOwner(ctx, f.admin, tenantID, test.address); !errors.Is(err, test.want) {
				t.Fatalf("error=%v want=%v", err, test.want)
			}
			if got := f.ownerEmail(t, userID); got != "wrong@refused.test" {
				t.Fatalf("email changed to %q", got)
			}
			if got := f.facts(t, tenantID, "member.updated.v1"); got != 0 {
				t.Fatalf("refusal published %d facts", got)
			}
		})
	}
	if err := f.store.CorrectInitialOwner(ctx, f.admin, "99999999-0000-0000-0000-000000000000", "right@refused.test"); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}
}

// console_app writes the fixed platform URI through the function, and no other.
func TestConsoleAppCannotWriteAnyOtherURIActor(t *testing.T) {
	f := newCorrectionFixture(t)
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

func TestOwnerSignalFollowsSignInsAndSurvivesEmailRetention(t *testing.T) {
	f := newCorrectionFixture(t)
	ctx := t.Context()
	tenantID, userID := f.tenant(t, "signal", "owner@signal.test")
	assertSignal := func(state platformdomain.OwnerState, email string) {
		t.Helper()
		tenant, err := f.store.Tenant(ctx, tenantID)
		if err != nil || tenant.OwnerState != state || tenant.InitialEmailStatus != email {
			t.Fatalf("tenant=%+v %v, want state=%s email=%s", tenant, err, state, email)
		}
		listed, err := f.store.ListTenants(ctx)
		if err != nil || len(listed) != 1 || listed[0].OwnerState != state || listed[0].InitialEmailStatus != email {
			t.Fatalf("listed=%+v %v", listed, err)
		}
	}
	assertSignal(platformdomain.OwnerNeverSignedIn, "pending")
	f.exec(t, `UPDATE access_email_outbox SET status = 'sent', sent_at = now() WHERE user_id = $1`, userID)
	assertSignal(platformdomain.OwnerNeverSignedIn, "sent")

	// A later account's message says nothing about the first owner, even once
	// the first owner's row has been retired.
	actor := tenantdomain.Actor{TenantID: tenantID, UserID: userID, TenantRole: tenantdomain.TenantRoleOwner}
	member, err := NewTenancyStore(f.store.pool).CreateAccount(ctx, actor, tenantdomain.AccountCreation{TenantID: tenantID, Email: "member@signal.test", TenantRole: tenantdomain.TenantRoleMember})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `DELETE FROM access_email_outbox WHERE user_id = $1`, userID)
	f.exec(t, `INSERT INTO access_email_outbox (message_type, tenant_id, user_id, status) VALUES ('access_email.send.v1', $1, $2, 'failed')
		ON CONFLICT (message_type, tenant_id, user_id) DO UPDATE SET status = 'failed'`, tenantID, member.UserID)
	assertSignal(platformdomain.OwnerNeverSignedIn, "not_queued")
	tenant, err := f.store.Tenant(ctx, tenantID)
	if err != nil || !tenant.OwnerNeedsAttention() {
		t.Fatalf("retired email hides the owner who never came: %+v %v", tenant, err)
	}

	f.exec(t, `UPDATE users SET first_login_at = now() WHERE id = $1`, userID)
	assertSignal(platformdomain.OwnerActive, "not_queued")
	if tenant, err = f.store.Tenant(ctx, tenantID); err != nil || tenant.OwnerNeedsAttention() {
		t.Fatalf("active owner flagged: %+v %v", tenant, err)
	}
	f.exec(t, `UPDATE users SET disabled_at = now() WHERE id = $1`, userID)
	assertSignal(platformdomain.OwnerMissing, "not_queued")
}

// The signal scopes itself to one tenant, and leaves the caller's scope as found.
func TestOwnerSignalRestoresTheTenantScope(t *testing.T) {
	f := newCorrectionFixture(t)
	ctx := t.Context()
	first, _ := f.tenant(t, "first", "owner@first.test")
	second, _ := f.tenant(t, "second", "owner@second.test")
	err := withTenant(ctx, f.store.pool, first, func(tx pgx.Tx) error {
		var state, email, scope string
		if err := tx.QueryRow(ctx, `SELECT owner_state, initial_email_status, current_setting('app.tenant_id') FROM tenant_owner_signal($1)`, second).Scan(&state, &email, &scope); err != nil {
			return err
		}
		if state != "never_signed_in" {
			t.Errorf("state=%s", state)
		}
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
}

// An application keeps a slug reserved after a tenant moved away from it, so the
// address check and the creation both refuse it.
func TestAddressTakenHonorsWhatApplicationsStillReserve(t *testing.T) {
	f := newCorrectionFixture(t)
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

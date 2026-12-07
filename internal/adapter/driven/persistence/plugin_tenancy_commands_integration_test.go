//go:build integration

package persistence

import (
	"bytes"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	authdomain "github.com/beewii/console/internal/core/auth/domain"
	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

const (
	pluginURI     = "urn:console:actor:plugin:billing"
	pluginRequest = "0123456789abcdef0123456789abcdef"
)

func pluginActor() platformdomain.Actor {
	return platformdomain.PluginActor("billing", pluginRequest)
}

// A tenant a plugin creates is the tenant an administrator creates, with the
// plugin as the actor of both journals and no principal anywhere.
func TestPluginCreatesATenantUnderItsOwnActor(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	created, err := f.store.CreateTenant(ctx, pluginActor(), platformdomain.CreateTenant{Slug: "plugged", Name: "Plugged", Domain: "plugged.console.test", OwnerEmail: f.actor.Email})
	if err != nil {
		t.Fatal(err)
	}
	// The administrator's own address does not link the owner: a plugin has
	// no principal.
	if got := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND tenant_role = 'owner' AND principal_id IS NULL`, created.ID); got != 1 {
		t.Fatalf("unlinked owners = %d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE tenant_id = $1 AND message_type = 'access_email.send.v1'`, created.ID); got != 1 {
		t.Fatalf("access emails = %d", got)
	}
	for _, action := range []string{"tenant.created", "tenant_domain.created"} {
		if got := f.count(t, `SELECT count(*) FROM platform_events WHERE action = $1 AND actor_uri = $2 AND actor_principal_id IS NULL AND request_id = $3`, action, pluginURI, pluginRequest); got != 1 {
			t.Errorf("platform journal %s = %d", action, got)
		}
	}
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND actor_uri = $2 AND request_id = $3`, created.ID, pluginURI, pluginRequest); got != 3 {
		t.Fatalf("tenant journal records under the plugin = %d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND actor_uri <> $2`, created.ID, pluginURI); got != 0 {
		t.Fatalf("tenant journal records under another actor = %d", got)
	}
	for _, event := range []string{"tenant.created.v1", "tenant_domain.created.v1", "member.created.v1", "organization.created.v1", "organization_membership.granted.v1"} {
		if got := f.facts(t, created.ID, event); got != 1 {
			t.Errorf("%s published %d times", event, got)
		}
	}
	// The administrator shell reads the plugin as the actor.
	events, err := f.store.AuditEvents(ctx, platformdomain.AuditFilter{Action: "tenant.created"}, 0, 10)
	if err != nil || len(events) != 1 || events[0].Actor != pluginURI || events[0].Unattributed {
		t.Fatalf("audit = %+v %v", events, err)
	}

	// The same slug is taken, and nothing of the second attempt stays.
	if _, err := f.store.CreateTenant(ctx, pluginActor(), platformdomain.CreateTenant{Slug: "plugged", Name: "Again", OwnerEmail: "other@example.com"}); !errors.Is(err, platformdomain.ErrConflict) {
		t.Fatalf("duplicate slug: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE action = 'tenant.created'`); got != 1 {
		t.Fatalf("tenant.created records = %d", got)
	}
}

func TestPluginChangesATenantLifecycleUnderItsOwnActor(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "lifecycle", "owner@lifecycle.test")
	plugin := pluginActor()

	if err := f.store.SetTenantStatus(ctx, plugin, tenantID, platformdomain.StatusSuspended); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id = $1 AND action = 'tenant.status_changed' AND actor_uri = $2`, tenantID, pluginURI); got != 1 {
		t.Fatalf("status records = %d", got)
	}

	if err := f.store.ScheduleTenantDeletion(ctx, plugin, tenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ScheduleTenantDeletion(ctx, plugin, tenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND action = 'tenant.deleted' AND actor_uri = $2`, tenantID, pluginURI); got != 1 {
		t.Fatalf("deletion journal = %d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM resource_deletions WHERE tenant_id = $1 AND actor_uri = $2`, tenantID, pluginURI); got != 1 {
		t.Fatalf("deletion actor = %d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id = $1 AND action = 'tenant.deletion_scheduled' AND actor_uri = $2`, tenantID, pluginURI); got != 1 {
		t.Fatalf("deletion audit = %d", got)
	}

	if err := f.store.CancelTenantDeletion(ctx, plugin, tenantID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CancelTenantDeletion(ctx, plugin, tenantID); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND action = 'tenant.updated' AND actor_uri = $2`, tenantID, pluginURI); got != 1 {
		t.Fatalf("cancellation journal = %d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id = $1 AND action = 'tenant.deletion_cancelled' AND actor_uri = $2`, tenantID, pluginURI); got != 1 {
		t.Fatalf("cancellation audit = %d", got)
	}
	tenant, err := f.store.Tenant(ctx, tenantID)
	if err != nil || tenant.Status != platformdomain.StatusSuspended {
		t.Fatalf("a cancelled deletion leaves the tenant suspended: %+v %v", tenant, err)
	}

	// The administrator's cancellation still names the platform.
	if err := f.store.ScheduleTenantDeletion(ctx, f.admin, tenantID, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CancelTenantDeletion(ctx, f.admin, tenantID); err != nil {
		t.Fatal(err)
	}
	if got := f.journal(t, tenantID, "tenant.updated", tenantID); got != 1 {
		t.Fatalf("platform cancellation journal = %d", got)
	}
	if err := f.store.CancelTenantDeletion(ctx, plugin, unknownTenant); err != nil {
		t.Fatalf("cancelling nothing: %v", err)
	}
	if err := f.store.SetTenantStatus(ctx, plugin, unknownTenant, platformdomain.StatusSuspended); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("status of an unknown tenant: %v", err)
	}
	if err := f.store.ScheduleTenantDeletion(ctx, plugin, unknownTenant, time.Hour); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("deletion of an unknown tenant: %v", err)
	}
}

// The functions that write under a plugin's actor serve the console only, and
// refuse a name that is not a plugin's.
func TestPluginJournalFunctionsServeTheConsoleOnly(t *testing.T) {
	f := newRecordFixture(t)
	for _, function := range []string{
		"plugin_schedule_tenant_deletion(uuid, text, text, bigint)",
		"plugin_cancel_tenant_deletion(uuid, text, text)",
		"record_plugin_tenancy_event(uuid, text, text, text, text, text)",
		"cancel_resource_deletion(text, uuid, uuid, text, text)",
	} {
		for _, role := range []string{"console_plugin", "console_plugin_platform", "public"} {
			var allowed bool
			if err := f.owner.QueryRow(`SELECT has_function_privilege($1, $2, 'EXECUTE')`, role, function).Scan(&allowed); err != nil {
				t.Fatal(err)
			}
			if allowed {
				t.Errorf("%s may execute %s", role, function)
			}
		}
	}
	tenantID, _ := f.tenant(t, "names", "owner@names.test")
	for _, plugin := range []string{"Billing", "billing:x", "-billing", "billing\x27--"} {
		if err := f.store.ScheduleTenantDeletion(t.Context(), platformdomain.Actor{Plugin: plugin}, tenantID, time.Hour); err == nil {
			t.Errorf("plugin name %q accepted", plugin)
		}
	}
	if _, err := f.owner.Exec(`INSERT INTO platform_events (actor_principal_id, actor_uri, action, subject_type, subject_id) VALUES ($1, $2, 'tenant.updated', 'tenant', $3)`, f.actor.ID, pluginURI, tenantID); err == nil {
		t.Fatal("a record named a principal and a plugin")
	}
}

func TestPluginSetsATenantMemberLimitOffTheChangeFeed(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, _ := f.tenant(t, "limited", "owner@limited.test")
	version := f.version(t, tenantID)
	published := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1`, tenantID)

	if err := f.store.SetTenantLimits(ctx, pluginActor(), tenantID, 4294967295); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetTenantLimits(ctx, pluginActor(), tenantID, 4294967295); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM tenants WHERE id = $1 AND max_active_members = 4294967295`, tenantID); got != 1 {
		t.Fatal("the limit was not stored")
	}
	if got := f.count(t, `SELECT count(*) FROM platform_events WHERE subject_id = $1 AND action = 'tenant.limits_changed' AND actor_uri = $2`, tenantID, pluginURI); got != 1 {
		t.Fatalf("limit records = %d", got)
	}
	if got := f.count(t, `SELECT count(*) FROM change_publication WHERE tenant_id = $1`, tenantID); got != published {
		t.Fatalf("a limit reached the change feed: %d facts, %d before", got, published)
	}
	if !f.version(t, tenantID).Equal(version) {
		t.Fatal("a limit changed the tenant's version")
	}
	if err := f.store.SetTenantLimits(ctx, pluginActor(), unknownTenant, 1); !errors.Is(err, platformdomain.ErrNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}
	deleteTenant(t, f.platformStoreFixture, tenantID)
	if err := f.store.SetTenantLimits(ctx, pluginActor(), tenantID, 1); !errors.Is(err, platformdomain.ErrRefused) {
		t.Fatalf("deleted tenant: %v", err)
	}
}

// memberLimitFixture is a tenant with its owner and a limit of two active
// members, so one seat is left.
type memberLimitFixture struct {
	recordFixture
	tenantID, ownerID string
	owner             tenantdomain.Actor
}

func newMemberLimitFixture(t *testing.T) memberLimitFixture {
	t.Helper()
	f := newRecordFixture(t)
	tenantID, ownerID := f.tenant(t, "seats", "owner@seats.test")
	if err := f.store.SetTenantLimits(t.Context(), pluginActor(), tenantID, 2); err != nil {
		t.Fatal(err)
	}
	return memberLimitFixture{f, tenantID, ownerID, tenantdomain.Actor{TenantID: tenantID, UserID: ownerID, TenantRole: tenantdomain.TenantRoleOwner}}
}

func TestTheMemberLimitRefusesEveryAccountBeyondIt(t *testing.T) {
	f := newMemberLimitFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(f.store.pool)
	member, err := tenancy.CreateAccount(ctx, f.owner, tenantdomain.AccountCreation{TenantID: f.tenantID, Email: "first@seats.test", TenantRole: tenantdomain.TenantRoleMember})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.CreateAccount(ctx, f.owner, tenantdomain.AccountCreation{TenantID: f.tenantID, Email: "second@seats.test", TenantRole: tenantdomain.TenantRoleMember}); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("an account beyond the limit: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND email = 'second@seats.test'`, f.tenantID); got != 0 {
		t.Fatal("the refused account stayed")
	}
	if got := f.count(t, `SELECT count(*) FROM access_email_outbox WHERE tenant_id = $1`, f.tenantID); got != 2 {
		t.Fatalf("access emails = %d, the refused account queued one", got)
	}
	// An active account changes freely at the limit.
	if _, err := tenancy.SetAccountTenantRole(ctx, f.owner, member.UserID, tenantdomain.TenantRoleOwner); err != nil {
		t.Fatalf("a change to an active account at the limit: %v", err)
	}
	// A suspension frees a seat, and its reactivation needs one.
	if _, err := tenancy.SetAccountStatus(ctx, f.owner, member.UserID, tenantdomain.StatusSuspended); err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.CreateAccount(ctx, f.owner, tenantdomain.AccountCreation{TenantID: f.tenantID, Email: "third@seats.test", TenantRole: tenantdomain.TenantRoleMember}); err != nil {
		t.Fatalf("an account on a freed seat: %v", err)
	}
	if _, err := tenancy.SetAccountStatus(ctx, f.owner, member.UserID, tenantdomain.StatusActive); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("a reactivation beyond the limit: %v", err)
	}
	// The platform recovers no owner beyond the limit either.
	if err := f.store.AddOwner(ctx, f.admin, f.tenantID, platformdomain.NewContact{Email: "rescue@seats.test", DisplayName: "Rescue"}); !errors.Is(err, platformdomain.ErrMemberLimit) {
		t.Fatalf("an owner beyond the limit: %v", err)
	}
	// A lower limit blocks growth only; 0 removes it.
	if err := f.store.SetTenantLimits(ctx, pluginActor(), f.tenantID, 1); err != nil {
		t.Fatal(err)
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND disabled_at IS NULL`, f.tenantID); got != 2 {
		t.Fatalf("a lower limit suspended accounts: %d active", got)
	}
	if err := f.store.SetTenantLimits(ctx, pluginActor(), f.tenantID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.SetAccountStatus(ctx, f.owner, member.UserID, tenantdomain.StatusActive); err != nil {
		t.Fatalf("a reactivation without a limit: %v", err)
	}
}

func TestTheMemberLimitHoldsInTheProvisioningAPI(t *testing.T) {
	f := newMemberLimitFixture(t)
	ctx := t.Context()
	users := NewUserStore(journalPool(t, f.platformStoreFixture, "console_provisioner"))
	actor := authdomain.ProvisioningActor(journalActor)
	account := func(id, email string, status authdomain.AccountStatus) authdomain.AccountProvisioning {
		return authdomain.AccountProvisioning{TenantID: f.tenantID, UserID: id, Email: email, TenantRole: "member", Status: status}
	}
	const first, second = "91000000-0000-4000-8000-000000000001", "91000000-0000-4000-8000-000000000002"
	if _, err := users.EnsureUser(ctx, actor, account(first, "first@seats.test", authdomain.AccountActive), nil); err != nil {
		t.Fatal(err)
	}
	// The same active account again, renamed, is not a new seat.
	renamed := account(first, "first@seats.test", authdomain.AccountActive)
	renamed.DisplayName = "First"
	if _, err := users.EnsureUser(ctx, actor, renamed, nil); err != nil {
		t.Fatalf("an unchanged active account at the limit: %v", err)
	}
	if _, err := users.EnsureUser(ctx, actor, account(second, "second@seats.test", authdomain.AccountActive), nil); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("an active account beyond the limit: %v", err)
	}
	// A suspended account takes no seat, and activating it needs one.
	if _, err := users.EnsureUser(ctx, actor, account(second, "second@seats.test", authdomain.AccountSuspended), nil); err != nil {
		t.Fatalf("a suspended account at the limit: %v", err)
	}
	if _, err := users.EnsureUser(ctx, actor, account(second, "second@seats.test", authdomain.AccountActive), nil); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("an activation beyond the limit: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND subject_id = $2 AND action = 'account.status_changed'`, f.tenantID, second); got != 0 {
		t.Fatal("a refused activation was journaled")
	}
	// Below a lowered limit, an active account still changes: the upsert's
	// insert attempt is no new seat.
	if err := f.store.SetTenantLimits(ctx, pluginActor(), f.tenantID, 1); err != nil {
		t.Fatal(err)
	}
	renamed.DisplayName = "First again"
	if _, err := users.EnsureUser(ctx, actor, renamed, nil); err != nil {
		t.Fatalf("an active account changed below a lowered limit: %v", err)
	}
	if _, err := users.EnsureUser(ctx, actor, account(second, "second@seats.test", authdomain.AccountActive), nil); !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("an activation below a lowered limit: %v", err)
	}
}

// Two writers racing for the last seat, through either role and either path,
// never both get it.
func TestTheLastSeatGoesToOneWriter(t *testing.T) {
	f := newMemberLimitFixture(t)
	ctx := t.Context()
	tenancy := NewTenancyStore(f.store.pool)
	suspended, err := tenancy.CreateAccount(ctx, f.owner, tenantdomain.AccountCreation{TenantID: f.tenantID, Email: "waiting@seats.test", TenantRole: tenantdomain.TenantRoleMember})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tenancy.SetAccountStatus(ctx, f.owner, suspended.UserID, tenantdomain.StatusSuspended); err != nil {
		t.Fatal(err)
	}
	users := NewUserStore(journalPool(t, f.platformStoreFixture, "console_provisioner"))
	for round := range 5 {
		start := make(chan struct{})
		errs := make([]error, 3)
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			<-start
			_, errs[0] = tenancy.SetAccountStatus(ctx, f.owner, suspended.UserID, tenantdomain.StatusActive)
		}()
		go func() {
			defer wg.Done()
			<-start
			_, errs[1] = tenancy.CreateAccount(ctx, f.owner, tenantdomain.AccountCreation{TenantID: f.tenantID, Email: fmt.Sprintf("racer%d@seats.test", round), TenantRole: tenantdomain.TenantRoleMember})
		}()
		go func() {
			defer wg.Done()
			<-start
			_, errs[2] = users.EnsureUser(ctx, authdomain.ProvisioningActor(journalActor), authdomain.AccountProvisioning{
				TenantID: f.tenantID, UserID: fmt.Sprintf("92000000-0000-4000-8000-%012d", round), Email: fmt.Sprintf("provisioned%d@seats.test", round), TenantRole: "member", Status: authdomain.AccountActive}, nil)
		}()
		close(start)
		wg.Wait()
		won := 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, tenantdomain.ErrMemberLimit):
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if active := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND disabled_at IS NULL AND deleted_at IS NULL`, f.tenantID); won != 1 || active != 2 {
			t.Fatalf("round %d: %d writers won, %d active accounts: %v", round, won, active, errs)
		}
		// Free the seat for the next round.
		f.exec(t, `UPDATE users SET disabled_at = now() WHERE tenant_id = $1 AND id <> $2 AND disabled_at IS NULL`, f.tenantID, f.ownerID)
	}
}

// Platform contacts read committed data whatever the connection default: under
// a repeatable read default, two of them would both take the last seat.
func TestPlatformContactsRaceForTheLastSeatUnderRepeatableRead(t *testing.T) {
	f := newMemberLimitFixture(t)
	parsed, err := url.Parse(roleDatabaseURL(t, f.databaseURL, "console_app", "console_app"))
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("default_transaction_isolation", "repeatable read")
	parsed.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	pool, err := Open(t.Context(), parsed.String(), 4)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	store := NewPlatformStore(pool)
	for round := range 5 {
		start := make(chan struct{})
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = store.AddContact(t.Context(), f.admin, f.tenantID, platformdomain.NewContact{Email: fmt.Sprintf("contact%d-%d@seats.test", round, i), DisplayName: "Contact", Functions: []string{"privacy"}})
			}()
		}
		close(start)
		wg.Wait()
		won := 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, platformdomain.ErrMemberLimit):
				t.Fatalf("round %d: %v", round, err)
			}
		}
		if active := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND disabled_at IS NULL AND deleted_at IS NULL`, f.tenantID); won != 1 || active != 2 {
			t.Fatalf("round %d: %d writers won, %d active accounts: %v", round, won, active, errs)
		}
		f.exec(t, `UPDATE users SET disabled_at = now() WHERE tenant_id = $1 AND id <> $2 AND disabled_at IS NULL`, f.tenantID, f.ownerID)
	}
}

// A first limit waits for a member write in flight: the write counts, and the
// next one is refused.
func TestAFirstLimitWaitsForAMemberWriteInFlight(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	tenantID, ownerID := f.tenant(t, "inflight", "owner@inflight.test")
	owner := tenantdomain.Actor{TenantID: tenantID, UserID: ownerID, TenantRole: tenantdomain.TenantRoleOwner}
	tenancy := NewTenancyStore(f.store.pool)
	// A product write holds the shared lifecycle lock, as every writer does,
	// and creates an account under no limit.
	inFlight, err := f.owner.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inFlight.Rollback() }()
	if _, err := inFlight.Exec(`SELECT pg_advisory_xact_lock_shared(1935761755,2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := inFlight.Exec(`INSERT INTO users (tenant_id, email) VALUES ($1, 'inflight@inflight.test')`, tenantID); err != nil {
		t.Fatal(err)
	}
	limited := make(chan error, 1)
	go func() { limited <- f.store.SetTenantLimits(ctx, pluginActor(), tenantID, 2) }()
	created := make(chan error, 1)
	go func() {
		// Started after the limit, so it queues behind it.
		time.Sleep(100 * time.Millisecond)
		_, err := tenancy.CreateAccount(ctx, owner, tenantdomain.AccountCreation{TenantID: tenantID, Email: "late@inflight.test", TenantRole: tenantdomain.TenantRoleMember})
		created <- err
	}()
	select {
	case err := <-limited:
		t.Fatalf("the limit did not wait for the write in flight: %v", err)
	case err := <-created:
		t.Fatalf("an account went in before the write in flight committed: %v", err)
	case <-time.After(400 * time.Millisecond):
	}
	if err := inFlight.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-limited; err != nil {
		t.Fatal(err)
	}
	if err := <-created; !errors.Is(err, tenantdomain.ErrMemberLimit) {
		t.Fatalf("an account beyond the first limit: %v", err)
	}
	if got := f.count(t, `SELECT count(*) FROM users WHERE tenant_id = $1 AND disabled_at IS NULL AND deleted_at IS NULL`, tenantID); got != 2 {
		t.Fatalf("active accounts = %d, limit 2", got)
	}
}

// The end-of-contract export goes to the customer: a plugin's acts read as the
// platform operator's.
func TestTheTenantExportHidesThePlugin(t *testing.T) {
	f := newRecordFixture(t)
	ctx := t.Context()
	created, err := f.store.CreateTenant(ctx, pluginActor(), platformdomain.CreateTenant{Slug: "exported", Name: "Exported", Domain: "exported.console.test", OwnerEmail: "owner@exported.test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.ScheduleTenantDeletion(ctx, pluginActor(), created.ID, time.Hour); err != nil {
		t.Fatal(err)
	}
	var export bytes.Buffer
	if _, err := NewProvisioningReadStore(journalPool(t, f.platformStoreFixture, "console_provisioner")).ExportTenant(ctx, created.ID, &export); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(export.Bytes(), []byte("billing")) || bytes.Contains(export.Bytes(), []byte("actor:plugin")) {
		t.Fatalf("the export names the plugin: %s", export.String())
	}
	if !bytes.Contains(export.Bytes(), []byte(`"actor_uri": "urn:console:actor:platform"`)) && !bytes.Contains(export.Bytes(), []byte(`"actor_uri":"urn:console:actor:platform"`)) {
		t.Fatalf("the export lacks the platform actor: %s", export.String())
	}
}

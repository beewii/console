//go:build integration

package persistence

import (
	"testing"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	"github.com/beewii/console/internal/core/tenancy/domain"
)

func TestAccountLocaleIsWrittenAuditedAndPublishedOnce(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	created, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()},
		platformdomain.CreateTenant{Slug: "acme", Name: "Acme", Domain: "acme.console.test", OwnerEmail: "owner@acme.test"})
	if err != nil {
		t.Fatal(err)
	}
	provisioner := journalPool(t, f, "console_provisioner")
	syncStore := NewAppSyncStore(provisioner)
	snapshot, err := syncStore.Snapshot(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	memberID := snapshot.Members[0].ID
	if snapshot.Members[0].Locale != "" {
		t.Fatalf("default locale = %q", snapshot.Members[0].Locale)
	}
	published := func(actorColumn string) (events, publications int) {
		t.Helper()
		if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM tenancy_events WHERE tenant_id = $1 AND subject_id = $2 AND action = 'account.updated' AND `+actorColumn+` IS NOT NULL`, created.ID, memberID).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM change_publication WHERE tenant_id = $1 AND event_type = 'member.updated.v1' AND resource_key->>'member_id' = $2`, created.ID, memberID).Scan(&publications); err != nil {
			t.Fatal(err)
		}
		return events, publications
	}

	console := NewTenancyStore(journalPool(t, f, "console_app"))
	own := domain.LocaleChange{TenantID: created.ID, UserID: memberID, Locale: "fr", ActorUserID: memberID}
	if changed, err := console.SetAccountLocale(ctx, own); err != nil || !changed {
		t.Fatalf("set: changed=%t err=%v", changed, err)
	}
	if changed, err := console.SetAccountLocale(ctx, own); err != nil || changed {
		t.Fatalf("same value: changed=%t err=%v", changed, err)
	}
	if events, publications := published("actor_user_id"); events != 1 || publications != 1 {
		t.Fatalf("own choice: events=%d publications=%d", events, publications)
	}

	adopted := domain.LocaleChange{TenantID: created.ID, UserID: memberID, Locale: "pt-BR", ActorURI: "urn:console:app:chat", RequestID: "0123456789abcdef0123456789abcdef"}
	if changed, err := NewTenancyStore(provisioner).SetAccountLocale(ctx, adopted); err != nil || !changed {
		t.Fatalf("adopt: changed=%t err=%v", changed, err)
	}
	if events, publications := published("actor_uri"); events != 1 || publications != 2 {
		t.Fatalf("adopted choice: events=%d publications=%d", events, publications)
	}
	member, found, err := syncStore.Member(ctx, created.ID, memberID)
	if err != nil || !found || member.Locale != "pt-BR" || member.Email != "owner@acme.test" {
		t.Fatalf("desired member = %+v found=%t err=%v", member, found, err)
	}
	read, err := NewProvisioningReadStore(provisioner).ReadMember(ctx, created.ID, memberID)
	if err != nil || read.Locale != "pt-BR" {
		t.Fatalf("provisioning read = %+v err=%v", read, err)
	}
	var sessionLocale string
	if err := f.owner.QueryRowContext(ctx, `SELECT locale FROM users WHERE id = $1`, memberID).Scan(&sessionLocale); err != nil || sessionLocale != "pt-BR" {
		t.Fatalf("stored locale = %q err=%v", sessionLocale, err)
	}

	if _, err := console.SetAccountLocale(ctx, domain.LocaleChange{TenantID: created.ID, UserID: "93000000-0000-0000-0000-000000000009", Locale: "fr", ActorUserID: memberID}); err == nil {
		t.Fatal("a missing account accepted a locale")
	}
	for _, invalid := range []string{"FR", "fr-fr", "en-US-x-test", "abcd"} {
		if _, err := f.owner.ExecContext(ctx, `UPDATE users SET locale = $2 WHERE id = $1`, memberID, invalid); err == nil {
			t.Fatalf("the check constraint accepted %q", invalid)
		}
	}
	if _, found, err := syncStore.Member(ctx, created.ID, "93000000-0000-0000-0000-000000000009"); err != nil || found {
		t.Fatalf("missing member found=%t err=%v", found, err)
	}
}

func TestMemberETagsAreKeptPerApplicationAndMember(t *testing.T) {
	f := newPlatformStoreFixture(t)
	ctx := t.Context()
	created, err := f.store.CreateTenant(ctx, platformdomain.Actor{PrincipalID: f.actor.ID, Permissions: platformdomain.Permissions()},
		platformdomain.CreateTenant{Slug: "acme", Name: "Acme", Domain: "acme.console.test", OwnerEmail: "owner@acme.test"})
	if err != nil {
		t.Fatal(err)
	}
	store := NewAppSyncStore(journalPool(t, f, "console_provisioner"))
	snapshot, err := store.Snapshot(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	memberID := snapshot.Members[0].ID
	if _, found, err := store.MemberETag(ctx, "chat", created.ID, memberID); err != nil || found {
		t.Fatalf("found=%t err=%v", found, err)
	}
	for _, etag := range []string{`W/"u-1"`, `W/"u-2"`} {
		if err := store.SaveMemberETag(ctx, "chat", created.ID, memberID, etag); err != nil {
			t.Fatal(err)
		}
	}
	if etag, found, err := store.MemberETag(ctx, "chat", created.ID, memberID); err != nil || !found || etag != `W/"u-2"` {
		t.Fatalf("etag=%q found=%t err=%v", etag, found, err)
	}
	if _, found, _ := store.MemberETag(ctx, "xolo", created.ID, memberID); found {
		t.Fatal("an ETag leaked to another application")
	}
	// A member the console does not have records nothing.
	if err := store.SaveMemberETag(ctx, "chat", created.ID, "93000000-0000-0000-0000-000000000009", `W/"u-1"`); err != nil {
		t.Fatal(err)
	}
	if err := store.ForgetMemberETag(ctx, "chat", created.ID, memberID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.MemberETag(ctx, "chat", created.ID, memberID); err != nil || found {
		t.Fatalf("after forget found=%t err=%v", found, err)
	}
}

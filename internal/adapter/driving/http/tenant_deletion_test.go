package httpadapter

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

const deletionDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// deletionPlatform answers one tenant in a given status, and records the deletion acts.
type deletionPlatform struct {
	fakePlatform
	status              platformdomain.Status
	deletion            platformdomain.Deletion
	retention           time.Duration
	scheduled, canceled int
	err                 error
}

func (p *deletionPlatform) Tenant(ctx context.Context, actor platformdomain.Actor, tenantID string) (platformdomain.Tenant, error) {
	tenant, err := p.fakePlatform.Tenant(ctx, actor, tenantID)
	if p.status != "" {
		tenant.Status = p.status
	}
	return tenant, err
}
func (p *deletionPlatform) ScheduleTenantDeletion(_ context.Context, _ platformdomain.Actor, _ string, retention time.Duration) error {
	p.scheduled++
	p.retention = retention
	return p.err
}
func (p *deletionPlatform) CancelTenantDeletion(context.Context, platformdomain.Actor, string) error {
	p.canceled++
	return p.err
}
func (p *deletionPlatform) TenantDeletion(context.Context, platformdomain.Actor, string) (platformdomain.Deletion, error) {
	return p.deletion, p.err
}

func newManagedTenantHandler(auth *fakeAuth, tenancy *fakeTenancy, platform platformManager) http.Handler {
	return NewHandler(Options{PlatformAccess: builtinPlatformAccess{}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Auth: auth, Tenancy: tenancy, Platform: platform, Standalone: true, BaseURL: "http://app.localhost:8080", Development: true, SessionTTL: time.Hour, DeletionRetention: time.Hour,
		Ownership: map[string]string{"tenant": "control_plane", "tenant_domain": "local", "organization": "local", "member": "local", "organization_membership": "local"}})
}

func TestDeleteTenantDialogIsOnTheOverviewOnly(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &deletionPlatform{})
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	expectPage(t, handler, base, http.StatusOK,
		`action="/platform/tenants/`+httpTenantID+`/deletion"`,
		`name="confirm"`,
		"Applications are suspended, not erased",
		"Nothing is purged until an operator confirms",
		"You can cancel until the purge",
	)
	for _, tab := range []string{"?tab=domains", "?tab=activity", "?tab=follow-up", "?tab=provisioning"} {
		if strings.Contains(get(t, handler, base+tab, false).Body.String(), `/deletion"`) {
			t.Errorf("deletion offered on %s", tab)
		}
	}
}

func TestDeleteTenantDialogAnnouncesThePurgeDate(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &deletionPlatform{})
	before := fullDate(englishContext(t), time.Now().Add(720*time.Hour))
	body := get(t, handler, "http://app.localhost:8080/platform/tenants/"+httpTenantID, false).Body.String()
	after := fullDate(englishContext(t), time.Now().Add(720*time.Hour))
	if !strings.Contains(body, before) && !strings.Contains(body, after) {
		t.Fatalf("the dialog does not announce %q", before)
	}
}

func TestScheduleTenantDeletionNeedsTheSlug(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &deletionPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	for _, form := range []string{"", "confirm=", "confirm=other", "confirm=DEMO"} {
		rec := request(t, handler, http.MethodPost, base+"/deletion", strings.NewReader(form), session())
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "notice=deletion-confirm") {
			t.Fatalf("form %q status=%d location=%q", form, rec.Code, rec.Header().Get("Location"))
		}
	}
	if platform.scheduled != 0 {
		t.Fatal("a wrong confirmation scheduled the deletion")
	}
	expectPage(t, handler, base+"?notice=deletion-confirm", http.StatusOK, "Not deleted: the confirmation did not match")
	rec := request(t, handler, http.MethodPost, base+"/deletion", strings.NewReader("confirm=+demo+"), session())
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "notice=deletion-scheduled") {
		t.Fatalf("status=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	if platform.scheduled != 1 || platform.retention != 720*time.Hour {
		t.Fatalf("scheduled=%d retention=%s", platform.scheduled, platform.retention)
	}
	expectPage(t, handler, base+"?notice=deletion-scheduled", http.StatusOK, "Deletion scheduled. Access is stopped.")
}

func TestTenantDeletionFailures(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &deletionPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	for _, test := range []struct {
		err  error
		code int
	}{
		{platformdomain.ErrNotFound, http.StatusNotFound},
		{platformdomain.ErrRefused, http.StatusConflict},
		{io.ErrUnexpectedEOF, http.StatusInternalServerError},
	} {
		platform.err = test.err
		if rec := request(t, handler, http.MethodPost, base+"/deletion", strings.NewReader("confirm=demo"), session()); rec.Code != test.code {
			t.Errorf("schedule err=%v status=%d", test.err, rec.Code)
		}
		if rec := request(t, handler, http.MethodPost, base+"/deletion/cancel", strings.NewReader(""), session()); rec.Code != test.code {
			t.Errorf("cancel err=%v status=%d", test.err, rec.Code)
		}
	}
	platform.err = nil
	unknown := "http://app.localhost:8080/platform/tenants/00000000-0000-0000-0000-000000000999/deletion"
	if rec := request(t, handler, http.MethodPost, unknown, strings.NewReader("confirm=demo"), session()); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tenant status=%d", rec.Code)
	}
}

func TestCancelTenantDeletion(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &deletionPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	rec := request(t, handler, http.MethodPost, base+"/deletion/cancel", strings.NewReader(""), session())
	if rec.Code != http.StatusSeeOther || platform.canceled != 1 || !strings.Contains(rec.Header().Get("Location"), "notice=deletion-cancelled") {
		t.Fatalf("status=%d canceled=%d location=%q", rec.Code, platform.canceled, rec.Header().Get("Location"))
	}
	expectPage(t, handler, base+"?notice=deletion-cancelled", http.StatusOK, "The tenant stays suspended until you reactivate it.")
}

func TestTenantDeletionPanelSaysWhatHoldsThePurgeBack(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &deletionPlatform{status: platformdomain.StatusDeleted}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	const export, grace, applications, ready = "the export, which an operator has not confirmed", "the grace period, still running", "applications that have not received the suspension yet", "Nothing holds the purge back"
	for _, test := range []struct {
		name     string
		deletion platformdomain.Deletion
		shown    []string
		hidden   []string
	}{
		{"everything", platformdomain.Deletion{DeletedAt: past, PurgeAfter: future, AwaitsApplications: true}, []string{export, grace, applications, "console provision export --tenant " + httpTenantID, "console provision confirm-export --tenant " + httpTenantID}, []string{ready, "Export confirmed"}},
		{"export", platformdomain.Deletion{DeletedAt: past, PurgeAfter: past}, []string{export, "console provision export"}, []string{grace, applications, ready}},
		{"grace", platformdomain.Deletion{DeletedAt: past, PurgeAfter: future, ConfirmedAt: past, ExportSHA256: deletionDigest}, []string{grace, "Export confirmed", deletionDigest}, []string{export, applications, ready, "console provision"}},
		{"applications", platformdomain.Deletion{DeletedAt: past, PurgeAfter: past, ConfirmedAt: past, ExportSHA256: deletionDigest, AwaitsApplications: true}, []string{applications, `href="/platform/tenants/` + httpTenantID + `?tab=provisioning"`}, []string{export, grace, ready}},
		{"nothing", platformdomain.Deletion{DeletedAt: past, PurgeAfter: past, ConfirmedAt: past, ExportSHA256: deletionDigest}, []string{ready}, []string{export, grace, applications}},
	} {
		platform.deletion = test.deletion
		expectPage(t, handler, base, http.StatusOK, append(test.shown, "Deletion scheduled", "Cancel deletion", "Applications are suspended, not erased", `action="/platform/tenants/`+httpTenantID+`/deletion/cancel"`)...)
		body := get(t, handler, base, false).Body.String()
		for _, hidden := range test.hidden {
			if strings.Contains(body, hidden) {
				t.Errorf("%s: shows %q", test.name, hidden)
			}
		}
	}
}

func TestTenantDeletionPanelIsOnEveryTabAndReplacesTheActions(t *testing.T) {
	auth, tenancy := platformFakes()
	future := time.Now().Add(time.Hour)
	platform := &deletionPlatform{status: platformdomain.StatusDeleted, deletion: platformdomain.Deletion{DeletedAt: time.Now(), PurgeAfter: future}}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	for _, tab := range []string{"", "?tab=domains", "?tab=activity", "?tab=follow-up", "?tab=provisioning", "/contacts"} {
		body := get(t, handler, base+tab, false).Body.String()
		if !strings.Contains(body, "Deletion scheduled") {
			t.Errorf("no panel on %q", tab)
		}
		if strings.Contains(body, `/deletion"`) || strings.Contains(body, `/status"`) || strings.Contains(body, "/edit") {
			t.Errorf("an act is offered on %q of a deleted tenant", tab)
		}
		_, panel, _ := strings.Cut(body, `id="tenant-deletion-title"`)
		panel, _, _ = strings.Cut(panel, "</section>")
		if strings.Contains(panel, "@") {
			t.Errorf("the panel names a person on %q", tab)
		}
	}
}

func TestLiveTenantHasNoDeletionPanel(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &deletionPlatform{status: platformdomain.StatusSuspended})
	body := get(t, handler, "http://app.localhost:8080/platform/tenants/"+httpTenantID, false).Body.String()
	if strings.Contains(body, "tenant-deletion-title") {
		t.Fatal("panel on a tenant nobody deleted")
	}
	if !strings.Contains(body, `/deletion"`) {
		t.Fatal("a suspended tenant cannot be deleted")
	}
}

func TestTenantDeletionFollowsTenantOwnership(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &deletionPlatform{}
	handler := newManagedTenantHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	for _, path := range []string{"/deletion", "/deletion/cancel"} {
		if rec := request(t, handler, http.MethodPost, base+path, strings.NewReader("confirm=demo"), session()); rec.Code != http.StatusForbidden {
			t.Fatalf("%s status=%d", path, rec.Code)
		}
	}
	if platform.scheduled+platform.canceled != 0 {
		t.Fatal("a refused act reached the platform")
	}
	if strings.Contains(get(t, handler, base, false).Body.String(), `/deletion"`) {
		t.Fatal("deletion offered on a control-plane tenant")
	}
	platform.status = platformdomain.StatusDeleted
	platform.deletion = platformdomain.Deletion{DeletedAt: time.Now(), PurgeAfter: time.Now().Add(time.Hour)}
	expectPage(t, handler, base, http.StatusOK, "Deletion scheduled", "the export, which an operator has not confirmed")
	body := get(t, handler, base, false).Body.String()
	if strings.Contains(body, "console provision") || strings.Contains(body, "/deletion/cancel") {
		t.Fatal("the panel offers an act on a control-plane tenant")
	}
}

func TestTenantDeletionNeedsThePlatformRole(t *testing.T) {
	auth, tenancy := platformFakes()
	auth.identity.PlatformRoles = nil
	platform := &deletionPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	for _, path := range []string{"/deletion", "/deletion/cancel"} {
		if rec := request(t, handler, http.MethodPost, base+path, strings.NewReader("confirm=demo"), session()); rec.Code != http.StatusForbidden {
			t.Fatalf("%s status=%d", path, rec.Code)
		}
	}
	if platform.scheduled+platform.canceled != 0 {
		t.Fatal("an act went through without the platform role")
	}
}

func TestDeletionActsHaveJournalSentences(t *testing.T) {
	ctx := englishContext(t)
	for action, want := range map[string]string{"tenant.deletion_scheduled": "Tenant deletion scheduled", "tenant.deletion_cancelled": "Tenant deletion cancelled"} {
		if got := platformEventSentence(ctx, platformdomain.Event{Action: action}); got != want {
			t.Errorf("%s: %q", action, got)
		}
	}
}

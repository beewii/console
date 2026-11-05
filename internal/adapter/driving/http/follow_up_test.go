package httpadapter

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// followUpPlatform answers with a set follow-up.
type followUpPlatform struct {
	contactPlatform
	followUp platformdomain.FollowUp
}

func (p *followUpPlatform) Tenant(ctx context.Context, actor platformdomain.Actor, tenantID string) (platformdomain.Tenant, error) {
	tenant, err := p.contactPlatform.Tenant(ctx, actor, tenantID)
	tenant.FollowUp = p.followUp
	return tenant, err
}

func TestFollowUpTabCountsAndNamesNobody(t *testing.T) {
	auth, tenancy := platformFakes()
	platform := &contactPlatform{}
	handler := newStandaloneTestHandler(auth, tenancy, platform)
	base := "http://app.localhost:8080/platform/tenants/" + httpTenantID
	url := base + "?tab=follow-up"
	expectPage(t, handler, base, http.StatusOK, `href="/platform/tenants/`+httpTenantID+`?tab=follow-up"`)
	last := ago(englishContext(t), demoFollowUp.LastSignInAt)
	expectPage(t, handler, url, http.StatusOK, "Nobody is named here.", "3 / 5", "Active users", ">5<", ">2<", ">1<", ">3<", last, "w-[60%]", `href="/platform/tenants/`+httpTenantID+`/contacts"`)
	body := get(t, handler, url, false).Body.String()
	if strings.Contains(body, "@") || strings.Contains(body, "Ada Owner") {
		t.Fatal("the follow-up names a person")
	}
	if platform.reads != 0 {
		t.Fatalf("the follow-up read contacts %d times", platform.reads)
	}
}

func TestFollowUpOfATenantNobodyUses(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &followUpPlatform{})
	expectPage(t, handler, "http://app.localhost:8080/platform/tenants/"+httpTenantID+"?tab=follow-up", http.StatusOK, "0 / 0", "never", "w-0")
}

func TestTenantListShowsAdoption(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &contactPlatform{})
	last := ago(englishContext(t), demoFollowUp.LastSignInAt)
	expectPage(t, handler, "http://app.localhost:8080/platform/tenants", http.StatusOK, ">Users<", ">Last sign-in<", ">5<", last)
}

// Dates per person stay on the one tab whose every opening is recorded, and only for
// someone who signed in.
func TestContactsTabShowsSignInDates(t *testing.T) {
	auth, tenancy := platformFakes()
	handler := newStandaloneTestHandler(auth, tenancy, &contactPlatform{})
	ctx := englishContext(t)
	first, last := ago(ctx, time.Date(2026, 1, 15, 9, 0, 0, 0, time.UTC)), ago(ctx, time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC))
	url := "http://app.localhost:8080/platform/tenants/" + httpTenantID + "/contacts"
	expectPage(t, handler, url, http.StatusOK, "First sign-in "+first+", last sign-in "+last)
	if got := strings.Count(get(t, handler, url, false).Body.String(), "First sign-in "); got != 1 {
		t.Fatalf("sign-in dates shown for %d contacts, want the one who signed in", got)
	}
}

func TestTenantOwnerIsToldAboutSignInDates(t *testing.T) {
	auth, tenancy := defaultFakes()
	auth.identity.TenantRole = "owner"
	handler := newTestHandler(auth, tenancy, true)
	expectPage(t, handler, "http://demo.localhost/admin/settings", http.StatusOK, "when each contact signed in")
}

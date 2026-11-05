package httpadapter

import (
	"bytes"
	"strings"
	"testing"

	"github.com/a-h/templ"

	"github.com/beewii/console/internal/adapter/driving/http/ui"
	platform "github.com/beewii/console/internal/core/platform/domain"
	"github.com/beewii/console/internal/core/tenancy/domain"
)

func TestDeletedResourcesHideMutationsInDocumentsAndFragments(t *testing.T) {
	person := personState{Writable: true, Account: domain.Account{UserID: httpUserID, Email: "deleted@example.test", Status: domain.StatusDeleted}}
	organizations := organizationsPageState{Writable: true, Cards: []orgCard{{Organization: domain.Organization{ID: "00000000-0000-0000-0000-000000000102", Slug: "deleted", Name: "Deleted", Status: domain.StatusDeleted}}}}
	tenant := tenantPageState{TenantsWritable: true, DomainsWritable: true, Tab: "domains", Row: tenantRow{Tenant: platform.Tenant{ID: httpTenantID, Name: "Gone", Slug: "gone", Domain: "deleted.test", Status: platform.StatusDeleted}}, Domains: []platform.Domain{{Hostname: "deleted.test", Status: platform.StatusActive}}}
	for _, tc := range []struct {
		name, forbidden string
		body            templ.Component
		platform        bool
	}{
		{"account", "/admin/accounts/" + httpUserID + "/status", personMain(person), false},
		{"organization", "/admin/organizations/deleted/status", organizationsMain(organizations), false},
		{"tenant", "/platform/tenants/" + httpTenantID + "/", tenantMain(tenant), true},
	} {
		for _, fragment := range []bool{false, true} {
			var component templ.Component
			switch {
			case tc.platform && fragment:
				component = platformFragment(ui.PlatformShell{Title: "T"}, tc.body)
			case tc.platform:
				component = platformDocument(ui.PlatformShell{Title: "T"}, tc.body)
			case fragment:
				component = userFragment(ui.Shell{Title: "T"}, tc.body)
			default:
				component = userDocument(ui.Shell{Title: "T"}, tc.body)
			}
			var b bytes.Buffer
			if err := component.Render(t.Context(), &b); err != nil {
				t.Fatal(err)
			}
			// Cancelling is the one act left on a deleted tenant.
			body := strings.ReplaceAll(b.String(), `action="/platform/tenants/`+httpTenantID+`/deletion/cancel"`, "")
			if strings.Contains(body, `action="`+tc.forbidden) || !strings.Contains(strings.ToLower(body), "deleted") {
				t.Fatalf("%s fragment=%t shows a deleted mutation", tc.name, fragment)
			}
		}
	}
}

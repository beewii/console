package service

import (
	"context"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
)

const supportTenant = "00000000-0000-0000-0000-000000000101"

func TestSupportReadsEachApplicationsViewOfTheTenant(t *testing.T) {
	compatible := domain.Manifest{Name: "x", Version: "1", ContractVersion: "0.1.0-draft.2"}
	base := "/v1/tenants/" + supportTenant
	reader := fakeReader{
		manifests: map[string]domain.Manifest{"xolo": compatible, "chat": compatible},
		tenants:   map[string]domain.RemoteTenant{"xolo": {Slug: "acme", Name: "Acme", Status: "active"}},
		lists: map[string][]domain.Resource{
			base + "/members":       {{Representation: map[string]string{"status": "active"}}, {Representation: map[string]string{"status": "active"}}, {Representation: map[string]string{"status": "suspended"}}},
			base + "/organizations": {{ID: "o1", Representation: map[string]string{"slug": "home"}}, {ID: "o2", Representation: map[string]string{"slug": "lab"}}},
		},
		settings: map[string]domain.SettingRows{
			"/v1/xolo/tenants/" + supportTenant + "/quotas":                  {Rows: [][]domain.Field{{{Name: "scope", Value: "tenant"}}}},
			"/v1/xolo/tenants/" + supportTenant + "/organizations/o1/alerts": {Rows: [][]domain.Field{{{Name: "name", Value: "Budget"}}}},
		},
		settingsErr: map[string]error{"/v1/xolo/tenants/" + supportTenant + "/organizations/o2/alerts": &domain.RequestError{Code: "http_503", Status: 503}},
	}
	apps := []domain.App{
		{ID: "xolo", Name: "Xolo", SupportReads: []domain.SupportRead{
			{Label: "Quotas", Path: "/v1/xolo/tenants/{tenant}/quotas", Fields: []string{"scope"}},
			{Label: "Alerts", Path: "/v1/xolo/tenants/{tenant}/organizations/{organization}/alerts", Fields: []string{"name"}},
		}},
		{ID: "chat", Name: "Chat"},
		{ID: "down", Name: "Down"},
	}
	supports, err := NewDirectory(apps, reader, fakeStatuses{}, time.Second).Support(context.Background(), supportTenant)
	if err != nil || len(supports) != 3 {
		t.Fatalf("supports = %+v, %v", supports, err)
	}
	xolo := supports[0]
	if !xolo.TenantFound || xolo.Tenant.Slug != "acme" || xolo.ActiveMembers != 2 || xolo.SuspendedMembers != 1 || xolo.MembersCode != "" {
		t.Fatalf("xolo = %+v", xolo)
	}
	if len(xolo.Settings) != 3 || xolo.Settings[0].Label != "Quotas" || xolo.Settings[0].Rows[0][0].Value != "tenant" ||
		xolo.Settings[1].Organization != "home" || xolo.Settings[1].Rows[0][0].Value != "Budget" ||
		xolo.Settings[2].Organization != "lab" || xolo.Settings[2].Code != "http_503" {
		t.Fatalf("xolo settings = %+v", xolo.Settings)
	}
	if supports[1].TenantFound || supports[1].Settings != nil || supports[1].Sync.State != domain.SyncPending {
		t.Fatalf("an application without the tenant = %+v", supports[1])
	}
	if supports[2].State.Status != domain.StatusUnreachable || supports[2].TenantFound {
		t.Fatalf("an unreachable application = %+v", supports[2])
	}
}

func TestSupportBoundsPerOrganizationReads(t *testing.T) {
	organizations := make([]domain.Resource, maxSupportOrganizations+5)
	for i := range organizations {
		organizations[i] = domain.Resource{ID: string(rune('a' + i)), Representation: map[string]string{"slug": "org"}}
	}
	reader := fakeReader{
		manifests: map[string]domain.Manifest{"xolo": {Name: "x", ContractVersion: "0.1.0-draft.2"}},
		tenants:   map[string]domain.RemoteTenant{"xolo": {Slug: "acme", Status: "active"}},
		lists:     map[string][]domain.Resource{"/v1/tenants/" + supportTenant + "/organizations": organizations},
	}
	apps := []domain.App{{ID: "xolo", SupportReads: []domain.SupportRead{{Label: "Alerts", Path: "/v1/xolo/tenants/{tenant}/organizations/{organization}/alerts", Fields: []string{"name"}}}}}
	supports, err := NewDirectory(apps, reader, fakeStatuses{}, time.Second).Support(context.Background(), supportTenant)
	if err != nil {
		t.Fatal(err)
	}
	settings := supports[0].Settings
	if len(settings) != maxSupportOrganizations+1 || settings[maxSupportOrganizations].Code != "too_many_organizations" {
		t.Fatalf("settings = %d views, last %+v", len(settings), settings[len(settings)-1])
	}
}

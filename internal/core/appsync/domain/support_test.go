package domain

import "testing"

func TestSupportReadResolve(t *testing.T) {
	read := SupportRead{Path: "/v1/xolo/tenants/{tenant}/organizations/{organization}/alerts?limit=10"}
	if got := read.Resolve("t/1", "o 1"); got != "/v1/xolo/tenants/t%2F1/organizations/o%201/alerts?limit=10" {
		t.Fatalf("resolved = %q", got)
	}
	if !read.PerOrganization() || (SupportRead{Path: "/v1/xolo/tenants/{tenant}/quotas"}).PerOrganization() {
		t.Fatal("per-organization detection")
	}
}

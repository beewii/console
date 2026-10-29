package domain

import "testing"

func TestCompareMemberTellsALanguageChoiceFromDrift(t *testing.T) {
	desired := MemberBody(Member{Email: "ada@example.test", DisplayName: "Ada", Locale: "fr", TenantRole: "owner", Status: "active"}, true)
	for _, tt := range []struct {
		name string
		held map[string]string
		want MemberDifference
	}{
		{"equal", map[string]string{"email": "ada@example.test", "display_name": "Ada", "locale": "fr", "tenant_role": "owner", "status": "active"}, MemberEqual},
		{"extension ignored", map[string]string{"email": "ada@example.test", "display_name": "Ada", "locale": "fr", "tenant_role": "owner", "status": "active", "identity": "x"}, MemberEqual},
		{"locale changed", map[string]string{"email": "ada@example.test", "display_name": "Ada", "locale": "es", "tenant_role": "owner", "status": "active"}, MemberLocaleOnly},
		{"locale cleared", map[string]string{"email": "ada@example.test", "display_name": "Ada", "tenant_role": "owner", "status": "active"}, MemberLocaleOnly},
		{"locale and name", map[string]string{"email": "ada@example.test", "display_name": "Ada L", "locale": "es", "tenant_role": "owner", "status": "active"}, MemberDiffers},
		{"role", map[string]string{"email": "ada@example.test", "display_name": "Ada", "locale": "fr", "tenant_role": "member", "status": "active"}, MemberDiffers},
		{"display name cleared", map[string]string{"email": "ada@example.test", "locale": "fr", "tenant_role": "owner", "status": "active"}, MemberDiffers},
	} {
		if got := CompareMember(tt.held, desired); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestMemberBodySendsLocaleOnlyWhenTheContractCarriesIt(t *testing.T) {
	member := Member{Email: "ada@example.test", Locale: "pt-BR", TenantRole: "member", Status: "deleted"}
	if body := MemberBody(member, false); len(body) != 3 || body["status"] != "suspended" {
		t.Fatalf("draft.2 body=%v", body)
	}
	if body := MemberBody(member, true); body["locale"] != "pt-BR" {
		t.Fatalf("draft.3 body=%v", body)
	}
	member.Locale = ""
	if _, sent := MemberBody(member, true)["locale"]; sent {
		t.Fatal("empty locale sent")
	}
}

func TestParseMemberPath(t *testing.T) {
	if tenantID, memberID, ok := ParseMemberPath(MemberPath("t", "m")); !ok || tenantID != "t" || memberID != "m" {
		t.Fatalf("member path: %q %q %t", tenantID, memberID, ok)
	}
	for _, path := range []string{"/v1/tenants/t", "/v1/tenants/t/organizations/o/members/m", "/v1/tenants/t/members/", "/v1/tenants//members/m", "v1/tenants/t/members/m/"} {
		if _, _, ok := ParseMemberPath(path); ok {
			t.Errorf("%q parsed as a member", path)
		}
	}
}

func TestSupportsMemberLocale(t *testing.T) {
	for version, want := range map[string]bool{
		"0.1.0-draft.3":  true,
		"0.1.0-draft.12": true,
		"0.1.0":          true,
		"0.1.1":          true,
		"0.1.0-draft.2":  false,
		"0.1.0-draft.1":  false,
		"0.1.0-rc.1":     false,
		"0.2.0-draft.3":  false,
		"bad":            false,
	} {
		if got := SupportsMemberLocale(version); got != want {
			t.Errorf("%s: %t", version, got)
		}
	}
}

package domain

import (
	"errors"
	"slices"
	"testing"
)

const (
	tenantA = "11111111-1111-4111-8111-111111111111"
	tenantB = "22222222-2222-4222-8222-222222222222"
)

func TestNormalizePluginName(t *testing.T) {
	for name, valid := range map[string]bool{"billing": true, "my-plugin2": true, "a": true, "": false, "Billing": false, "my--plugin": false, "plugin-": false, "2fa": false, "a_b": false} {
		_, err := NormalizePluginName(name)
		if (err == nil) != valid {
			t.Errorf("NormalizePluginName(%q) error = %v, want valid %v", name, err, valid)
		}
	}
	long := "a"
	for len(long) < 64 {
		long += "b"
	}
	if _, err := NormalizePluginName(long); err == nil {
		t.Fatal("a 64-byte name was accepted")
	}
}

func TestNormalizeOffer(t *testing.T) {
	offer, err := NormalizeOffer(Offer{Plugin: "billing", Audience: AudienceListed, Tenants: []string{tenantB, " " + tenantA, "22222222-2222-4222-8222-222222222222"}, Revision: 3})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(offer.Tenants, []string{tenantA, tenantB}) || offer.Revision != 3 {
		t.Fatalf("offer = %+v", offer)
	}
	if !offer.Covers(tenantA) || offer.Covers("33333333-3333-4333-8333-333333333333") {
		t.Fatal("a listed offer covers its tenants only")
	}
	all, err := NormalizeOffer(Offer{Plugin: "billing", Audience: AudienceAll})
	if err != nil || !all.Covers(tenantA) {
		t.Fatalf("all offer = %+v, %v", all, err)
	}
	none, err := NormalizeOffer(Offer{Plugin: "billing", Audience: AudienceNone})
	if err != nil || none.Covers(tenantA) {
		t.Fatalf("none offer = %+v, %v", none, err)
	}
	for name, offer := range map[string]Offer{
		"listed without tenants": {Plugin: "billing", Audience: AudienceListed},
		"all with tenants":       {Plugin: "billing", Audience: AudienceAll, Tenants: []string{tenantA}},
		"unknown audience":       {Plugin: "billing", Audience: "some"},
		"bad tenant":             {Plugin: "billing", Audience: AudienceListed, Tenants: []string{"acme"}},
		"bad plugin":             {Plugin: "Billing", Audience: AudienceAll},
		"negative revision":      {Plugin: "billing", Audience: AudienceAll, Revision: -1},
	} {
		var invalid *ValidationError
		if _, err := NormalizeOffer(offer); !errors.As(err, &invalid) {
			t.Errorf("%s: error = %v, want a validation error", name, err)
		}
	}
}

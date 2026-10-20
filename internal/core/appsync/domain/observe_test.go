package domain

import (
	"testing"
	"time"
)

func TestObserveKeepsEachTenantsLastEventAndFlagsExternalChanges(t *testing.T) {
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	page := EventPage{Events: []Event{
		{Type: "tenant.created.v1", TenantID: "t1", RequestID: "ours", Time: at},
		{Type: "member.updated.v1", TenantID: "t2", RequestID: "theirs", Time: at.Add(time.Second)},
		{Type: "member.created.v1", TenantID: "t1", RequestID: "ours", Time: at.Add(2 * time.Second)},
		{Type: "Not A Type", TenantID: "t1", RequestID: "theirs", Time: at.Add(3 * time.Second)},
		{Type: "tenant.updated.v1", RequestID: "theirs", Time: at.Add(4 * time.Second)},
		{Type: "xolo.quota.updated.v1", TenantID: "t3", RequestID: "theirs", Time: at.Add(5 * time.Second)},
	}}
	got := Observe(page, func(id string) bool { return id == "ours" })
	want := []Observation{
		{TenantID: "t1", Type: "member.created.v1", Time: at.Add(2 * time.Second)},
		{TenantID: "t2", Type: "member.updated.v1", Time: at.Add(time.Second), External: true},
		{TenantID: "t3", Type: "xolo.quota.updated.v1", Time: at.Add(5 * time.Second), External: true},
	}
	if len(got) != len(want) {
		t.Fatalf("observations = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("observation %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

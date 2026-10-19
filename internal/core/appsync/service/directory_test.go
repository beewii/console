package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
)

type fakeReader struct {
	manifests map[string]domain.Manifest
	health    map[string]error
	ownership map[string]map[string]string
	ownerErr  map[string]error
	block     map[string]bool
}

func (f fakeReader) Manifest(ctx context.Context, app domain.App) (domain.Manifest, error) {
	if f.block[app.ID] {
		<-ctx.Done()
		return domain.Manifest{}, &domain.RequestError{Code: "timeout"}
	}
	manifest, ok := f.manifests[app.ID]
	if !ok {
		return domain.Manifest{}, &domain.RequestError{Code: "connection_failed"}
	}
	return manifest, nil
}

func (f fakeReader) Health(_ context.Context, app domain.App) error { return f.health[app.ID] }

func (f fakeReader) Ownership(_ context.Context, app domain.App) (map[string]string, error) {
	return f.ownership[app.ID], f.ownerErr[app.ID]
}

func TestOverviewReportsEachApplicationIndependently(t *testing.T) {
	compatible := domain.Manifest{Name: "x", Version: "1", ContractVersion: "0.1.0-draft.2"}
	reader := fakeReader{
		manifests: map[string]domain.Manifest{
			"ok": compatible, "sick": compatible, "old": {ContractVersion: "0.0.9"}, "noauth": compatible,
		},
		health:    map[string]error{"sick": &domain.RequestError{Code: "http_503"}},
		ownership: map[string]map[string]string{"ok": {"tenant": "control_plane", "alert": "shared"}},
		ownerErr:  map[string]error{"noauth": &domain.RequestError{Code: "invalid_response"}},
		block:     map[string]bool{"slow": true},
	}
	apps := []domain.App{
		{ID: "ok", HealthPath: "/health", OwnershipPath: "/ownership"},
		{ID: "down"},
		{ID: "sick", HealthPath: "/health"},
		{ID: "old", HealthPath: "/health", OwnershipPath: "/ownership"},
		{ID: "noauth", OwnershipPath: "/ownership"},
		{ID: "slow"},
	}
	states := NewDirectory(apps, reader, 50*time.Millisecond).Overview(context.Background())

	want := []struct {
		status domain.Status
		code   string
	}{
		{domain.StatusReachable, ""},
		{domain.StatusUnreachable, "connection_failed"},
		{domain.StatusUnhealthy, "http_503"},
		{domain.StatusIncompatible, "unsupported_contract"},
		{domain.StatusReachable, ""},
		{domain.StatusUnreachable, "timeout"},
	}
	if len(states) != len(want) {
		t.Fatalf("got %d states", len(states))
	}
	for i, w := range want {
		if states[i].App.ID != apps[i].ID || states[i].Status != w.status || states[i].Code != w.code {
			t.Errorf("state %d = %s %s %q, want %s %q", i, states[i].App.ID, states[i].Status, states[i].Code, w.status, w.code)
		}
	}
	if !slices.Equal(states[0].Ownership, []domain.Authority{{Family: "alert", Owner: "shared"}, {Family: "tenant", Owner: "control_plane"}}) {
		t.Errorf("ownership not sorted by family: %+v", states[0].Ownership)
	}
	if states[3].Ownership != nil || states[3].OwnershipCode != "" {
		t.Errorf("an incompatible application must not be read further: %+v", states[3])
	}
	if states[4].OwnershipCode != "invalid_response" || states[4].Ownership != nil {
		t.Errorf("ownership failure = %+v", states[4])
	}
}

func TestOverviewWithoutApplications(t *testing.T) {
	if states := NewDirectory(nil, fakeReader{}, time.Second).Overview(context.Background()); len(states) != 0 {
		t.Fatalf("states = %+v", states)
	}
}

func TestOverviewHonorsAShorterCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	states := NewDirectory([]domain.App{{ID: "slow"}}, fakeReader{block: map[string]bool{"slow": true}}, time.Hour).Overview(ctx)
	if len(states) != 1 || states[0].Status != domain.StatusUnreachable || states[0].Code != "timeout" {
		t.Fatalf("states = %+v", states)
	}
}

func TestOverviewKeepsUnhealthyStatusWhenOwnershipFails(t *testing.T) {
	reader := fakeReader{
		manifests: map[string]domain.Manifest{"app": {ContractVersion: "0.1.0-draft.2"}},
		health:    map[string]error{"app": &domain.RequestError{Code: "http_503"}},
		ownerErr:  map[string]error{"app": &domain.RequestError{Code: "http_404"}},
	}
	states := NewDirectory([]domain.App{{ID: "app", HealthPath: "/health", OwnershipPath: "/ownership"}}, reader, time.Second).Overview(context.Background())
	if states[0].Status != domain.StatusUnhealthy || states[0].Code != "http_503" || states[0].OwnershipCode != "http_404" {
		t.Fatalf("state = %+v", states[0])
	}
}

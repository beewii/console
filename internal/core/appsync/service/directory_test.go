package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
)

type fakeReader struct {
	manifests   map[string]domain.Manifest
	health      map[string]error
	ownership   map[string]map[string]string
	ownerErr    map[string]error
	block       map[string]bool
	tenants     map[string]domain.RemoteTenant
	tenantErr   error
	lists       map[string][]domain.Resource
	settings    map[string]domain.SettingRows
	settingsErr map[string]error
}

func (f fakeReader) Tenant(_ context.Context, app domain.App, _ string) (domain.RemoteTenant, bool, error) {
	tenant, ok := f.tenants[app.ID]
	return tenant, ok, f.tenantErr
}

func (f fakeReader) ListPage(_ context.Context, _ domain.App, collection domain.Collection, _ string) (domain.ListPage, error) {
	return domain.ListPage{Resources: f.lists[collection.Path]}, nil
}

func (f fakeReader) Settings(_ context.Context, _ domain.App, path string, _ []string) (domain.SettingRows, error) {
	return f.settings[path], f.settingsErr[path]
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
	states := NewDirectory(apps, reader, nil, 50*time.Millisecond).Overview(context.Background())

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
	if states := NewDirectory(nil, fakeReader{}, nil, time.Second).Overview(context.Background()); len(states) != 0 {
		t.Fatalf("states = %+v", states)
	}
}

func TestOverviewHonorsAShorterCallerDeadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	states := NewDirectory([]domain.App{{ID: "slow"}}, fakeReader{block: map[string]bool{"slow": true}}, nil, time.Hour).Overview(ctx)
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
	states := NewDirectory([]domain.App{{ID: "app", HealthPath: "/health", OwnershipPath: "/ownership"}}, reader, nil, time.Second).Overview(context.Background())
	if states[0].Status != domain.StatusUnhealthy || states[0].Code != "http_503" || states[0].OwnershipCode != "http_404" {
		t.Fatalf("state = %+v", states[0])
	}
}

type fakeStatuses []domain.TenantSync

func (f fakeStatuses) TenantSyncs(context.Context, []string) ([]domain.TenantSync, error) {
	return f, nil
}

func (fakeStatuses) TenantObservations(context.Context, []string) ([]domain.TenantObservation, error) {
	return nil, nil
}

func (fakeStatuses) ObservationProgress(context.Context) (map[string]domain.ObservationProgress, error) {
	return nil, nil
}

func TestTenantStatusesFillPendingInDeclarationOrder(t *testing.T) {
	at := time.Date(2026, 10, 9, 20, 0, 0, 0, time.UTC)
	apps := []domain.App{{ID: "chat", Name: "Chat"}, {ID: "xolo", Name: "Xolo"}}
	records := fakeStatuses{{AppID: "xolo", TenantID: "t1", SyncedAt: at}, {AppID: "chat", TenantID: "t2", ErrorCode: "conflict"}}
	statuses, err := NewDirectory(apps, fakeReader{}, records, time.Second).TenantStatuses(context.Background(), []string{"t1", "t2"})
	if err != nil {
		t.Fatal(err)
	}
	t1, t2 := statuses["t1"], statuses["t2"]
	if len(t1) != 2 || t1[0].AppID != "chat" || t1[0].State != domain.SyncPending || t1[1].State != domain.SyncSynced {
		t.Errorf("t1 = %+v", t1)
	}
	if t2[0].State != domain.SyncError || t2[0].ErrorCode != "conflict" || t2[1].State != domain.SyncPending {
		t.Errorf("t2 = %+v", t2)
	}
}

func TestLaunchesUseRecordedStatus(t *testing.T) {
	apps := []domain.App{{ID: "chat", Name: "Chat", PublicURL: "https://chat.example.com", LaunchPath: "/"}}
	records := fakeStatuses{{AppID: "chat", TenantID: "t1", SyncedAt: time.Now()}}
	launches, err := NewDirectory(apps, fakeReader{}, records, time.Second).Launches(context.Background(), "t1", "acme", "home", false)
	if err != nil || len(launches) != 1 || launches[0].URL != "https://acme.chat.example.com/" {
		t.Fatalf("launches = %+v, %v", launches, err)
	}
	launches, err = NewDirectory(apps, fakeReader{}, records, time.Second).Launches(context.Background(), "t2", "beta", "home", false)
	if err != nil || launches[0].URL != "" || launches[0].Status.State != domain.SyncPending {
		t.Fatalf("unsynced tenant launches = %+v, %v", launches, err)
	}
}

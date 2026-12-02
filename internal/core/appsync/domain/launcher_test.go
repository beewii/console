package domain

import (
	"testing"
	"time"
)

func TestLaunches(t *testing.T) {
	synced := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	apps := []App{
		{ID: "chat", Name: "Chat", PublicURL: "http://chat.localhost:18081", LaunchPath: "/"},
		{ID: "xolo", Name: "Xolo", PublicURL: "https://Xolo.example.com", LaunchPath: "/usage?tab=me", SettingsLinks: []SettingsLink{{Label: "Providers", Path: "/orgs/{organization}/admin/providers"}}},
		{ID: "new", Name: "New", PublicURL: "https://new.example.com"},
	}
	statuses := []TenantAppStatus{
		{AppID: "chat", State: SyncSynced, SyncedAt: synced},
		{AppID: "xolo", State: SyncError, ErrorCode: "conflict", SyncedAt: synced},
	}
	launches := Launches(apps, statuses, "acme", "home team", true)
	if len(launches) != 3 {
		t.Fatalf("launches = %+v", launches)
	}
	if launches[0].URL != "http://acme.chat.localhost:18081/" || len(launches[0].Settings) != 0 {
		t.Errorf("chat = %+v", launches[0])
	}
	if launches[1].URL != "https://acme.xolo.example.com/usage?tab=me" || len(launches[1].Settings) != 1 || launches[1].Settings[0].URL != "https://acme.xolo.example.com/orgs/home%20team/admin/providers" {
		t.Errorf("xolo = %+v", launches[1])
	}
	if launches[2].URL != "" || launches[2].Status.State != SyncPending || launches[2].Name != "New" {
		t.Errorf("an application never synced must not be openable: %+v", launches[2])
	}
	if withoutSettings := Launches(apps, statuses, "acme", "home", false); len(withoutSettings[1].Settings) != 0 {
		t.Error("settings links shown without permission")
	}
}

func TestLaunchesLeaveOutAHeadlessApplication(t *testing.T) {
	synced := time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC)
	apps := []App{
		{ID: "accounts", Name: "Accounts", PublicURL: "https://accounts.example.com", Headless: true},
		{ID: "chat", Name: "Chat", PublicURL: "https://chat.example.com"},
	}
	statuses := []TenantAppStatus{{AppID: "accounts", State: SyncSynced, SyncedAt: synced}, {AppID: "chat", State: SyncSynced, SyncedAt: synced}}
	launches := Launches(apps, statuses, "acme", "home", true)
	if len(launches) != 1 || launches[0].AppID != "chat" {
		t.Fatalf("launches = %+v", launches)
	}
}

func TestLaunchesNeverOfferAnApplicationWithoutASuccessfulSync(t *testing.T) {
	apps := []App{{ID: "chat", Name: "Chat", PublicURL: "https://chat.example.com", SettingsLinks: []SettingsLink{{Label: "Help", Path: "/help"}}}}
	launches := Launches(apps, []TenantAppStatus{{AppID: "chat", State: SyncError, ErrorCode: "conflict"}}, "acme", "home", true)
	if launches[0].URL != "" || len(launches[0].Settings) != 0 || launches[0].Status.ErrorCode != "conflict" {
		t.Fatalf("launch = %+v", launches[0])
	}
}

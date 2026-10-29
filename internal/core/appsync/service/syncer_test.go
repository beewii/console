package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
	"github.com/beewii/console/internal/core/appsync/port/driven"
)

type fakeDesired struct {
	snapshots map[string]domain.TenantSnapshot
	calls     *[]string
	broken    map[string]bool
}

func (f fakeDesired) TenantIDs(context.Context) ([]string, error) {
	ids := make([]string, 0, len(f.snapshots))
	for id := range f.snapshots {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}

func (f fakeDesired) Member(_ context.Context, tenantID, memberID string) (domain.Member, bool, error) {
	for _, member := range f.snapshots[tenantID].Members {
		if member.ID == memberID {
			return member, true, nil
		}
	}
	return domain.Member{}, false, nil
}

func (f fakeDesired) Snapshot(_ context.Context, id string) (domain.TenantSnapshot, error) {
	if f.calls != nil {
		*f.calls = append(*f.calls, "snapshot:"+id)
	}
	if f.broken[id] {
		return domain.TenantSnapshot{}, errors.New("scan tenant row")
	}
	snapshot, ok := f.snapshots[id]
	if !ok {
		return domain.TenantSnapshot{}, domain.ErrTenantNotFound
	}
	return snapshot, nil
}

// fakeAdopter records the locales adopted, and refuses those in refuse.
type fakeAdopter struct {
	mu      sync.Mutex
	adopted []string
	refuse  map[string]bool
	desired *map[string]domain.TenantSnapshot
}

func (f *fakeAdopter) AdoptMemberLocale(_ context.Context, appID, tenantID, memberID, locale string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse[locale] {
		return domain.ErrLocaleRefused
	}
	f.adopted = append(f.adopted, appID+":"+memberID+":"+locale)
	if f.desired != nil {
		snapshot := (*f.desired)[tenantID]
		for i := range snapshot.Members {
			if snapshot.Members[i].ID == memberID {
				snapshot.Members[i].Locale = locale
			}
		}
	}
	return nil
}

type fakeFeed struct {
	position int64
	pages    map[int64]domain.TouchedTenants
	expired  bool
}

func (f *fakeFeed) Position(context.Context) (int64, error) { return f.position, nil }

func (f *fakeFeed) TouchedTenants(_ context.Context, after int64, _ int) (domain.TouchedTenants, error) {
	if f.expired {
		return domain.TouchedTenants{}, domain.ErrHistoryExpired
	}
	if page, ok := f.pages[after]; ok {
		return page, nil
	}
	return domain.TouchedTenants{Next: after}, nil
}

type record struct {
	tenant, code string
}

type fakeStore struct {
	mu           sync.Mutex
	cursor       int64
	found        bool
	records      []record
	outcomes     []domain.TenantSync
	begun        []string
	calls        []string
	hosts        map[string][]string
	purged       map[string]bool
	eventCursor  string
	observations []domain.Observation
	clock        time.Time
	caughtUpAt   time.Time
	restarts     int
	leases       int
	lost         int
	etags        map[string]string
}

type fakeLease struct{ store *fakeStore }

func (l fakeLease) Check(context.Context) error {
	l.store.mu.Lock()
	defer l.store.mu.Unlock()
	if l.store.lost > 0 {
		l.store.lost--
		return errors.New("connection lost")
	}
	return nil
}

func (fakeLease) Release() {}

func (f *fakeStore) AcquireApp(context.Context, string) (driven.AppLease, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leases++
	return fakeLease{f}, nil
}

func (f *fakeStore) BeginTenant(_ context.Context, _, tenantID string, _ time.Time) ([]string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.purged[tenantID] {
		return nil, false, nil
	}
	f.begun = append(f.begun, tenantID)
	f.calls = append(f.calls, "begin:"+tenantID)
	return slices.Clone(f.hosts[tenantID]), true, nil
}

func (f *fakeStore) AddHostname(_ context.Context, _, tenantID, hostname string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hosts == nil {
		f.hosts = map[string][]string{}
	}
	if !slices.Contains(f.hosts[tenantID], hostname) {
		f.hosts[tenantID] = append(f.hosts[tenantID], hostname)
	}
	return true, nil
}

func (f *fakeStore) EventCursor(context.Context, string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.eventCursor, f.eventCursor != "", nil
}

func (f *fakeStore) RestartEvents(_ context.Context, _, cursor string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.eventCursor = cursor
	f.restarts++
	return nil
}

func (f *fakeStore) ObservationClock(context.Context) (time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clock, nil
}

func (f *fakeStore) ApplyEvents(_ context.Context, _ string, observations []domain.Observation, next string, caughtUpAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.observations = append(f.observations, observations...)
	f.eventCursor = next
	if caughtUpAt.After(f.caughtUpAt) {
		f.caughtUpAt = caughtUpAt
	}
	return nil
}

func (f *fakeStore) Cursor(context.Context, string) (int64, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cursor, f.found, nil
}

func (f *fakeStore) SaveCursor(_ context.Context, _ string, position int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cursor, f.found = position, true
	return nil
}

func (f *fakeStore) MemberETag(_ context.Context, appID, tenantID, memberID string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	etag, ok := f.etags[appID+"/"+tenantID+"/"+memberID]
	return etag, ok, nil
}

func (f *fakeStore) SaveMemberETag(_ context.Context, appID, tenantID, memberID, etag string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.etags == nil {
		f.etags = map[string]string{}
	}
	f.etags[appID+"/"+tenantID+"/"+memberID] = etag
	return nil
}

func (f *fakeStore) ForgetMemberETag(_ context.Context, appID, tenantID, memberID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.etags, appID+"/"+tenantID+"/"+memberID)
	return nil
}

func (f *fakeStore) RecordTenant(_ context.Context, outcome domain.TenantSync) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, record{outcome.TenantID, outcome.ErrorCode})
	f.outcomes = append(f.outcomes, outcome)
	return nil
}

type fakeWriter struct {
	mu          sync.Mutex
	contract    string
	fail        map[string]error
	held        map[string][]domain.Resource
	listErr     error
	puts        []string
	listed      []string
	bodies      map[string]map[string]string
	requests    []string
	feedEnd     string
	feed        map[string]domain.EventPage
	feedExpired map[string]bool
}

func (f *fakeWriter) Manifest(context.Context, domain.App) (domain.Manifest, error) {
	return domain.Manifest{Name: "x", ContractVersion: f.contract}, nil
}

func (f *fakeWriter) Put(_ context.Context, _ domain.App, write domain.Write) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.puts = append(f.puts, write.Path)
	f.requests = append(f.requests, write.RequestID)
	if f.bodies == nil {
		f.bodies = map[string]map[string]string{}
	}
	f.bodies[write.Path] = write.Body
	for suffix, err := range f.fail {
		if strings.HasSuffix(write.Path, suffix) {
			return "", err
		}
	}
	return "", nil
}

func (f *fakeWriter) Member(context.Context, domain.App, string, string) (domain.RemoteMember, bool, error) {
	return domain.RemoteMember{}, false, nil
}

func (f *fakeWriter) EventCursor(context.Context, domain.App) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.feedEnd, nil
}

func (f *fakeWriter) Events(_ context.Context, _ domain.App, cursor string) (domain.EventPage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.feedExpired[cursor] {
		return domain.EventPage{}, domain.ErrCursorExpired
	}
	page, ok := f.feed[cursor]
	if !ok {
		return domain.EventPage{Next: cursor}, nil
	}
	return page, nil
}

func (f *fakeWriter) ListPage(_ context.Context, _ domain.App, collection domain.Collection, _ string) (domain.ListPage, error) {
	f.mu.Lock()
	f.listed = append(f.listed, collection.Path)
	f.mu.Unlock()
	if f.listErr != nil {
		return domain.ListPage{}, f.listErr
	}
	return domain.ListPage{Resources: f.held[collection.Path]}, nil
}

func tenant(id string) domain.TenantSnapshot {
	return domain.TenantSnapshot{ID: id, Slug: id, Name: id, Status: "active",
		Members: []domain.Member{{ID: id + "-owner", Email: "owner@" + id + ".test", TenantRole: "owner", Status: "active"}}}
}

func newTestSyncer(t *testing.T, desired fakeDesired, feed *fakeFeed, store *fakeStore, writer driven.AppWriter) *Syncer {
	t.Helper()
	return newTestAppSyncer(t, domain.App{ID: "chat", PublicURL: "https://chat.example.com"}, desired, feed, store, writer)
}

func newTestAppSyncer(t *testing.T, app domain.App, desired fakeDesired, feed *fakeFeed, store *fakeStore, writer driven.AppWriter) *Syncer {
	t.Helper()
	syncer, err := NewSyncer(app, desired, feed, store, writer, &fakeAdopter{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Millisecond, time.Hour, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	// Tests have no previous lease holder to wait for.
	syncer.grace = 0
	return syncer
}

func TestFullPassReconcilesEveryTenantThenCheckpoints(t *testing.T) {
	store, writer := &fakeStore{}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "b": tenant("b")}}, &fakeFeed{position: 42}, store, writer)
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !store.found || store.cursor != 42 {
		t.Errorf("cursor = %d found=%v, want 42", store.cursor, store.found)
	}
	if !slices.Equal(store.records, []record{{"a", ""}, {"b", ""}}) {
		t.Errorf("records = %v", store.records)
	}
	if len(writer.puts) != 6 || writer.puts[0] != "/v1/tenants/a" {
		t.Errorf("puts = %v", writer.puts)
	}
}

func TestIncompatibleContractWritesNothing(t *testing.T) {
	store, writer := &fakeStore{}, &fakeWriter{contract: "0.2.0"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, store, writer)
	if err := syncer.fullPass(context.Background()); !errors.Is(err, domain.ErrIncompatible) {
		t.Fatalf("error = %v", err)
	}
	if len(writer.puts) != 0 || store.found {
		t.Fatalf("puts=%v cursor saved=%v", writer.puts, store.found)
	}
}

func TestIncrementalReconcilesTouchedTenants(t *testing.T) {
	store, writer := &fakeStore{cursor: 10, found: true}, &fakeWriter{contract: "0.1.0-draft.2"}
	feed := &fakeFeed{pages: map[int64]domain.TouchedTenants{10: {TenantIDs: []string{"b", "gone"}, Next: 15, HasMore: true}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "b": tenant("b")}}, feed, store, writer)
	more, err := syncer.incremental(context.Background())
	if err != nil || !more {
		t.Fatalf("more=%v err=%v", more, err)
	}
	if store.cursor != 15 || !slices.Equal(store.records, []record{{"b", ""}}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
	if more, err := syncer.incremental(context.Background()); err != nil || more || len(writer.puts) != 3 {
		t.Fatalf("idle page: more=%v err=%v puts=%v", more, err, writer.puts)
	}
}

func TestRemovedResourcesAreSuspendedAfterThePlan(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Organizations = []domain.Organization{{ID: "o1", Slug: "home", Name: "Home", Status: "active"}}
	snapshot.Memberships = []domain.Membership{{OrganizationID: "o1", MemberID: "a-owner", Role: "owner", Status: "active"}}
	org := "/v1/tenants/a/organizations/o1"
	writer := &fakeWriter{contract: "0.1.0-draft.2", held: map[string][]domain.Resource{
		org + "/members": {
			{Path: org + "/members/a-owner", ID: "a-owner", Representation: map[string]string{"role": "owner", "status": "active"}},
			{Path: org + "/members/removed", ID: "removed", Representation: map[string]string{"role": "admin", "status": "active"}},
		},
		org + "/teams":              {{Path: org + "/teams/gone", ID: "gone", Representation: map[string]string{"slug": "ops", "name": "Ops", "status": "active"}}},
		org + "/teams/gone/members": {{Path: org + "/teams/gone/members/removed", ID: "removed", Representation: map[string]string{"status": "active"}}},
	}}
	store := &fakeStore{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	stale := writer.puts[len(writer.puts)-3:]
	if !slices.Equal(stale, []string{org + "/members/removed", org + "/teams/gone", org + "/teams/gone/members/removed"}) {
		t.Fatalf("puts = %v", writer.puts)
	}
	if body := writer.bodies[org+"/members/removed"]; body["role"] != "admin" || body["status"] != "suspended" {
		t.Errorf("removed membership body = %v", body)
	}
	if !slices.Equal(store.records, []record{{"a", ""}}) {
		t.Errorf("records = %v", store.records)
	}
}

func TestBindingsAreListedOnlyForAnApplicationThatDeclaresSome(t *testing.T) {
	bindings := "/v1/tenants/a/service-bindings"
	writer := &fakeWriter{contract: "0.1.0-draft.2"}
	if err := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, &fakeStore{}, writer).reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(writer.listed, bindings) || slices.ContainsFunc(writer.puts, func(path string) bool { return strings.HasPrefix(path, bindings) }) {
		t.Fatalf("an application without bindings: listed %v, puts %v", writer.listed, writer.puts)
	}

	app := domain.App{ID: "chat", PublicURL: "https://chat.example.com", Bindings: []domain.Binding{{ServiceID: "xolo", PublicURL: "https://xolo.example.com", APIPath: "/api/v1", Audience: "xolo"}}}
	writer = &fakeWriter{contract: "0.1.0-draft.2", held: map[string][]domain.Resource{bindings: {
		{Path: bindings + "/xolo", ID: "xolo", Representation: map[string]string{"endpoint": "https://acme.xolo.example.com/api/v1", "audience": "xolo", "status": "active"}},
		{Path: bindings + "/removed", ID: "removed", Representation: map[string]string{"endpoint": "https://a.removed.example.com", "audience": "removed", "status": "active"}},
	}}}
	if err := newTestAppSyncer(t, app, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, &fakeStore{}, writer).reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(writer.listed, bindings) || !slices.Contains(writer.puts, bindings+"/xolo") || writer.puts[len(writer.puts)-1] != bindings+"/removed" || writer.bodies[bindings+"/removed"]["status"] != "suspended" {
		t.Fatalf("listed %v, puts %v", writer.listed, writer.puts)
	}
}

func TestListFailureIsHandledLikeAWriteFailure(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Organizations = []domain.Organization{{ID: "o1", Slug: "home", Name: "Home", Status: "active"}}
	store := &fakeStore{cursor: 1, found: true}
	writer := &fakeWriter{contract: "0.1.0-draft.2", listErr: &domain.RequestError{Code: "http_503", Status: http.StatusServiceUnavailable, RetryAfter: 5 * time.Second}}
	feed := &fakeFeed{pages: map[int64]domain.TouchedTenants{1: {TenantIDs: []string{"a"}, Next: 2}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, feed, store, writer)
	now := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
	syncer.now = func() time.Time { return now }
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.records, []record{{"a", "http_503"}}) || !syncer.retries["a"].due.Equal(now.Add(5*time.Second)) {
		t.Fatalf("records=%v retries=%v", store.records, syncer.retries)
	}
}

func TestRejectedWriteIsRecordedAndCursorAdvances(t *testing.T) {
	store := &fakeStore{cursor: 1, found: true}
	writer := &fakeWriter{contract: "0.1.0-draft.2", fail: map[string]error{"/members/a-owner": &domain.RequestError{Code: "conflict", Status: http.StatusConflict}}}
	feed := &fakeFeed{pages: map[int64]domain.TouchedTenants{1: {TenantIDs: []string{"a", "b"}, Next: 2}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "b": tenant("b")}}, feed, store, writer)
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.cursor != 2 || !slices.Equal(store.records, []record{{"a", "conflict"}, {"b", ""}}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
}

func TestTransientWriteStopsWithoutCheckpoint(t *testing.T) {
	store := &fakeStore{cursor: 1, found: true}
	writer := &fakeWriter{contract: "0.1.0-draft.2", fail: map[string]error{"/v1/tenants/a": &domain.RequestError{Code: "connection_failed"}}}
	feed := &fakeFeed{pages: map[int64]domain.TouchedTenants{1: {TenantIDs: []string{"a", "b"}, Next: 2}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "b": tenant("b")}}, feed, store, writer)
	if _, err := syncer.incremental(context.Background()); domain.CodeOf(err) != "connection_failed" {
		t.Fatalf("error = %v", err)
	}
	if store.cursor != 1 || !slices.Equal(store.records, []record{{"a", "connection_failed"}}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
}

func TestMissingCursorOrExpiredHistoryNeedsFullPass(t *testing.T) {
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, &fakeStore{}, &fakeWriter{})
	if _, err := syncer.incremental(context.Background()); !errors.Is(err, domain.ErrHistoryExpired) {
		t.Fatalf("missing cursor error = %v", err)
	}
	syncer = newTestSyncer(t, fakeDesired{}, &fakeFeed{expired: true}, &fakeStore{found: true}, &fakeWriter{})
	if _, err := syncer.incremental(context.Background()); !errors.Is(err, domain.ErrHistoryExpired) {
		t.Fatalf("expired error = %v", err)
	}
}

func TestRunStartsWithFullPassAndStopsOnCancel(t *testing.T) {
	store, writer := &fakeStore{}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{position: 7}, store, writer)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- syncer.Run(ctx) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		store.mu.Lock()
		synced := store.found && store.cursor == 7
		store.mu.Unlock()
		if synced {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("full pass did not complete")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() = %v", err)
	}
}

func TestNewSyncerValidatesIntervals(t *testing.T) {
	if _, err := NewSyncer(domain.App{}, fakeDesired{}, &fakeFeed{}, &fakeStore{}, &fakeWriter{}, &fakeAdopter{}, nil, time.Minute, time.Minute, time.Second); err == nil {
		t.Fatal("full interval equal to poll accepted")
	}
}

func TestOutcomeRecordsTheSnapshotTimeOnlyOnSuccess(t *testing.T) {
	readAt := time.Date(2026, 10, 19, 21, 0, 0, 0, time.UTC)
	ok, failing := tenant("a"), tenant("b")
	ok.ReadAt, failing.ReadAt = readAt, readAt
	store := &fakeStore{}
	writer := &fakeWriter{contract: "0.1.0-draft.2", fail: map[string]error{"/v1/tenants/b": &domain.RequestError{Code: "conflict", Status: http.StatusConflict}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": ok, "b": failing}}, &fakeFeed{}, store, writer)
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := store.outcomes[0]; got.AppID != "chat" || !got.SyncedAt.Equal(readAt) || got.AttemptedAt.IsZero() || got.ErrorCode != "" {
		t.Errorf("success outcome = %+v", got)
	}
	if got := store.outcomes[1]; !got.SyncedAt.IsZero() || got.ErrorCode != "conflict" {
		t.Errorf("rejection outcome = %+v", got)
	}
}

func TestContentErrorsSkipTheTenantInsteadOfBlockingTheApplication(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Organizations = []domain.Organization{{ID: "o1", Slug: "home", Name: "Home", Status: "active"}}
	store := &fakeStore{cursor: 1, found: true}
	writer := &fakeWriter{contract: "0.1.0-draft.2", listErr: &domain.RequestError{Code: "invalid_response"}}
	feed := &fakeFeed{pages: map[int64]domain.TouchedTenants{1: {TenantIDs: []string{"a", "b"}, Next: 2}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot, "b": tenant("b")}}, feed, store, writer)
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatalf("error = %v", err)
	}
	if store.cursor != 2 || !slices.Equal(store.records, []record{{"a", "invalid_response"}, {"b", "invalid_response"}}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
}

type failingRecords struct{ fakeStore }

func (f *failingRecords) RecordTenant(context.Context, domain.TenantSync) error {
	return errors.New("database down")
}

func TestRecordFailureKeepsTheOriginalCode(t *testing.T) {
	writer := &fakeWriter{contract: "0.1.0-draft.2", fail: map[string]error{"/v1/tenants/a": &domain.RequestError{Code: "conflict", Status: http.StatusConflict}}}
	syncer, err := NewSyncer(domain.App{ID: "chat", PublicURL: "https://chat.example.com"}, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, &failingRecords{}, writer, &fakeAdopter{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Millisecond, time.Hour, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	err = syncer.reconcile(context.Background(), "a")
	if err == nil || !strings.Contains(err.Error(), "after conflict") || !strings.Contains(err.Error(), "database down") {
		t.Fatalf("error = %v", err)
	}
}

func TestTenantIsRecordedBeforeTheFirstRemoteWrite(t *testing.T) {
	store, writer := &fakeStore{purged: map[string]bool{"gone": true}}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "gone": tenant("gone")}}, &fakeFeed{}, store, writer)
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.begun, []string{"a"}) {
		t.Fatalf("begun = %v", store.begun)
	}
	for _, path := range writer.puts {
		if strings.HasPrefix(path, "/v1/tenants/gone") {
			t.Fatalf("wrote to a tenant purged before its first write: %v", writer.puts)
		}
	}
}

func TestDeletingTheLastConsoleDomainSuspendsTheHost(t *testing.T) {
	host := "/v1/tenants/a/domains/a.chat.example.com"
	// The console domain was created, suspended and deleted before this
	// application ever synced the tenant.
	snapshot := tenant("a")
	snapshot.HadConsoleDomain = true
	store, writer := &fakeStore{}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if writer.bodies[host]["status"] != "suspended" {
		t.Fatalf("domain body = %v", writer.bodies[host])
	}
}

func TestATenantThatNeverHadAConsoleDomainKeepsAnActiveHost(t *testing.T) {
	host := "/v1/tenants/a/domains/a.chat.example.com"
	store, writer := &fakeStore{}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil || writer.bodies[host]["status"] != "active" {
		t.Fatalf("sync: %v %v", err, writer.bodies[host])
	}
}

func TestRenamedTenantSuspendsItsPreviousHostname(t *testing.T) {
	store, writer := &fakeStore{hosts: map[string][]string{"a": {"old.chat.example.com"}}}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if body := writer.bodies["/v1/tenants/a/domains/old.chat.example.com"]; body["status"] != "suspended" {
		t.Fatalf("previous hostname body = %v, puts = %v", body, writer.puts)
	}
	if !slices.Equal(store.hosts["a"], []string{"old.chat.example.com", "a.chat.example.com"}) {
		t.Fatalf("hosts = %v", store.hosts["a"])
	}
}

func TestOneFailingTenantDoesNotHoldBackTheOthers(t *testing.T) {
	store := &fakeStore{cursor: 1, found: true}
	writer := &fakeWriter{contract: "0.1.0-draft.2", fail: map[string]error{"/v1/tenants/a": &domain.RequestError{Code: "http_503", Status: http.StatusServiceUnavailable}}}
	feed := &fakeFeed{pages: map[int64]domain.TouchedTenants{1: {TenantIDs: []string{"a", "b"}, Next: 2}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "b": tenant("b")}}, feed, store, writer)
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatalf("error = %v", err)
	}
	if store.cursor != 2 || !slices.Equal(store.records, []record{{"a", "http_503"}, {"b", ""}}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
	if _, retried := syncer.retries["a"]; !retried {
		t.Fatalf("retries = %v", syncer.retries)
	}
}

func TestLostLeaseIsAcquiredAgain(t *testing.T) {
	store, writer := &fakeStore{lost: 1}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{position: 7}, store, writer)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- syncer.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		store.mu.Lock()
		synced := store.leases == 2 && store.found
		store.mu.Unlock()
		if synced {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lease was not acquired again")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run() = %v", err)
	}
}

func TestGuardIsRecordedBeforeTheSnapshotIsRead(t *testing.T) {
	store := &fakeStore{}
	desired := fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}, calls: &store.calls}
	syncer := newTestSyncer(t, desired, &fakeFeed{}, store, &fakeWriter{contract: "0.1.0-draft.2"})
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.calls, []string{"begin:a", "snapshot:a"}) {
		t.Fatalf("calls = %v", store.calls)
	}
}

type rateLimitedWriter struct {
	fakeWriter
	limitOn string
	limited bool
}

func (r *rateLimitedWriter) Put(ctx context.Context, app domain.App, write domain.Write) (string, error) {
	r.mu.Lock()
	if write.Path == r.limitOn && !r.limited {
		r.limited = true
		r.mu.Unlock()
		return "", &domain.RequestError{Code: "rate_limited", Status: http.StatusTooManyRequests}
	}
	r.mu.Unlock()
	return r.fakeWriter.Put(ctx, app, write)
}

func TestRateLimitedRequestIsRetriedInPlace(t *testing.T) {
	store := &fakeStore{}
	writer := &rateLimitedWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}, limitOn: "/v1/tenants/a/members/a-owner"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(writer.puts, []string{"/v1/tenants/a", "/v1/tenants/a/domains/a.chat.example.com", "/v1/tenants/a/members/a-owner"}) {
		t.Fatalf("puts = %v, want the rate-limited write retried without resending the prefix", writer.puts)
	}
	if !slices.Equal(store.records, []record{{"a", ""}}) {
		t.Fatalf("records = %v", store.records)
	}
}

type failOnceWriter struct {
	fakeWriter
	failures map[string]error
}

func (f *failOnceWriter) Put(ctx context.Context, app domain.App, write domain.Write) (string, error) {
	f.mu.Lock()
	err, ok := f.failures[write.Path]
	delete(f.failures, write.Path)
	f.mu.Unlock()
	if ok {
		return "", err
	}
	return f.fakeWriter.Put(ctx, app, write)
}

func TestApplicationWideFailureResumesWhereItStopped(t *testing.T) {
	snapshots := map[string]domain.TenantSnapshot{}
	for _, id := range []string{"a", "b", "c", "d"} {
		snapshots[id] = tenant(id)
	}
	store := &fakeStore{}
	writer := &failOnceWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}, failures: map[string]error{
		"/v1/tenants/b": &domain.RequestError{Code: "http_503", Status: http.StatusServiceUnavailable},
		"/v1/tenants/c": &domain.RequestError{Code: "connection_failed"},
	}}
	feed := &fakeFeed{position: 5}
	syncer := newTestSyncer(t, fakeDesired{snapshots: snapshots}, feed, store, writer)
	if err := syncer.fullPass(context.Background()); domain.CodeOf(err) != "connection_failed" || store.found {
		t.Fatalf("first attempt error = %v, cursor saved = %v", err, store.found)
	}
	feed.position = 9
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatalf("resumed attempt error = %v", err)
	}
	if !slices.Equal(store.records, []record{{"a", ""}, {"b", "http_503"}, {"c", "connection_failed"}, {"c", ""}, {"d", ""}}) {
		t.Fatalf("records = %v", store.records)
	}
	if store.cursor != 5 {
		t.Fatalf("cursor = %d, want the position captured when the pass started", store.cursor)
	}
	if _, retried := syncer.retries["b"]; !retried {
		t.Fatalf("retries = %v, want b retried on its own", syncer.retries)
	}
}

type hangingLease struct{}

func (hangingLease) Check(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func (hangingLease) Release() {}

func TestHungLeaseCheckCancelsThePass(t *testing.T) {
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, &fakeStore{}, &fakeWriter{contract: "0.1.0-draft.2"})
	done := make(chan error, 1)
	go func() { done <- syncer.runLeased(context.Background(), hangingLease{}) }()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("runLeased() = %v", err)
		}
	case <-time.After(LeaseLossDetection + 2*time.Second):
		t.Fatal("a hung lease check did not cancel the pass")
	}
}

type emailWriter struct {
	fakeWriter
	holder map[string]string
}

func (e *emailWriter) Put(ctx context.Context, app domain.App, write domain.Write) (string, error) {
	e.mu.Lock()
	email := write.Body["email"]
	if email != "" {
		if owner, held := e.holder[email]; held && owner != write.Path {
			e.mu.Unlock()
			return "", &domain.RequestError{Code: "conflict", Status: http.StatusConflict}
		}
		for held, owner := range e.holder {
			if owner == write.Path {
				delete(e.holder, held)
			}
		}
		e.holder[email] = write.Path
	}
	e.mu.Unlock()
	return e.fakeWriter.Put(ctx, app, write)
}

func TestEmailMovedBetweenMembersConverges(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Members = append(snapshot.Members,
		domain.Member{ID: "m1-new", Email: "x@a.test", TenantRole: "member", Status: "active"},
		domain.Member{ID: "m2-old", Email: "y@a.test", TenantRole: "member", Status: "active"},
	)
	writer := &emailWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}, holder: map[string]string{"x@a.test": "/v1/tenants/a/members/m2-old"}}
	store := &fakeStore{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.records, []record{{"a", ""}}) || writer.holder["x@a.test"] != "/v1/tenants/a/members/m1-new" {
		t.Fatalf("records = %v holder = %v", store.records, writer.holder)
	}
}

type blockingWriter struct {
	fakeWriter
	cancelled chan struct{}
}

func (b *blockingWriter) Put(ctx context.Context, _ domain.App, _ domain.Write) (string, error) {
	<-ctx.Done()
	close(b.cancelled)
	return "", &domain.RequestError{Code: "timeout"}
}

func TestLosingTheLeaseInterruptsAWriteInFlight(t *testing.T) {
	store := &fakeStore{lost: 1}
	writer := &blockingWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}, cancelled: make(chan struct{})}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, store, writer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = syncer.Run(ctx) }()
	select {
	case <-writer.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the write in flight was not interrupted")
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.records) != 0 {
		t.Fatalf("an interrupted pass recorded outcomes: %v", store.records)
	}
}

func TestTransientFailureAfterAConflictIsNotMaskedByIt(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Members = append(snapshot.Members, domain.Member{ID: "m2", Email: "m2@a.test", TenantRole: "member", Status: "active"})
	store := &fakeStore{cursor: 1, found: true}
	writer := &fakeWriter{contract: "0.1.0-draft.2", fail: map[string]error{
		"/members/a-owner": &domain.RequestError{Code: "conflict", Status: http.StatusConflict},
		"/members/m2":      &domain.RequestError{Code: "connection_failed"},
	}}
	feed := &fakeFeed{pages: map[int64]domain.TouchedTenants{1: {TenantIDs: []string{"a"}, Next: 2}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, feed, store, writer)
	if _, err := syncer.incremental(context.Background()); domain.CodeOf(err) != "connection_failed" {
		t.Fatalf("error = %v", err)
	}
	if store.cursor != 1 || !slices.Equal(store.records, []record{{"a", "connection_failed"}}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
}

func TestEmailChainAcrossThreeMembersConverges(t *testing.T) {
	snapshot := tenant("a")
	// m1 takes m2's email, m2 takes m3's, and m3 moves to a free one.
	snapshot.Members = append(snapshot.Members,
		domain.Member{ID: "m1", Email: "two@a.test", TenantRole: "member", Status: "active"},
		domain.Member{ID: "m2", Email: "three@a.test", TenantRole: "member", Status: "active"},
		domain.Member{ID: "m3", Email: "free@a.test", TenantRole: "member", Status: "active"},
	)
	writer := &emailWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}, holder: map[string]string{
		"two@a.test":   "/v1/tenants/a/members/m2",
		"three@a.test": "/v1/tenants/a/members/m3",
	}}
	store := &fakeStore{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.records, []record{{"a", ""}}) || writer.holder["two@a.test"] != "/v1/tenants/a/members/m1" || writer.holder["three@a.test"] != "/v1/tenants/a/members/m2" {
		t.Fatalf("records = %v holder = %v", store.records, writer.holder)
	}
}

type pagedWriter struct {
	fakeWriter
	limited bool
	cursors []string
}

func (p *pagedWriter) ListPage(_ context.Context, _ domain.App, collection domain.Collection, cursor string) (domain.ListPage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cursors = append(p.cursors, cursor)
	switch cursor {
	case "":
		return domain.ListPage{Resources: []domain.Resource{{Path: collection.Path + "/one", ID: "one", Representation: map[string]string{"role": "member", "status": "active"}}}, Next: "page2"}, nil
	case "page2":
		if !p.limited {
			p.limited = true
			return domain.ListPage{}, &domain.RequestError{Code: "rate_limited", Status: http.StatusTooManyRequests}
		}
		return domain.ListPage{Resources: []domain.Resource{{Path: collection.Path + "/two", ID: "two", Representation: map[string]string{"role": "member", "status": "active"}}}}, nil
	}
	return domain.ListPage{}, errors.New("unexpected cursor")
}

func TestRateLimitedPageIsRetriedWithoutRestartingTheList(t *testing.T) {
	writer := &pagedWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}}
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, &fakeStore{}, writer)
	resources, err := syncer.list(context.Background(), domain.MembershipCollection("t", "o"))
	if err != nil || len(resources) != 2 {
		t.Fatalf("resources = %+v, %v", resources, err)
	}
	if !slices.Equal(writer.cursors, []string{"", "page2", "page2"}) {
		t.Fatalf("cursors = %q, want the limited page retried alone", writer.cursors)
	}
}

type loopingWriter struct{ fakeWriter }

func (*loopingWriter) ListPage(_ context.Context, _ domain.App, _ domain.Collection, cursor string) (domain.ListPage, error) {
	return domain.ListPage{Next: cursor + "x"}, nil
}

func TestListStopsAnEndlessTraversal(t *testing.T) {
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, &fakeStore{}, &loopingWriter{})
	if _, err := syncer.list(context.Background(), domain.MembershipCollection("t", "o")); domain.CodeOf(err) != "response_too_large" {
		t.Fatalf("error = %v", err)
	}
}

func TestFailingTenantIsRetriedWhileOthersKeepSyncing(t *testing.T) {
	store := &fakeStore{}
	writer := &fakeWriter{contract: "0.1.0-draft.2", fail: map[string]error{
		"/v1/tenants/b": &domain.RequestError{Code: "http_503", Status: http.StatusServiceUnavailable},
	}}
	feed := &fakeFeed{position: 4}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "b": tenant("b"), "c": tenant("c")}}, feed, store, writer)
	now := time.Date(2026, 10, 20, 8, 0, 0, 0, time.UTC)
	syncer.now = func() time.Time { return now }
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatalf("full pass error = %v", err)
	}
	if store.cursor != 4 || !slices.Equal(store.records, []record{{"a", ""}, {"b", "http_503"}, {"c", ""}}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
	// a changes while b keeps failing: the change reaches the application.
	feed.pages = map[int64]domain.TouchedTenants{4: {TenantIDs: []string{"a"}, Next: 5}}
	store.records = nil
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.cursor != 5 || !slices.Equal(store.records, []record{{"a", ""}}) {
		t.Fatalf("before b is due: cursor=%d records=%v", store.cursor, store.records)
	}
	now = now.Add(minBackoff)
	store.records = nil
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.records, []record{{"b", "http_503"}}) || syncer.retries["b"].backoff != 2*minBackoff {
		t.Fatalf("due retry: records=%v retries=%v", store.records, syncer.retries)
	}
	delete(writer.fail, "/v1/tenants/b")
	now = now.Add(2 * minBackoff)
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, retried := syncer.retries["b"]; retried {
		t.Fatalf("retries = %v after b recovered", syncer.retries)
	}
}

func TestConsoleErrorOnOneTenantDoesNotStopTheApplication(t *testing.T) {
	store := &fakeStore{cursor: 1, found: true}
	feed := &fakeFeed{pages: map[int64]domain.TouchedTenants{1: {TenantIDs: []string{"a", "b", "c"}, Next: 2}}}
	desired := fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "b": tenant("b"), "c": tenant("c")}, broken: map[string]bool{"b": true}}
	syncer := newTestSyncer(t, desired, feed, store, &fakeWriter{contract: "0.1.0-draft.2"})
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatalf("error = %v", err)
	}
	if store.cursor != 2 || !slices.Equal(store.records, []record{{"a", ""}, {"b", "console_error"}, {"c", ""}}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
	if _, retried := syncer.retries["b"]; !retried {
		t.Fatalf("retries = %v", syncer.retries)
	}
}

func TestTenantCreatedDuringAnInterruptedPassIsSyncedFromTheFeed(t *testing.T) {
	store := &fakeStore{}
	writer := &failOnceWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}, failures: map[string]error{
		"/v1/tenants/c": &domain.RequestError{Code: "connection_failed"},
	}}
	desired := fakeDesired{snapshots: map[string]domain.TenantSnapshot{"b": tenant("b"), "c": tenant("c")}}
	feed := &fakeFeed{position: 5}
	syncer := newTestSyncer(t, desired, feed, store, writer)
	if err := syncer.fullPass(context.Background()); domain.CodeOf(err) != "connection_failed" {
		t.Fatalf("first attempt error = %v", err)
	}
	// a sorts before the resume point and is created while the pass waits.
	desired.snapshots["a"] = tenant("a")
	feed.position = 8
	feed.pages = map[int64]domain.TouchedTenants{5: {TenantIDs: []string{"a"}, Next: 8}}
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.cursor != 5 {
		t.Fatalf("cursor = %d, want the position captured before a was created", store.cursor)
	}
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.cursor != 8 || store.records[len(store.records)-1] != (record{"a", ""}) {
		t.Fatalf("cursor=%d records=%v", store.cursor, store.records)
	}
}

func TestStaleSuspensionsAreSentDespiteARejectedWrite(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Organizations = []domain.Organization{{ID: "o1", Slug: "home", Name: "Home", Status: "active"}}
	snapshot.Teams = []domain.Team{{OrganizationID: "o1", ID: "t2", Slug: "reused", Name: "Reused", Status: "active"}}
	org := "/v1/tenants/a/organizations/o1"
	writer := &fakeWriter{contract: "0.1.0-draft.2",
		fail: map[string]error{org + "/teams/t2": &domain.RequestError{Code: "conflict", Status: http.StatusConflict}},
		held: map[string][]domain.Resource{org + "/members": {{Path: org + "/members/removed", ID: "removed", Representation: map[string]string{"role": "member", "status": "active"}}}},
	}
	store := &fakeStore{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if writer.bodies[org+"/members/removed"]["status"] != "suspended" {
		t.Fatalf("removed membership was not suspended: puts = %v", writer.puts)
	}
	if !slices.Equal(store.records, []record{{"a", "conflict"}}) {
		t.Fatalf("records = %v, want the original rejection", store.records)
	}
}

func TestReusedTenantUUIDSuspendsThePreviousIncarnation(t *testing.T) {
	tenantPath := "/v1/tenants/a"
	old := tenantPath + "/organizations/old"
	writer := &fakeWriter{contract: "0.1.0-draft.2", held: map[string][]domain.Resource{
		tenantPath + "/organizations": {{Path: old, ID: "old", Representation: map[string]string{"slug": "legacy", "name": "Legacy", "status": "active"}}},
		tenantPath + "/members": {
			{Path: tenantPath + "/members/a-owner", ID: "a-owner", Representation: map[string]string{"email": "owner@a.test", "tenant_role": "owner", "status": "active"}},
			{Path: tenantPath + "/members/ghost", ID: "ghost", Representation: map[string]string{"email": "ghost@a.test", "display_name": "Ghost", "tenant_role": "owner", "status": "active"}},
		},
		old + "/members": {{Path: old + "/members/ghost", ID: "ghost", Representation: map[string]string{"role": "owner", "status": "active"}}},
	}}
	store := &fakeStore{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{old, tenantPath + "/members/ghost"} {
		if writer.bodies[path]["status"] != "suspended" {
			t.Errorf("%s = %v, want suspended", path, writer.bodies[path])
		}
	}
	// The old organization is suspended, so its memberships grant nothing; its
	// last owner membership could not be suspended anyway.
	if _, written := writer.bodies[old+"/members/ghost"]; written {
		t.Errorf("membership below the retired organization was written: %v", writer.bodies[old+"/members/ghost"])
	}
	if body := writer.bodies[tenantPath+"/members/ghost"]; body["email"] != "ghost@a.test" || body["display_name"] != "Ghost" {
		t.Errorf("ghost body = %v, want its representation kept", body)
	}
	if writer.bodies[tenantPath+"/members/a-owner"]["status"] != "active" {
		t.Errorf("declared owner = %v", writer.bodies[tenantPath+"/members/a-owner"])
	}
}

type missingParentWriter struct{ fakeWriter }

func (*missingParentWriter) ListPage(context.Context, domain.App, domain.Collection, string) (domain.ListPage, error) {
	return domain.ListPage{}, &domain.RequestError{Code: "parent_not_found", Status: http.StatusNotFound}
}

func TestMissingParentListMeansNothingHeld(t *testing.T) {
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, &fakeStore{}, &missingParentWriter{})
	if resources, err := syncer.list(context.Background(), domain.OrganizationCollection("t")); err != nil || resources != nil {
		t.Fatalf("resources = %v, %v", resources, err)
	}
}

func TestConflictingTeamAndItsMembershipDoNotHoldBackRevocations(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Organizations = []domain.Organization{{ID: "o1", Slug: "home", Name: "Home", Status: "active"}}
	snapshot.Memberships = []domain.Membership{{OrganizationID: "o1", MemberID: "a-owner", Role: "owner", Status: "active"}}
	snapshot.Teams = []domain.Team{{OrganizationID: "o1", ID: "t2", Slug: "reused", Name: "Reused", Status: "active"}}
	snapshot.TeamMemberships = []domain.TeamMembership{{OrganizationID: "o1", TeamID: "t2", MemberID: "a-owner", Status: "active"}}
	org := "/v1/tenants/a/organizations/o1"
	writer := &fakeWriter{contract: "0.1.0-draft.2",
		fail: map[string]error{
			org + "/teams/t2":                 &domain.RequestError{Code: "conflict", Status: http.StatusConflict},
			org + "/teams/t2/members/a-owner": &domain.RequestError{Code: "parent_not_found", Status: http.StatusNotFound},
		},
		held: map[string][]domain.Resource{org + "/members": {{Path: org + "/members/removed", ID: "removed", Representation: map[string]string{"role": "member", "status": "active"}}}},
	}
	store := &fakeStore{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatalf("reconcile = %v, want the conflict recorded, not a retry", err)
	}
	if writer.bodies[org+"/members/removed"]["status"] != "suspended" {
		t.Fatalf("removed membership was not suspended: puts = %v", writer.puts)
	}
	if !slices.Equal(store.records, []record{{"a", "conflict"}}) {
		t.Fatalf("records = %v", store.records)
	}
}

func TestRejectedWriteDoesNotStopTheRestOfThePlan(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Members = append(snapshot.Members,
		domain.Member{ID: "invalid", Email: "invalid@a.test", TenantRole: "member", Status: "active"},
		domain.Member{ID: "leaving", Email: "leaving@a.test", TenantRole: "member", Status: "suspended"},
	)
	writer := &fakeWriter{contract: "0.1.0-draft.2", fail: map[string]error{
		"/members/invalid": &domain.RequestError{Code: "invalid_representation", Status: http.StatusBadRequest},
	}}
	store := &fakeStore{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if writer.bodies["/v1/tenants/a/members/leaving"]["status"] != "suspended" {
		t.Fatalf("a later suspension was not sent: puts = %v", writer.puts)
	}
	if !slices.Equal(store.records, []record{{"a", "invalid_representation"}}) {
		t.Fatalf("records = %v", store.records)
	}
}

type releasingWriter struct {
	emailWriter
}

// Put refuses a membership while its member is not stored, as an application
// refuses a child whose parent write failed.
func (r *releasingWriter) Put(ctx context.Context, app domain.App, write domain.Write) (string, error) {
	r.mu.Lock()
	_, memberStored := r.bodies["/v1/tenants/a/members/newcomer"]
	r.mu.Unlock()
	if strings.HasSuffix(write.Path, "/members/newcomer") && strings.Contains(write.Path, "/organizations/") && !memberStored {
		return "", &domain.RequestError{Code: "parent_not_found", Status: http.StatusNotFound}
	}
	return r.emailWriter.Put(ctx, app, write)
}

func TestChildSetAsideDuringAConflictIsSentOnceItResolves(t *testing.T) {
	snapshot := tenant("a")
	snapshot.Organizations = []domain.Organization{{ID: "o1", Slug: "home", Name: "Home", Status: "active"}}
	snapshot.Members = append(snapshot.Members,
		domain.Member{ID: "newcomer", Email: "x@a.test", TenantRole: "member", Status: "active"},
		domain.Member{ID: "previous", Email: "y@a.test", TenantRole: "member", Status: "active"},
	)
	snapshot.Memberships = []domain.Membership{{OrganizationID: "o1", MemberID: "newcomer", Role: "member", Status: "active"}}
	writer := &releasingWriter{emailWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}, holder: map[string]string{"x@a.test": "/v1/tenants/a/members/previous"}}}
	store := &fakeStore{}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": snapshot}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if writer.bodies["/v1/tenants/a/organizations/o1/members/newcomer"]["status"] != "active" {
		t.Fatalf("membership set aside was never sent: puts = %v", writer.puts)
	}
	if !slices.Equal(store.records, []record{{"a", ""}}) {
		t.Fatalf("records = %v", store.records)
	}
}

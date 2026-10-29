package service

import (
	"context"
	"io"
	"log/slog"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
)

func TestObservationStartsAtTheCurrentEndOfTheFeed(t *testing.T) {
	store, writer := &fakeStore{}, &fakeWriter{contract: "0.1.0-draft.2", feedEnd: "c0"}
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, store, writer)
	if delay, err := syncer.observeOnce(context.Background()); err != nil || delay != 0 || store.eventCursor != "c0" {
		t.Fatalf("delay=%s err=%v cursor=%q", delay, err, store.eventCursor)
	}
}

func TestOwnWritesAreObservedWithoutDrift(t *testing.T) {
	store, writer := &fakeStore{}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, store, writer)
	if err := syncer.reconcile(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if len(writer.requests) == 0 || slices.Contains(writer.requests, "") {
		t.Fatalf("request IDs = %v", writer.requests)
	}
	for _, id := range writer.requests {
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
			t.Fatalf("request ID %q is not 32 lowercase hexadecimal characters", id)
		}
	}
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	store.eventCursor = "c1"
	writer.feed = map[string]domain.EventPage{"c1": {Next: "c2", Events: []domain.Event{
		{Type: "tenant.created.v1", TenantID: "a", RequestID: writer.requests[0], Time: at},
	}}}
	if delay, err := syncer.observeOnce(context.Background()); err != nil || delay != syncer.poll {
		t.Fatalf("delay=%s err=%v", delay, err)
	}
	if store.eventCursor != "c2" || len(store.observations) != 1 || store.observations[0].External {
		t.Fatalf("cursor=%q observations=%+v", store.eventCursor, store.observations)
	}
	syncer.takeExternal()
	if len(syncer.retries) != 0 {
		t.Fatalf("own write scheduled a reconciliation: %v", syncer.retries)
	}
}

func TestExternalChangeSchedulesAReconciliationAtOnce(t *testing.T) {
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	store := &fakeStore{eventCursor: "c1"}
	writer := &fakeWriter{contract: "0.1.0-draft.2", feed: map[string]domain.EventPage{"c1": {Next: "c2", HasMore: true, Events: []domain.Event{
		{Type: "member.updated.v1", TenantID: "a", RequestID: "0123456789abcdef0123456789abcdef", Time: at},
	}}}}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{}, store, writer)
	now := at.Add(time.Hour)
	syncer.now = func() time.Time { return now }
	if delay, err := syncer.observeOnce(context.Background()); err != nil || delay != 0 {
		t.Fatalf("a page with more events must be followed at once: delay=%s err=%v", delay, err)
	}
	if len(store.observations) != 1 || !store.observations[0].External {
		t.Fatalf("observations = %+v", store.observations)
	}
	syncer.takeExternal()
	if retry, ok := syncer.retries["a"]; !ok || retry.due.After(now) {
		t.Fatalf("retries = %v", syncer.retries)
	}
	store.cursor, store.found = 1, true
	if _, err := syncer.incremental(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, pending := syncer.retries["a"]; pending || !slices.Equal(store.records, []record{{"a", ""}}) {
		t.Fatalf("retries=%v records=%v", syncer.retries, store.records)
	}
}

func TestExpiredEventCursorResumesFromTheCurrentEnd(t *testing.T) {
	store := &fakeStore{eventCursor: "old"}
	writer := &fakeWriter{contract: "0.1.0-draft.2", feedEnd: "now", feedExpired: map[string]bool{"old": true}}
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, store, writer)
	if _, err := syncer.observeOnce(context.Background()); err != nil || store.eventCursor != "now" {
		t.Fatalf("err=%v cursor=%q", err, store.eventCursor)
	}
}

func TestSentRequestsForgetExpiredIDs(t *testing.T) {
	sent := newSentRequests()
	now := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	sent.now = func() time.Time { return now }
	id := sent.issue()
	if !sent.has(id) || sent.has("0123456789abcdef0123456789abcdef") {
		t.Fatal("issued ID not remembered, or unknown ID accepted")
	}
	now = now.Add(sentRequestTTL + time.Second)
	if sent.has(id) {
		t.Fatal("expired ID still remembered")
	}
}

func TestSentRequestsKeepTheRecentGenerationAtTheCap(t *testing.T) {
	sent := newSentRequests()
	first := sent.issue()
	for range maxSentRequests {
		sent.issue()
	}
	if !sent.has(first) {
		t.Fatal("an ID of the previous generation was forgotten")
	}
	last := ""
	for range maxSentRequests {
		last = sent.issue()
	}
	if sent.has(first) || !sent.has(last) {
		t.Fatal("generations did not rotate")
	}
	if len(sent.current)+len(sent.previous) > 2*maxSentRequests {
		t.Fatalf("remembered %d IDs", len(sent.current)+len(sent.previous))
	}
}

type orderedWriter struct {
	fakeWriter
	putsAtCursor chan int
}

func (o *orderedWriter) EventCursor(ctx context.Context, app domain.App) (string, error) {
	o.mu.Lock()
	puts := len(o.puts)
	o.mu.Unlock()
	select {
	case o.putsAtCursor <- puts:
	default:
	}
	return o.fakeWriter.EventCursor(ctx, app)
}

func TestEventCursorIsCapturedBeforeTheFirstWrite(t *testing.T) {
	store := &fakeStore{}
	writer := &orderedWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2", feedEnd: "c0"}, putsAtCursor: make(chan int, 1)}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{position: 1}, store, writer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = syncer.Run(ctx) }()
	select {
	case puts := <-writer.putsAtCursor:
		if puts != 0 {
			t.Fatalf("the cursor was captured after %d writes", puts)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event cursor was never captured")
	}
}

func TestHorizonAdvancesOnlyOnACaughtUpPageToTheTimeBeforeItsRequest(t *testing.T) {
	requested := time.Date(2026, 10, 20, 11, 0, 0, 0, time.UTC)
	store := &fakeStore{eventCursor: "c1", clock: requested}
	writer := &fakeWriter{contract: "0.1.0-draft.2", feed: map[string]domain.EventPage{
		"c1": {Next: "c2", HasMore: true},
		"c2": {Next: "c3"},
	}}
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, store, writer)
	if _, err := syncer.observeOnce(context.Background()); err != nil || !store.caughtUpAt.IsZero() {
		t.Fatalf("a page with more to read moved the horizon: %v %v", store.caughtUpAt, err)
	}
	if _, err := syncer.observeOnce(context.Background()); err != nil || !store.caughtUpAt.Equal(requested) {
		t.Fatalf("caught-up page horizon = %v %v, want %v", store.caughtUpAt, err, requested)
	}
}

func TestMissedEventsKeepTheHorizonAndAskForAFullPass(t *testing.T) {
	for name, store := range map[string]*fakeStore{
		"expired cursor": {eventCursor: "old", clock: time.Now()},
		"late capture":   {clock: time.Now()},
	} {
		t.Run(name, func(t *testing.T) {
			writer := &fakeWriter{contract: "0.1.0-draft.2", feedEnd: "now", feedExpired: map[string]bool{"old": true}}
			syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, store, writer)
			if _, err := syncer.observeOnce(context.Background()); err != nil || store.eventCursor != "now" || store.restarts != 1 {
				t.Fatalf("err=%v cursor=%q restarts=%d", err, store.eventCursor, store.restarts)
			}
			if !syncer.takeExternal() {
				t.Fatal("no full pass was requested")
			}
		})
	}
}

type flakyCursorWriter struct {
	orderedWriter
	failures int
}

func (f *flakyCursorWriter) EventCursor(ctx context.Context, app domain.App) (string, error) {
	f.mu.Lock()
	failing := f.failures > 0
	if failing {
		f.failures--
	}
	f.mu.Unlock()
	if failing {
		return "", &domain.RequestError{Code: "http_503", Status: 503}
	}
	return f.orderedWriter.EventCursor(ctx, app)
}

func TestWritesWaitForTheInitialEventCursor(t *testing.T) {
	store := &fakeStore{}
	writer := &flakyCursorWriter{orderedWriter: orderedWriter{fakeWriter: fakeWriter{contract: "0.1.0-draft.2", feedEnd: "c0"}, putsAtCursor: make(chan int, 1)}, failures: 1}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a")}}, &fakeFeed{position: 1}, store, writer)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = syncer.Run(ctx) }()
	select {
	case puts := <-writer.putsAtCursor:
		if puts != 0 {
			t.Fatalf("%d writes ran before the cursor was captured", puts)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the event cursor was never captured")
	}
}

func TestExternalChangeKeepsALaterRetry(t *testing.T) {
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, &fakeStore{}, &fakeWriter{})
	now := time.Date(2026, 10, 20, 11, 0, 0, 0, time.UTC)
	syncer.now = func() time.Time { return now }
	syncer.retries["limited"] = tenantRetry{due: now.Add(30 * time.Second), backoff: 30 * time.Second}
	syncer.retries["overdue"] = tenantRetry{due: now.Add(-time.Second), backoff: minBackoff}
	for _, tenantID := range []string{"limited", "overdue", "fresh"} {
		syncer.external <- tenantID
	}
	syncer.takeExternal()
	if !syncer.retries["limited"].due.Equal(now.Add(30*time.Second)) || !syncer.retries["overdue"].due.Equal(now) || !syncer.retries["fresh"].due.Equal(now) {
		t.Fatalf("retries = %v", syncer.retries)
	}
}

func TestFullPassRequestedByTheObserverStartsOver(t *testing.T) {
	store, writer := &fakeStore{}, &fakeWriter{contract: "0.1.0-draft.2"}
	syncer := newTestSyncer(t, fakeDesired{snapshots: map[string]domain.TenantSnapshot{"a": tenant("a"), "b": tenant("b")}}, &fakeFeed{position: 9}, store, writer)
	// An earlier pass stopped at b after handling a.
	syncer.pass = &fullPassState{position: 3, from: "b"}
	syncer.resync <- struct{}{}
	if !syncer.takeExternal() {
		t.Fatal("full pass request lost")
	}
	if err := syncer.fullPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(store.records, []record{{"a", ""}, {"b", ""}}) || store.cursor != 9 {
		t.Fatalf("records=%v cursor=%d", store.records, store.cursor)
	}
}

func TestRestartIsRecorded(t *testing.T) {
	horizon := time.Now()
	store := &fakeStore{eventCursor: "old", caughtUpAt: horizon}
	writer := &fakeWriter{contract: "0.1.0-draft.2", feedEnd: "now", feedExpired: map[string]bool{"old": true}}
	syncer := newTestSyncer(t, fakeDesired{}, &fakeFeed{}, store, writer)
	if _, err := syncer.observeOnce(context.Background()); err != nil || store.restarts != 1 || !store.caughtUpAt.Equal(horizon) {
		t.Fatalf("restarts=%d horizon=%v err=%v", store.restarts, store.caughtUpAt, err)
	}
}

type endlessFeed struct {
	fakeWriter
	pages int
}

func (e *endlessFeed) Events(_ context.Context, _ domain.App, cursor string) (domain.EventPage, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.pages++
	return domain.EventPage{Next: cursor + "x", HasMore: true}, nil
}

func TestCatchUpIsBoundedPerPollInterval(t *testing.T) {
	store := &fakeStore{eventCursor: "c"}
	writer := &endlessFeed{fakeWriter: fakeWriter{contract: "0.1.0-draft.2"}}
	syncer, err := NewSyncer(domain.App{ID: "chat"}, fakeDesired{}, &fakeFeed{}, store, writer, &fakeAdopter{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Hour, 2*time.Hour, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { syncer.observe(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-done
	writer.mu.Lock()
	defer writer.mu.Unlock()
	if writer.pages != maxCatchUpPages {
		t.Fatalf("read %d pages back to back, want %d before waiting a poll interval", writer.pages, maxCatchUpPages)
	}
}

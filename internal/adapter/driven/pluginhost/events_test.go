package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/beewii/console/pkg/pluginsdk"
)

const (
	tenantA = "a1b2c3d4-0000-4000-8000-00000000000a"
	tenantB = "a1b2c3d4-0000-4000-8000-00000000000b"
)

// fakeFeed is the change feed and the cursors of an EventStore, in memory.
type fakeFeed struct {
	mu       sync.Mutex
	events   []pluginsdk.Event
	floor    int64
	cursors  map[string]EventCursor
	failures map[string][]EventFailure
	// lost makes every read and write of a lease fail, as after a lost
	// session.
	lost bool
	// onRead runs before each read, outside the lock.
	onRead func()
}

func newFakeFeed(events ...pluginsdk.Event) *fakeFeed {
	return &fakeFeed{events: events, cursors: map[string]EventCursor{}, failures: map[string][]EventFailure{}}
}

func (f *fakeFeed) Acquire(_ context.Context, plugin string) (EventLease, error) {
	return &fakeLease{feed: f, plugin: plugin}, nil
}

func (f *fakeFeed) cursor(plugin string) EventCursor {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cursors[plugin]
}

func (f *fakeFeed) failed(plugin string) []EventFailure {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.failures[plugin])
}

type fakeLease struct {
	feed   *fakeFeed
	plugin string
}

func (l *fakeLease) Cursor(context.Context) (EventCursor, error) {
	return l.feed.cursor(l.plugin), nil
}

func (l *fakeLease) Read(_ context.Context, after int64, types []string, limit int) (EventPage, error) {
	f := l.feed
	f.mu.Lock()
	onRead := f.onRead
	f.mu.Unlock()
	if onRead != nil {
		onRead()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost {
		return EventPage{}, errors.New("lease lost")
	}
	if after < f.floor {
		return EventPage{Through: f.floor, Expired: true}, nil
	}
	page := EventPage{Through: after}
	for _, event := range f.events {
		page.Through = max(page.Through, event.Sequence)
		if event.Sequence <= after || !slices.Contains(types, event.Type) {
			continue
		}
		if len(page.Events) == limit {
			page.Through = page.Events[len(page.Events)-1].Sequence
			break
		}
		page.Events = append(page.Events, event)
	}
	return page, nil
}

func (l *fakeLease) write(change func(*fakeFeed)) error {
	f := l.feed
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost {
		return errors.New("lease lost")
	}
	change(f)
	return nil
}

func (l *fakeLease) Advance(_ context.Context, sequence int64) error {
	return l.write(func(f *fakeFeed) {
		if sequence > f.cursors[l.plugin].Sequence {
			f.cursors[l.plugin] = EventCursor{Sequence: sequence}
		}
	})
}

func (l *fakeLease) Retry(_ context.Context, sequence int64, attempts int, at time.Time) error {
	return l.write(func(f *fakeFeed) {
		if sequence-1 >= f.cursors[l.plugin].Sequence {
			f.cursors[l.plugin] = EventCursor{Sequence: sequence - 1, Attempts: attempts, NextAttemptAt: at}
		}
	})
}

func (l *fakeLease) Fail(_ context.Context, failure EventFailure, sequence int64) error {
	return l.write(func(f *fakeFeed) {
		f.failures[l.plugin] = append(f.failures[l.plugin], failure)
		f.cursors[l.plugin] = EventCursor{Sequence: sequence}
	})
}

func (l *fakeLease) Release() {}

// fakeTarget stands for the Manager: each plugin subscribes as declared and
// answers each event with the next error scripted for its ID, nil after.
type fakeTarget struct {
	mu        sync.Mutex
	plugins   map[string]Plugin
	errors    map[string][]error
	delivered map[string][]pluginsdk.Event
	// onDeliver runs after each delivery, outside the lock.
	onDeliver func(plugin string, event pluginsdk.Event)
	// block makes a delivery of that plugin/event ID wait for its context.
	block string
	// live, when set for a plugin, is the scope of the process a delivery
	// reaches, published as the Manager does once a delivery finds it.
	live map[string]pluginsdk.Scope
}

func newFakeTarget(plugins ...Plugin) *fakeTarget {
	target := &fakeTarget{plugins: map[string]Plugin{}, errors: map[string][]error{}, delivered: map[string][]pluginsdk.Event{}}
	for _, plugin := range plugins {
		target.plugins[plugin.Name] = plugin
	}
	return target
}

func subscriber(name string, scope pluginsdk.Scope, types ...string) Plugin {
	return Plugin{Name: name, Manifest: pluginsdk.Manifest{Scope: scope, EventTypes: types}}
}

func (t *fakeTarget) Plugins() []Plugin {
	t.mu.Lock()
	defer t.mu.Unlock()
	var plugins []Plugin
	for _, plugin := range t.plugins {
		plugins = append(plugins, plugin)
	}
	return plugins
}

func (t *fakeTarget) Subscription(plugin string) (pluginsdk.Scope, []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.plugins[plugin].Manifest.Scope, slices.Clone(t.plugins[plugin].Manifest.EventTypes)
}

// subscribe replaces the event types of plugin, as a restart with another
// manifest does.
func (t *fakeTarget) subscribe(plugin string, types ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	published := t.plugins[plugin]
	published.Manifest.EventTypes = types
	t.plugins[plugin] = published
}

func (t *fakeTarget) DeliverEvent(ctx context.Context, plugin string, scope pluginsdk.Scope, event pluginsdk.Event) error {
	t.mu.Lock()
	if live, ok := t.live[plugin]; ok && live != scope {
		published := t.plugins[plugin]
		published.Manifest.Scope = live
		t.plugins[plugin] = published
		t.mu.Unlock()
		return fmt.Errorf("plugin %s: %w", plugin, errScopeChanged)
	}
	t.delivered[plugin] = append(t.delivered[plugin], event)
	var err error
	if scripted := t.errors[event.ID]; len(scripted) > 0 {
		err, t.errors[event.ID] = scripted[0], scripted[1:]
	}
	block, onDeliver := t.block, t.onDeliver
	t.mu.Unlock()
	if block == plugin+"/"+event.ID {
		<-ctx.Done()
		return ctx.Err()
	}
	if onDeliver != nil {
		onDeliver(plugin, event)
	}
	return err
}

func (t *fakeTarget) deliveries(plugin string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var ids []string
	for _, event := range t.delivered[plugin] {
		ids = append(ids, event.ID)
	}
	return ids
}

// fakeClock moves by every delay it is asked to wait, at once.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	delays []time.Duration
	// onWait runs on each wait other than the poll interval, outside the
	// lock.
	onWait func()
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) After(delay time.Duration) <-chan time.Time {
	c.mu.Lock()
	onWait := c.onWait
	c.mu.Unlock()
	if onWait != nil && delay != time.Second {
		onWait()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(delay)
	c.delays = append(c.delays, delay)
	ready := make(chan time.Time, 1)
	ready <- c.now
	return ready
}

// retries are the waits other than the poll interval.
func (c *fakeClock) retries() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	var delays []time.Duration
	for _, delay := range c.delays {
		if delay != time.Second {
			delays = append(delays, delay)
		}
	}
	return delays
}

type switchableActivations struct {
	mu      sync.Mutex
	enabled map[string]bool
	err     error
}

func (a *switchableActivations) IsEnabled(_ context.Context, tenantID, _ string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.enabled[tenantID], a.err
}

func (a *switchableActivations) set(tenantID string, enabled bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.enabled[tenantID] = enabled
}

func event(id string, sequence int64, tenantID string) pluginsdk.Event {
	return pluginsdk.Event{ID: id, Sequence: sequence, Type: "member.updated.v1", TenantID: tenantID}
}

// runDispatcher runs a dispatcher until done reports true, then stops it and
// checks it returns.
func runDispatcher(t *testing.T, target eventTarget, feed EventStore, activations Activations, maxAttempts int, done func() bool) *fakeClock {
	t.Helper()
	return runDispatcherOn(t, newFakeClock(), target, feed, activations, maxAttempts, done)
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)}
}

func runDispatcherOn(t *testing.T, clock *fakeClock, target eventTarget, feed EventStore, activations Activations, maxAttempts int, done func() bool) *fakeClock {
	t.Helper()
	dispatcher := newDispatcher(target, DispatcherOptions{Store: feed, Activations: activations, MaxAttempts: maxAttempts, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), PollInterval: time.Second, now: clock.Now, after: clock.After})
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		dispatcher.Run(ctx)
		close(stopped)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the dispatcher did not reach the expected state")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
	return clock
}

func TestDispatcherRedeliversAFailedEventBeforeTheNext(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	target.errors["a"] = []error{errors.New("not now")}
	clock := runDispatcher(t, target, feed, &switchableActivations{}, 10, func() bool { return feed.cursor("p").Sequence == 2 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a", "a", "b"}) {
		t.Fatalf("deliveries = %v", got)
	}
	target.mu.Lock()
	first, second := target.delivered["p"][0], target.delivered["p"][1]
	target.mu.Unlock()
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("the redelivery differs: %+v, %+v", first, second)
	}
	if retries := clock.retries(); !reflect.DeepEqual(retries, []time.Duration{5 * time.Second}) {
		t.Fatalf("retry delays = %v", retries)
	}
	if failures := feed.failed("p"); len(failures) != 0 {
		t.Fatalf("failures = %+v", failures)
	}
}

func TestDispatcherRecordsAnExhaustedEventAndMovesOn(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	refused := errors.New("refused")
	target.errors["a"] = []error{refused, refused, refused}
	var failuresBeforeB []EventFailure
	target.onDeliver = func(_ string, delivered pluginsdk.Event) {
		if delivered.ID == "b" {
			failuresBeforeB = feed.failed("p")
		}
	}
	clock := runDispatcher(t, target, feed, &switchableActivations{}, 3, func() bool { return feed.cursor("p").Sequence == 2 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a", "a", "a", "b"}) {
		t.Fatalf("deliveries = %v", got)
	}
	want := []EventFailure{{Sequence: 1, EventID: "a", EventType: "member.updated.v1", Attempts: 3, Reason: FailureHandler}}
	if !reflect.DeepEqual(failuresBeforeB, want) {
		t.Fatalf("failures when b was delivered = %+v", failuresBeforeB)
	}
	if retries := clock.retries(); !reflect.DeepEqual(retries, []time.Duration{5 * time.Second, 10 * time.Second}) {
		t.Fatalf("retry delays = %v", retries)
	}
}

func TestRetryDelayDoublesUpToFifteenMinutes(t *testing.T) {
	for attempts, want := range map[int]time.Duration{1: 5 * time.Second, 2: 10 * time.Second, 3: 20 * time.Second, 8: 640 * time.Second, 9: 15 * time.Minute, 10: 15 * time.Minute, 100: 15 * time.Minute} {
		if got := retryDelay(attempts); got != want {
			t.Errorf("retryDelay(%d) = %s, want %s", attempts, got, want)
		}
	}
}

func TestFailureReason(t *testing.T) {
	for err, want := range map[error]string{
		errors.New("refused"): FailureHandler,
		fmt.Errorf("plugin p: hook timed out: %w", context.DeadlineExceeded): FailureTimeout,
		fmt.Errorf("plugin p: %w", ErrUnavailable):                           FailureUnavailable,
	} {
		if got := failureReason(err); got != want {
			t.Errorf("failureReason(%v) = %s, want %s", err, got, want)
		}
	}
}

func TestDispatcherSendsATenantPluginOnlyTheEventsOfEnabledTenants(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantB), event("c", 3, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopeTenant, "member.updated.v1"))
	activations := &switchableActivations{enabled: map[string]bool{tenantA: true}}
	runDispatcher(t, target, feed, activations, 10, func() bool { return feed.cursor("p").Sequence == 3 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a", "c"}) {
		t.Fatalf("deliveries = %v", got)
	}
}

func TestDispatcherReadsTheActivationAgainBeforeARetry(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantB))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopeTenant, "member.updated.v1"))
	target.errors["a"] = []error{errors.New("not now")}
	activations := &switchableActivations{enabled: map[string]bool{tenantA: true, tenantB: true}}
	// The tenant turns the plugin off during the backoff.
	target.onDeliver = func(_ string, delivered pluginsdk.Event) {
		if delivered.ID == "a" {
			activations.set(tenantA, false)
		}
	}
	runDispatcher(t, target, feed, activations, 10, func() bool { return feed.cursor("p").Sequence == 2 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("deliveries = %v", got)
	}
}

func TestDispatcherKeepsTheEventWhenTheActivationCannotBeRead(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopeTenant, "member.updated.v1"))
	activations := &switchableActivations{enabled: map[string]bool{tenantA: true}, err: errors.New("database down")}
	reads := 0
	runDispatcher(t, target, feed, countingActivations{activations, &reads}, 10, func() bool { return readsAtLeast(activations, &reads, 3) })
	if got := target.deliveries("p"); len(got) != 0 || feed.cursor("p").Sequence != 0 {
		t.Fatalf("deliveries = %v, cursor = %+v", got, feed.cursor("p"))
	}
}

type countingActivations struct {
	*switchableActivations
	reads *int
}

func (a countingActivations) IsEnabled(ctx context.Context, tenantID, plugin string) (bool, error) {
	a.mu.Lock()
	*a.reads++
	a.mu.Unlock()
	return a.switchableActivations.IsEnabled(ctx, tenantID, plugin)
}

func readsAtLeast(activations *switchableActivations, reads *int, count int) bool {
	activations.mu.Lock()
	defer activations.mu.Unlock()
	return *reads >= count
}

func TestDispatcherSkipsAnEventThePluginNoLongerSubscribesTo(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	target.errors["a"] = []error{fmt.Errorf("plugin p: %w", ErrNotFound)}
	runDispatcher(t, target, feed, &switchableActivations{}, 10, func() bool { return feed.cursor("p").Sequence == 2 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a", "b"}) || len(feed.failed("p")) != 0 {
		t.Fatalf("deliveries = %v, failures = %+v", got, feed.failed("p"))
	}
}

func TestDispatcherPassesOverUnsubscribedTypes(t *testing.T) {
	other := event("x", 2, tenantA)
	other.Type = "tenant.updated.v1"
	feed := newFakeFeed(event("a", 1, tenantA), other, event("b", 3, tenantA), event("y", 4, tenantA))
	feed.events[3].Type = "tenant.updated.v1"
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	runDispatcher(t, target, feed, &switchableActivations{}, 10, func() bool { return feed.cursor("p").Sequence == 4 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("deliveries = %v", got)
	}
}

func TestDispatcherKeepsSubscribersApart(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantA))
	target := newFakeTarget(subscriber("broken", pluginsdk.ScopePlatform, "member.updated.v1"), subscriber("healthy", pluginsdk.ScopePlatform, "member.updated.v1"), subscriber("idle", pluginsdk.ScopePlatform))
	target.block = "broken/a"
	runDispatcher(t, target, feed, &switchableActivations{}, 10, func() bool { return feed.cursor("healthy").Sequence == 2 })
	if feed.cursor("broken").Sequence != 0 {
		t.Fatalf("broken cursor = %+v", feed.cursor("broken"))
	}
	if got := target.deliveries("idle"); len(got) != 0 {
		t.Fatalf("idle deliveries = %v", got)
	}
}

func TestDispatcherRecordsNothingForADeliveryCutByShutdown(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	target.block = "p/a"
	runDispatcher(t, target, feed, &switchableActivations{}, 1, func() bool { return len(target.deliveries("p")) == 1 })
	if cursor := feed.cursor("p"); cursor != (EventCursor{}) || len(feed.failed("p")) != 0 {
		t.Fatalf("cursor = %+v, failures = %+v", cursor, feed.failed("p"))
	}
}

func TestDispatcherRecordsExpiredHistoryAndResumesAtTheFloor(t *testing.T) {
	feed := newFakeFeed(event("a", 5, tenantA), event("b", 6, tenantA))
	feed.floor = 5
	feed.cursors["p"] = EventCursor{Sequence: 2}
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	runDispatcher(t, target, feed, &switchableActivations{}, 10, func() bool { return feed.cursor("p").Sequence == 6 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("deliveries = %v", got)
	}
	if failures := feed.failed("p"); !reflect.DeepEqual(failures, []EventFailure{{Sequence: 2, Reason: FailureExpired}}) {
		t.Fatalf("failures = %+v", failures)
	}
}

func TestDispatcherStopsDeliveringOnceItsLeaseIsLost(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	// The session ends while a is delivered: its cursor write fails, and
	// every read after it.
	target.onDeliver = func(string, pluginsdk.Event) {
		feed.mu.Lock()
		feed.lost = true
		feed.mu.Unlock()
	}
	lostReads := 0
	feed.onRead = func() {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		if feed.lost {
			lostReads++
		}
	}
	runDispatcher(t, target, feed, &switchableActivations{}, 10, func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return lostReads >= 2
	})
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a"}) || feed.cursor("p").Sequence != 0 {
		t.Fatalf("deliveries without a lease = %v, cursor = %+v", got, feed.cursor("p"))
	}
}

// A retry belongs to its event: once the plugin no longer subscribes to it,
// the dispatcher moves on with the feed instead of spinning on an empty page.
func TestDispatcherDropsTheRetryOfAnEventNoLongerSubscribedTo(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	target.errors["a"] = []error{errors.New("not now")}
	target.onDeliver = func(plugin string, _ pluginsdk.Event) { target.subscribe(plugin, "tenant.updated.v1") }
	runDispatcher(t, target, feed, &switchableActivations{}, 10, func() bool { return feed.cursor("p") == EventCursor{Sequence: 1} })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("deliveries = %v", got)
	}
}

// The next event the plugin subscribes to gets every attempt, not those left
// by an event it dropped.
func TestDispatcherStartsTheNextEventWithItsOwnAttempts(t *testing.T) {
	other := event("b", 2, tenantA)
	other.Type = "tenant.updated.v1"
	feed := newFakeFeed(event("a", 1, tenantA), other)
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	target.errors["a"] = []error{errors.New("not now"), errors.New("not now")}
	target.errors["b"] = []error{errors.New("no"), errors.New("no"), errors.New("no")}
	target.onDeliver = func(plugin string, delivered pluginsdk.Event) {
		if delivered.ID == "a" && len(target.deliveries(plugin)) == 2 {
			target.subscribe(plugin, "tenant.updated.v1")
		}
	}
	runDispatcher(t, target, feed, &switchableActivations{}, 3, func() bool { return len(feed.failed("p")) == 1 })
	failures := feed.failed("p")
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a", "a", "b", "b", "b"}) || failures[0].EventID != "b" || failures[0].Attempts != 3 || feed.cursor("p") != (EventCursor{Sequence: 2}) {
		t.Fatalf("deliveries = %v, failures = %+v, cursor = %+v", got, failures, feed.cursor("p"))
	}
}

// The activation is checked for the scope of the process that receives the
// event: a platform plugin replaced by a tenant build gets only the events
// of the tenants that enabled it.
func TestDispatcherChecksTheScopeOfTheProcessThatReceives(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantB))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	target.live = map[string]pluginsdk.Scope{"p": pluginsdk.ScopeTenant}
	activations := &switchableActivations{enabled: map[string]bool{tenantA: true}}
	runDispatcher(t, target, feed, activations, 10, func() bool { return feed.cursor("p").Sequence == 2 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a"}) || len(feed.failed("p")) != 0 {
		t.Fatalf("deliveries = %v, failures = %+v", got, feed.failed("p"))
	}
}

// No delivery follows a retry wait without a read under the lease: a
// replica whose session ended during the backoff delivers nothing more.
func TestDispatcherReadsUnderTheLeaseAfterARetryWait(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	target.errors["a"] = []error{errors.New("not now")}
	clock := newFakeClock()
	clock.onWait = func() {
		feed.mu.Lock()
		feed.lost = true
		feed.mu.Unlock()
	}
	lostReads := 0
	feed.onRead = func() {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		if feed.lost {
			lostReads++
		}
	}
	runDispatcherOn(t, clock, target, feed, &switchableActivations{}, 10, func() bool {
		feed.mu.Lock()
		defer feed.mu.Unlock()
		return lostReads >= 2
	})
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("deliveries = %v", got)
	}
}

// History pruned during a retry wait is recorded as expired, not delivered.
func TestDispatcherRecordsHistoryPrunedDuringARetryWait(t *testing.T) {
	feed := newFakeFeed(event("a", 1, tenantA), event("b", 2, tenantA))
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	target.errors["a"] = []error{errors.New("not now")}
	clock := newFakeClock()
	clock.onWait = func() {
		feed.mu.Lock()
		feed.floor = 1
		feed.mu.Unlock()
	}
	runDispatcherOn(t, clock, target, feed, &switchableActivations{}, 10, func() bool { return feed.cursor("p").Sequence == 2 })
	failures := feed.failed("p")
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"a", "b"}) || len(failures) != 1 || failures[0].Reason != FailureExpired {
		t.Fatalf("deliveries = %v, failures = %+v", got, failures)
	}
}

// A page read with the types of a process replaced meanwhile is read again
// with the new ones, so it never reads through an event now subscribed to.
func TestDispatcherReadsAgainWhenTheTypesChangeDuringARead(t *testing.T) {
	added := event("x", 1, tenantA)
	added.Type = "tenant.updated.v1"
	feed := newFakeFeed(added)
	target := newFakeTarget(subscriber("p", pluginsdk.ScopePlatform, "member.updated.v1"))
	var once sync.Once
	feed.onRead = func() { once.Do(func() { target.subscribe("p", "member.updated.v1", "tenant.updated.v1") }) }
	runDispatcher(t, target, feed, &switchableActivations{}, 10, func() bool { return feed.cursor("p").Sequence == 1 })
	if got := target.deliveries("p"); !reflect.DeepEqual(got, []string{"x"}) {
		t.Fatalf("deliveries = %v", got)
	}
}

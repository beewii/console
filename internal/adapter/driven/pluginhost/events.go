package pluginhost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

// The reasons an event failed for good.
const (
	// FailureHandler is an error the plugin answered.
	FailureHandler = "failed"
	// FailureTimeout is a delivery that outlived the event timeout.
	FailureTimeout = "timeout"
	// FailureUnavailable is a plugin that could not be started.
	FailureUnavailable = "unavailable"
	// FailureExpired is history the retention removed before its delivery.
	FailureExpired = "expired"
)

const (
	firstRetryDelay = 5 * time.Second
	lastRetryDelay  = 15 * time.Minute
	eventPageSize   = 100
	// settleTimeout bounds the write that records the outcome of a delivery,
	// which a shutdown does not cancel.
	settleTimeout = 5 * time.Second
)

// EventStore keeps the progress of each plugin through the change feed.
type EventStore interface {
	// Acquire waits, as long as ctx lasts, until no other process delivers
	// the events of plugin, and returns the lease under which this one does.
	// The first lease of a plugin starts its cursor at the current end of
	// the feed.
	Acquire(ctx context.Context, plugin string) (EventLease, error)
}

// EventLease is the right of one process alone to deliver the events of one
// plugin. Its methods fail once it is lost.
type EventLease interface {
	Cursor(ctx context.Context) (EventCursor, error)
	// Read returns, in order, at most limit events of types after the
	// sequence after, up to the end of the committed feed.
	Read(ctx context.Context, after int64, types []string, limit int) (EventPage, error)
	// Advance moves the cursor forward to sequence and clears its attempts.
	Advance(ctx context.Context, sequence int64) error
	// Retry records attempts failed attempts of the event at sequence, to
	// try again at at: the cursor moves just before it.
	Retry(ctx context.Context, sequence int64, attempts int, at time.Time) error
	// Fail records failure and moves the cursor forward to sequence, both or
	// neither.
	Fail(ctx context.Context, failure EventFailure, sequence int64) error
	Release()
}

// EventCursor is the last sequence settled for a plugin. With Attempts, the
// event at Sequence+1 has failed that many times and is tried again at
// NextAttemptAt; any other event starts afresh.
type EventCursor struct {
	Sequence      int64
	Attempts      int
	NextAttemptAt time.Time
}

// EventPage is a page of the feed. Through is the position read through: the
// last event when the page is full, else the end of the committed feed.
// Expired reports a cursor below the retention floor, then Through.
type EventPage struct {
	Events  []pluginsdk.Event
	Through int64
	Expired bool
}

// EventFailure is an event, or history, a plugin never got. Sequence is that
// of the event, or the cursor history expired after.
type EventFailure struct {
	Sequence  int64
	EventID   string
	EventType string
	Attempts  int
	Reason    string
}

// Subscription returns the scope and event types the live process of plugin
// declares; an unknown plugin subscribes to nothing.
func (m *Manager) Subscription(plugin string) (pluginsdk.Scope, []string) {
	m.mu.Lock()
	loaded := m.entries[plugin]
	m.mu.Unlock()
	if loaded == nil {
		return 0, nil
	}
	loaded.mu.Lock()
	defer loaded.mu.Unlock()
	return loaded.plugin.Manifest.Scope, slices.Clone(loaded.plugin.Manifest.EventTypes)
}

// errScopeChanged reports a live process of another scope than the one its
// delivery was checked for: the dispatcher reads the subscription again.
var errScopeChanged = errors.New("the plugin scope changed")

// DeliverEvent hands event to the live process of plugin, which must
// subscribe to its type, else ErrNotFound, and be of scope, the one the
// caller checked the event for, else errScopeChanged. A dead plugin is
// restarted first.
// The event timeout bounds the call and the wait for a restart. A plugin that
// does not implement HandleEvent succeeds, and its own error keeps its
// message.
func (m *Manager) DeliverEvent(ctx context.Context, plugin string, scope pluginsdk.Scope, event pluginsdk.Event) error {
	ctx, cancel := context.WithTimeout(ctx, m.options.EventTimeout)
	defer cancel()
	live, err := m.live(ctx, plugin, func(p Plugin) bool { return slices.Contains(p.Manifest.EventTypes, event.Type) })
	if err != nil {
		return err
	}
	if live.plugin.Manifest.Scope != scope {
		return fmt.Errorf("plugin %s: %w", plugin, errScopeChanged)
	}
	err = callHook(ctx, live.rpc, func(ctx context.Context, client pluginv1.PluginClient) error {
		_, err := client.HandleEvent(ctx, &pluginv1.HandleEventRequest{
			Id:                   event.ID,
			Sequence:             event.Sequence,
			Type:                 event.Type,
			TenantId:             event.TenantID,
			ResourceType:         event.ResourceType,
			ResourceKey:          string(event.ResourceKey),
			Etag:                 event.ETag,
			OccurredAtUnixMicros: event.OccurredAt.UnixMicro(),
		})
		return err
	})
	if err != nil {
		return fmt.Errorf("plugin %s: %w", plugin, err)
	}
	return nil
}

// eventTarget is what the dispatcher needs of the Manager.
type eventTarget interface {
	Plugins() []Plugin
	Subscription(plugin string) (pluginsdk.Scope, []string)
	DeliverEvent(ctx context.Context, plugin string, scope pluginsdk.Scope, event pluginsdk.Event) error
}

// DispatcherOptions configure a Dispatcher. Store, Activations, MaxAttempts
// and Logger are required.
type DispatcherOptions struct {
	Store       EventStore
	Activations Activations
	MaxAttempts int
	Logger      *slog.Logger
	// PollInterval spaces the reads of a feed that has nothing new, and the
	// attempts to acquire a lease; zero is two seconds.
	PollInterval time.Duration

	now   func() time.Time
	after func(time.Duration) <-chan time.Time
}

// Dispatcher delivers the change feed to the plugins of a Manager.
type Dispatcher struct {
	target  eventTarget
	options DispatcherOptions
}

func NewDispatcher(manager *Manager, options DispatcherOptions) *Dispatcher {
	return newDispatcher(manager, options)
}

func newDispatcher(target eventTarget, options DispatcherOptions) *Dispatcher {
	if options.PollInterval <= 0 {
		options.PollInterval = 2 * time.Second
	}
	if options.now == nil {
		options.now = time.Now
	}
	if options.after == nil {
		options.after = time.After
	}
	return &Dispatcher{target: target, options: options}
}

// Run follows the feed for every plugin the manager loaded, one loop each,
// until ctx is done, and returns once every loop has stopped. A loop idles
// while its plugin subscribes to nothing.
func (d *Dispatcher) Run(ctx context.Context) {
	var loops sync.WaitGroup
	for _, plugin := range d.target.Plugins() {
		loops.Go(func() { d.follow(ctx, plugin.Name) })
	}
	loops.Wait()
}

// follow holds the lease of plugin while it subscribes to events, and
// acquires it again after any failure of the store.
func (d *Dispatcher) follow(ctx context.Context, plugin string) {
	logger := d.options.Logger
	for ctx.Err() == nil {
		if _, types := d.target.Subscription(plugin); len(types) == 0 {
			d.wait(ctx, d.options.PollInterval)
			continue
		}
		lease, err := d.options.Store.Acquire(ctx, plugin)
		if err != nil {
			if ctx.Err() == nil {
				logger.WarnContext(ctx, "plugin events not acquired", "plugin", plugin, "error", err)
				d.wait(ctx, d.options.PollInterval)
			}
			continue
		}
		err = d.deliver(ctx, plugin, lease)
		lease.Release()
		if err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "plugin events interrupted", "plugin", plugin, "error", err)
			d.wait(ctx, d.options.PollInterval)
		}
	}
}

// deliver moves the cursor of plugin through the feed under lease: past an
// event delivered, one the plugin no longer subscribes to, one of a tenant
// that has not enabled a tenant plugin, one that failed MaxAttempts times,
// and history expired. A failed attempt keeps the cursor where it is until
// the next one. It returns nil once the plugin subscribes to nothing, and on
// any error of the store or of ctx.
func (d *Dispatcher) deliver(ctx context.Context, plugin string, lease EventLease) error {
	cursor, err := lease.Cursor(ctx)
	if err != nil {
		return err
	}
	for {
		_, types := d.target.Subscription(plugin)
		if len(types) == 0 {
			return nil
		}
		page, err := lease.Read(ctx, cursor.Sequence, types, eventPageSize)
		if err != nil {
			return err
		}
		// A restart that changed the types while the page was read would
		// let it read through events of a type now subscribed to: read it
		// again with the types of the live process.
		if _, current := d.target.Subscription(plugin); !slices.Equal(current, types) {
			continue
		}
		if page.Expired {
			if err := d.settle(ctx, func(ctx context.Context) error {
				return lease.Fail(ctx, EventFailure{Sequence: cursor.Sequence, Reason: FailureExpired}, page.Through)
			}); err != nil {
				return err
			}
			d.options.Logger.WarnContext(ctx, "plugin events expired before their delivery", "plugin", plugin, "after", cursor.Sequence, "resumed_at", page.Through)
			cursor = EventCursor{Sequence: page.Through}
			continue
		}
		if cursor.Attempts > 0 {
			// The attempts belong to the event at Sequence+1: once the plugin
			// no longer subscribes to it, the next event starts afresh, and
			// the next write of the cursor clears them.
			if len(page.Events) == 0 || page.Events[0].Sequence != cursor.Sequence+1 {
				cursor = EventCursor{Sequence: cursor.Sequence}
			} else if wait := cursor.NextAttemptAt.Sub(d.options.now()); wait > 0 {
				// The page is read again after the wait, under the lease, so
				// no delivery follows a wait without it: a replica that lost
				// its session, or history pruned meanwhile, stops here.
				if !d.wait(ctx, wait) {
					return ctx.Err()
				}
				continue
			}
		}
		for _, event := range page.Events {
			if cursor, err = d.attempt(ctx, plugin, lease, cursor, event); err != nil {
				return err
			}
			if cursor.Attempts > 0 {
				break
			}
		}
		if cursor.Attempts > 0 {
			continue
		}
		if page.Through > cursor.Sequence {
			if err := d.settle(ctx, func(ctx context.Context) error { return lease.Advance(ctx, page.Through) }); err != nil {
				return err
			}
			cursor = EventCursor{Sequence: page.Through}
		}
		if len(page.Events) < eventPageSize && !d.wait(ctx, d.options.PollInterval) {
			return ctx.Err()
		}
	}
}

// attempt delivers event once and records the outcome, returning the cursor
// that follows. A shutdown during the delivery records nothing: the event
// stays next.
func (d *Dispatcher) attempt(ctx context.Context, plugin string, lease EventLease, cursor EventCursor, event pluginsdk.Event) (EventCursor, error) {
	passed := EventCursor{Sequence: event.Sequence}
	scope, _ := d.target.Subscription(plugin)
	if scope == pluginsdk.ScopeTenant {
		// Read before each attempt, so a tenant that turned the plugin off
		// during a backoff gets nothing more.
		enabled, err := d.options.Activations.IsEnabled(ctx, event.TenantID, plugin)
		if err != nil {
			return cursor, fmt.Errorf("read activation: %w", err)
		}
		if !enabled {
			return passed, d.settle(ctx, func(ctx context.Context) error { return lease.Advance(ctx, event.Sequence) })
		}
	}
	err := d.target.DeliverEvent(ctx, plugin, scope, event)
	if ctx.Err() != nil {
		return cursor, ctx.Err()
	}
	// The process that would receive the event is of another scope than
	// the one checked: nothing is recorded, and the next lease starts from
	// the subscription of that process.
	if errors.Is(err, errScopeChanged) {
		return cursor, err
	}
	// ErrNotFound: the live process no longer subscribes to the type.
	if err == nil || errors.Is(err, ErrNotFound) {
		return passed, d.settle(ctx, func(ctx context.Context) error { return lease.Advance(ctx, event.Sequence) })
	}
	logger := d.options.Logger
	attempts := cursor.Attempts + 1
	if attempts >= d.options.MaxAttempts {
		failure := EventFailure{Sequence: event.Sequence, EventID: event.ID, EventType: event.Type, Attempts: attempts, Reason: failureReason(err)}
		if err := d.settle(ctx, func(ctx context.Context) error { return lease.Fail(ctx, failure, event.Sequence) }); err != nil {
			return cursor, err
		}
		logger.WarnContext(ctx, "plugin event failed for good", "plugin", plugin, "event_id", event.ID, "event_type", event.Type, "sequence", event.Sequence, "attempts", attempts, "error", err)
		return passed, nil
	}
	next := EventCursor{Sequence: event.Sequence - 1, Attempts: attempts, NextAttemptAt: d.options.now().Add(retryDelay(attempts))}
	if err := d.settle(ctx, func(ctx context.Context) error {
		return lease.Retry(ctx, event.Sequence, next.Attempts, next.NextAttemptAt)
	}); err != nil {
		return cursor, err
	}
	logger.InfoContext(ctx, "plugin event failed, retrying", "plugin", plugin, "event_id", event.ID, "event_type", event.Type, "sequence", event.Sequence, "attempts", attempts, "next_attempt_at", next.NextAttemptAt, "error", err)
	return next, nil
}

// settle records an outcome even when ctx ends meanwhile: the delivery it
// follows has already happened.
func (d *Dispatcher) settle(ctx context.Context, write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
	defer cancel()
	return write(ctx)
}

// wait reports whether delay elapsed before ctx was done.
func (d *Dispatcher) wait(ctx context.Context, delay time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-d.options.after(delay):
		return true
	}
}

// retryDelay is the wait after attempts failed attempts: five seconds
// doubled for each further attempt, at most fifteen minutes.
func retryDelay(attempts int) time.Duration {
	delay := firstRetryDelay
	for range attempts - 1 {
		if delay >= lastRetryDelay/2 {
			return lastRetryDelay
		}
		delay *= 2
	}
	return delay
}

func failureReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return FailureTimeout
	case errors.Is(err, ErrUnavailable):
		return FailureUnavailable
	}
	return FailureHandler
}

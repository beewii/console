package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
)

const (
	// sentRequestTTL keeps a write's request ID long enough for its event to
	// be read back, even behind a backlog.
	sentRequestTTL = time.Hour
	// maxSentRequests bounds each of the two generations of request IDs.
	maxSentRequests = 50000
	// externalBuffer bounds the tenants waiting for a reconciliation after an
	// external change; a full buffer drops them for the next full pass.
	externalBuffer = 1000
	// maxCatchUpPages bounds the pages read back to back while a feed has more
	// to read; the observer then waits one poll interval, so an application
	// that always has more cannot keep it, or the pool, busy.
	maxCatchUpPages = 100
)

// sentRequests remembers the request IDs of recent writes in two
// generations: a full current generation becomes the previous one, so the
// most recent IDs are always kept. Only an ID two generations old is
// forgotten, and its event then reads as external, which costs one
// reconciliation. A restart, or a lease that moves to another worker, starts
// empty, with the same effect once for the earlier writes.
type sentRequests struct {
	mu                sync.Mutex
	current, previous map[string]time.Time
	now               func() time.Time
}

func newSentRequests() *sentRequests {
	return &sentRequests{current: map[string]time.Time{}, previous: map[string]time.Time{}, now: time.Now}
}

// issue returns a new request ID and remembers it.
func (r *sentRequests) issue() string {
	id := domain.NewRequestID()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.current) >= maxSentRequests {
		r.previous, r.current = r.current, make(map[string]time.Time, maxSentRequests)
	}
	r.current[id] = r.now()
	return id
}

func (r *sentRequests) has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.current[id]
	if !ok {
		at, ok = r.previous[id]
	}
	return ok && r.now().Sub(at) <= sentRequestTTL
}

// observe reads the application's event feed while the lease holds: it
// records the last event of each tenant, checkpoints after applying each page,
// and hands tenants changed outside the console to the sync loop. In an
// application that carries member locale, each member event is handled on its
// own first (observeMember), so a language chosen there is adopted rather
// than reconciled away. An expired
// cursor resumes from the current end of the feed; the events in between are
// lost to observation only, since full passes still reconcile every tenant.
func (s *Syncer) observe(ctx context.Context) {
	backoff := time.Duration(0)
	pages := 0
	for {
		delay, err := s.observeOnce(ctx)
		if pages++; delay > 0 || err != nil {
			pages = 0
		} else if pages >= maxCatchUpPages {
			delay, pages = s.poll, 0
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			backoff = min(max(2*backoff, minBackoff), maxBackoff)
			delay = max(backoff, min(domain.RetryAfterOf(err), maxBackoff))
			var requestErr *domain.RequestError
			if errors.As(err, &requestErr) {
				s.logger.WarnContext(ctx, "application observation failed", "code", requestErr.Code, "retry_in", delay)
			} else {
				s.logger.ErrorContext(ctx, "application observation failed", "error", err, "retry_in", delay)
			}
		} else {
			backoff = 0
		}
		if !sleep(ctx, delay) {
			return
		}
	}
}

// observeOnce applies one page and returns the delay before the next one.
func (s *Syncer) observeOnce(ctx context.Context) (time.Duration, error) {
	cursor, found, err := s.store.EventCursor(ctx, s.app.ID)
	if err != nil {
		return 0, fmt.Errorf("read event cursor: %w", err)
	}
	if !found {
		// Writes may have run without a cursor, so their events are lost to
		// observation; a full pass makes up for it.
		return 0, s.resumeObservation(ctx)
	}
	// Taken before the request, so a page that catches up covers every event
	// published by then, including those of writes that finished earlier.
	requestedAt, err := s.store.ObservationClock(ctx)
	if err != nil {
		return 0, fmt.Errorf("read observation clock: %w", err)
	}
	var page domain.EventPage
	err = s.retry(ctx, func() (callErr error) {
		page, callErr = s.client.Events(ctx, s.app, cursor)
		return callErr
	})
	if errors.Is(err, domain.ErrCursorExpired) {
		s.logger.WarnContext(ctx, "application event history expired; observation resumes from the current end of the feed")
		return 0, s.resumeObservation(ctx)
	}
	if err != nil {
		return 0, err
	}
	if page.Skipped > 0 {
		s.logger.WarnContext(ctx, "application events could not be decoded and were skipped", "count", page.Skipped)
	}
	external := make([]bool, len(page.Events))
	for i, event := range page.Events {
		external[i] = !s.sent.has(event.RequestID)
	}
	if s.memberLocale.Load() {
		for i, event := range page.Events {
			if !event.MemberEvent() {
				continue
			}
			own, deferred, err := s.observeMember(ctx, event)
			if err != nil {
				return 0, err
			}
			if deferred {
				// Nothing of the page is applied, so the cursor stays before
				// the event until the member's write is answered.
				return minBackoff, nil
			}
			external[i] = !own
		}
	}
	caughtUpAt := requestedAt
	if page.HasMore {
		caughtUpAt = time.Time{}
	}
	observations := domain.Observe(page, func(i int) bool { return external[i] })
	if err := s.store.ApplyEvents(ctx, s.app.ID, observations, page.Next, caughtUpAt); err != nil {
		return 0, fmt.Errorf("apply application events: %w", err)
	}
	for _, observation := range observations {
		if !observation.External {
			continue
		}
		select {
		case s.external <- observation.TenantID:
		default:
			s.logger.WarnContext(ctx, "too many external changes waiting; the tenant is reconciled by the next full pass", "tenant_id", observation.TenantID)
		}
	}
	if page.HasMore {
		return 0, nil
	}
	return s.poll, nil
}

// resumeObservation restarts from the current end of the feed after events
// were missed, and asks the sync loop for a full pass, which reconciles
// whatever changed meanwhile without being observed.
func (s *Syncer) resumeObservation(ctx context.Context) error {
	if err := s.restartObservation(ctx); err != nil {
		return err
	}
	select {
	case s.resync <- struct{}{}:
	default:
	}
	return nil
}

// startObservation captures the end of the feed unless a cursor is stored.
func (s *Syncer) startObservation(ctx context.Context) error {
	_, found, err := s.store.EventCursor(ctx, s.app.ID)
	if err != nil {
		return fmt.Errorf("read event cursor: %w", err)
	}
	if found {
		return nil
	}
	return s.restartObservation(ctx)
}

// restartObservation captures the current end of the feed as the cursor and
// records the restart: the events before it were not read, so only a sync
// completed after it, such as that of the full pass it asks for, counts as
// observed.
func (s *Syncer) restartObservation(ctx context.Context) error {
	s.members.forgetAdopted()
	var cursor string
	err := s.retry(ctx, func() (callErr error) {
		cursor, callErr = s.client.EventCursor(ctx, s.app)
		return callErr
	})
	if err != nil {
		return err
	}
	if err := s.store.RestartEvents(ctx, s.app.ID, cursor); err != nil {
		return fmt.Errorf("save event cursor: %w", err)
	}
	return nil
}

// takeExternal schedules an immediate reconciliation of the tenants changed
// outside the console, so the drift lasts only until it succeeds. A tenant
// already waiting for a later retry, such as a Retry-After, keeps waiting.
// It also reports whether the observer asked for a full pass; events were
// then missed, possibly about tenants an interrupted pass already handled, so
// that pass is dropped and the next one starts over.
func (s *Syncer) takeExternal() (fullPass bool) {
	for {
		select {
		case tenantID := <-s.external:
			if retry, pending := s.retries[tenantID]; !pending || !retry.due.After(s.now()) {
				retry.due = s.now()
				s.retries[tenantID] = retry
			}
		case <-s.resync:
			fullPass, s.pass = true, nil
		default:
			return fullPass
		}
	}
}

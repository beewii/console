package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	// maxSentRequests bounds the memory of request IDs; past it, expired IDs
	// are dropped, then all of them if needed. A forgotten ID makes its event
	// read as external, which only costs a reconciliation.
	maxSentRequests = 100000
	// externalBuffer bounds the tenants waiting for a reconciliation after an
	// external change; a full buffer drops them for the next full pass.
	externalBuffer = 1000
)

// sentRequests remembers the request IDs of recent writes. A restart forgets
// them, so events of earlier writes read as external once.
type sentRequests struct {
	mu  sync.Mutex
	ids map[string]time.Time
	now func() time.Time
}

func newSentRequests() *sentRequests {
	return &sentRequests{ids: map[string]time.Time{}, now: time.Now}
}

// issue returns a new random request ID, 32 lowercase hexadecimal characters
// as the contract requires, and remembers it.
func (r *sentRequests) issue() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	id := hex.EncodeToString(raw[:])
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ids) >= maxSentRequests {
		for known, at := range r.ids {
			if r.now().Sub(at) > sentRequestTTL {
				delete(r.ids, known)
			}
		}
		if len(r.ids) >= maxSentRequests {
			clear(r.ids)
		}
	}
	r.ids[id] = r.now()
	return id
}

func (r *sentRequests) has(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.ids[id]
	return ok && r.now().Sub(at) <= sentRequestTTL
}

// observe reads the application's event feed while the lease holds: it
// records the last event of each tenant, checkpoints after applying each page,
// and hands tenants changed outside the console to the sync loop. An expired
// cursor resumes from the current end of the feed; the events in between are
// lost to observation only, since full passes still reconcile every tenant.
func (s *Syncer) observe(ctx context.Context) {
	backoff := time.Duration(0)
	for {
		delay, err := s.observeOnce(ctx)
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
		return 0, s.restartObservation(ctx)
	}
	var page domain.EventPage
	err = s.retry(ctx, func() (callErr error) {
		page, callErr = s.client.Events(ctx, s.app, cursor)
		return callErr
	})
	if errors.Is(err, domain.ErrCursorExpired) {
		s.logger.WarnContext(ctx, "application event history expired; observation resumes from the current end of the feed")
		return 0, s.restartObservation(ctx)
	}
	if err != nil {
		return 0, err
	}
	observations := domain.Observe(page, s.sent.has)
	if err := s.store.ApplyEvents(ctx, s.app.ID, observations, page.Next); err != nil {
		return 0, fmt.Errorf("apply application events: %w", err)
	}
	for _, observation := range observations {
		if !observation.External {
			continue
		}
		select {
		case s.external <- observation.TenantID:
		default:
		}
	}
	if page.HasMore {
		return 0, nil
	}
	return s.poll, nil
}

// restartObservation captures the current end of the feed as the cursor.
func (s *Syncer) restartObservation(ctx context.Context) error {
	var cursor string
	err := s.retry(ctx, func() (callErr error) {
		cursor, callErr = s.client.EventCursor(ctx, s.app)
		return callErr
	})
	if err != nil {
		return err
	}
	if err := s.store.ApplyEvents(ctx, s.app.ID, nil, cursor); err != nil {
		return fmt.Errorf("save event cursor: %w", err)
	}
	return nil
}

// takeExternal schedules an immediate reconciliation of the tenants changed
// outside the console, so the drift lasts only until it succeeds.
func (s *Syncer) takeExternal() {
	for {
		select {
		case tenantID := <-s.external:
			retry := s.retries[tenantID]
			retry.due = s.now()
			s.retries[tenantID] = retry
		default:
			return
		}
	}
}

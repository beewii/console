package domain

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"regexp"
	"time"
)

// ErrCursorExpired means the application no longer holds the events after an
// observation cursor; observation resumes from a freshly captured cursor.
var ErrCursorExpired = errors.New("event cursor expired")

// eventTypePattern accepts the contract's event types, such as
// team.created.v1, and extension types of the same shape. Anything else is
// never stored.
var eventTypePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}(\.[a-z0-9_]{1,63}){1,4}$`)

// requestIDPattern is the contract's X-Request-ID syntax.
var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// NewRequestID returns a random request ID in the contract's syntax: 16
// random bytes as lowercase hexadecimal.
func NewRequestID() string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// ValidRequestID reports whether id has the contract's X-Request-ID syntax.
func ValidRequestID(id string) bool { return requestIDPattern.MatchString(id) }

// Event is what the console keeps of one application event: its type, the
// tenant it concerns, the application's time for it and the request ID of
// the write that caused it. The event's key beyond the tenant, its ETag and
// its source are not kept, and events carry no content.
type Event struct {
	Type, TenantID, RequestID string
	Time                      time.Time
}

// EventPage is one page of an application's event feed, its events in the
// feed's sequence order. Next is the cursor to poll from; HasMore reports that
// more events are already published. Skipped counts events that could not be
// decoded and were left out.
type EventPage struct {
	Events  []Event
	Next    string
	HasMore bool
	Skipped int
}

// Observation is the latest event of one tenant within a page, as recorded.
// External reports that some event of the tenant in that page was not caused
// by the console.
type Observation struct {
	TenantID, Type string
	Time           time.Time
	External       bool
}

// Observe reduces a page to one observation per tenant, in first-seen order,
// keeping each tenant's last event. sent reports whether the console issued a
// request ID. Events without a tenant or with an unexpected type are skipped.
func Observe(page EventPage, sent func(requestID string) bool) []Observation {
	byTenant := map[string]int{}
	var observations []Observation
	for _, event := range page.Events {
		if event.TenantID == "" || !eventTypePattern.MatchString(event.Type) {
			continue
		}
		external := !sent(event.RequestID)
		index, seen := byTenant[event.TenantID]
		if !seen {
			byTenant[event.TenantID] = len(observations)
			observations = append(observations, Observation{TenantID: event.TenantID, Type: event.Type, Time: event.Time, External: external})
			continue
		}
		observation := &observations[index]
		observation.Type, observation.Time = event.Type, event.Time
		observation.External = observation.External || external
	}
	return observations
}

// TenantObservation is what the console recorded about one tenant's events
// in one application. ObservedAt and ExternalAt are console times; LastEventAt
// is the application's.
type TenantObservation struct {
	AppID, TenantID string
	LastEventType   string
	LastEventAt     time.Time
	ObservedAt      time.Time
	// ExternalAt is when the console last observed a change it did not make.
	ExternalAt time.Time
}

// ObservationProgress is how far an application's observer has read, in
// store time. Until is the horizon: every event the application had
// published by then has been read. RestartedAt is when observation last
// restarted at the end of the feed; the events before it were never read, so
// only a sync completed after it can count as observed.
type ObservationProgress struct {
	Until, RestartedAt time.Time
}

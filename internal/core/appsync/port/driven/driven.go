// Package driven declares what the directory and the syncer need from the
// applications and from the console's own storage.
package driven

import (
	"context"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
)

// AppReader reads App Covenant metadata from an application. Failures are
// *domain.RequestError values carrying a fixed code.
type AppReader interface {
	Manifest(context.Context, domain.App) (domain.Manifest, error)
	// Health succeeds when the application answers its health path.
	Health(context.Context, domain.App) error
	// Ownership maps each resource family to its write authority.
	Ownership(context.Context, domain.App) (map[string]string, error)
	// Tenant reads the application's representation of a tenant; found is
	// false when the application does not hold it.
	Tenant(ctx context.Context, app domain.App, tenantID string) (tenant domain.RemoteTenant, found bool, err error)
	// ListPage reads one page of a collection, the first when cursor is
	// empty.
	ListPage(ctx context.Context, app domain.App, collection domain.Collection, cursor string) (domain.ListPage, error)
	// Settings reads the rows of a support read's resolved path, keeping only
	// the named fields, as scalar values.
	Settings(ctx context.Context, app domain.App, path string, fields []string) (domain.SettingRows, error)
}

// AppWriter applies idempotent writes to an application and reads back the
// child lists that only the application can still show.
type AppWriter interface {
	Manifest(context.Context, domain.App) (domain.Manifest, error)
	// Put returns the ETag of the resulting representation, empty when the
	// application sent none. A refused If-Match is a 412 RequestError.
	Put(context.Context, domain.App, domain.Write) (etag string, err error)
	// Member reads one member back; found is false when the application does
	// not hold it.
	Member(ctx context.Context, app domain.App, tenantID, memberID string) (member domain.RemoteMember, found bool, err error)
	// ListPage reads one page of a collection, the first when cursor is
	// empty, so that a rate-limited page can be retried on its own.
	ListPage(ctx context.Context, app domain.App, collection domain.Collection, cursor string) (domain.ListPage, error)
	// EventCursor captures the current end of the application's event feed.
	EventCursor(context.Context, domain.App) (string, error)
	// Events reads the events after cursor; domain.ErrCursorExpired means the
	// application no longer holds them.
	Events(ctx context.Context, app domain.App, cursor string) (domain.EventPage, error)
}

// DesiredState reads the console's own tenants.
type DesiredState interface {
	// TenantIDs lists every tenant in ascending order, so an interrupted
	// full pass can resume after the tenants it already handled.
	TenantIDs(context.Context) ([]string, error)
	// Snapshot returns domain.ErrTenantNotFound for a purged tenant.
	Snapshot(ctx context.Context, tenantID string) (domain.TenantSnapshot, error)
	// Member reads one member's desired state; found is false when the
	// console does not have it.
	Member(ctx context.Context, tenantID, memberID string) (member domain.Member, found bool, err error)
}

// LocaleAdopter records the language a person chose in an application as
// their account's locale, audited under that application. It returns
// domain.ErrLocaleRefused when the console cannot adopt it.
type LocaleAdopter interface {
	AdoptMemberLocale(ctx context.Context, appID, tenantID, memberID, locale string) error
}

// ChangeFeed reads the console's change publication.
type ChangeFeed interface {
	// Position is the current end of the feed.
	Position(context.Context) (int64, error)
	// TouchedTenants returns domain.ErrHistoryExpired when after has been pruned.
	TouchedTenants(ctx context.Context, after int64, limit int) (domain.TouchedTenants, error)
}

// AppLease is the exclusive right to sync one application.
type AppLease interface {
	// Check fails once the lease may have been lost.
	Check(context.Context) error
	Release()
}

// SyncStore keeps each application's feed position and per-tenant outcome,
// and what its observer reads back.
type SyncStore interface {
	ObservationStore
	// AcquireApp waits until no other worker syncs the application.
	AcquireApp(ctx context.Context, appID string) (AppLease, error)
	// BeginTenant records, before the tenant's snapshot is read and before
	// any remote write, that the application may hold the tenant, so that its
	// purges and its children's wait for a successful sync. It returns the
	// hostnames already sent; found is false when the tenant has been purged.
	BeginTenant(ctx context.Context, appID, tenantID string, at time.Time) (sent []string, found bool, err error)
	// AddHostname adds the hostname about to be sent; found is false when the
	// tenant has been purged since BeginTenant.
	AddHostname(ctx context.Context, appID, tenantID, hostname string) (found bool, err error)
	Cursor(ctx context.Context, appID string) (position int64, found bool, err error)
	SaveCursor(ctx context.Context, appID string, position int64) error
	// RecordTenant stores an attempt. A SyncedAt other than zero marks it
	// synced as of that snapshot time and is kept across later failures.
	RecordTenant(context.Context, domain.TenantSync) error
	// MemberETag reads the ETag recorded for the console's last write of a
	// member to the application, or of a read-back equal to its desired
	// representation.
	MemberETag(ctx context.Context, appID, tenantID, memberID string) (etag string, found bool, err error)
	// SaveMemberETag records it. A member the console no longer has records
	// nothing.
	SaveMemberETag(ctx context.Context, appID, tenantID, memberID, etag string) error
	ForgetMemberETag(ctx context.Context, appID, tenantID, memberID string) error
}

// ObservationStore keeps each application's event cursor and the
// observations read from its feed.
type ObservationStore interface {
	EventCursor(ctx context.Context, appID string) (cursor string, found bool, err error)
	// RestartEvents stores a freshly captured cursor and records the restart
	// time, since the events before that cursor were not read.
	RestartEvents(ctx context.Context, appID, cursor string) error
	// ObservationClock reads the store's time, which the sync records use.
	ObservationClock(context.Context) (time.Time, error)
	// ApplyEvents records the observations of one page and moves the cursor
	// in the same transaction, so a page is never checkpointed unapplied.
	// Observations of tenants the console does not have are dropped. A
	// non-zero caughtUpAt, the store time taken before requesting a page that
	// caught up with the feed, moves the observation horizon forward.
	ApplyEvents(ctx context.Context, appID string, observations []domain.Observation, next string, caughtUpAt time.Time) error
}

// SyncStatusReader reads the recorded outcomes and observations of some
// tenants.
type SyncStatusReader interface {
	TenantSyncs(ctx context.Context, tenantIDs []string) ([]domain.TenantSync, error)
	TenantObservations(ctx context.Context, tenantIDs []string) ([]domain.TenantObservation, error)
	// ObservationProgress returns, per application, how far its observer has
	// read.
	ObservationProgress(context.Context) (map[string]domain.ObservationProgress, error)
}

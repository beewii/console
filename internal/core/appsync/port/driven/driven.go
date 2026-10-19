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
}

// AppWriter applies idempotent writes to an application and reads back the
// child lists that only the application can still show.
type AppWriter interface {
	Manifest(context.Context, domain.App) (domain.Manifest, error)
	Put(context.Context, domain.App, domain.Write) error
	// List returns every item of a collection, across all of its pages.
	List(context.Context, domain.App, domain.Collection) ([]domain.Resource, error)
	// Status reads one unit's status; found is false when the application
	// does not hold it.
	Status(ctx context.Context, app domain.App, path string) (status string, found bool, err error)
}

// DesiredState reads the console's own tenants.
type DesiredState interface {
	TenantIDs(context.Context) ([]string, error)
	// Snapshot returns domain.ErrTenantNotFound for a purged tenant.
	Snapshot(ctx context.Context, tenantID string) (domain.TenantSnapshot, error)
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

// SyncStore keeps each application's feed position and per-tenant outcome.
type SyncStore interface {
	// AcquireApp waits until no other worker syncs the application.
	AcquireApp(ctx context.Context, appID string) (AppLease, error)
	// BeginTenant records, before any remote write, that the application may
	// now hold the tenant, so that its purge waits for a successful sync. It
	// adds hostname to the hostnames already sent and returns the earlier
	// ones; found is false when the tenant has been purged meanwhile.
	BeginTenant(ctx context.Context, appID, tenantID string, at time.Time, hostname string) (previous []string, found bool, err error)
	Cursor(ctx context.Context, appID string) (position int64, found bool, err error)
	SaveCursor(ctx context.Context, appID string, position int64) error
	// RecordTenant stores an attempt. A SyncedAt other than zero marks it
	// synced as of that snapshot time and is kept across later failures.
	RecordTenant(context.Context, domain.TenantSync) error
}

// SyncStatusReader reads every recorded per-tenant outcome.
type SyncStatusReader interface {
	TenantSyncs(context.Context) ([]domain.TenantSync, error)
}

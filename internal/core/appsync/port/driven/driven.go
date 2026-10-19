// Package driven declares what the directory and the syncer need from the
// applications and from the console's own storage.
package driven

import (
	"context"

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

// SyncStore keeps each application's feed position and per-tenant outcome.
type SyncStore interface {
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

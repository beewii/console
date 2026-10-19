package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
	"github.com/beewii/console/internal/core/appsync/port/driven"
)

const (
	changePageSize = 100
	minBackoff     = 2 * time.Second
	maxBackoff     = time.Minute
)

// Syncer reconciles the console's tenants into one application. It runs a
// full pass at start, after the change feed expires and every full interval;
// between passes it reconciles only the tenants the change feed touched.
// Every reconciliation sends a whole tenant, so a missed or repeated change
// is harmless. Logs carry application and tenant IDs, never emails.
type Syncer struct {
	app     domain.App
	desired driven.DesiredState
	changes driven.ChangeFeed
	store   driven.SyncStore
	client  driven.AppWriter
	logger  *slog.Logger
	poll    time.Duration
	full    time.Duration
	now     func() time.Time
}

func NewSyncer(app domain.App, desired driven.DesiredState, changes driven.ChangeFeed, store driven.SyncStore, client driven.AppWriter, logger *slog.Logger, poll, full time.Duration) (*Syncer, error) {
	if desired == nil || changes == nil || store == nil || client == nil || poll <= 0 || full <= poll {
		return nil, errors.New("application syncer dependencies and intervals must be valid")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Syncer{app: app, desired: desired, changes: changes, store: store, client: client, logger: logger.With("app", app.ID), poll: poll, full: full, now: time.Now}, nil
}

// Run returns only when ctx is cancelled. It first waits for the
// application's lease, so a single worker syncs each application: two workers
// sending snapshots read at different times could let an older one undo a
// newer suspension. Every failure, including one of the console's own
// database, is logged and retried with backoff; a lost lease is acquired
// again, followed by a full pass.
func (s *Syncer) Run(ctx context.Context) error {
	for {
		lease, err := s.store.AcquireApp(ctx, s.app.ID)
		if err == nil {
			err = s.runLeased(ctx, lease)
			lease.Release()
		}
		if ctx.Err() != nil {
			return nil
		}
		s.logger.ErrorContext(ctx, "application sync lease unavailable", "error", err, "retry_in", minBackoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(minBackoff):
		}
	}
}

// runLeased syncs while the lease holds and returns the error that lost it.
func (s *Syncer) runLeased(ctx context.Context, lease driven.AppLease) error {
	var lastFull time.Time
	needFull := true
	backoff := time.Duration(0)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		if err := lease.Check(ctx); err != nil {
			return fmt.Errorf("check application sync lease: %w", err)
		}
		var err error
		more := false
		if needFull || s.now().Sub(lastFull) >= s.full {
			if err = s.fullPass(ctx); err == nil {
				needFull, lastFull = false, s.now()
			}
		} else {
			more, err = s.incremental(ctx)
			if errors.Is(err, domain.ErrHistoryExpired) {
				needFull, err, more = true, nil, true
			}
		}
		delay := s.poll
		if more {
			delay = 0
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			backoff = min(max(2*backoff, minBackoff), maxBackoff)
			delay = max(backoff, min(domain.RetryAfterOf(err), maxBackoff))
			if code := errorCode(err); code == "internal_error" {
				s.logger.ErrorContext(ctx, "application sync failed", "error", err, "retry_in", delay)
			} else {
				s.logger.WarnContext(ctx, "application sync failed", "code", code, "retry_in", delay)
			}
		} else {
			backoff = 0
		}
		timer.Reset(delay)
	}
}

// fullPass reconciles every tenant, then moves the cursor to the feed position
// captured before reading, so changes made during the pass are read again.
func (s *Syncer) fullPass(ctx context.Context) error {
	if err := s.checkManifest(ctx); err != nil {
		return err
	}
	position, err := s.changes.Position(ctx)
	if err != nil {
		return fmt.Errorf("read change position: %w", err)
	}
	tenantIDs, err := s.desired.TenantIDs(ctx)
	if err != nil {
		return fmt.Errorf("list tenants: %w", err)
	}
	if err := s.reconcileAll(ctx, tenantIDs); err != nil {
		return err
	}
	if err := s.store.SaveCursor(ctx, s.app.ID, position); err != nil {
		return fmt.Errorf("save sync cursor: %w", err)
	}
	s.logger.InfoContext(ctx, "application full sync completed", "tenants", len(tenantIDs))
	return nil
}

// reconcileAll keeps going after a transient failure of one tenant, so that
// one tenant never holds back the others' suspensions, and returns the first
// one; the caller then keeps its cursor and retries every tenant. A failure
// of the whole application stops at once.
func (s *Syncer) reconcileAll(ctx context.Context, tenantIDs []string) error {
	var first error
	for _, tenantID := range tenantIDs {
		err := s.reconcile(ctx, tenantID)
		if err == nil {
			continue
		}
		if ctx.Err() != nil || domain.AppWide(err) {
			return err
		}
		if first == nil {
			first = err
		}
	}
	return first
}

// incremental reconciles the tenants touched after the cursor and reports
// whether more changes are waiting.
func (s *Syncer) incremental(ctx context.Context) (bool, error) {
	cursor, found, err := s.store.Cursor(ctx, s.app.ID)
	if err != nil {
		return false, fmt.Errorf("read sync cursor: %w", err)
	}
	if !found {
		return false, domain.ErrHistoryExpired
	}
	page, err := s.changes.TouchedTenants(ctx, cursor, changePageSize)
	if err != nil {
		return false, err
	}
	if len(page.TenantIDs) > 0 {
		if err := s.checkManifest(ctx); err != nil {
			return false, err
		}
	}
	if err := s.reconcileAll(ctx, page.TenantIDs); err != nil {
		return false, err
	}
	if page.Next != cursor {
		if err := s.store.SaveCursor(ctx, s.app.ID, page.Next); err != nil {
			return false, fmt.Errorf("save sync cursor: %w", err)
		}
	}
	return page.HasMore, nil
}

func (s *Syncer) checkManifest(ctx context.Context) error {
	manifest, err := s.client.Manifest(ctx, s.app)
	if err != nil {
		return err
	}
	if !domain.CompatibleContract(manifest.ContractVersion) {
		return domain.ErrIncompatible
	}
	return nil
}

// reconcile sends a whole tenant, then suspends what the application still
// holds but the console removed. Before the first remote write it records that
// the application may hold the tenant, which holds back the tenant's purges
// until a sync succeeds. A rejected call, including a 401 or 403 of a
// misconfigured certificate, is recorded and the tenant is skipped until the
// next full pass, at most one full interval later; its purges keep waiting
// until then. A transient failure is recorded and returned, so that the
// cursor does not move past the tenant.
func (s *Syncer) reconcile(ctx context.Context, tenantID string) error {
	snapshot, err := s.desired.Snapshot(ctx, tenantID)
	if errors.Is(err, domain.ErrTenantNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read tenant snapshot: %w", err)
	}
	host := domain.TenantHostname(snapshot.Slug, s.app)
	previous, found, err := s.store.BeginTenant(ctx, s.app.ID, tenantID, s.now(), host)
	if err != nil {
		return fmt.Errorf("begin tenant sync: %w", err)
	}
	if !found {
		return nil
	}
	hosts := domain.Hosts{Previous: previous}
	if len(snapshot.DomainStatuses) == 0 {
		var status string
		status, found, err = s.client.Status(ctx, s.app, domain.DomainPath(tenantID, host))
		hosts.CurrentSuspended = found && status == domain.ResourceSuspended
	}
	if err == nil {
		err = s.put(ctx, domain.Plan(snapshot, s.app, hosts))
	}
	if err == nil {
		var held []domain.Resource
		if held, err = s.held(ctx, snapshot); err == nil {
			err = s.put(ctx, domain.Stale(snapshot, s.app, held))
		}
	}
	outcome := domain.TenantSync{AppID: s.app.ID, TenantID: tenantID, AttemptedAt: s.now()}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		outcome.ErrorCode = domain.CodeOf(err)
		if recordErr := s.store.RecordTenant(ctx, outcome); recordErr != nil {
			return fmt.Errorf("record tenant sync after %s: %w", outcome.ErrorCode, recordErr)
		}
		if domain.Transient(err) {
			return err
		}
		s.logger.WarnContext(ctx, "application rejected tenant sync", "tenant_id", tenantID, "code", outcome.ErrorCode)
		return nil
	}
	outcome.SyncedAt = snapshot.ReadAt
	if err := s.store.RecordTenant(ctx, outcome); err != nil {
		return fmt.Errorf("record tenant sync: %w", err)
	}
	return nil
}

func (s *Syncer) put(ctx context.Context, writes []domain.Write) error {
	for _, write := range writes {
		if err := s.client.Put(ctx, s.app, write); err != nil {
			return err
		}
	}
	return nil
}

// held lists the memberships, teams and team memberships the application
// holds below the tenant's organizations, including teams only it still has.
func (s *Syncer) held(ctx context.Context, snapshot domain.TenantSnapshot) ([]domain.Resource, error) {
	var held []domain.Resource
	for _, organization := range snapshot.Organizations {
		memberships, err := s.client.List(ctx, s.app, domain.MembershipCollection(snapshot.ID, organization.ID))
		if err != nil {
			return nil, err
		}
		teams, err := s.client.List(ctx, s.app, domain.TeamCollection(snapshot.ID, organization.ID))
		if err != nil {
			return nil, err
		}
		held = append(append(held, memberships...), teams...)
		for _, team := range teams {
			members, err := s.client.List(ctx, s.app, domain.TeamMembershipCollection(snapshot.ID, organization.ID, team.ID))
			if err != nil {
				return nil, err
			}
			held = append(held, members...)
		}
	}
	return held, nil
}

func errorCode(err error) string {
	if errors.Is(err, domain.ErrIncompatible) {
		return "unsupported_contract"
	}
	var requestErr *domain.RequestError
	if errors.As(err, &requestErr) {
		return requestErr.Code
	}
	return "internal_error"
}

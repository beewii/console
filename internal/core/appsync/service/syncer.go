package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/beewii/console/internal/core/appsync/domain"
	"github.com/beewii/console/internal/core/appsync/port/driven"
)

const (
	changePageSize = 100
	minBackoff     = 2 * time.Second
	maxBackoff     = time.Minute
	// leaseCheckInterval and leaseCheckTimeout bound how long a pass keeps
	// writing after its lease is lost, even when the lock connection hangs.
	leaseCheckInterval = time.Second
	leaseCheckTimeout  = time.Second
	// LeaseLossDetection is the longest a pass keeps writing after losing its
	// lease; a new holder's grace must exceed it plus the request timeout.
	LeaseLossDetection = leaseCheckInterval + leaseCheckTimeout
	// rateLimitRetries is how often one request is retried after a 429, so a
	// tenant larger than one rate-limit window still completes.
	rateLimitRetries = 5
	// maxListPages bounds one collection traversal, so an application cannot
	// keep the syncer paging forever, even with empty pages.
	maxListPages = 100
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
	grace   time.Duration
	now     func() time.Time
	// pass is the full pass in progress, kept across an application-wide
	// failure so that the retry resumes instead of starting over.
	pass *fullPassState
	// retries holds the tenants whose last reconciliation failed transiently,
	// each retried on its own backoff by the incremental passes, so that one
	// failing tenant never holds back the pass, the cursor or other tenants.
	retries map[string]tenantRetry
	// sent holds the request IDs of recent writes, so the observer can tell
	// the console's own changes from the application's; external carries the
	// tenants changed outside the console from the observer to the sync loop.
	sent     *sentRequests
	external chan string
	// resync carries the observer's request for a full pass after it missed
	// events.
	resync chan struct{}
	// locales adopts a language chosen in the application. memberLocale
	// reports that the manifest last read declares a contract carrying
	// member locale; the observer reads it concurrently.
	locales      driven.LocaleAdopter
	memberLocale atomic.Bool
	// members holds the member steps of an application that carries member
	// locale; see member.go.
	members memberSteps
}

type tenantRetry struct {
	due     time.Time
	backoff time.Duration
}

type fullPassState struct {
	position int64
	from     string
}

// NewSyncer takes the client's request timeout. A new lease holder waits that
// timeout plus LeaseLossDetection and one second before writing, so that a
// request the previous holder sent before losing the lease has landed.
func NewSyncer(app domain.App, desired driven.DesiredState, changes driven.ChangeFeed, store driven.SyncStore, client driven.AppWriter, locales driven.LocaleAdopter, logger *slog.Logger, poll, full, requestTimeout time.Duration) (*Syncer, error) {
	if desired == nil || changes == nil || store == nil || client == nil || locales == nil || poll <= 0 || full <= poll || requestTimeout <= 0 {
		return nil, errors.New("application syncer dependencies and intervals must be valid")
	}
	grace := requestTimeout + LeaseLossDetection + time.Second
	if logger == nil {
		logger = slog.Default()
	}
	return &Syncer{app: app, desired: desired, changes: changes, store: store, client: client, logger: logger.With("app", app.ID), poll: poll, full: full, grace: grace, now: time.Now, retries: map[string]tenantRetry{},
		sent: newSentRequests(), external: make(chan string, externalBuffer), resync: make(chan struct{}, 1), locales: locales, members: newMemberSteps()}, nil
}

// Run returns only when ctx is cancelled. It first waits for the
// application's lease, so a single worker syncs each application: two workers
// sending snapshots read at different times could let an older one undo a
// newer suspension. A pass stops within leaseCheckInterval of losing the
// lease, and a new holder waits out the grace before its first write. Every
// failure, including one of the console's own database, is logged and retried
// with backoff; a lost lease is acquired again, followed by a full pass.
func (s *Syncer) Run(ctx context.Context) error {
	for {
		lease, err := s.store.AcquireApp(ctx, s.app.ID)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			s.logger.ErrorContext(ctx, "acquire application sync lease failed", "error", err, "retry_in", minBackoff)
		} else {
			s.logger.InfoContext(ctx, "application sync lease acquired")
			err = s.runLeased(ctx, lease)
			lease.Release()
			if ctx.Err() != nil {
				return nil
			}
			s.logger.WarnContext(ctx, "application sync lease lost", "error", err, "retry_in", minBackoff)
		}
		if !sleep(ctx, minBackoff) {
			return nil
		}
	}
}

func sleep(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// runLeased syncs while the lease holds and returns the error that lost it.
// A watcher checks the lease and cancels the pass's context once it fails,
// which interrupts remote writes and outcome recording alike. runLeased waits
// for the watcher before returning, so the lease is never released while a
// check still uses it.
func (s *Syncer) runLeased(parent context.Context, lease driven.AppLease) error {
	ctx, cancel := context.WithCancelCause(parent)
	var watcher sync.WaitGroup
	defer func() {
		cancel(nil)
		watcher.Wait()
	}()
	watcher.Go(func() {
		ticker := time.NewTicker(leaseCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				checkCtx, cancelCheck := context.WithTimeout(ctx, leaseCheckTimeout)
				err := lease.Check(checkCtx)
				cancelCheck()
				if err != nil {
					cancel(fmt.Errorf("check application sync lease: %w", err))
					return
				}
			}
		}
	})
	if !sleep(ctx, s.grace) {
		return context.Cause(ctx)
	}
	// Another worker may have synced since this one last held the lease, so
	// the first pass of a new lease is a whole one, and writes nothing less.
	s.pass = nil
	s.members.forgetAdopted()
	// The feed's end is captured before the first write, so the observer
	// reads every event this lease's writes cause. Nothing is written until
	// it is: events are part of the contract. The manifest is read first, so
	// the observer knows from its first page whether members carry a locale.
	for backoff := minBackoff; ; backoff = min(2*backoff, maxBackoff) {
		err := s.checkManifest(ctx)
		if err == nil {
			err = s.startObservation(ctx)
		}
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		s.logger.WarnContext(ctx, "prepare application observation failed; writes wait for it", "code", domain.CodeOf(err), "retry_in", backoff)
		if !sleep(ctx, backoff) {
			return context.Cause(ctx)
		}
	}
	watcher.Go(func() { s.observe(ctx) })
	var lastFull time.Time
	needFull := true
	backoff := time.Duration(0)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-timer.C:
		}
		if s.takeExternal() {
			needFull = true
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
				return context.Cause(ctx)
			}
			backoff = min(max(2*backoff, minBackoff), maxBackoff)
			delay = max(backoff, min(domain.RetryAfterOf(err), maxBackoff))
			var requestErr *domain.RequestError
			if errors.As(err, &requestErr) || errors.Is(err, domain.ErrIncompatible) {
				s.logger.WarnContext(ctx, "application sync failed", "code", domain.CodeOf(err), "retry_in", delay)
			} else {
				s.logger.ErrorContext(ctx, "application sync failed", "error", err, "retry_in", delay)
			}
		} else {
			backoff = 0
		}
		timer.Reset(delay)
	}
}

// fullPass reconciles every tenant, then moves the cursor to the feed position
// captured when the pass started, so changes made during the pass are read
// again. A tenant that fails transiently is left to the retries and does not
// fail the pass. After an application-wide failure, such as rate limiting,
// the next attempt resumes at the tenant it stopped at instead of spending the
// application's budget on the tenants already handled; the position kept may
// then have expired, which only costs another full pass.
func (s *Syncer) fullPass(ctx context.Context) error {
	if err := s.checkManifest(ctx); err != nil {
		return err
	}
	if s.pass == nil {
		position, err := s.changes.Position(ctx)
		if err != nil {
			return fmt.Errorf("read change position: %w", err)
		}
		s.pass = &fullPassState{position: position}
	}
	tenantIDs, err := s.desired.TenantIDs(ctx)
	if err != nil {
		return fmt.Errorf("list tenants: %w", err)
	}
	pending := tenantIDs
	for len(pending) > 0 && pending[0] < s.pass.from {
		pending = pending[1:]
	}
	if stoppedAt, err := s.reconcileAll(ctx, pending); err != nil {
		s.pass.from = stoppedAt
		return err
	}
	if err := s.store.SaveCursor(ctx, s.app.ID, s.pass.position); err != nil {
		return fmt.Errorf("save sync cursor: %w", err)
	}
	s.pass = nil
	s.logger.InfoContext(ctx, "application full sync completed", "tenants", len(tenantIDs))
	return nil
}

// reconcileAll hands a tenant that fails transiently to the retries and goes
// on, so that one tenant never holds back the others. A failure of the whole
// application stops at once and reports the tenant it stopped at.
func (s *Syncer) reconcileAll(ctx context.Context, tenantIDs []string) (stoppedAt string, err error) {
	for _, tenantID := range tenantIDs {
		err := s.reconcile(ctx, tenantID)
		switch {
		case err == nil:
			delete(s.retries, tenantID)
		case ctx.Err() != nil || domain.AppWide(err):
			return tenantID, err
		default:
			retry := s.retries[tenantID]
			retry.backoff = min(max(2*retry.backoff, minBackoff), maxBackoff)
			retry.due = s.now().Add(max(retry.backoff, min(domain.RetryAfterOf(err), maxBackoff)))
			s.retries[tenantID] = retry
			s.logger.WarnContext(ctx, "tenant sync will be retried", "tenant_id", tenantID, "code", domain.CodeOf(err), "retry_in", retry.due.Sub(s.now()))
		}
	}
	return "", nil
}

// dueRetries lists the tenants whose retry is due, in ascending order.
func (s *Syncer) dueRetries() []string {
	var due []string
	for tenantID, retry := range s.retries {
		if !retry.due.After(s.now()) {
			due = append(due, tenantID)
		}
	}
	slices.Sort(due)
	return due
}

// incremental retries the tenants that are due, then reconciles the tenants
// touched after the cursor and reports whether more changes are waiting. The
// cursor moves past a tenant that fails transiently, since it is retried.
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
	due := s.dueRetries()
	if len(page.TenantIDs) > 0 || len(due) > 0 {
		if err := s.checkManifest(ctx); err != nil {
			return false, err
		}
	}
	if _, err := s.reconcileAll(ctx, due); err != nil {
		return false, err
	}
	if _, err := s.reconcileAll(ctx, page.TenantIDs); err != nil {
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
	s.memberLocale.Store(domain.SupportsMemberLocale(manifest.ContractVersion))
	return nil
}

// target is the application as the plan addresses it, with the member
// locale its manifest declares.
func (s *Syncer) target() domain.App {
	app := s.app
	app.MemberLocale = s.memberLocale.Load()
	return app
}

// reconcile sends a whole tenant, then suspends what the application still
// holds but the console no longer declares. It records that the application
// may hold the tenant before reading the snapshot, so a child deleted after
// the snapshot cannot be purged before its suspension is sent. A rejected
// call, including a 401 or 403 of a misconfigured certificate, is recorded
// and the tenant is skipped until the next full pass, at most one full
// interval later; its purges keep waiting until then. Stale suspensions are
// still sent after a rejected write, so one refused resource never holds back
// the tenant's revocations. A transient failure is recorded and returned, and
// the tenant is retried on its own backoff. A console failure before any
// write is recorded as console_error.
func (s *Syncer) reconcile(ctx context.Context, tenantID string) error {
	sent, found, err := s.store.BeginTenant(ctx, s.app.ID, tenantID, s.now())
	if err != nil {
		return fmt.Errorf("begin tenant sync: %w", err)
	}
	if !found {
		s.members.settleUnanswered(tenantID, nil)
		return nil
	}
	snapshot, err := s.desired.Snapshot(ctx, tenantID)
	if errors.Is(err, domain.ErrTenantNotFound) {
		s.members.settleUnanswered(tenantID, nil)
		return nil
	}
	if err != nil {
		return s.consoleFailure(ctx, tenantID, fmt.Errorf("read tenant snapshot: %w", err))
	}
	app := s.target()
	host := domain.TenantHostname(snapshot.Slug, app)
	if found, err = s.store.AddHostname(ctx, s.app.ID, tenantID, host); err != nil {
		return s.consoleFailure(ctx, tenantID, fmt.Errorf("record tenant hostname: %w", err))
	}
	if !found {
		return nil
	}
	plan := domain.Plan(snapshot, app, domain.Hosts{Previous: sent})
	err = s.put(ctx, plan)
	if err == nil || !domain.Transient(err) {
		held, staleErr := s.held(ctx, snapshot)
		if staleErr == nil {
			stale := domain.Stale(snapshot, app, held)
			s.members.settleUnanswered(tenantID, slices.Concat(plan, stale))
			staleErr = s.put(ctx, stale)
		}
		if staleErr != nil && (err == nil || domain.Transient(staleErr)) {
			err = staleErr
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

// consoleFailure records a failure of the console itself, so the platform page
// stops showing an older success, and returns it for a retry.
func (s *Syncer) consoleFailure(ctx context.Context, tenantID string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	outcome := domain.TenantSync{AppID: s.app.ID, TenantID: tenantID, AttemptedAt: s.now(), ErrorCode: "console_error"}
	if recordErr := s.store.RecordTenant(ctx, outcome); recordErr != nil {
		return errors.Join(err, fmt.Errorf("record tenant sync: %w", recordErr))
	}
	return err
}

// put sends every write, in order, and returns the first rejection. A
// rejected write never stops the others, so a later suspension still goes
// out. A write refused with a conflict is retried after the others, in rounds
// while a round makes progress, because a later write of the same tenant may
// release the value it needs, as when an email moves from one member to
// another; a conflict left after the rounds is reported. While a write is
// rejected or in conflict, a parent_not_found is most likely its child and is
// set aside; once every conflict is resolved and nothing was rejected, the
// set-aside writes are sent again, so the tenant is only recorded as synced
// when they arrive. Any other transient or application-wide failure is
// returned at once, so the tenant is retried.
func (s *Syncer) put(ctx context.Context, writes []domain.Write) error {
	var rejected error
	var deferred, orphans []domain.Write
	conflicts := map[string]error{}
	send := func(write domain.Write) error {
		var err error
		if tenantID, memberID, member := domain.ParseMemberPath(write.Path); member && s.memberLocale.Load() {
			err = s.putMember(ctx, tenantID, memberID, write)
		} else {
			write.RequestID = s.sent.issue()
			err = s.retry(ctx, func() error {
				_, putErr := s.client.Put(ctx, s.app, write)
				return putErr
			})
		}
		switch {
		case err == nil:
			delete(conflicts, write.Path)
		case domain.Conflict(err):
			if _, pending := conflicts[write.Path]; !pending {
				deferred = append(deferred, write)
				conflicts[write.Path] = err
			}
		case !domain.Transient(err):
			if rejected == nil {
				rejected = err
			} else {
				s.logger.WarnContext(ctx, "application rejected another tenant write", "code", domain.CodeOf(err))
			}
		case (rejected != nil || len(conflicts) > 0) && domain.ParentMissing(err) && ctx.Err() == nil:
			orphans = append(orphans, write)
		default:
			return err
		}
		return nil
	}
	for _, write := range writes {
		if err := send(write); err != nil {
			return err
		}
	}
	for len(deferred) > 0 {
		round, before := deferred, len(conflicts)
		deferred = nil
		for _, write := range round {
			delete(conflicts, write.Path)
			if err := send(write); err != nil {
				return err
			}
		}
		if len(conflicts) == before {
			break
		}
	}
	if rejected != nil {
		return rejected
	}
	for _, write := range writes {
		if err, pending := conflicts[write.Path]; pending {
			return err
		}
	}
	for _, write := range orphans {
		// Nothing is pending any more, so a failure is returned as it is.
		if err := send(write); err != nil {
			return err
		}
	}
	return rejected
}

// retry repeats one request after a 429, waiting the delay the application
// asked for (at least minBackoff, at most maxBackoff), instead of restarting
// the tenant. Losing the lease interrupts the wait.
func (s *Syncer) retry(ctx context.Context, call func() error) error {
	for attempt := 0; ; attempt++ {
		err := call()
		var requestErr *domain.RequestError
		if attempt == rateLimitRetries || !errors.As(err, &requestErr) || requestErr.Status != http.StatusTooManyRequests {
			return err
		}
		if !sleep(ctx, min(max(requestErr.RetryAfter, minBackoff), maxBackoff)) {
			return err
		}
	}
}

// list follows a collection's pages, retrying a rate-limited page on its own
// so that a collection longer than one rate-limit window still completes.
func (s *Syncer) list(ctx context.Context, collection domain.Collection) ([]domain.Resource, error) {
	return traverse(func(cursor string) (page domain.ListPage, err error) {
		err = s.retry(ctx, func() (callErr error) {
			page, callErr = s.client.ListPage(ctx, s.app, collection, cursor)
			return callErr
		})
		return page, err
	})
}

// traverse follows a collection's pages from the first. A missing parent,
// such as a tenant the application never received, holds nothing. A
// repeated cursor is invalid_response; more than maxListPages pages is
// response_too_large.
func traverse(fetch func(cursor string) (domain.ListPage, error)) ([]domain.Resource, error) {
	var resources []domain.Resource
	seen := make(map[string]struct{})
	cursor := ""
	for range maxListPages {
		page, err := fetch(cursor)
		var requestErr *domain.RequestError
		if cursor == "" && errors.As(err, &requestErr) && requestErr.Status == http.StatusNotFound {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		resources = append(resources, page.Resources...)
		if page.Next == "" {
			return resources, nil
		}
		if _, repeated := seen[page.Next]; repeated {
			return nil, &domain.RequestError{Code: "invalid_response"}
		}
		seen[page.Next] = struct{}{}
		cursor = page.Next
	}
	return nil, &domain.RequestError{Code: "response_too_large"}
}

// held lists what the application holds below the tenant: its organizations
// and members, and the memberships, teams and team memberships of every
// organization the snapshot or the application has, so a purged tenant's
// previous incarnation is found when its UUID comes back. Service bindings
// are listed only for an application that declares some: one that does not
// serve the extension would answer 404.
func (s *Syncer) held(ctx context.Context, snapshot domain.TenantSnapshot) ([]domain.Resource, error) {
	organizations, err := s.list(ctx, domain.OrganizationCollection(snapshot.ID))
	if err != nil {
		return nil, err
	}
	members, err := s.list(ctx, domain.MemberCollection(snapshot.ID))
	if err != nil {
		return nil, err
	}
	held := append(slices.Clone(organizations), members...)
	if len(s.app.Bindings) > 0 {
		bindings, err := s.list(ctx, domain.BindingCollection(snapshot.ID))
		if err != nil {
			return nil, err
		}
		held = append(held, bindings...)
	}
	organizationIDs := make([]string, 0, len(snapshot.Organizations)+len(organizations))
	for _, organization := range snapshot.Organizations {
		organizationIDs = append(organizationIDs, organization.ID)
	}
	for _, organization := range organizations {
		organizationIDs = append(organizationIDs, organization.ID)
	}
	slices.Sort(organizationIDs)
	for _, organizationID := range slices.Compact(organizationIDs) {
		memberships, err := s.list(ctx, domain.MembershipCollection(snapshot.ID, organizationID))
		if err != nil {
			return nil, err
		}
		teams, err := s.list(ctx, domain.TeamCollection(snapshot.ID, organizationID))
		if err != nil {
			return nil, err
		}
		held = append(append(held, memberships...), teams...)
		for _, team := range teams {
			teamMembers, err := s.list(ctx, domain.TeamMembershipCollection(snapshot.ID, organizationID, team.ID))
			if err != nil {
				return nil, err
			}
			held = append(held, teamMembers...)
		}
	}
	return held, nil
}

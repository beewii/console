package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/beewii/console/internal/core/plugins/domain"
)

const (
	tenantA = "11111111-1111-4111-8111-111111111111"
	tenantB = "22222222-2222-4222-8222-222222222222"
	userID  = "33333333-3333-4333-8333-333333333333"
)

// fakeStore keeps offers and activations in memory, with the semantics of
// the driven port. Its methods take mu, which guards trace too.
type fakeStore struct {
	mu      *sync.Mutex
	offers  map[string]domain.Offer
	active  map[string][]string
	ever    map[string][]string
	audit   []string
	deleted map[string]bool
	forgot  []string
	trace   *[]string
}

func newFakeStore(mu *sync.Mutex, trace *[]string) *fakeStore {
	return &fakeStore{mu: mu, offers: map[string]domain.Offer{}, active: map[string][]string{}, ever: map[string][]string{}, deleted: map[string]bool{}, trace: trace}
}

func (s *fakeStore) Offers(context.Context) ([]domain.Offer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var offers []domain.Offer
	for _, offer := range s.offers {
		offers = append(offers, offer)
	}
	return offers, nil
}

func (s *fakeStore) ReplaceOffer(_ context.Context, offer domain.Offer) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.offers[offer.Plugin].Revision != offer.Revision {
		return nil, domain.ErrStale
	}
	offer.Revision++
	s.offers[offer.Plugin] = offer
	var revoked []string
	for tenant, plugins := range s.active {
		if slices.Contains(plugins, offer.Plugin) && !offer.Covers(tenant) {
			s.active[tenant] = slices.DeleteFunc(plugins, func(p string) bool { return p == offer.Plugin })
			s.audit = append(s.audit, "withdrawn "+offer.Plugin+" "+tenant)
			revoked = append(revoked, tenant)
		}
	}
	slices.Sort(revoked)
	*s.trace = append(*s.trace, "commit offer")
	return revoked, nil
}

func (s *fakeStore) OfferedTo(_ context.Context, tenantID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var plugins []string
	for name, offer := range s.offers {
		if offer.Covers(tenantID) {
			plugins = append(plugins, name)
		}
	}
	return plugins, nil
}

func (s *fakeStore) Enabled(_ context.Context, tenantID string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.active[tenantID]), nil
}

func (s *fakeStore) Writable(_ context.Context, tenantID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleted[tenantID] {
		return domain.ErrDeleted
	}
	return nil
}

func (s *fakeStore) Enable(_ context.Context, tenantID, plugin, user string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleted[tenantID] {
		return false, domain.ErrDeleted
	}
	if !s.offers[plugin].Covers(tenantID) {
		return false, domain.ErrNotOffered
	}
	if slices.Contains(s.active[tenantID], plugin) {
		return false, nil
	}
	s.active[tenantID] = append(s.active[tenantID], plugin)
	s.ever[tenantID] = append(s.ever[tenantID], plugin)
	s.audit = append(s.audit, "enabled "+plugin+" "+tenantID+" by "+user)
	*s.trace = append(*s.trace, "commit enable")
	return true, nil
}

func (s *fakeStore) Disable(_ context.Context, tenantID, plugin, user string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deleted[tenantID] {
		return false, domain.ErrDeleted
	}
	if !slices.Contains(s.active[tenantID], plugin) {
		return false, nil
	}
	s.active[tenantID] = slices.DeleteFunc(s.active[tenantID], func(p string) bool { return p == plugin })
	s.audit = append(s.audit, "disabled "+plugin+" "+tenantID+" by "+user)
	*s.trace = append(*s.trace, "commit disable")
	return true, nil
}

func (s *fakeStore) Forget(_ context.Context, plugin string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgot = append(s.forgot, plugin)
	delete(s.offers, plugin)
	return nil
}

// fakeRuntime records every hook in trace and fails those listed in fail.
// during, when set, runs inside each hook, outside mu.
type fakeRuntime struct {
	mu       *sync.Mutex
	platform []string
	fail     map[string]bool
	trace    *[]string
	during   func(name, plugin, tenantID string)
}

func (r *fakeRuntime) PlatformPlugins() []string { return r.platform }

func (r *fakeRuntime) hook(name, plugin, tenantID string) error {
	if r.during != nil {
		r.during(name, plugin, tenantID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	*r.trace = append(*r.trace, name+" "+plugin+" "+tenantID)
	if r.fail[name+" "+plugin] {
		return errors.New("plugin refused")
	}
	return nil
}

func (r *fakeRuntime) OnEnable(_ context.Context, plugin, tenantID string) error {
	return r.hook("OnEnable", plugin, tenantID)
}

func (r *fakeRuntime) OnDisable(_ context.Context, plugin, tenantID string) error {
	return r.hook("OnDisable", plugin, tenantID)
}

func (r *fakeRuntime) OnTenantPurge(_ context.Context, plugin, tenantID string) error {
	return r.hook("OnTenantPurge", plugin, tenantID)
}

func (r *fakeRuntime) OnUninstall(_ context.Context, plugin string) error {
	return r.hook("OnUninstall", plugin, "")
}

func newTestService() (*Service, *fakeStore, *fakeRuntime, *[]string) {
	trace, mu := &[]string{}, &sync.Mutex{}
	store := newFakeStore(mu, trace)
	runtime := &fakeRuntime{mu: mu, fail: map[string]bool{}, trace: trace}
	return New(store, runtime, slog.New(slog.NewTextHandler(io.Discard, nil))), store, runtime, trace
}

func TestOfferIsBasedOnARevision(t *testing.T) {
	service, _, _, _ := newTestService()
	ctx := context.Background()
	if err := service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	if err := service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceNone}); !errors.Is(err, domain.ErrStale) {
		t.Fatalf("an offer based on revision 0 after revision 1: error = %v, want ErrStale", err)
	}
	if err := service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceNone, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	var invalid *domain.ValidationError
	if err := service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceListed, Revision: 2}); !errors.As(err, &invalid) {
		t.Fatalf("a listed offer without tenants: error = %v", err)
	}
}

func TestEnableRunsTheHookBeforeTheCommitAndKeepsThePluginOffOnFailure(t *testing.T) {
	service, store, runtime, trace := newTestService()
	ctx := context.Background()
	if err := service.Enable(ctx, tenantA, "billing", userID); !errors.Is(err, domain.ErrNotOffered) {
		t.Fatalf("enable before the offer: error = %v, want ErrNotOffered", err)
	}
	if err := service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	runtime.fail["OnEnable billing"] = true
	if err := service.Enable(ctx, tenantA, "billing", userID); !errors.Is(err, domain.ErrHookFailed) {
		t.Fatalf("enable with a failing hook: error = %v, want ErrHookFailed", err)
	}
	if enabled, _ := service.Enabled(ctx, tenantA); len(enabled) != 0 || len(store.audit) != 0 {
		t.Fatalf("a failed OnEnable left %v enabled and audit %v", enabled, store.audit)
	}
	runtime.fail["OnEnable billing"] = false
	*trace = nil
	if err := service.Enable(ctx, tenantA, "billing", userID); err != nil {
		t.Fatal(err)
	}
	if want := []string{"OnEnable billing " + tenantA, "commit enable"}; !slices.Equal(*trace, want) {
		t.Fatalf("trace = %v, want %v", *trace, want)
	}
	*trace = nil
	if err := service.Enable(ctx, tenantA, "billing", userID); err != nil || len(*trace) != 0 {
		t.Fatalf("enabling twice: error = %v, trace %v, want nothing", err, *trace)
	}
	if active, _ := service.IsEnabled(ctx, tenantA, "billing"); !active {
		t.Fatal("the plugin is not enabled")
	}
	if active, _ := service.IsEnabled(ctx, "not-a-tenant", "billing"); active {
		t.Fatal("a malformed tenant has a plugin enabled")
	}
}

// A tenant pending deletion is refused before any hook, enabled or not; one
// scheduled while OnEnable runs refuses the activation, which is followed by
// OnDisable, so the plugin undoes what it prepared.
func TestEnableOfATenantPendingDeletion(t *testing.T) {
	service, store, runtime, trace := newTestService()
	ctx := context.Background()
	if err := service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceAll}); err != nil {
		t.Fatal(err)
	}
	if err := service.Enable(ctx, tenantB, "billing", userID); err != nil {
		t.Fatal(err)
	}
	store.deleted[tenantA], store.deleted[tenantB] = true, true
	*trace = nil
	for _, tenant := range []string{tenantA, tenantB} {
		if err := service.Enable(ctx, tenant, "billing", userID); !errors.Is(err, domain.ErrDeleted) {
			t.Fatalf("enable on a deleted tenant: error = %v", err)
		}
	}
	if len(*trace) != 0 {
		t.Fatalf("hooks called for a frozen tenant: %v", *trace)
	}
	store.deleted[tenantA] = false
	runtime.during = func(name, _, tenantID string) {
		if name == "OnEnable" {
			store.mu.Lock()
			store.deleted[tenantID] = true
			store.mu.Unlock()
		}
	}
	if err := service.Enable(ctx, tenantA, "billing", userID); !errors.Is(err, domain.ErrDeleted) {
		t.Fatalf("enable across a deletion: error = %v", err)
	}
	runtime.during = nil
	if want := []string{"OnEnable billing " + tenantA, "OnDisable billing " + tenantA}; !slices.Equal(*trace, want) {
		t.Fatalf("trace = %v, want %v", *trace, want)
	}
	if err := service.Disable(ctx, tenantA, "billing", userID); !errors.Is(err, domain.ErrDeleted) {
		t.Fatalf("disable on a deleted tenant: error = %v", err)
	}
}

func TestDisableNotifiesAfterTheCommitAndHoldsOnFailure(t *testing.T) {
	service, _, runtime, trace := newTestService()
	ctx := context.Background()
	_ = service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceAll})
	if err := service.Enable(ctx, tenantA, "billing", userID); err != nil {
		t.Fatal(err)
	}
	runtime.fail["OnDisable billing"] = true
	*trace = nil
	if err := service.Disable(ctx, tenantA, "billing", userID); err != nil {
		t.Fatalf("a failing OnDisable: error = %v, want the change to hold", err)
	}
	if want := []string{"commit disable", "OnDisable billing " + tenantA}; !slices.Equal(*trace, want) {
		t.Fatalf("trace = %v, want %v", *trace, want)
	}
	*trace = nil
	if err := service.Disable(ctx, tenantA, "billing", userID); err != nil || len(*trace) != 0 {
		t.Fatalf("disabling twice: error = %v, trace %v", err, *trace)
	}
}

func TestNarrowingAnOfferWithdrawsAndNotifiesUncoveredTenantsOnly(t *testing.T) {
	service, store, _, trace := newTestService()
	ctx := context.Background()
	_ = service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceAll})
	for _, tenant := range []string{tenantA, tenantB} {
		if err := service.Enable(ctx, tenant, "billing", userID); err != nil {
			t.Fatal(err)
		}
	}
	*trace = nil
	if err := service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceListed, Tenants: []string{tenantA}, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	service.Wait()
	if want := []string{"commit offer", "OnDisable billing " + tenantB}; !slices.Equal(*trace, want) {
		t.Fatalf("trace = %v, want %v", *trace, want)
	}
	if enabled, _ := service.Enabled(ctx, tenantB); len(enabled) != 0 {
		t.Fatalf("tenant B kept %v", enabled)
	}
	if enabled, _ := service.Enabled(ctx, tenantA); !slices.Equal(enabled, []string{"billing"}) {
		t.Fatalf("tenant A has %v", enabled)
	}
	if !slices.Contains(store.audit, "withdrawn billing "+tenantB) {
		t.Fatalf("audit = %v", store.audit)
	}
}

func TestNoticeTenantPurgeReachesEveryPluginOnceAndGoesOnPastFailures(t *testing.T) {
	service, _, runtime, trace := newTestService()
	runtime.platform = []string{"accounts", "billing"}
	runtime.fail["OnTenantPurge analytics"] = true
	service.NoticeTenantPurge(context.Background(), tenantA, []string{"billing", "analytics", "billing"})
	want := []string{"OnTenantPurge accounts " + tenantA, "OnTenantPurge analytics " + tenantA, "OnTenantPurge billing " + tenantA}
	if !slices.Equal(*trace, want) {
		t.Fatalf("trace = %v, want %v", *trace, want)
	}
}

func TestUninstallForgetsThePluginOnlyAfterItsHook(t *testing.T) {
	service, store, runtime, _ := newTestService()
	ctx := context.Background()
	runtime.fail["OnUninstall billing"] = true
	if err := service.Uninstall(ctx, "billing"); !errors.Is(err, domain.ErrHookFailed) || len(store.forgot) != 0 {
		t.Fatalf("a failing OnUninstall: error = %v, forgot %v", err, store.forgot)
	}
	runtime.fail["OnUninstall billing"] = false
	if err := service.Uninstall(ctx, "billing"); err != nil || !slices.Equal(store.forgot, []string{"billing"}) {
		t.Fatalf("uninstall: error = %v, forgot %v", err, store.forgot)
	}
}

// A withdrawal committed while OnEnable runs refuses the activation, and the
// plugin is told to undo it.
func TestEnableUndoesItsHookWhenTheOfferIsWithdrawnMeanwhile(t *testing.T) {
	service, store, runtime, trace := newTestService()
	ctx := context.Background()
	_ = service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceAll})
	runtime.during = func(name, _, _ string) {
		if name == "OnEnable" {
			store.mu.Lock()
			store.offers["billing"] = domain.Offer{Plugin: "billing", Audience: domain.AudienceNone, Revision: 2}
			store.mu.Unlock()
		}
	}
	*trace = nil
	if err := service.Enable(ctx, tenantA, "billing", userID); !errors.Is(err, domain.ErrNotOffered) {
		t.Fatalf("enable across a withdrawal: error = %v", err)
	}
	if want := []string{"OnEnable billing " + tenantA, "OnDisable billing " + tenantA}; !slices.Equal(*trace, want) {
		t.Fatalf("trace = %v, want %v", *trace, want)
	}
}

// A withdrawal notice that finds the plugin on again, enabled meanwhile by
// another replica, is skipped: the plugin's last hook stays OnEnable.
func TestWithdrawalNoticeSkipsAPluginEnabledAgain(t *testing.T) {
	service, store, _, trace := newTestService()
	ctx := context.Background()
	_ = service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceAll})
	if err := service.Enable(ctx, tenantB, "billing", userID); err != nil {
		t.Fatal(err)
	}
	// Hold the hooks of the pair so the notice waits behind the re-enable.
	unlock := service.hooks.lock(tenantB + "|billing")
	*trace = nil
	if err := service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceListed, Tenants: []string{tenantA}, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.offers["billing"] = domain.Offer{Plugin: "billing", Audience: domain.AudienceAll, Revision: 3}
	store.active[tenantB] = []string{"billing"}
	store.mu.Unlock()
	unlock()
	service.Wait()
	if want := []string{"commit offer"}; !slices.Equal(*trace, want) {
		t.Fatalf("trace = %v, want %v", *trace, want)
	}
}

// An enable that follows a disable waits for its OnDisable, so the plugin
// gets the hooks in the order of the changes.
func TestHooksOfOnePairFollowTheOrderOfTheirChanges(t *testing.T) {
	service, _, runtime, trace := newTestService()
	ctx := context.Background()
	_ = service.Offer(ctx, domain.Offer{Plugin: "billing", Audience: domain.AudienceAll})
	if err := service.Enable(ctx, tenantA, "billing", userID); err != nil {
		t.Fatal(err)
	}
	inDisable, release := make(chan struct{}), make(chan struct{})
	runtime.during = func(name, _, _ string) {
		if name == "OnDisable" {
			close(inDisable)
			<-release
		}
	}
	*trace = nil
	disabled := make(chan error, 1)
	go func() { disabled <- service.Disable(ctx, tenantA, "billing", userID) }()
	<-inDisable
	enabled := make(chan error, 1)
	go func() { enabled <- service.Enable(ctx, tenantA, "billing", userID) }()
	select {
	case err := <-enabled:
		t.Fatalf("the enable overtook OnDisable: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	runtime.during = nil
	close(release)
	if err := <-disabled; err != nil {
		t.Fatal(err)
	}
	if err := <-enabled; err != nil {
		t.Fatal(err)
	}
	want := []string{"commit disable", "OnDisable billing " + tenantA, "OnEnable billing " + tenantA, "commit enable"}
	if !slices.Equal(*trace, want) {
		t.Fatalf("trace = %v, want %v", *trace, want)
	}
}

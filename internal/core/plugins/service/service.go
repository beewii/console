// Package service orchestrates the offer and activation of tenant plugins
// with their lifecycle hooks.
package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/beewii/console/internal/core/plugins/domain"
	"github.com/beewii/console/internal/core/plugins/port/driven"
)

// Service runs no hook while it holds a database connection, so a hook's own
// Host calls and a restart of its plugin always find one. Within this
// process it runs the hooks of one tenant and plugin one at a time, each with
// the change it follows, and a disable notice reads the state again first
// and is skipped once the plugin is on again: the last hook a plugin gets
// matches the committed state, except across replicas when a re-enable
// commits between that read and the notice.
type Service struct {
	store   driven.Store
	runtime driven.Runtime
	logger  *slog.Logger
	hooks   keyedMutex
	notices sync.WaitGroup
}

func New(store driven.Store, runtime driven.Runtime, logger *slog.Logger) *Service {
	return &Service{store: store, runtime: runtime, logger: logger, hooks: keyedMutex{held: map[string]*keyLock{}}}
}

// Wait returns once the withdrawal notices sent after Offer are delivered.
func (s *Service) Wait() { s.notices.Wait() }

// Offers returns every stored offer.
func (s *Service) Offers(ctx context.Context) ([]domain.Offer, error) {
	offers, err := s.store.Offers(ctx)
	if err != nil {
		return nil, fmt.Errorf("read plugin offers: %w", err)
	}
	return offers, nil
}

// Offer replaces the offer of a plugin, based on the revision offer.Revision
// names: another one is domain.ErrStale. Each tenant the new offer no longer
// covers loses its activation; Offer returns once that commits, and its
// plugin is told with OnDisable in the background, one tenant after another
// (see Wait). A failed notice is logged and the withdrawal holds.
func (s *Service) Offer(ctx context.Context, offer domain.Offer) error {
	offer, err := domain.NormalizeOffer(offer)
	if err != nil {
		return err
	}
	revoked, err := s.store.ReplaceOffer(ctx, offer)
	if err != nil {
		return fmt.Errorf("replace plugin offer: %w", err)
	}
	if len(revoked) > 0 {
		ctx := context.WithoutCancel(ctx)
		s.notices.Go(func() {
			for _, tenantID := range revoked {
				unlock := s.hooks.lock(tenantID + "|" + offer.Plugin)
				s.disabled(ctx, offer.Plugin, tenantID)
				unlock()
			}
		})
	}
	return nil
}

// OfferedTo lists the plugins offered to a tenant.
func (s *Service) OfferedTo(ctx context.Context, tenantID string) ([]string, error) {
	tenantID, err := domain.NormalizeTenantID(tenantID)
	if err != nil {
		return nil, err
	}
	plugins, err := s.store.OfferedTo(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("read plugins offered to tenant: %w", err)
	}
	return plugins, nil
}

// Enabled lists the plugins a tenant enabled.
func (s *Service) Enabled(ctx context.Context, tenantID string) ([]string, error) {
	tenantID, err := domain.NormalizeTenantID(tenantID)
	if err != nil {
		return nil, err
	}
	plugins, err := s.store.Enabled(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("read enabled plugins: %w", err)
	}
	return plugins, nil
}

// IsEnabled reports whether a tenant enabled a plugin. A malformed tenant ID
// has enabled nothing.
func (s *Service) IsEnabled(ctx context.Context, tenantID, plugin string) (bool, error) {
	if _, err := domain.NormalizeTenantID(tenantID); err != nil {
		return false, nil
	}
	enabled, err := s.Enabled(ctx, tenantID)
	if err != nil {
		return false, err
	}
	return slices.Contains(enabled, plugin), nil
}

// Enable turns a plugin offered to a tenant on, for the tenant user userID.
// OnEnable runs first, outside any transaction, while the plugin still sees
// the tenant as off; its failure leaves the plugin off and is returned
// wrapped in domain.ErrHookFailed. When the activation is then refused, an
// offer withdrawn or a deletion scheduled meanwhile, the plugin is told with
// OnDisable. A plugin already enabled is left as it is, without a hook.
func (s *Service) Enable(ctx context.Context, tenantID, plugin, userID string) error {
	tenantID, plugin, err := normalizeTarget(tenantID, plugin)
	if err != nil {
		return err
	}
	unlock := s.hooks.lock(tenantID + "|" + plugin)
	defer unlock()
	// A frozen or unknown tenant is refused before any hook; the activation
	// checks again, for a deletion scheduled while OnEnable runs.
	if err := s.store.Writable(ctx, tenantID); err != nil {
		return fmt.Errorf("enable plugin: %w", err)
	}
	enabled, err := s.store.Enabled(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("enable plugin: %w", err)
	}
	if slices.Contains(enabled, plugin) {
		return nil
	}
	offered, err := s.store.OfferedTo(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("enable plugin: %w", err)
	}
	if !slices.Contains(offered, plugin) {
		return fmt.Errorf("enable plugin: %w", domain.ErrNotOffered)
	}
	if err := s.runtime.OnEnable(ctx, plugin, tenantID); err != nil {
		return fmt.Errorf("enable plugin: %w: %w", domain.ErrHookFailed, err)
	}
	if _, err := s.store.Enable(ctx, tenantID, plugin, userID); err != nil {
		s.disabled(context.WithoutCancel(ctx), plugin, tenantID)
		return fmt.Errorf("enable plugin: %w", err)
	}
	return nil
}

// Disable turns a plugin off for a tenant, for the tenant user userID, then
// tells the plugin with OnDisable when it was on. A failed notice is logged
// and the change holds.
func (s *Service) Disable(ctx context.Context, tenantID, plugin, userID string) error {
	tenantID, plugin, err := normalizeTarget(tenantID, plugin)
	if err != nil {
		return err
	}
	unlock := s.hooks.lock(tenantID + "|" + plugin)
	defer unlock()
	changed, err := s.store.Disable(ctx, tenantID, plugin, userID)
	if err != nil {
		return fmt.Errorf("disable plugin: %w", err)
	}
	if changed {
		s.disabled(context.WithoutCancel(ctx), plugin, tenantID)
	}
	return nil
}

// NoticeTenantPurge tells, before a tenant is purged, every plugin it enabled
// once and every platform plugin, once each. A failure is logged and the
// next plugin is told: the purge goes on, and each plugin owns the retention
// of its own data.
func (s *Service) NoticeTenantPurge(ctx context.Context, tenantID string, enabledOnce []string) {
	plugins := slices.Concat(enabledOnce, s.runtime.PlatformPlugins())
	slices.Sort(plugins)
	for _, plugin := range slices.Compact(plugins) {
		if err := s.runtime.OnTenantPurge(ctx, plugin, tenantID); err != nil {
			s.logger.WarnContext(ctx, "plugin tenant purge notice failed", "plugin", plugin, "tenant_id", tenantID, "error", err)
		}
	}
}

// Uninstall runs OnUninstall, then, once it succeeded, forgets everything the
// host keeps for the plugin, so a later install starts with no offer, no
// activation, no grant and no setting. A failed hook changes nothing.
func (s *Service) Uninstall(ctx context.Context, plugin string) error {
	plugin, err := domain.NormalizePluginName(plugin)
	if err != nil {
		return err
	}
	if err := s.runtime.OnUninstall(ctx, plugin); err != nil {
		return fmt.Errorf("%w: %w", domain.ErrHookFailed, err)
	}
	if err := s.store.Forget(ctx, plugin); err != nil {
		return fmt.Errorf("forget plugin: %w", err)
	}
	return nil
}

// disabled tells the plugin it is off for the tenant, unless it is on again:
// the caller holds the hook lock of the pair.
func (s *Service) disabled(ctx context.Context, plugin, tenantID string) {
	enabled, err := s.store.Enabled(ctx, tenantID)
	if err != nil {
		s.logger.WarnContext(ctx, "plugin disable notice skipped", "plugin", plugin, "tenant_id", tenantID, "error", err)
		return
	}
	if slices.Contains(enabled, plugin) {
		return
	}
	if err := s.runtime.OnDisable(ctx, plugin, tenantID); err != nil {
		s.logger.WarnContext(ctx, "plugin disable notice failed", "plugin", plugin, "tenant_id", tenantID, "error", err)
	}
}

func normalizeTarget(tenantID, plugin string) (string, string, error) {
	tenantID, err := domain.NormalizeTenantID(tenantID)
	if err != nil {
		return "", "", err
	}
	plugin, err = domain.NormalizePluginName(plugin)
	if err != nil {
		return "", "", err
	}
	return tenantID, plugin, nil
}

// keyedMutex serializes callers by key and forgets a key nobody holds.
type keyedMutex struct {
	mu   sync.Mutex
	held map[string]*keyLock
}

type keyLock struct {
	sync.Mutex
	users int
}

func (k *keyedMutex) lock(key string) (unlock func()) {
	k.mu.Lock()
	entry := k.held[key]
	if entry == nil {
		entry = &keyLock{}
		k.held[key] = entry
	}
	entry.users++
	k.mu.Unlock()
	entry.Lock()
	return func() {
		entry.Unlock()
		k.mu.Lock()
		if entry.users--; entry.users == 0 {
			delete(k.held, key)
		}
		k.mu.Unlock()
	}
}

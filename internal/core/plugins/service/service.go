// Package service orchestrates the offer and activation of tenant plugins
// with their lifecycle hooks.
package service

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/beewii/console/internal/core/plugins/domain"
	"github.com/beewii/console/internal/core/plugins/port/driven"
)

type Service struct {
	store   driven.Store
	runtime driven.Runtime
	logger  *slog.Logger
}

func New(store driven.Store, runtime driven.Runtime, logger *slog.Logger) *Service {
	return &Service{store: store, runtime: runtime, logger: logger}
}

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
// covers loses its activation, then its plugin is told with OnDisable; a
// failed notice is logged and the withdrawal holds.
func (s *Service) Offer(ctx context.Context, offer domain.Offer) error {
	offer, err := domain.NormalizeOffer(offer)
	if err != nil {
		return err
	}
	revoked, err := s.store.ReplaceOffer(ctx, offer)
	if err != nil {
		return fmt.Errorf("replace plugin offer: %w", err)
	}
	for _, tenantID := range revoked {
		s.disabled(ctx, offer.Plugin, tenantID)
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
// OnEnable runs before the activation commits, while the plugin still sees
// the tenant as off; its failure cancels the activation and is returned
// wrapped in domain.ErrHookFailed. A plugin already enabled is left as it is,
// without calling the hook.
func (s *Service) Enable(ctx context.Context, tenantID, plugin, userID string) error {
	tenantID, plugin, err := normalizeTarget(tenantID, plugin)
	if err != nil {
		return err
	}
	_, err = s.store.Enable(ctx, tenantID, plugin, userID, func(ctx context.Context) error {
		if err := s.runtime.OnEnable(ctx, plugin, tenantID); err != nil {
			return fmt.Errorf("%w: %w", domain.ErrHookFailed, err)
		}
		return nil
	})
	if err != nil {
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
	changed, err := s.store.Disable(ctx, tenantID, plugin, userID)
	if err != nil {
		return fmt.Errorf("disable plugin: %w", err)
	}
	if changed {
		s.disabled(ctx, plugin, tenantID)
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

func (s *Service) disabled(ctx context.Context, plugin, tenantID string) {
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

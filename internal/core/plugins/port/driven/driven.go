// Package driven declares what the plugin offer and activation use cases
// need: their store and the running plugin processes.
package driven

import (
	"context"

	"github.com/beewii/console/internal/core/plugins/domain"
)

// Store keeps offers, activations and their audit.
type Store interface {
	// Offers returns every stored offer, by plugin name.
	Offers(ctx context.Context) ([]domain.Offer, error)
	// ReplaceOffer stores offer when the stored revision, 0 for none, still
	// equals offer.Revision, else returns domain.ErrStale. In the same
	// transaction it removes the activations of the tenants the new offer no
	// longer covers, a tenant pending deletion included, audits each as
	// withdrawn, and returns those tenants.
	ReplaceOffer(ctx context.Context, offer domain.Offer) (revoked []string, err error)
	// OfferedTo lists the plugins offered to tenantID, by name.
	OfferedTo(ctx context.Context, tenantID string) ([]string, error)
	// Enabled lists the plugins tenantID enabled, by name, as committed.
	Enabled(ctx context.Context, tenantID string) ([]string, error)
	// Writable returns domain.ErrNotFound for an unknown tenant and
	// domain.ErrDeleted for a tenant pending deletion, as committed.
	Writable(ctx context.Context, tenantID string) error
	// Enable activates plugin for tenantID and audits it under userID, unless
	// it is already active. It returns whether it activated,
	// domain.ErrNotOffered when the plugin is not offered to the tenant,
	// domain.ErrNotFound for an unknown tenant and domain.ErrDeleted for a
	// tenant pending deletion. It holds the offer of plugin until the commit,
	// so no withdrawal interleaves.
	Enable(ctx context.Context, tenantID, plugin, userID string) (bool, error)
	// Disable removes the activation and audits it under userID, and returns
	// whether there was one; the errors are those of Enable but
	// domain.ErrNotOffered.
	Disable(ctx context.Context, tenantID, plugin, userID string) (bool, error)
	// Forget removes everything the host keeps for plugin: offer,
	// activations and their audit, role grants and settings.
	Forget(ctx context.Context, plugin string) error
}

// Runtime reaches the running plugin processes. Each hook runs under a
// deadline, and an error reports a failure of the plugin or of the call.
type Runtime interface {
	// PlatformPlugins lists the platform plugins the runtime loaded.
	PlatformPlugins() []string
	OnEnable(ctx context.Context, plugin, tenantID string) error
	OnDisable(ctx context.Context, plugin, tenantID string) error
	OnTenantPurge(ctx context.Context, plugin, tenantID string) error
	OnUninstall(ctx context.Context, plugin string) error
}

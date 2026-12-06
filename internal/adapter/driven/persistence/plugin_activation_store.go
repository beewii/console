package persistence

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
)

// PluginActivationStore keeps the offers of tenant plugins, their activation
// per tenant and its audit, which stays out of tenancy_events. An owner act
// takes the lifecycle lock and refuses a tenant pending deletion; a
// withdrawal does not, so it reaches a frozen tenant too. Enable holds the
// offer of its plugin until it commits, so an offer change waits for it, and
// every read sees committed state only, so OnEnable, which runs before the
// commit, still finds the plugin off.
type PluginActivationStore struct {
	pool *pgxpool.Pool
}

func NewPluginActivationStore(pool *pgxpool.Pool) *PluginActivationStore {
	return &PluginActivationStore{pool: pool}
}

func (s *PluginActivationStore) Offers(ctx context.Context) ([]pluginsdomain.Offer, error) {
	rows, err := s.pool.Query(ctx, `SELECT o.plugin_name, o.audience, o.revision,
		COALESCE(array_agg(t.tenant_id::text ORDER BY t.tenant_id) FILTER (WHERE t.tenant_id IS NOT NULL), '{}')
		FROM plugin_offers o LEFT JOIN plugin_offer_tenants t ON t.plugin_name = o.plugin_name
		GROUP BY o.plugin_name ORDER BY o.plugin_name`)
	if err != nil {
		return nil, fmt.Errorf("read plugin offers: %w", err)
	}
	var offers []pluginsdomain.Offer
	var offer pluginsdomain.Offer
	var audience string
	if _, err := pgx.ForEachRow(rows, []any{&offer.Plugin, &audience, &offer.Revision, &offer.Tenants}, func() error {
		offer.Audience = pluginsdomain.Audience(audience)
		if len(offer.Tenants) == 0 {
			offer.Tenants = nil
		}
		offers = append(offers, offer)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read plugin offers: %w", err)
	}
	return offers, nil
}

func (s *PluginActivationStore) ReplaceOffer(ctx context.Context, offer pluginsdomain.Offer) ([]string, error) {
	// Read committed, whatever the connection default: once the offer row an
	// enable holds is free, the withdrawal must see the activation it
	// committed.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin plugin offer: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A withdrawal deletes activations: it waits for a purge in progress,
	// which deletes them too.
	if err := LockLifecycleWrites(ctx, tx); err != nil {
		return nil, fmt.Errorf("replace plugin offer: %w", err)
	}
	tenants := offer.Tenants
	if tenants == nil {
		tenants = []string{}
	}
	rows, err := tx.Query(ctx, `SELECT replace_plugin_offer($1, $2, $3::uuid[], $4)::text`, offer.Plugin, string(offer.Audience), tenants, offer.Revision)
	if err != nil {
		return nil, offerError(err)
	}
	revoked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, offerError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit plugin offer: %w", err)
	}
	return revoked, nil
}

func offerError(err error) error {
	switch {
	case pgCode(err, "P7530"):
		return pluginsdomain.ErrStale
	case isForeignKey(err):
		return fmt.Errorf("replace plugin offer: %w", pluginsdomain.ErrNotFound)
	}
	return fmt.Errorf("replace plugin offer: %w", err)
}

func (s *PluginActivationStore) OfferedTo(ctx context.Context, tenantID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT o.plugin_name FROM plugin_offers o
		WHERE o.audience = 'all' OR (o.audience = 'listed' AND EXISTS (SELECT 1 FROM plugin_offer_tenants t WHERE t.plugin_name = o.plugin_name AND t.tenant_id = $1))
		ORDER BY o.plugin_name`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("read offered plugins: %w", err)
	}
	plugins, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read offered plugins: %w", err)
	}
	return plugins, nil
}

func (s *PluginActivationStore) Enabled(ctx context.Context, tenantID string) ([]string, error) {
	var plugins []string
	err := withTenantReadOnly(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT plugin_name FROM plugin_activations WHERE tenant_id = $1 ORDER BY plugin_name`, tenantID)
		if err != nil {
			return err
		}
		plugins, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("read enabled plugins: %w", err)
	}
	return plugins, nil
}

func (s *PluginActivationStore) Enable(ctx context.Context, tenantID, plugin, userID string, prepare func(context.Context) error) (bool, error) {
	var enabled bool
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		// The lifecycle lock first: a deletion scheduled meanwhile waits for
		// this enable, hook included, or this enable sees it.
		if err := LockLifecycleWrites(ctx, tx); err != nil {
			return err
		}
		if err := checkTenant(ctx, tx, tenantID, true); err != nil {
			return err
		}
		var offered bool
		if err := tx.QueryRow(ctx, `SELECT hold_plugin_offer($1, $2)`, plugin, tenantID).Scan(&offered); err != nil {
			return err
		}
		if !offered {
			return pluginsdomain.ErrNotOffered
		}
		// A concurrent enable of the same plugin waits here for the other to
		// commit, then finds the row and calls no hook.
		tag, err := tx.Exec(ctx, `INSERT INTO plugin_activations (tenant_id, plugin_name) VALUES ($1, $2) ON CONFLICT DO NOTHING`, tenantID, plugin)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO plugin_activation_events (tenant_id, plugin_name, action, actor_user_id) VALUES ($1, $2, 'enabled', NULLIF($3, '')::uuid)`, tenantID, plugin, userID); err != nil {
			return err
		}
		if err := prepare(ctx); err != nil {
			return err
		}
		enabled = true
		return nil
	})
	if err != nil {
		return false, activationError(err)
	}
	return enabled, nil
}

func (s *PluginActivationStore) Disable(ctx context.Context, tenantID, plugin, userID string) (bool, error) {
	var disabled bool
	err := withTenant(ctx, s.pool, tenantID, func(tx pgx.Tx) error {
		if err := LockLifecycleWrites(ctx, tx); err != nil {
			return err
		}
		if err := checkTenant(ctx, tx, tenantID, true); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM plugin_activations WHERE tenant_id = $1 AND plugin_name = $2`, tenantID, plugin)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO plugin_activation_events (tenant_id, plugin_name, action, actor_user_id) VALUES ($1, $2, 'disabled', NULLIF($3, '')::uuid)`, tenantID, plugin, userID); err != nil {
			return err
		}
		disabled = true
		return nil
	})
	if err != nil {
		return false, activationError(err)
	}
	return disabled, nil
}

// activationError maps the tenant errors of checkTenant and of the lifecycle
// to the plugins vocabulary; anything else, such as a failed hook, passes
// unchanged.
func activationError(err error) error {
	switch {
	case errors.Is(err, tenantdomain.ErrNotFound):
		return pluginsdomain.ErrNotFound
	case errors.Is(err, tenantdomain.ErrDeleted):
		return pluginsdomain.ErrDeleted
	}
	return err
}

// Forget removes everything the host keeps for plugin. Only the owner may
// run it.
func (s *PluginActivationStore) Forget(ctx context.Context, plugin string) error {
	if _, err := s.pool.Exec(ctx, `SELECT forget_plugin($1)`, plugin); err != nil {
		return fmt.Errorf("forget plugin: %w", err)
	}
	return nil
}

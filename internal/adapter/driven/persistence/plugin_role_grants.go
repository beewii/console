package persistence

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// PluginRoleGrants persists the roles each plugin permission is granted to,
// such as tenant:owner. Seeding only adds rows, so replicas that run
// different manifests of one plugin never remove each other's grants.
type PluginRoleGrants struct {
	pool *pgxpool.Pool
}

func NewPluginRoleGrants(pool *pgxpool.Pool) *PluginRoleGrants {
	return &PluginRoleGrants{pool: pool}
}

// Seed grants each declared permission key of plugin to its roles in
// defaults, in one statement, keeping every row already stored. Rows go in
// key order, so concurrent seeds of one plugin never wait on each other in a
// cycle.
func (s *PluginRoleGrants) Seed(ctx context.Context, plugin string, defaults map[string][]string) error {
	var permissions, roles []string
	for _, permission := range slices.Sorted(maps.Keys(defaults)) {
		for _, role := range slices.Compact(slices.Sorted(slices.Values(defaults[permission]))) {
			permissions, roles = append(permissions, permission), append(roles, role)
		}
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO plugin_role_grants (plugin_name, permission, role)
		SELECT $1, permission, role FROM unnest($2::text[], $3::text[]) AS wanted(permission, role) ORDER BY permission, role
		ON CONFLICT DO NOTHING`, plugin, permissions, roles); err != nil {
		return fmt.Errorf("seed plugin role grants: %w", err)
	}
	return nil
}

// Granted returns, by permission key of plugin, which of roles it is
// granted to.
func (s *PluginRoleGrants) Granted(ctx context.Context, plugin string, roles []string) (map[string][]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT permission, role FROM plugin_role_grants WHERE plugin_name = $1 AND role = ANY($2) ORDER BY permission, role`, plugin, roles)
	if err != nil {
		return nil, fmt.Errorf("read plugin role grants: %w", err)
	}
	granted := map[string][]string{}
	var permission, role string
	if _, err := pgx.ForEachRow(rows, []any{&permission, &role}, func() error {
		granted[permission] = append(granted[permission], role)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read plugin role grants: %w", err)
	}
	return granted, nil
}

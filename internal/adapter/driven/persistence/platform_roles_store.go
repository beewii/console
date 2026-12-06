package persistence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
)

// customRoleColumns reads a custom role r with its explicit permissions and
// the number of grants holding it.
const customRoleColumns = `r.id, r.name, r.description, r.version, r.created_at, r.updated_at,
	ARRAY(SELECT rp.permission FROM access_role_permissions rp WHERE rp.role_id = r.id),
	(SELECT count(*) FROM platform_role_assignments a WHERE a.custom_role_id = r.id)`

func scanCustomRole(row pgx.Row) (platformdomain.CustomRole, error) {
	var role platformdomain.CustomRole
	var permissions []string
	if err := row.Scan(&role.ID, &role.Name, &role.Description, &role.Version, &role.CreatedAt, &role.UpdatedAt, &permissions, &role.Members); err != nil {
		return platformdomain.CustomRole{}, err
	}
	role.Permissions = catalogOrder(permissions)
	return role, nil
}

// catalogOrder sorts stored keys in catalog order, keys the catalog no
// longer declares last: they grant nothing, but they are still stored.
func catalogOrder(keys []string) []platformdomain.Permission {
	catalog := platformdomain.Permissions()
	rank := func(key string) int {
		if i := slices.Index(catalog, platformdomain.Permission(key)); i >= 0 {
			return i
		}
		return len(catalog)
	}
	slices.SortFunc(keys, func(a, b string) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	})
	permissions := make([]platformdomain.Permission, 0, len(keys))
	for _, key := range keys {
		permissions = append(permissions, platformdomain.Permission(key))
	}
	return permissions
}

func (s *PlatformStore) CustomRoles(ctx context.Context) ([]platformdomain.CustomRole, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+customRoleColumns+` FROM access_roles r WHERE r.scope = 'platform' ORDER BY lower(r.name), r.id`)
	if err != nil {
		return nil, fmt.Errorf("query platform roles: %w", err)
	}
	roles, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (platformdomain.CustomRole, error) { return scanCustomRole(row) })
	if err != nil {
		return nil, fmt.Errorf("read platform roles: %w", err)
	}
	return roles, nil
}

func (s *PlatformStore) CustomRole(ctx context.Context, roleID string) (platformdomain.CustomRole, error) {
	role, err := scanCustomRole(s.pool.QueryRow(ctx, `SELECT `+customRoleColumns+` FROM access_roles r WHERE r.id = $1 AND r.scope = 'platform'`, roleID))
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.CustomRole{}, platformdomain.ErrNotFound
	}
	if err != nil {
		return platformdomain.CustomRole{}, fmt.Errorf("read platform role: %w", err)
	}
	return role, nil
}

func (s *PlatformStore) CreateRole(ctx context.Context, actor platformdomain.Actor, name, description string) (platformdomain.CustomRole, error) {
	var role platformdomain.CustomRole
	err := s.teamAct(ctx, actor, func(tx pgx.Tx, at time.Time) error {
		err := tx.QueryRow(ctx, `
			INSERT INTO access_roles (scope, name, description, created_by, created_at, updated_at) VALUES ('platform', $1, $2, $3, $4, $4)
			RETURNING id, version, created_at, updated_at`, name, description, actor.PrincipalID, at).
			Scan(&role.ID, &role.Version, &role.CreatedAt, &role.UpdatedAt)
		if isUnique(err) {
			return platformdomain.ErrConflict
		}
		if err != nil {
			return fmt.Errorf("create platform role: %w", err)
		}
		role.Name, role.Description = name, description
		return recordRoleEvent(ctx, tx, actor, platformdomain.ActionRoleCreated, role.ID, at)
	})
	if err != nil {
		return platformdomain.CustomRole{}, err
	}
	return role, nil
}

func (s *PlatformStore) UpdateRole(ctx context.Context, actor platformdomain.Actor, roleID string, version int64, name, description string) error {
	return s.teamAct(ctx, actor, func(tx pgx.Tx, at time.Time) error {
		if err := lockRole(ctx, tx, roleID, version); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE access_roles SET name = $2, description = $3, version = version + 1, updated_at = $4
			WHERE id = $1 AND (name, description) IS DISTINCT FROM ($2, $3)`, roleID, name, description, at)
		if isUnique(err) {
			return platformdomain.ErrConflict
		}
		if err != nil {
			return fmt.Errorf("update platform role: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		return recordRoleEvent(ctx, tx, actor, platformdomain.ActionRoleUpdated, roleID, at)
	})
}

func (s *PlatformStore) DeleteRole(ctx context.Context, actor platformdomain.Actor, roleID string, version int64) error {
	return s.teamAct(ctx, actor, func(tx pgx.Tx, at time.Time) error {
		if err := lockRole(ctx, tx, roleID, version); err != nil {
			return err
		}
		// The foreign key restricts the delete as well, but a failed statement
		// would abort the transaction: ask first.
		var used bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM platform_role_assignments WHERE custom_role_id = $1)`, roleID).Scan(&used); err != nil {
			return fmt.Errorf("query platform role grants: %w", err)
		}
		if used {
			return platformdomain.ErrRoleInUse
		}
		if _, err := tx.Exec(ctx, `DELETE FROM access_roles WHERE id = $1`, roleID); pgCode(err, "23503") {
			return platformdomain.ErrRoleInUse
		} else if err != nil {
			return fmt.Errorf("delete platform role: %w", err)
		}
		return recordRoleEvent(ctx, tx, actor, platformdomain.ActionRoleDeleted, roleID, at)
	})
}

func (s *PlatformStore) SetRolePermission(ctx context.Context, actor platformdomain.Actor, roleID string, version int64, permission platformdomain.Permission, granted bool) error {
	return s.teamAct(ctx, actor, func(tx pgx.Tx, at time.Time) error {
		if err := lockRole(ctx, tx, roleID, version); err != nil {
			return err
		}
		statement, action := `DELETE FROM access_role_permissions WHERE role_id = $1 AND permission = $2`, platformdomain.ActionRolePermissionRevoked
		if granted {
			statement, action = `INSERT INTO access_role_permissions (role_id, permission) VALUES ($1, $2) ON CONFLICT DO NOTHING`, platformdomain.ActionRolePermissionGranted
		}
		tag, err := tx.Exec(ctx, statement, roleID, string(permission))
		if err != nil {
			return fmt.Errorf("set platform role permission: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE access_roles SET version = version + 1, updated_at = $2 WHERE id = $1`, roleID, at); err != nil {
			return fmt.Errorf("stamp platform role: %w", err)
		}
		return recordRoleEvent(ctx, tx, actor, action, roleID+":"+string(permission), at)
	})
}

// lockRole locks a custom role's row and requires the version its caller
// checked.
func lockRole(ctx context.Context, tx pgx.Tx, roleID string, version int64) error {
	var current int64
	err := tx.QueryRow(ctx, `SELECT version FROM access_roles WHERE id = $1 AND scope = 'platform' FOR UPDATE`, roleID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return platformdomain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("lock platform role: %w", err)
	}
	if current != version {
		return platformdomain.ErrStale
	}
	return nil
}

// recordRoleEvent writes a platform_role record. Its subject is the role ID,
// or the role ID and a permission key: never a name, which may change.
func recordRoleEvent(ctx context.Context, tx pgx.Tx, actor platformdomain.Actor, action, subject string, at time.Time) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO platform_events (actor_principal_id, action, subject_type, subject_id, occurred_at, request_id)
		VALUES ($1, $2, 'platform_role', $3, $4, COALESCE(NULLIF($5, ''), replace(gen_random_uuid()::text, '-', '')))`,
		actor.PrincipalID, action, subject, at, actor.RequestID); err != nil {
		return fmt.Errorf("record %s: %w", action, err)
	}
	return nil
}

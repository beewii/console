package persistence

import (
	"context"
	"fmt"
	"io"

	"github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/jackc/pgx/v5"
)

// exportFamilies are the seven built-in resource families. All SQL fragments are static
// application literals, never caller input.
var exportFamilies = []struct{ kind, key, representation, from string }{
	{"tenant", `jsonb_build_object('tenant_id',id)`, `jsonb_build_object('slug',slug,'name',name,'status',CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `tenants WHERE id=$1 ORDER BY id`},
	{"tenant_domain", `jsonb_build_object('tenant_id',tenant_id,'hostname',hostname)`, `jsonb_build_object('status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `tenant_domains WHERE tenant_id=$1 ORDER BY hostname COLLATE "C"`},
	{"organization", `jsonb_build_object('tenant_id',tenant_id,'organization_id',id)`, `jsonb_build_object('slug',slug,'name',name,'status',CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `organizations WHERE tenant_id=$1 ORDER BY id`},
	{"member", `jsonb_build_object('tenant_id',tenant_id,'member_id',id)`, `jsonb_build_object('email',email,'tenant_role',tenant_role,'status',CASE WHEN deleted_at IS NOT NULL THEN 'deleted' WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)
 || CASE WHEN display_name='' THEN '{}'::jsonb ELSE jsonb_build_object('display_name',display_name) END
 || CASE WHEN locale='' THEN '{}'::jsonb ELSE jsonb_build_object('locale',locale) END
 || CASE WHEN identity_issuer IS NULL THEN '{}'::jsonb ELSE jsonb_build_object('identity',jsonb_build_object('issuer',identity_issuer,'subject',identity_subject)) END`, `users WHERE tenant_id=$1 ORDER BY id`},
	{"organization_membership", `jsonb_build_object('tenant_id',tenant_id,'organization_id',organization_id,'member_id',user_id)`, `jsonb_build_object('role',role,'status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `organization_memberships WHERE tenant_id=$1 ORDER BY organization_id,user_id`},
	{"team", `jsonb_build_object('tenant_id',tenant_id,'organization_id',organization_id,'team_id',id)`, `jsonb_build_object('slug',slug,'name',name,'status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `teams WHERE tenant_id=$1 ORDER BY organization_id,id`},
	{"team_membership", `jsonb_build_object('tenant_id',tenant_id,'organization_id',organization_id,'team_id',team_id,'member_id',user_id)`, `jsonb_build_object('status',CASE WHEN disabled_at IS NULL THEN 'active' ELSE 'suspended' END)`, `team_memberships WHERE tenant_id=$1 ORDER BY organization_id,team_id,user_id`},
}

// offboardingFamilies are what a purge destroys beyond the resource families: they have
// no PUT or GET representation, so they carry no ETag and only a tenant export has them.
// The export goes to the customer, to whom a platform plugin stays invisible: its acts
// read as the platform operator's.
var offboardingFamilies = []struct{ kind, key, representation, from string }{
	{"tenant_record", `jsonb_build_object('tenant_id',tenant_id)`, `jsonb_strip_nulls(jsonb_build_object('reference',reference,'legal_name',legal_name,'country',country,'registration_number',registration_number,'external_reference',external_reference))`, `tenant_profiles WHERE tenant_id=$1`},
	{"tenant_contact", `jsonb_build_object('tenant_id',tenant_id,'member_id',user_id,'function',function)`, `jsonb_build_object('created_at',created_at)`, `tenant_contacts WHERE tenant_id=$1 ORDER BY user_id,function`},
	{"tenant_event", `jsonb_build_object('tenant_id',tenant_id,'event_id',id)`, `jsonb_strip_nulls(jsonb_build_object('action',action,'subject_type',subject_type,'subject_id',subject_id,'actor_uri',CASE WHEN starts_with(actor_uri,'urn:console:actor:plugin:') THEN 'urn:console:actor:platform' ELSE actor_uri END,'actor_member_id',actor_user_id,'request_id',request_id,'occurred_at',occurred_at))`, `tenancy_events WHERE tenant_id=$1 ORDER BY occurred_at,id`},
}

// exportWriter streams rows of one read-only snapshot as lines and counts them.
type exportWriter struct {
	tx    pgx.Tx
	out   io.Writer
	count int64
}

func (w *exportWriter) rows(ctx context.Context, query string, args ...any) error {
	rows, err := w.tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return err
		}
		if _, err := w.out.Write(append(data, '\n')); err != nil {
			return err
		}
		w.count++
	}
	return rows.Err()
}

// resources writes one tenant's seven families under its row security.
func (w *exportWriter) resources(ctx context.Context, tenantID string) error {
	if _, err := w.tx.Exec(ctx, `SELECT set_config('app.tenant_id',$1,true)`, tenantID); err != nil {
		return err
	}
	for _, resource := range exportFamilies {
		query := `SELECT jsonb_build_object('type','resource','resource_type','` + resource.kind + `','key',` + resource.key + `,'representation',` + resource.representation + `,'etag','W/"u-'||(extract(epoch FROM updated_at)*1000000)::bigint::text||'"') FROM ` + resource.from
		if err := w.rows(ctx, query, tenantID); err != nil {
			return fmt.Errorf("export %s: %w", resource.kind, err)
		}
	}
	return nil
}

// Export writes the seven built-in resource families from one read-only snapshot.
// Tenant IDs are paged in bounded batches; scoped rows use transaction-local RLS.
// The caller captures a feed cursor before this snapshot and secures the output.
func (s *ProvisioningReadStore) Export(ctx context.Context, out io.Writer) (int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, fmt.Errorf("begin export snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	writer := &exportWriter{tx: tx, out: out}
	after := ""
	for {
		rows, err := tx.Query(ctx, `SELECT id::text FROM tenants WHERE id::text>$1 ORDER BY id LIMIT 100`, after)
		if err != nil {
			return 0, fmt.Errorf("list export tenants: %w", err)
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return 0, err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return 0, err
		}
		if len(ids) == 0 {
			break
		}
		for _, id := range ids {
			if err := writer.resources(ctx, id); err != nil {
				return 0, err
			}
		}
		after = ids[len(ids)-1]
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit export snapshot: %w", err)
	}
	return writer.count, nil
}

// ExportTenant writes one tenant's end-of-contract export from one read-only snapshot:
// its seven families, then the record, contacts and journal its purge destroys. The
// tenant comes first, so a reader can tell its status and version from the first line. It
// returns domain.ErrNotFound for an unknown tenant.
func (s *ProvisioningReadStore) ExportTenant(ctx context.Context, tenantID string, out io.Writer) (int64, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, fmt.Errorf("begin tenant export snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenants WHERE id=$1)`, tenantID).Scan(&exists); err != nil {
		return 0, fmt.Errorf("find export tenant: %w", err)
	}
	if !exists {
		return 0, domain.ErrNotFound
	}
	writer := &exportWriter{tx: tx, out: out}
	if err := writer.resources(ctx, tenantID); err != nil {
		return 0, err
	}
	for _, family := range offboardingFamilies {
		query := `SELECT jsonb_build_object('type','record','resource_type','` + family.kind + `','key',` + family.key + `,'representation',` + family.representation + `) FROM ` + family.from
		if err := writer.rows(ctx, query, tenantID); err != nil {
			return 0, fmt.Errorf("export %s: %w", family.kind, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit tenant export snapshot: %w", err)
	}
	return writer.count, nil
}

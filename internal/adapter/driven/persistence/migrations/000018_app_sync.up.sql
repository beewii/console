-- Outbound synchronization of tenants into the applications this console
-- controls out of band. Both tables hold identifiers, times and fixed error
-- codes only, never personal data. They are control-plane bookkeeping read
-- across tenants by the platform page, like tenants and tenant_domains, so
-- they carry no row-level security.
CREATE TABLE app_sync_cursors (
    app_id     text PRIMARY KEY CHECK (app_id ~ '^[a-z][a-z0-9]{0,15}$'),
    position   bigint NOT NULL CHECK (position >= 0),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE app_tenant_sync (
    app_id       text NOT NULL CHECK (app_id ~ '^[a-z][a-z0-9]{0,15}$'),
    -- A purged tenant takes its sync records with it.
    tenant_id    uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    attempted_at timestamptz NOT NULL,
    synced_at    timestamptz,
    error_code   text CHECK (error_code ~ '^[a-z0-9_]{1,64}$'),
    -- Every application hostname ever sent for the tenant, so that a slug
    -- change can suspend the previous ones: the contract has no domain list.
    hostnames    text[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (app_id, tenant_id)
);
CREATE INDEX app_tenant_sync_tenant_idx ON app_tenant_sync (tenant_id);

REVOKE ALL ON app_sync_cursors, app_tenant_sync FROM PUBLIC, console_app, console_provisioner, console_webhook;
GRANT SELECT, INSERT, UPDATE ON app_sync_cursors, app_tenant_sync TO console_provisioner;
GRANT SELECT ON app_tenant_sync TO console_app;

-- Revocation is a suspension sent to each application. Once a tenant,
-- organization or member is purged, nothing remains to send, so the purge
-- waits until every application that ever received the tenant has been
-- reconciled from a snapshot read after the deletion. The syncer inserts its
-- row under the shared lifecycle lock before its first remote write, so a row
-- exists, with synced_at NULL, whenever an application may hold the tenant. An application removed
-- from CONSOLE_APPS keeps blocking until an operator deletes its rows here.
-- A later product migration replacing this hook must keep this guard.
CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
    IF EXISTS(SELECT 1 FROM public.app_tenant_sync s JOIN public.resource_deletions d
        ON d.resource_type=kind AND d.tenant_id=scope AND d.resource_id=target
        WHERE s.tenant_id=scope AND (s.synced_at IS NULL OR s.synced_at <= d.deleted_at)) THEN
        RAISE EXCEPTION 'applications have not received the suspension yet' USING ERRCODE='P7520';
    END IF;
END $$;
REVOKE ALL ON FUNCTION purge_product_resources(text,uuid,uuid) FROM PUBLIC;

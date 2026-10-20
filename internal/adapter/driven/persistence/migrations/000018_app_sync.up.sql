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
    -- Every application hostname the syncer was about to send for the
    -- tenant, recorded before the write so none is ever missed, so that a slug
    -- change can suspend the previous ones: the contract has no domain list.
    hostnames    text[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (app_id, tenant_id)
);
CREATE INDEX app_tenant_sync_tenant_idx ON app_tenant_sync (tenant_id);

-- Tenants that have ever had a console hostname, recorded when the hostname
-- is created, whatever the syncs saw. A tenant whose console hostnames are all
-- deleted gets its application hosts suspended: a deleted domain leaves no
-- status to tell a suspended one from an active one. Holds identifiers only.
CREATE TABLE tenant_domain_history (
    tenant_id uuid PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE
);
INSERT INTO tenant_domain_history (tenant_id) SELECT DISTINCT tenant_id FROM tenant_domains;
CREATE FUNCTION record_tenant_domain_history() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    INSERT INTO public.tenant_domain_history (tenant_id) VALUES (NEW.tenant_id) ON CONFLICT DO NOTHING;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION record_tenant_domain_history() FROM PUBLIC;
CREATE TRIGGER record_tenant_domain_history AFTER INSERT ON tenant_domains FOR EACH ROW EXECUTE FUNCTION record_tenant_domain_history();

REVOKE ALL ON tenant_domain_history FROM PUBLIC, console_app, console_provisioner, console_webhook;
GRANT SELECT ON tenant_domain_history TO console_provisioner;

REVOKE ALL ON app_sync_cursors, app_tenant_sync FROM PUBLIC, console_app, console_provisioner, console_webhook;
GRANT SELECT, INSERT, UPDATE ON app_sync_cursors, app_tenant_sync TO console_provisioner;
GRANT SELECT ON app_tenant_sync TO console_app;

-- Revocation is a suspension sent to each application. Once a tenant,
-- organization or member is purged, nothing remains to send, so the purge
-- waits until every application that ever received the tenant has been
-- reconciled from a snapshot read after the deletion. The syncer inserts its
-- row under the shared lifecycle lock before reading the snapshot, so a row
-- exists, with synced_at NULL, whenever an application may hold the tenant.
-- An application removed from CONSOLE_APPS keeps blocking until an operator
-- deletes its rows here; the worker warns about it at startup.
CREATE FUNCTION purge_awaits_app_sync(kind text, scope uuid, target uuid) RETURNS boolean
LANGUAGE sql STABLE SET search_path=pg_catalog AS $$
    SELECT EXISTS(SELECT 1 FROM public.app_tenant_sync s JOIN public.resource_deletions d
        ON d.resource_type=kind AND d.tenant_id=scope AND d.resource_id=target
        WHERE s.tenant_id=scope AND (s.synced_at IS NULL OR s.synced_at <= d.deleted_at))
$$;
REVOKE ALL ON FUNCTION purge_awaits_app_sync(text,uuid,uuid) FROM PUBLIC;

-- The hook rechecks inside the purge transaction, which the selection below
-- cannot. A later product migration replacing this hook must keep this guard.
CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
    IF public.purge_awaits_app_sync(kind,scope,target) THEN
        RAISE EXCEPTION 'applications have not received the suspension yet' USING ERRCODE='P7520';
    END IF;
END $$;
REVOKE ALL ON FUNCTION purge_product_resources(text,uuid,uuid) FROM PUBLIC;

-- Purges waiting for a sync are left out of the batch, so they can never fill
-- it and starve purges that are ready.
CREATE OR REPLACE FUNCTION pending_resource_purges() RETURNS TABLE(resource_type text,tenant_id uuid,resource_id uuid)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT d.resource_type,d.tenant_id,d.resource_id FROM public.resource_deletions d
    WHERE d.confirmed_at IS NOT NULL AND d.purge_after<=clock_timestamp()
    AND (d.resource_type='tenant' OR NOT EXISTS(SELECT 1 FROM public.tenants t WHERE t.id=d.tenant_id AND t.deleted_at IS NOT NULL))
    AND NOT public.purge_awaits_app_sync(d.resource_type,d.tenant_id,d.resource_id)
    ORDER BY d.purge_after,d.tenant_id,d.resource_type,d.resource_id LIMIT 100
$$;
REVOKE ALL ON FUNCTION pending_resource_purges() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION pending_resource_purges() TO console_webhook;

-- Counts the due purges left waiting, for the purge worker's log.
CREATE FUNCTION deferred_resource_purges() RETURNS bigint
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT count(*) FROM public.resource_deletions d
    WHERE d.confirmed_at IS NOT NULL AND d.purge_after<=clock_timestamp()
    AND public.purge_awaits_app_sync(d.resource_type,d.tenant_id,d.resource_id)
$$;
REVOKE ALL ON FUNCTION deferred_resource_purges() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION deferred_resource_purges() TO console_webhook;

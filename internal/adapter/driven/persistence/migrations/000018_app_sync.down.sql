-- Rolling back removes the purge guard, so it refuses while any due or
-- pending deletion still waits for an application to receive its suspension.
-- Sync those tenants, or delete the rows of applications no longer declared,
-- first. Then it restores the original purge selection and empty hook, and
-- drops only synchronization bookkeeping; the next worker start with
-- applications declared runs a full pass again.
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM resource_deletions d WHERE purge_awaits_app_sync(d.resource_type,d.tenant_id,d.resource_id)) THEN
        RAISE EXCEPTION 'applications have not received every pending suspension; sync them before rolling back 000018';
    END IF;
END $$;

CREATE OR REPLACE FUNCTION pending_resource_purges() RETURNS TABLE(resource_type text,tenant_id uuid,resource_id uuid)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT d.resource_type,d.tenant_id,d.resource_id FROM public.resource_deletions d
    WHERE d.confirmed_at IS NOT NULL AND d.purge_after<=clock_timestamp()
    AND (d.resource_type='tenant' OR NOT EXISTS(SELECT 1 FROM public.tenants t WHERE t.id=d.tenant_id AND t.deleted_at IS NOT NULL))
    ORDER BY d.purge_after,d.tenant_id,d.resource_type,d.resource_id LIMIT 100
$$;
REVOKE ALL ON FUNCTION pending_resource_purges() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION pending_resource_purges() TO console_webhook;

CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$ BEGIN RETURN; END $$;
REVOKE ALL ON FUNCTION purge_product_resources(text,uuid,uuid) FROM PUBLIC;
DROP FUNCTION deferred_resource_purges();
DROP FUNCTION purge_awaits_app_sync(text,uuid,uuid);
DROP TRIGGER record_tenant_domain_history ON tenant_domains;
DROP FUNCTION record_tenant_domain_history();
DROP TABLE tenant_domain_history;
DROP TABLE app_tenant_sync;
DROP TABLE app_sync_cursors;

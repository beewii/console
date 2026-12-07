-- A binary of this version calls the functions removed below, so stop the servers before
-- rolling back. Platform journal records of plugins lose their actor and read as
-- unattributed; the tenant journal keeps it.
DROP FUNCTION record_plugin_tenancy_event(uuid, text, text, text, text, text);
DROP FUNCTION plugin_cancel_tenant_deletion(uuid, text, text);
DROP FUNCTION plugin_schedule_tenant_deletion(uuid, text, text, bigint);
DROP FUNCTION plugin_actor(text);

-- Restored as migration 000027 created it.
CREATE OR REPLACE FUNCTION platform_cancel_tenant_deletion(scope uuid, request text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(1935761755,2);
    PERFORM set_config('app.tenant_id', scope::text, true);
    DELETE FROM public.resource_deletions WHERE resource_type='tenant' AND tenant_id=scope AND resource_id=scope;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    UPDATE public.tenants SET deleted_at=NULL, updated_at=clock_timestamp() WHERE id=scope;
    INSERT INTO public.tenancy_events (tenant_id, actor_uri, request_id, action, subject_type, subject_id)
    VALUES (scope, 'urn:console:actor:platform', COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')), 'tenant.updated', 'tenant', scope::text);
    RETURN true;
END $$;
DROP FUNCTION cancel_resource_deletion(text, uuid, uuid, text, text);

ALTER TABLE platform_events DROP COLUMN actor_uri;

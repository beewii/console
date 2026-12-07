-- A platform plugin runs the tenancy commands it declares under its own actor,
-- urn:console:actor:plugin:<name>, which no principal stands behind. The
-- platform journal names it in actor_uri, and the tenant journal in its own
-- actor_uri. console_app still writes the tenant journal only through the
-- functions below, which fix the URI from a validated plugin name.
ALTER TABLE platform_events
    ADD COLUMN actor_uri text,
    ADD CONSTRAINT platform_events_actor_uri_check CHECK (actor_uri IS NULL OR (
        actor_principal_id IS NULL AND length(actor_uri) <= 88
        AND actor_uri ~ '^urn:console:actor:plugin:[a-z](-?[a-z0-9])*$'));

-- cancel_resource_deletion is the counterpart of schedule_resource_deletion:
-- it takes the deletion of a tenant back until the purge, under the actor it
-- is given. The tenant stays suspended, a confirmed export goes with the
-- deletion, and the new updated_at keeps an older export from confirming a
-- later deletion. tenant.updated makes applications read the tenant again.
-- Organizations and members have no cancellation yet.
CREATE FUNCTION cancel_resource_deletion(kind text, scope uuid, target uuid, actor text, request text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    IF kind IS DISTINCT FROM 'tenant' OR target IS DISTINCT FROM scope OR actor IS NULL OR length(actor) NOT BETWEEN 1 AND 2048
       OR request IS NULL OR request !~ '^[0-9a-f]{32}$' THEN RAISE EXCEPTION 'invalid deletion cancellation' USING ERRCODE='22023'; END IF;
    PERFORM pg_advisory_xact_lock(1935761755,2);
    PERFORM set_config('app.tenant_id', scope::text, true);
    DELETE FROM public.resource_deletions WHERE resource_type=kind AND tenant_id=scope AND resource_id=target;
    IF NOT FOUND THEN
        RETURN false;
    END IF;
    UPDATE public.tenants SET deleted_at=NULL, updated_at=clock_timestamp() WHERE id=scope;
    INSERT INTO public.tenancy_events (tenant_id, actor_uri, request_id, action, subject_type, subject_id)
    VALUES (scope, actor, request, 'tenant.updated', 'tenant', scope::text);
    RETURN true;
END $$;
REVOKE ALL ON FUNCTION cancel_resource_deletion(text, uuid, uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION cancel_resource_deletion(text, uuid, uuid, text, text) TO console_provisioner;

CREATE OR REPLACE FUNCTION platform_cancel_tenant_deletion(scope uuid, request text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    RETURN public.cancel_resource_deletion('tenant', scope, scope, 'urn:console:actor:platform',
        COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')));
END $$;

-- plugin_actor returns the URI of a plugin name, or refuses a name that is not
-- one, so console_app writes no other URI through the functions below.
CREATE FUNCTION plugin_actor(plugin text) RETURNS text
LANGUAGE plpgsql IMMUTABLE SET search_path=pg_catalog AS $$
BEGIN
    IF plugin IS NULL OR length(plugin) > 63 OR plugin !~ '^[a-z](-?[a-z0-9])*$' THEN
        RAISE EXCEPTION 'invalid plugin name' USING ERRCODE='22023';
    END IF;
    RETURN 'urn:console:actor:plugin:' || plugin;
END $$;
REVOKE ALL ON FUNCTION plugin_actor(text) FROM PUBLIC;

CREATE FUNCTION plugin_schedule_tenant_deletion(scope uuid, plugin text, request text, retention_seconds bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE actor text := public.plugin_actor(plugin);
BEGIN
    PERFORM pg_advisory_xact_lock(1935761755,2);
    IF EXISTS(SELECT 1 FROM public.resource_deletions WHERE resource_type='tenant' AND tenant_id=scope AND resource_id=scope) THEN
        RETURN false;
    END IF;
    PERFORM public.schedule_resource_deletion('tenant', scope, scope, actor,
        COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')), retention_seconds);
    RETURN true;
END $$;
REVOKE ALL ON FUNCTION plugin_schedule_tenant_deletion(uuid, text, text, bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION plugin_schedule_tenant_deletion(uuid, text, text, bigint) TO console_app;

CREATE FUNCTION plugin_cancel_tenant_deletion(scope uuid, plugin text, request text) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    RETURN public.cancel_resource_deletion('tenant', scope, scope, public.plugin_actor(plugin),
        COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')));
END $$;
REVOKE ALL ON FUNCTION plugin_cancel_tenant_deletion(uuid, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION plugin_cancel_tenant_deletion(uuid, text, text) TO console_app;

-- The tenant journal of a tenant a plugin creates names the plugin, as
-- record_platform_tenancy_event names the platform, for the facts of the
-- creation only and in the caller's tenant transaction.
CREATE FUNCTION record_plugin_tenancy_event(scope uuid, plugin text, event_action text, event_subject text, subject_key text, request text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    IF current_setting('app.tenant_id', true) IS DISTINCT FROM scope::text THEN
        RAISE EXCEPTION 'plugin tenancy event outside its tenant scope' USING ERRCODE = '42501';
    END IF;
    IF (event_action, event_subject) NOT IN (VALUES
        ('account.created', 'account'),
        ('organization.created', 'organization'),
        ('organization_membership.granted', 'organization_membership')
    ) THEN
        RAISE EXCEPTION 'plugin tenancy event not allowed' USING ERRCODE = '22023';
    END IF;
    INSERT INTO public.tenancy_events (tenant_id, actor_uri, request_id, action, subject_type, subject_id)
    VALUES (scope, public.plugin_actor(plugin), COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')), event_action, event_subject, subject_key);
END $$;
REVOKE ALL ON FUNCTION record_plugin_tenancy_event(uuid, text, text, text, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION record_plugin_tenancy_event(uuid, text, text, text, text, text) TO console_app;

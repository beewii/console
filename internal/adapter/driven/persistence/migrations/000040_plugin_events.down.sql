-- Event cursors and failures are lost: a plugin starts again at the end of the
-- feed once this migration is applied again.
CREATE OR REPLACE FUNCTION forget_plugin(plugin text) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE scope uuid; previous_scope text:=current_setting('app.tenant_id', true);
BEGIN
    DELETE FROM public.plugin_offers WHERE plugin_name=plugin;
    DELETE FROM public.plugin_activations WHERE plugin_name=plugin;
    DELETE FROM public.plugin_activation_events WHERE plugin_name=plugin;
    DELETE FROM public.plugin_role_grants WHERE plugin_name=plugin;
    DELETE FROM public.plugin_instance_configs WHERE plugin_name=plugin;
    DELETE FROM public.plugin_instance_secrets WHERE plugin_name=plugin;
    -- The tenant settings keep their tenant row security.
    FOR scope IN SELECT id FROM public.tenants LOOP
        PERFORM set_config('app.tenant_id', scope::text, true);
        DELETE FROM public.plugin_configs WHERE tenant_id=scope AND plugin_name=plugin;
        DELETE FROM public.plugin_secrets WHERE tenant_id=scope AND plugin_name=plugin;
    END LOOP;
    PERFORM set_config('app.tenant_id', COALESCE(previous_scope, ''), true);
END $$;
REVOKE ALL ON FUNCTION forget_plugin(text) FROM PUBLIC;

DROP FUNCTION plugin_event_page(bigint, text[], integer);
DROP FUNCTION plugin_event_bounds();
REVOKE EXECUTE ON FUNCTION refresh_change_horizon() FROM console_app;
DROP TABLE plugin_event_failures;
DROP TABLE plugin_event_cursors;

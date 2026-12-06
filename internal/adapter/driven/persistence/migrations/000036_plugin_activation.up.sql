-- The platform offers each tenant plugin to no tenant, to all, or to a listed
-- set, and each tenant owner enables the plugins offered to the tenant. Every
-- tenant plugin starts off. The activation audit lives here, apart from
-- tenancy_events and platform_events.
CREATE TABLE plugin_offers (
    plugin_name text PRIMARY KEY CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    audience    text NOT NULL CHECK (audience IN ('none', 'all', 'listed')),
    -- Grows by one with every change, so an editor acts on what they saw. A
    -- withdrawn offer keeps its row, so its revision never comes back.
    revision    bigint NOT NULL CHECK (revision > 0),
    updated_at  timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE plugin_offer_tenants (
    plugin_name text NOT NULL REFERENCES plugin_offers (plugin_name) ON DELETE CASCADE,
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    PRIMARY KEY (plugin_name, tenant_id)
);
CREATE INDEX plugin_offer_tenants_tenant ON plugin_offer_tenants (tenant_id);

CREATE TABLE plugin_activations (
    tenant_id   uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_name text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    enabled_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, plugin_name)
);
CREATE INDEX plugin_activations_plugin ON plugin_activations (plugin_name);

-- Who turned a plugin on or off for a tenant: one of its users, or the
-- platform for a withdrawal. A member purge erases the user, not the record.
-- The enabled records tell the purge notice which plugins a tenant enabled
-- once; the tenant purge removes them all.
CREATE TABLE plugin_activation_events (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant_id     uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_name   text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    action        text NOT NULL CHECK (action IN ('enabled', 'disabled', 'withdrawn')),
    actor_user_id uuid,
    actor_uri     text CHECK (actor_uri = 'urn:console:actor:platform'),
    occurred_at   timestamptz NOT NULL DEFAULT now(),
    CHECK (actor_user_id IS NULL OR actor_uri IS NULL),
    FOREIGN KEY (tenant_id, actor_user_id) REFERENCES users (tenant_id, id) ON DELETE SET NULL (actor_user_id)
);
CREATE INDEX plugin_activation_events_tenant ON plugin_activation_events (tenant_id, plugin_name);

ALTER TABLE plugin_activations ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_activations FORCE ROW LEVEL SECURITY;
ALTER TABLE plugin_activation_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE plugin_activation_events FORCE ROW LEVEL SECURITY;
CREATE POLICY plugin_activations_tenant_policy ON plugin_activations
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
CREATE POLICY plugin_activation_events_tenant_policy ON plugin_activation_events
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);
-- The owner-run functions below act on every tenant: a withdrawal, the purge
-- notice, the views of the activated tenants and the uninstall.
CREATE POLICY plugin_activations_owner ON plugin_activations TO console USING (true) WITH CHECK (true);
CREATE POLICY plugin_activation_events_owner ON plugin_activation_events TO console USING (true) WITH CHECK (true);

REVOKE ALL ON plugin_offers, plugin_offer_tenants, plugin_activations, plugin_activation_events FROM PUBLIC;
GRANT SELECT ON plugin_offers, plugin_offer_tenants TO console_app;
GRANT SELECT, INSERT, DELETE ON plugin_activations TO console_app;
GRANT INSERT ON plugin_activation_events TO console_app;

-- Pending deletion of the tenant freezes its activations against a new
-- enable. A removal stays allowed: the owner's disable is refused by the
-- application under the lifecycle lock, and a platform withdrawal reaches a
-- frozen tenant too.
CREATE FUNCTION protect_deleted_plugin_activation() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
    IF current_user <> 'console' THEN
        PERFORM public.require_live_resource('tenant', NEW.tenant_id, NEW.tenant_id);
    END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION protect_deleted_plugin_activation() FROM PUBLIC;
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR UPDATE ON plugin_activations FOR EACH ROW EXECUTE FUNCTION protect_deleted_plugin_activation();

-- Whether plugin is offered to scope, holding the offer until the end of the
-- transaction: an enable keeps it across OnEnable, so a concurrent offer
-- change waits for the commit and then withdraws what it no longer covers.
CREATE FUNCTION hold_plugin_offer(plugin text, scope uuid) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE offered text;
BEGIN
    SELECT o.audience INTO offered FROM public.plugin_offers o WHERE o.plugin_name=plugin FOR SHARE;
    RETURN COALESCE(offered='all' OR (offered='listed' AND EXISTS(
        SELECT 1 FROM public.plugin_offer_tenants t WHERE t.plugin_name=plugin AND t.tenant_id=scope)), false);
END $$;
REVOKE ALL ON FUNCTION hold_plugin_offer(text, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hold_plugin_offer(text, uuid) TO console_app;

-- Replaces the offer of plugin when its revision, 0 for none, is still
-- expected, else raises P7530. The activations the new offer no longer covers
-- go in the same transaction, each audited as withdrawn, and the function
-- returns their tenants. An unknown listed tenant violates the foreign key.
CREATE FUNCTION replace_plugin_offer(plugin text, wanted text, listed uuid[], expected bigint) RETURNS SETOF uuid
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE stored bigint; scope uuid;
BEGIN
    SELECT o.revision INTO stored FROM public.plugin_offers o WHERE o.plugin_name=plugin FOR UPDATE;
    IF COALESCE(stored, 0) <> expected THEN
        RAISE EXCEPTION 'plugin offer changed' USING ERRCODE='P7530';
    END IF;
    IF stored IS NULL THEN
        -- Two first offers: the later one waits for the earlier and finds it.
        INSERT INTO public.plugin_offers (plugin_name, audience, revision) VALUES (plugin, wanted, 1) ON CONFLICT DO NOTHING;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'plugin offer changed' USING ERRCODE='P7530';
        END IF;
    ELSE
        UPDATE public.plugin_offers SET audience=wanted, revision=revision+1, updated_at=clock_timestamp() WHERE plugin_name=plugin;
    END IF;
    DELETE FROM public.plugin_offer_tenants WHERE plugin_name=plugin;
    IF wanted='listed' THEN
        INSERT INTO public.plugin_offer_tenants (plugin_name, tenant_id) SELECT plugin, t FROM unnest(listed) AS t;
    END IF;
    FOR scope IN
        DELETE FROM public.plugin_activations a
        WHERE a.plugin_name=plugin AND NOT (wanted='all' OR (wanted='listed' AND a.tenant_id=ANY(listed)))
        RETURNING a.tenant_id
    LOOP
        INSERT INTO public.plugin_activation_events (tenant_id, plugin_name, action, actor_uri)
        VALUES (scope, plugin, 'withdrawn', 'urn:console:actor:platform');
        RETURN NEXT scope;
    END LOOP;
END $$;
REVOKE ALL ON FUNCTION replace_plugin_offer(text, text, uuid[], bigint) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION replace_plugin_offer(text, text, uuid[], bigint) TO console_app;

-- The tenants that enabled the plugin of the calling role, console_plugin_<name>,
-- for the read views of that plugin; any other role gets none.
CREATE FUNCTION plugin_activated_tenants() RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT a.tenant_id FROM public.plugin_activations a
    WHERE starts_with(session_user::text, 'console_plugin_') AND a.plugin_name=substr(session_user::text, 16)
$$;
REVOKE ALL ON FUNCTION plugin_activated_tenants() FROM PUBLIC;

-- The plugins scope enabled once, for the notice before its purge, or NULL
-- when the purge of scope is not due: the purge worker holds the lifecycle
-- lock from this check to purge_resource, so a cancelled deletion is never
-- announced.
CREATE FUNCTION tenant_purge_plugins(scope uuid) RETURNS text[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT CASE WHEN EXISTS(
            SELECT 1 FROM public.resource_deletions d
            WHERE d.resource_type='tenant' AND d.tenant_id=scope AND d.resource_id=scope
              AND d.confirmed_at IS NOT NULL AND d.purge_after<=clock_timestamp())
        AND NOT public.purge_awaits_app_sync('tenant', scope, scope)
    THEN ARRAY(SELECT DISTINCT e.plugin_name FROM public.plugin_activation_events e
               WHERE e.tenant_id=scope AND e.action='enabled' ORDER BY e.plugin_name)
    END
$$;
REVOKE ALL ON FUNCTION tenant_purge_plugins(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION tenant_purge_plugins(uuid) TO console_webhook;

-- Removes everything the host keeps for an uninstalled plugin. The operator
-- runs it as the owner, after the plugin's OnUninstall succeeded.
CREATE FUNCTION forget_plugin(plugin text) RETURNS void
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

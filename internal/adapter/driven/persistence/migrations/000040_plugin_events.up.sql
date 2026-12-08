-- The server delivers the change feed to the plugins that subscribe to it,
-- one cursor per plugin. The issue planned this as 000035, a number taken
-- since; it follows 000039.
--
-- A cursor is the last sequence settled for a plugin, delivered or given up,
-- and the failed attempts of the event after it. Only the server process that
-- holds the session lock of the plugin writes it, on the connection holding
-- that lock. A failure records an event, or history, the plugin never got:
-- identifiers, a type and a closed reason, never an error text.
CREATE TABLE plugin_event_cursors (
    plugin_name     text PRIMARY KEY CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    sequence        bigint NOT NULL CHECK (sequence >= 0),
    attempts        integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz,
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CHECK ((attempts = 0) = (next_attempt_at IS NULL))
);

CREATE TABLE plugin_event_failures (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    plugin_name text NOT NULL CHECK (plugin_name ~ '^[a-z][a-z0-9-]{0,62}$'),
    sequence    bigint NOT NULL CHECK (sequence >= 0),
    event_id    uuid,
    event_type  text CHECK (length(event_type) <= 200),
    attempts    integer NOT NULL CHECK (attempts >= 0),
    reason      text NOT NULL CHECK (reason IN ('failed', 'timeout', 'unavailable', 'expired')),
    failed_at   timestamptz NOT NULL DEFAULT now(),
    CHECK ((reason = 'expired') = (event_id IS NULL AND event_type IS NULL))
);
CREATE INDEX plugin_event_failures_plugin ON plugin_event_failures (plugin_name, id DESC);

REVOKE ALL ON plugin_event_cursors, plugin_event_failures FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON plugin_event_cursors TO console_app;
GRANT SELECT, INSERT, DELETE ON plugin_event_failures TO console_app;

-- The data plane still reads no publication table. The server reads the feed
-- through the two functions below only, as identifiers and statuses, never a
-- request ID, after refreshing the horizon in its own short transaction. Call
-- both in one repeatable-read transaction, so the bounds and the rows come
-- from one snapshot while retention prunes.
GRANT EXECUTE ON FUNCTION refresh_change_horizon() TO console_app;

CREATE FUNCTION plugin_event_bounds(OUT horizon bigint, OUT retention_floor bigint)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT s.horizon, s.retention_floor FROM public.change_publication_state s WHERE s.singleton
$$;
REVOKE ALL ON FUNCTION plugin_event_bounds() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION plugin_event_bounds() TO console_app;

CREATE FUNCTION plugin_event_page(after bigint, types text[], page_size integer)
RETURNS TABLE (sequence bigint, id uuid, tenant_id uuid, event_type text, resource_type text, resource_key jsonb, etag text, occurred_at timestamptz)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog AS $$
    SELECT p.sequence, p.id, p.tenant_id, p.event_type, p.resource_type, p.resource_key, p.etag, p.occurred_at
    FROM public.change_publication p
    WHERE p.sequence > after
      AND p.sequence <= (SELECT s.horizon FROM public.change_publication_state s WHERE s.singleton)
      AND p.event_type = ANY(types)
    ORDER BY p.sequence
    LIMIT LEAST(GREATEST(page_size, 0), 1000)
$$;
REVOKE ALL ON FUNCTION plugin_event_page(bigint, text[], integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION plugin_event_page(bigint, text[], integer) TO console_app;

-- The uninstall forgets the event cursor and failures of the plugin too.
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
    DELETE FROM public.plugin_event_cursors WHERE plugin_name=plugin;
    DELETE FROM public.plugin_event_failures WHERE plugin_name=plugin;
    -- The tenant settings keep their tenant row security.
    FOR scope IN SELECT id FROM public.tenants LOOP
        PERFORM set_config('app.tenant_id', scope::text, true);
        DELETE FROM public.plugin_configs WHERE tenant_id=scope AND plugin_name=plugin;
        DELETE FROM public.plugin_secrets WHERE tenant_id=scope AND plugin_name=plugin;
    END LOOP;
    PERFORM set_config('app.tenant_id', COALESCE(previous_scope, ''), true);
END $$;
REVOKE ALL ON FUNCTION forget_plugin(text) FROM PUBLIC;

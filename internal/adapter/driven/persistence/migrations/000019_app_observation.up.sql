-- Observation of the applications' event feeds. Each application has its own
-- opaque cursor. Per tenant the console keeps only the last event's type and
-- time, never its key, ETag or any content, and the console times it was
-- observed and last saw a change it did not make. Like the sync bookkeeping of
-- 000018, these tables hold identifiers, times and event types only, are read
-- across tenants by the platform page, and carry no row-level security.
CREATE TABLE app_event_cursors (
    app_id     text PRIMARY KEY CHECK (app_id ~ '^[a-z][a-z0-9]{0,15}$'),
    cursor     text NOT NULL CHECK (length(cursor) BETWEEN 1 AND 2048 AND cursor ~ '^[!-~]+$'),
    updated_at timestamptz NOT NULL DEFAULT now(),
    -- Every event the application had published by this database time has
    -- been read: it is the time taken before the request of a page that
    -- caught up with the feed.
    observed_until timestamptz,
    -- When observation last restarted at the end of the feed: the events
    -- before it were never read, so only syncs completed after it can count
    -- as observed.
    restarted_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE app_tenant_observation (
    app_id          text NOT NULL CHECK (app_id ~ '^[a-z][a-z0-9]{0,15}$'),
    -- A purged tenant takes its observations with it.
    tenant_id       uuid NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    last_event_type text NOT NULL CHECK (last_event_type ~ '^[a-z][a-z0-9_]{0,63}(\.[a-z0-9_]{1,63}){1,4}$'),
    last_event_at   timestamptz NOT NULL,
    observed_at     timestamptz NOT NULL,
    external_at     timestamptz,
    PRIMARY KEY (app_id, tenant_id)
);
CREATE INDEX app_tenant_observation_tenant_idx ON app_tenant_observation (tenant_id);

-- When the last successful sync finished, in database time: the snapshot time
-- of 000018 precedes the writes, so readiness waits for an observation horizon
-- past this instead. Rows from before this migration have none until their
-- next sync.
ALTER TABLE app_tenant_sync ADD COLUMN completed_at timestamptz;

REVOKE ALL ON app_event_cursors, app_tenant_observation FROM PUBLIC, console_app, console_provisioner, console_webhook;
GRANT SELECT, INSERT, UPDATE ON app_event_cursors, app_tenant_observation TO console_provisioner;
-- The platform page reads how far each observer has read, never the opaque
-- cursor itself.
GRANT SELECT ON app_tenant_observation TO console_app;
GRANT SELECT (app_id, observed_until, restarted_at) ON app_event_cursors TO console_app;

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
    PRIMARY KEY (app_id, tenant_id)
);
CREATE INDEX app_tenant_sync_tenant_idx ON app_tenant_sync (tenant_id);

REVOKE ALL ON app_sync_cursors, app_tenant_sync FROM PUBLIC, console_app, console_provisioner, console_webhook;
GRANT SELECT, INSERT, UPDATE ON app_sync_cursors, app_tenant_sync TO console_provisioner;
GRANT SELECT ON app_tenant_sync TO console_app;

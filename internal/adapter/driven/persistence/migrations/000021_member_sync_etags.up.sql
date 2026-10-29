-- The ETag each application returned for the console's last successful PUT of
-- a member, or read back from it while equal to the console's desired
-- representation. A member event carrying this ETag is the console's own
-- write. Like the other sync bookkeeping, it holds identifiers and opaque
-- versions only, is read by the worker across tenants, and carries no
-- row-level security. A purged member or tenant takes its rows with it.
CREATE TABLE app_member_sync (
    app_id     text NOT NULL CHECK (app_id ~ '^[a-z][a-z0-9]{0,15}$'),
    tenant_id  uuid NOT NULL,
    member_id  uuid NOT NULL,
    etag       text NOT NULL CHECK (length(etag) BETWEEN 1 AND 256 AND etag ~ '^[!-~]+$'),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (app_id, tenant_id, member_id),
    FOREIGN KEY (tenant_id, member_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX app_member_sync_member_idx ON app_member_sync (tenant_id, member_id);

REVOKE ALL ON app_member_sync FROM PUBLIC, console_app, console_provisioner, console_webhook;
GRANT SELECT, INSERT, UPDATE, DELETE ON app_member_sync TO console_provisioner;

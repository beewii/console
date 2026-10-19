-- Drops only synchronization bookkeeping; the next worker start with
-- applications declared runs a full pass again.
DROP TABLE app_tenant_sync;
DROP TABLE app_sync_cursors;

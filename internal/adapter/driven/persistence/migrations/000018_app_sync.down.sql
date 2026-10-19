-- Restores the empty purge hook, then drops only synchronization bookkeeping;
-- the next worker start with applications declared runs a full pass again.
CREATE OR REPLACE FUNCTION purge_product_resources(kind text, scope uuid, target uuid) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$ BEGIN RETURN; END $$;
REVOKE ALL ON FUNCTION purge_product_resources(text,uuid,uuid) FROM PUBLIC;
DROP TABLE app_tenant_sync;
DROP TABLE app_sync_cursors;

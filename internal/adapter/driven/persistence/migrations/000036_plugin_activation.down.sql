-- Lock first: a check without the lock could miss a row a writer is about
-- to commit, which DROP TABLE would then discard. The activations and their
-- audit cannot be restored, and the purge worker reads the audit to know
-- which plugins to tell: refuse while any row remains. The migration owner
-- is NOBYPASSRLS; let it see every tenant's rows for the check.
LOCK TABLE plugin_offers, plugin_offer_tenants, plugin_activations, plugin_activation_events IN ACCESS EXCLUSIVE MODE;
ALTER TABLE plugin_activations NO FORCE ROW LEVEL SECURITY;
ALTER TABLE plugin_activation_events NO FORCE ROW LEVEL SECURITY;
DO $$ BEGIN IF EXISTS(SELECT 1 FROM plugin_offers) OR EXISTS(SELECT 1 FROM plugin_offer_tenants) OR EXISTS(SELECT 1 FROM plugin_activations) OR EXISTS(SELECT 1 FROM plugin_activation_events) THEN RAISE EXCEPTION 'plugin offers or activations exist; migration 000036 cannot be rolled back without a forward fix'; END IF; END $$;
DROP FUNCTION forget_plugin(text);
DROP FUNCTION tenant_purge_plugins(uuid);
DROP FUNCTION plugin_activated_tenants();
DROP FUNCTION replace_plugin_offer(text, text, uuid[], bigint);
DROP FUNCTION hold_plugin_offer(text, uuid);
DROP TABLE plugin_activation_events;
DROP TABLE plugin_activations;
DROP FUNCTION protect_deleted_plugin_activation();
DROP TABLE plugin_offer_tenants;
DROP TABLE plugin_offers;

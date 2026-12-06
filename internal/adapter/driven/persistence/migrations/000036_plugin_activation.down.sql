-- Dropping the activations turns every tenant plugin off, the state every
-- tenant starts in; the offers and the audit go with them.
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

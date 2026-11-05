-- Audit rows written by this version stay: they hold identifiers only and an
-- older binary shows an unknown platform action by its name. Stop the servers
-- before rolling back, since a running binary still calls these functions.
DROP TRIGGER publish_platform_event ON platform_events;
CREATE TRIGGER publish_platform_event AFTER INSERT ON platform_events
    FOR EACH ROW EXECUTE FUNCTION publish_change_event();
DROP FUNCTION record_platform_account_update(uuid, uuid, text);
DROP FUNCTION tenant_owner_signal(uuid);

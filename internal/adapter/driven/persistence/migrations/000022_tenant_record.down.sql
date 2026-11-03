-- Destroys every tenant record, reference included: applying this migration again
-- assigns new references. Audit rows written by this version stay: they hold identifiers only and an older binary shows an unknown
-- action by its name. Stop the servers before rolling back, since a running
-- binary still calls these functions.
DROP TRIGGER publish_platform_event ON platform_events;
CREATE TRIGGER publish_platform_event AFTER INSERT ON platform_events
    FOR EACH ROW EXECUTE FUNCTION publish_change_event();
DROP TRIGGER publish_tenancy_event ON tenancy_events;
CREATE TRIGGER publish_tenancy_event AFTER INSERT ON tenancy_events
    FOR EACH ROW EXECUTE FUNCTION publish_change_event();
DROP FUNCTION record_platform_tenancy_event(uuid, text, text, text, text);
DROP FUNCTION tenant_follow_up(uuid);
DROP TRIGGER create_tenant_profile ON tenants;
DROP FUNCTION create_tenant_profile();
DROP TABLE tenant_profiles;
DROP FUNCTION next_tenant_reference(timestamptz);
DROP SEQUENCE tenant_reference_sequence;

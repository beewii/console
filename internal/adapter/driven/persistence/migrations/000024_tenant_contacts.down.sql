-- Destroys every designation and pending notice. Audit rows written by this version
-- stay: they hold identifiers only and an older binary shows an unknown action by
-- its name. Stop the servers before rolling back.
CREATE OR REPLACE FUNCTION record_platform_tenancy_event(scope uuid, event_action text, event_subject text, subject_key text, request text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    IF current_setting('app.tenant_id', true) IS DISTINCT FROM scope::text THEN
        RAISE EXCEPTION 'platform tenancy event outside its tenant scope' USING ERRCODE = '42501';
    END IF;
    IF (event_action, event_subject) NOT IN (VALUES
        ('account.created', 'account'),
        ('organization.created', 'organization'),
        ('organization_membership.granted', 'organization_membership'),
        ('tenant.updated', 'tenant'),
        ('tenant.record_updated', 'tenant')
    ) THEN
        RAISE EXCEPTION 'platform tenancy event not allowed' USING ERRCODE = '22023';
    END IF;
    INSERT INTO public.tenancy_events (tenant_id, actor_uri, request_id, action, subject_type, subject_id)
    VALUES (scope, 'urn:console:actor:platform', COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')), event_action, event_subject, subject_key);
END $$;
DROP TRIGGER publish_tenancy_event ON tenancy_events;
CREATE TRIGGER publish_tenancy_event AFTER INSERT ON tenancy_events
    FOR EACH ROW WHEN (NEW.action <> 'tenant.record_updated')
    EXECUTE FUNCTION publish_change_event();
DELETE FROM access_email_outbox WHERE message_type = 'tenant_notice.send.v1';
ALTER TABLE access_email_outbox DROP CONSTRAINT access_email_outbox_message_type_check;
ALTER TABLE access_email_outbox ADD CONSTRAINT access_email_outbox_message_type_check
    CHECK (message_type = 'access_email.send.v1');
DROP TABLE tenant_contacts;
DROP FUNCTION protect_deleted_contact();

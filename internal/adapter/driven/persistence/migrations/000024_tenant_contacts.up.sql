-- A contact is an account the customer or the operator designated, under one or
-- more functions. Every owner is a contact without a row here. An account is a
-- member of the tenant whichever applies, so the designation adds nothing to what
-- applications receive and is never published. The foreign key removes the
-- designation with its account, so purges need no change.
CREATE TABLE tenant_contacts (
    tenant_id  uuid NOT NULL,
    user_id    uuid NOT NULL,
    function   text NOT NULL CHECK (function IN ('administrative', 'technical', 'security', 'privacy')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, user_id, function),
    FOREIGN KEY (tenant_id, user_id) REFERENCES users (tenant_id, id) ON DELETE CASCADE
);

ALTER TABLE tenant_contacts ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_contacts FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_contacts_tenant_policy ON tenant_contacts
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON tenant_contacts FROM PUBLIC;
GRANT SELECT, INSERT, DELETE ON tenant_contacts TO console_app;

-- Pending deletion of the tenant or the member freezes a designation. Owner-run
-- lifecycle functions and cascades bypass this guard.
CREATE FUNCTION protect_deleted_contact() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE item record;
BEGIN
    IF TG_OP='DELETE' THEN item:=OLD; ELSE item:=NEW; END IF;
    IF current_user <> 'console' THEN
        PERFORM public.require_live_resource('member',item.tenant_id,item.user_id);
    END IF;
    RETURN item;
END $$;
REVOKE ALL ON FUNCTION protect_deleted_contact() FROM PUBLIC;
CREATE TRIGGER protect_deleted_resource BEFORE INSERT OR DELETE ON tenant_contacts
    FOR EACH ROW EXECUTE FUNCTION protect_deleted_contact();

-- A notice tells a tenant's owners that the operator acted, and nothing else: its
-- body has no detail, and the journal holds the facts.
ALTER TABLE access_email_outbox DROP CONSTRAINT access_email_outbox_message_type_check;
ALTER TABLE access_email_outbox ADD CONSTRAINT access_email_outbox_message_type_check
    CHECK (message_type IN ('access_email.send.v1', 'tenant_notice.send.v1'));

-- A designation is the console's own business, so it stays out of publication.
DROP TRIGGER publish_tenancy_event ON tenancy_events;
CREATE TRIGGER publish_tenancy_event AFTER INSERT ON tenancy_events
    FOR EACH ROW WHEN (NEW.action NOT IN ('tenant.record_updated', 'account.contact_designated', 'account.contact_updated', 'account.contact_withdrawn'))
    EXECUTE FUNCTION publish_change_event();

CREATE OR REPLACE FUNCTION record_platform_tenancy_event(scope uuid, event_action text, event_subject text, subject_key text, request text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
    IF current_setting('app.tenant_id', true) IS DISTINCT FROM scope::text THEN
        RAISE EXCEPTION 'platform tenancy event outside its tenant scope' USING ERRCODE = '42501';
    END IF;
    IF (event_action, event_subject) NOT IN (VALUES
        ('account.created', 'account'),
        ('account.updated', 'account'),
        ('account.status_changed', 'account'),
        ('account.tenant_role_changed', 'account'),
        ('account.contact_designated', 'account'),
        ('account.contact_updated', 'account'),
        ('account.contact_withdrawn', 'account'),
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

-- Destroys every tenant record, reference included: applying this migration again
-- assigns new references. Audit rows written by this version stay: they hold
-- identifiers only and an older binary shows an unknown action by its name. Stop
-- the servers before rolling back, since a running binary still calls these
-- functions.
DROP TRIGGER publish_platform_event ON platform_events;
CREATE TRIGGER publish_platform_event AFTER INSERT ON platform_events
    FOR EACH ROW WHEN (NEW.action <> 'tenant.owner_corrected')
    EXECUTE FUNCTION publish_change_event();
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

-- Restored as migration 000022 created them.
-- What the administrator shell may know about a tenant's owners: a state, never
-- an identity or a count. A sign-in decides it, because the access email's
-- outbox row is deleted after CONSOLE_ACCESS_EMAIL_RETENTION and cannot prove
-- anything later. users is under forced row security, so the function scopes
-- itself to one tenant rather than reading across tenants.
CREATE FUNCTION tenant_owner_signal(scope uuid, OUT owner_state text, OUT initial_email_status text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE previous_scope text := current_setting('app.tenant_id', true);
BEGIN
    PERFORM set_config('app.tenant_id', scope::text, true);
    SELECT CASE
            WHEN NOT COALESCE(bool_or(tenant_role = 'owner' AND disabled_at IS NULL AND deleted_at IS NULL), false) THEN 'no_active_owner'
            WHEN bool_or(tenant_role = 'owner' AND disabled_at IS NULL AND deleted_at IS NULL AND first_login_at IS NOT NULL) THEN 'active'
            ELSE 'never_signed_in'
        END
    INTO owner_state
    FROM public.users WHERE tenant_id = scope;
    -- The first account is the owner the platform created the tenant with.
    SELECT COALESCE(q.status, 'not_queued')
    INTO initial_email_status
    FROM public.users u
    LEFT JOIN public.access_email_outbox q
        ON q.tenant_id = u.tenant_id AND q.user_id = u.id AND q.message_type = 'access_email.send.v1'
    WHERE u.tenant_id = scope
    ORDER BY u.created_at, u.id LIMIT 1;
    initial_email_status := COALESCE(initial_email_status, 'not_queued');
    PERFORM set_config('app.tenant_id', COALESCE(previous_scope, ''), true);
END $$;
REVOKE ALL ON FUNCTION tenant_owner_signal(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION tenant_owner_signal(uuid) TO console_app;

-- A correction from the administrator shell enters the tenant's journal under
-- one fixed URI, without the administrator's identity. console_app has no grant
-- on actor_uri, so this function is the only URI it can write. The row policy
-- still binds the row to the caller's tenant transaction.
CREATE FUNCTION record_platform_account_update(scope uuid, account uuid, request text) RETURNS void
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
    INSERT INTO public.tenancy_events (tenant_id, actor_uri, request_id, action, subject_type, subject_id)
    VALUES (scope, 'urn:console:actor:platform', COALESCE(NULLIF(request, ''), replace(gen_random_uuid()::text, '-', '')), 'account.updated', 'account', account::text)
$$;
REVOKE ALL ON FUNCTION record_platform_account_update(uuid, uuid, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION record_platform_account_update(uuid, uuid, text) TO console_app;

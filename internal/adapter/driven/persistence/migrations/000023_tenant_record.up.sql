-- The record replaces the blind correction of the first owner of 000022, whose
-- functions go first. Rows it wrote in platform_events stay as audit history.
DROP FUNCTION record_platform_account_update(uuid, uuid, text);
DROP FUNCTION tenant_owner_signal(uuid);

-- A tenant's record: what the console keeps about a customer. It is separate
-- from tenants so that editing it does not move tenants.updated_at, the source
-- of the ETag sent to applications. Only the name, which lives in tenants, ever
-- reaches an application. console_app has no write grant on reference, which
-- makes the generated reference immutable.
CREATE SEQUENCE tenant_reference_sequence;

CREATE TABLE tenant_profiles (
    tenant_id           uuid PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    reference           text NOT NULL UNIQUE CHECK (reference ~ '^BW-[0-9]{4}-[0-9]{5,}$'),
    legal_name          text CHECK (octet_length(legal_name) BETWEEN 1 AND 200),
    country             text CHECK (country ~ '^[A-Z]{2}$'),
    registration_number text CHECK (octet_length(registration_number) BETWEEN 1 AND 64),
    external_reference  text CHECK (octet_length(external_reference) BETWEEN 1 AND 64),
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);

-- The sequence is global and never restarts, so the year only says when the
-- tenant was created. lpad alone would truncate a sixth digit.
CREATE FUNCTION next_tenant_reference(created timestamptz) RETURNS text
LANGUAGE sql SET search_path=pg_catalog AS $$
    SELECT 'BW-' || to_char(created AT TIME ZONE 'UTC', 'YYYY') || '-'
        || lpad(n::text, GREATEST(5, length(n::text)), '0')
    FROM (SELECT nextval('public.tenant_reference_sequence') AS n) s
$$;
REVOKE ALL ON FUNCTION next_tenant_reference(timestamptz) FROM PUBLIC;

-- Row security starts after the backfill, because a restricted migration owner
-- could not write another tenant's row under a forced policy.
INSERT INTO tenant_profiles (tenant_id, reference)
SELECT id, next_tenant_reference(created_at)
FROM (SELECT id, created_at FROM tenants ORDER BY created_at, id) t;

ALTER TABLE tenant_profiles ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_profiles FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_profiles_tenant_policy ON tenant_profiles
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid);

REVOKE ALL ON tenant_profiles, tenant_reference_sequence FROM PUBLIC;
GRANT SELECT ON tenant_profiles TO console_app;
GRANT UPDATE (legal_name, country, registration_number, external_reference, updated_at)
    ON tenant_profiles TO console_app;

-- Every tenant has a record, whichever path created it, mTLS included. The
-- function scopes itself to the new tenant and leaves the caller's scope as found.
CREATE FUNCTION create_tenant_profile() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE previous_scope text := current_setting('app.tenant_id', true);
BEGIN
    PERFORM set_config('app.tenant_id', NEW.id::text, true);
    INSERT INTO public.tenant_profiles (tenant_id, reference)
    VALUES (NEW.id, public.next_tenant_reference(NEW.created_at));
    PERFORM set_config('app.tenant_id', COALESCE(previous_scope, ''), true);
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION create_tenant_profile() FROM PUBLIC;
CREATE TRIGGER create_tenant_profile AFTER INSERT ON tenants
    FOR EACH ROW EXECUTE FUNCTION create_tenant_profile();

-- What the administrator shell shows of every tenant at once: its reference and
-- the state of its owners, never an identity or a count. A sign-in decides the
-- owner state, because the access email's outbox row is deleted after
-- CONSOLE_ACCESS_EMAIL_RETENTION. The email state is the best one among active
-- owners, so one owner's failure does not hide that another's email is on its
-- way. users is under forced row security, so the function scopes itself to one
-- tenant rather than reading across tenants.
CREATE FUNCTION tenant_follow_up(scope uuid, OUT reference text, OUT owner_state text, OUT owner_email_status text)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE previous_scope text := current_setting('app.tenant_id', true);
BEGIN
    PERFORM set_config('app.tenant_id', scope::text, true);
    SELECT p.reference INTO reference FROM public.tenant_profiles p WHERE p.tenant_id = scope;
    SELECT CASE
            WHEN NOT COALESCE(bool_or(u.tenant_role = 'owner' AND u.disabled_at IS NULL AND u.deleted_at IS NULL), false) THEN 'no_active_owner'
            WHEN bool_or(u.tenant_role = 'owner' AND u.disabled_at IS NULL AND u.deleted_at IS NULL AND u.first_login_at IS NOT NULL) THEN 'active'
            ELSE 'never_signed_in'
        END
    INTO owner_state
    FROM public.users u WHERE u.tenant_id = scope;
    SELECT q.status
    INTO owner_email_status
    FROM public.users u
    JOIN public.access_email_outbox q
        ON q.tenant_id = u.tenant_id AND q.user_id = u.id AND q.message_type = 'access_email.send.v1'
    WHERE u.tenant_id = scope AND u.tenant_role = 'owner' AND u.disabled_at IS NULL AND u.deleted_at IS NULL
    ORDER BY CASE q.status WHEN 'sent' THEN 0 WHEN 'processing' THEN 1 WHEN 'pending' THEN 2 ELSE 3 END
    LIMIT 1;
    reference := COALESCE(reference, '');
    owner_email_status := COALESCE(owner_email_status, 'not_queued');
    PERFORM set_config('app.tenant_id', COALESCE(previous_scope, ''), true);
END $$;
REVOKE ALL ON FUNCTION tenant_follow_up(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION tenant_follow_up(uuid) TO console_app;

-- An act of the administrator shell enters the tenant's journal under one fixed
-- URI, without the administrator's identity. console_app has no grant on
-- actor_uri, so this function is the only URI it can write, and only for the
-- listed acts. It runs in the caller's tenant transaction rather than choosing
-- a scope, so it refuses a call made for another tenant whatever the owner's
-- row security attributes.
CREATE FUNCTION record_platform_tenancy_event(scope uuid, event_action text, event_subject text, subject_key text, request text) RETURNS void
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
REVOKE ALL ON FUNCTION record_platform_tenancy_event(uuid, text, text, text, text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION record_platform_tenancy_event(uuid, text, text, text, text) TO console_app;

-- A record edit is the console's own business, so it reaches no application. A
-- rename from either shell is published once, by the tenant journal row, which
-- leaves the platform audit row as an audit record only.
DROP TRIGGER publish_tenancy_event ON tenancy_events;
CREATE TRIGGER publish_tenancy_event AFTER INSERT ON tenancy_events
    FOR EACH ROW WHEN (NEW.action <> 'tenant.record_updated')
    EXECUTE FUNCTION publish_change_event();
DROP TRIGGER publish_platform_event ON platform_events;
CREATE TRIGGER publish_platform_event AFTER INSERT ON platform_events
    FOR EACH ROW WHEN (NEW.action IN ('tenant.created', 'tenant.status_changed', 'tenant_domain.created', 'tenant_domain.status_changed'))
    EXECUTE FUNCTION publish_change_event();

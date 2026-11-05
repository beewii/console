-- How a tenant is adopted, in counts: the operator is a processor for members who are
-- not contacts, so it reads how many and never who. Dropping and recreating the function
-- in this transaction leaves the existing columns in place for a running binary. It
-- still scopes itself to one tenant, so it needs no exception under a restricted owner.
DROP FUNCTION tenant_follow_up(uuid);
CREATE FUNCTION tenant_follow_up(scope uuid,
    OUT reference text, OUT owner_state text, OUT owner_email_status text,
    OUT active_users integer, OUT suspended_users integer, OUT never_signed_in_users integer,
    OUT organization_count integer, OUT last_sign_in_at timestamptz)
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE previous_scope text := current_setting('app.tenant_id', true);
BEGIN
    PERFORM set_config('app.tenant_id', scope::text, true);
    SELECT p.reference INTO reference FROM public.tenant_profiles p WHERE p.tenant_id = scope;
    SELECT CASE
            WHEN NOT COALESCE(bool_or(u.tenant_role = 'owner' AND u.disabled_at IS NULL AND u.deleted_at IS NULL), false) THEN 'no_active_owner'
            WHEN bool_or(u.tenant_role = 'owner' AND u.disabled_at IS NULL AND u.deleted_at IS NULL AND u.first_login_at IS NOT NULL) THEN 'active'
            ELSE 'never_signed_in'
        END,
        count(*) FILTER (WHERE u.disabled_at IS NULL AND u.deleted_at IS NULL),
        count(*) FILTER (WHERE u.disabled_at IS NOT NULL AND u.deleted_at IS NULL),
        count(*) FILTER (WHERE u.disabled_at IS NULL AND u.deleted_at IS NULL AND u.first_login_at IS NULL),
        max(u.last_login_at) FILTER (WHERE u.deleted_at IS NULL)
    INTO owner_state, active_users, suspended_users, never_signed_in_users, last_sign_in_at
    FROM public.users u WHERE u.tenant_id = scope;
    SELECT count(*) INTO organization_count FROM public.organizations o WHERE o.tenant_id = scope AND o.deleted_at IS NULL;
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

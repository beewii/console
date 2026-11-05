-- Restored as migration 000023 created it. A binary of this version reads the columns
-- removed here, so stop the servers before rolling back.
DROP FUNCTION tenant_follow_up(uuid);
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

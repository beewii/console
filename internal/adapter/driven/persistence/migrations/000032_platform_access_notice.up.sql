-- The platform access notice tells a person that the team gave them a console
-- grant. It is addressed to a principal, not to a tenant account: its row
-- carries principal_id only, and the tenant messages keep tenant_id and
-- user_id only. The recipient is still resolved at claim time.
ALTER TABLE access_email_outbox
    ADD COLUMN principal_id uuid REFERENCES principals (id) ON DELETE CASCADE,
    ALTER COLUMN tenant_id DROP NOT NULL,
    ALTER COLUMN user_id DROP NOT NULL;

ALTER TABLE access_email_outbox DROP CONSTRAINT access_email_outbox_message_type_check;
ALTER TABLE access_email_outbox ADD CONSTRAINT access_email_outbox_message_type_check
    CHECK (message_type IN ('access_email.send.v1', 'tenant_notice.send.v1', 'platform_access.send.v1'));
ALTER TABLE access_email_outbox ADD CONSTRAINT access_email_outbox_shape_check CHECK (
    CASE message_type
        WHEN 'platform_access.send.v1' THEN principal_id IS NOT NULL AND tenant_id IS NULL AND user_id IS NULL
        ELSE principal_id IS NULL AND tenant_id IS NOT NULL AND user_id IS NOT NULL
    END
);

-- One notice per principal, which a new first console grant queues again.
CREATE UNIQUE INDEX access_email_outbox_principal_idx
    ON access_email_outbox (message_type, principal_id) WHERE principal_id IS NOT NULL;

-- A fold deletes the pending principal, and with it its notice: the survivor
-- is queued one in its place.
CREATE OR REPLACE FUNCTION fold_pending_principal(pending uuid, survivor uuid)
RETURNS void
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
BEGIN
    IF pending = survivor THEN
        RAISE EXCEPTION 'a principal cannot fold into itself';
    END IF;
    PERFORM 1 FROM public.principals WHERE id IN (pending, survivor) ORDER BY id FOR UPDATE;
    IF EXISTS (SELECT 1 FROM public.external_identities WHERE principal_id = pending)
       OR EXISTS (SELECT 1 FROM public.users WHERE principal_id = pending) THEN
        RAISE EXCEPTION 'principal % is not pending', pending USING ERRCODE = 'P0002';
    END IF;
    IF EXISTS (SELECT 1 FROM public.platform_role_assignments WHERE principal_id = pending AND source = 'console')
       AND EXISTS (SELECT 1 FROM public.platform_role_assignments WHERE principal_id = survivor AND source = 'console') THEN
        RAISE EXCEPTION 'both principals hold a console grant' USING ERRCODE = 'P0002';
    END IF;
    INSERT INTO public.platform_role_assignments (principal_id, source, builtin_role, granted_by, granted_at)
    SELECT survivor, source, builtin_role, granted_by, granted_at
    FROM public.platform_role_assignments WHERE principal_id = pending
    ON CONFLICT (principal_id, source) DO NOTHING;
    -- The notice the pending principal is still owed goes to the survivor, which
    -- takes its console grant at the same verified address: the sign-in that
    -- folds may still be refused, on a tenant host without an account.
    IF EXISTS (SELECT 1 FROM public.access_email_outbox
               WHERE message_type = 'platform_access.send.v1' AND principal_id = pending
                 AND status IN ('pending', 'processing'))
       AND EXISTS (SELECT 1 FROM public.platform_role_assignments WHERE principal_id = pending AND source = 'console') THEN
        INSERT INTO public.access_email_outbox (message_type, principal_id)
        VALUES ('platform_access.send.v1', survivor)
        ON CONFLICT (message_type, principal_id) WHERE principal_id IS NOT NULL DO UPDATE SET
            id = gen_random_uuid(), status = 'pending', attempts = 0, available_at = now(),
            lease_expires_at = NULL, last_error_code = NULL, sent_at = NULL, updated_at = now()
        WHERE public.access_email_outbox.status NOT IN ('pending', 'processing');
    END IF;
    DELETE FROM public.principals WHERE id = pending;
END
$$;

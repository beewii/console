-- Custom roles cannot become built-in ones: their grants would be lost. The
-- table locks wait for a role being created and keep new ones out until the
-- table is dropped. They are taken together, grants first, as a team act
-- reads them, so that neither waits for the other in turn.
LOCK TABLE platform_role_assignments, access_roles IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM access_roles) THEN
        RAISE EXCEPTION 'custom platform roles exist: delete them on the platform roles page before migrating down';
    END IF;
END
$$;

-- The fold copies built-in grants only again.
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
    -- The notice of the pending principal's console grant moves to the
    -- survivor with the grant, at the same verified address: the sign-in that
    -- folds may still be refused, on a tenant host without an account. The row
    -- keeps its id, status, attempts and lease, whatever its status, so a worker
    -- already sending it completes it, and one already sent is not sent again.
    -- The survivor holds no console grant, so its own row is of an earlier,
    -- revoked grant, already out of the queue: it gives way.
    IF EXISTS (SELECT 1 FROM public.access_email_outbox
               WHERE message_type = 'platform_access.send.v1' AND principal_id = pending)
       AND EXISTS (SELECT 1 FROM public.platform_role_assignments WHERE principal_id = pending AND source = 'console') THEN
        DELETE FROM public.access_email_outbox
        WHERE message_type = 'platform_access.send.v1' AND principal_id = survivor;
        UPDATE public.access_email_outbox SET principal_id = survivor, updated_at = now()
        WHERE message_type = 'platform_access.send.v1' AND principal_id = pending;
    END IF;
    DELETE FROM public.principals WHERE id = pending;
END
$$;

-- No grant holds a custom role: every role is gone, and a grant restricts it.
DROP INDEX platform_role_assignments_custom_role_idx;
ALTER TABLE platform_role_assignments
    DROP CONSTRAINT platform_role_assignments_custom_console,
    DROP CONSTRAINT platform_role_assignments_one_role,
    DROP COLUMN custom_role_id,
    ALTER COLUMN builtin_role SET NOT NULL;

DROP TABLE access_role_permissions;
DROP TABLE access_roles;

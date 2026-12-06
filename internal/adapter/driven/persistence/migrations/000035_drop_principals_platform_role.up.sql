-- platform_role_assignments becomes the only store of platform roles. A
-- replica of an earlier release still writes principals.platform_role and
-- fails once it is gone: see docs/operations/upgrading.md. The orphan purge
-- loses its guard on the column first, since a plpgsql body is only checked
-- when it runs; its two statements and their locking stay as they were.
CREATE OR REPLACE FUNCTION delete_orphan_principals(older_than timestamptz)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    candidates uuid[];
    removed bigint;
BEGIN
    SELECT coalesce(array_agg(c.id), '{}') INTO candidates FROM (
        SELECT p.id FROM public.principals p
        WHERE p.updated_at < older_than
          AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id)
          AND NOT EXISTS (SELECT 1 FROM public.platform_role_assignments a WHERE a.principal_id = p.id)
        FOR UPDATE OF p SKIP LOCKED
    ) c;
    DELETE FROM public.principals p
    WHERE p.id = ANY (candidates)
      AND p.updated_at < older_than
      AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id)
      AND NOT EXISTS (SELECT 1 FROM public.platform_role_assignments a WHERE a.principal_id = p.id);
    GET DIAGNOSTICS removed = ROW_COUNT;
    RETURN removed;
END
$$;

ALTER TABLE principals DROP COLUMN platform_role;

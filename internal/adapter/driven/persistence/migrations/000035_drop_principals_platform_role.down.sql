-- The column comes back as the admin:platform copy of the assignments of
-- every source; operators and custom roles stay NULL, and the assignments
-- themselves are kept.
ALTER TABLE principals ADD COLUMN platform_role text
    CONSTRAINT principals_platform_role_check CHECK (platform_role IS NULL OR platform_role = 'admin:platform');

UPDATE principals p SET platform_role = 'admin:platform'
WHERE EXISTS (SELECT 1 FROM platform_role_assignments a WHERE a.principal_id = p.id AND a.builtin_role = 'admin:platform');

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
        WHERE p.platform_role IS NULL
          AND p.updated_at < older_than
          AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id)
          AND NOT EXISTS (SELECT 1 FROM public.platform_role_assignments a WHERE a.principal_id = p.id)
        FOR UPDATE OF p SKIP LOCKED
    ) c;
    DELETE FROM public.principals p
    WHERE p.id = ANY (candidates)
      AND p.platform_role IS NULL
      AND p.updated_at < older_than
      AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id)
      AND NOT EXISTS (SELECT 1 FROM public.platform_role_assignments a WHERE a.principal_id = p.id);
    GET DIAGNOSTICS removed = ROW_COUNT;
    RETURN removed;
END
$$;

-- Sources and operator roles are lost: a principal keeps admin:platform in
-- principals.platform_role when any of its rows granted it.
DROP FUNCTION fold_pending_principal(uuid, uuid);

CREATE OR REPLACE FUNCTION delete_orphan_principals(older_than timestamptz)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog
AS $$
DECLARE
    removed bigint;
BEGIN
    DELETE FROM public.principals p
    WHERE p.platform_role IS NULL
      AND p.updated_at < older_than
      AND NOT EXISTS (SELECT 1 FROM public.users u WHERE u.principal_id = p.id);
    GET DIAGNOSTICS removed = ROW_COUNT;
    RETURN removed;
END
$$;

UPDATE principals p SET platform_role = 'admin:platform'
WHERE p.platform_role IS NULL
  AND EXISTS (SELECT 1 FROM platform_role_assignments a WHERE a.principal_id = p.id AND a.builtin_role = 'admin:platform');

DROP TABLE platform_role_assignments;

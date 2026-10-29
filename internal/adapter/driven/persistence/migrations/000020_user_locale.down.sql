-- Drops every stored language choice; browsers keep their console_locale
-- cookie.
DROP FUNCTION resolve_active_principal_account(uuid, uuid);
CREATE FUNCTION resolve_active_principal_account(
    requested_principal_id uuid,
    requested_tenant_id uuid
)
RETURNS TABLE (tenant_id uuid, user_id uuid, email text, display_name text, tenant_role text)
LANGUAGE sql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
    SELECT u.tenant_id, u.id, u.email, COALESCE(u.display_name, ''), u.tenant_role
    FROM public.users u
    JOIN public.tenants t ON t.id = u.tenant_id
    WHERE u.principal_id = requested_principal_id
      AND u.tenant_id = requested_tenant_id
      AND u.disabled_at IS NULL
      AND t.disabled_at IS NULL
$$;
ALTER FUNCTION resolve_active_principal_account(uuid, uuid) OWNER TO console;
REVOKE ALL ON FUNCTION resolve_active_principal_account(uuid, uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION resolve_active_principal_account(uuid, uuid) TO console_app;

ALTER TABLE users DROP COLUMN locale;

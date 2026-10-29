-- The person's preferred interface language, per tenant account. Empty means
-- no choice. The check mirrors the App Covenant draft.3 canonical tag: 2-3
-- lowercase letters, an optional 4-letter script with only its first letter
-- uppercase, an optional 2-letter uppercase or 3-digit region, at most 12
-- bytes. A valid tag the console does not offer is kept as it is.
ALTER TABLE users ADD COLUMN locale text NOT NULL DEFAULT ''
    CONSTRAINT users_locale_check CHECK (
        octet_length(locale) <= 12
        AND locale ~ '^([a-z]{2,3}(-[A-Z][a-z]{3})?(-([A-Z]{2}|[0-9]{3}))?)?$');

-- The signed-in account carries its locale, so the console renders in it.
DROP FUNCTION resolve_active_principal_account(uuid, uuid);
CREATE FUNCTION resolve_active_principal_account(
    requested_principal_id uuid,
    requested_tenant_id uuid
)
RETURNS TABLE (tenant_id uuid, user_id uuid, email text, display_name text, tenant_role text, locale text)
LANGUAGE sql
SECURITY DEFINER
STABLE
SET search_path = pg_catalog
AS $$
    SELECT u.tenant_id, u.id, u.email, COALESCE(u.display_name, ''), u.tenant_role, u.locale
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

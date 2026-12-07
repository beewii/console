-- The read contract of plugins: views of the core in plugin_api_v1, whose
-- columns are frozen. An incompatible change goes to plugin_api_v2. No view
-- exposes an email, display name, locale or contact.
--
-- Each plugin logs in as its own role console_plugin_<name>, a member of
-- console_plugin for a tenant plugin or console_plugin_platform for a
-- platform plugin. The operator creates both groups, and each plugin role
-- with its schema plugin_<name>, before this migration.
DO $$ BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='console_plugin' AND NOT rolcanlogin AND NOT rolbypassrls AND NOT rolsuper)
       OR NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname='console_plugin_platform' AND NOT rolcanlogin AND NOT rolbypassrls AND NOT rolsuper) THEN
        RAISE EXCEPTION 'create the NOLOGIN NOBYPASSRLS non-superuser console_plugin and console_plugin_platform roles before migration 000037';
    END IF;
END $$;

CREATE SCHEMA plugin_api_v1;
REVOKE ALL ON SCHEMA plugin_api_v1 FROM PUBLIC;

-- A tenant view returns the rows of one tenant, the one the transaction
-- selects with app.tenant_id, and only when it enabled the plugin of the
-- calling role. Both predicates are explicit: the owner reads every user
-- (users_owner_read), and tenants and tenant_domains have no row security.
CREATE VIEW plugin_api_v1.tenants WITH (security_barrier = true) AS
    SELECT t.id, t.slug, t.name,
           CASE WHEN t.deleted_at IS NOT NULL THEN 'deleted' WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.tenants t
    WHERE t.id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
      AND t.id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.domains WITH (security_barrier = true) AS
    SELECT d.tenant_id, d.hostname,
           CASE WHEN d.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.tenant_domains d
    WHERE d.tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
      AND d.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.organizations WITH (security_barrier = true) AS
    SELECT o.tenant_id, o.id, o.slug, o.name,
           CASE WHEN o.deleted_at IS NOT NULL THEN 'deleted' WHEN o.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.organizations o
    WHERE o.tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
      AND o.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.members WITH (security_barrier = true) AS
    SELECT u.tenant_id, u.id, u.tenant_role AS role,
           CASE WHEN u.deleted_at IS NOT NULL THEN 'deleted' WHEN u.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.users u
    WHERE u.tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
      AND u.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.memberships WITH (security_barrier = true) AS
    SELECT m.tenant_id, m.organization_id, m.user_id AS member_id, m.role,
           CASE WHEN m.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.organization_memberships m
    WHERE m.tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
      AND m.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.teams WITH (security_barrier = true) AS
    SELECT t.tenant_id, t.organization_id, t.id, t.slug, t.name,
           CASE WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.teams t
    WHERE t.tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
      AND t.tenant_id IN (SELECT public.plugin_activated_tenants());

CREATE VIEW plugin_api_v1.team_memberships WITH (security_barrier = true) AS
    SELECT m.tenant_id, m.organization_id, m.team_id, m.user_id AS member_id,
           CASE WHEN m.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.team_memberships m
    WHERE m.tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::uuid
      AND m.tenant_id IN (SELECT public.plugin_activated_tenants());

-- A platform plugin serves the whole instance: it reads every tenant and
-- domain, and nothing inside a tenant.
CREATE VIEW plugin_api_v1.platform_tenants WITH (security_barrier = true) AS
    SELECT t.id, t.slug, t.name,
           CASE WHEN t.deleted_at IS NOT NULL THEN 'deleted' WHEN t.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.tenants t;

CREATE VIEW plugin_api_v1.platform_domains WITH (security_barrier = true) AS
    SELECT d.tenant_id, d.hostname,
           CASE WHEN d.disabled_at IS NULL THEN 'active' ELSE 'suspended' END AS status
    FROM public.tenant_domains d;

REVOKE ALL ON plugin_api_v1.tenants, plugin_api_v1.domains, plugin_api_v1.organizations,
    plugin_api_v1.members, plugin_api_v1.memberships, plugin_api_v1.teams,
    plugin_api_v1.team_memberships, plugin_api_v1.platform_tenants,
    plugin_api_v1.platform_domains FROM PUBLIC;
GRANT USAGE ON SCHEMA plugin_api_v1 TO console_plugin, console_plugin_platform;
GRANT SELECT ON plugin_api_v1.tenants, plugin_api_v1.domains, plugin_api_v1.organizations,
    plugin_api_v1.members, plugin_api_v1.memberships, plugin_api_v1.teams,
    plugin_api_v1.team_memberships TO console_plugin;
GRANT SELECT ON plugin_api_v1.platform_tenants, plugin_api_v1.platform_domains TO console_plugin_platform;
-- A view checks the functions it calls against the reader, not its owner.
GRANT EXECUTE ON FUNCTION public.plugin_activated_tenants() TO console_plugin;

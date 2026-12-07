-- No CASCADE: a plugin object built on a view stops the rollback instead of
-- being dropped with it. The groups, the plugin roles and their schemas stay.
REVOKE EXECUTE ON FUNCTION public.plugin_activated_tenants() FROM console_plugin;
DROP VIEW plugin_api_v1.platform_domains;
DROP VIEW plugin_api_v1.platform_tenants;
DROP VIEW plugin_api_v1.team_memberships;
DROP VIEW plugin_api_v1.teams;
DROP VIEW plugin_api_v1.memberships;
DROP VIEW plugin_api_v1.members;
DROP VIEW plugin_api_v1.organizations;
DROP VIEW plugin_api_v1.domains;
DROP VIEW plugin_api_v1.tenants;
DROP SCHEMA plugin_api_v1;

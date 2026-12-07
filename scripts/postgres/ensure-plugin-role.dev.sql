-- DEVELOPMENT ONLY. Creates the database role and schema of one plugin, with a
-- well-known password published in this repository, reset on every run. Never
-- run it against a shared or production cluster: see docs/operations/deployment.md.
--
--   psql -v ON_ERROR_STOP=1 -v name=<plugin> -v scope=tenant|platform -f ensure-plugin-role.dev.sql
--
-- The role is console_plugin_<name>, with the plugin name as is, and its
-- password the role name. It is a member of console_plugin (tenant scope) or
-- console_plugin_platform (platform scope), never both, which
-- ensure-roles.dev.sql creates. The schema is plugin_<name> with '-' as '_',
-- owned by the role. Nothing changes when a check fails.
SELECT set_config('console.plugin_name', :'name', false), set_config('console.plugin_scope', :'scope', false) \g /dev/null

DO $$
DECLARE
    plugin  text := current_setting('console.plugin_name');
    scope   text := current_setting('console.plugin_scope');
    login   text := 'console_plugin_' || plugin;
    target  text := 'plugin_' || replace(plugin, '-', '_');
    target_group text := CASE scope WHEN 'tenant' THEN 'console_plugin' WHEN 'platform' THEN 'console_plugin_platform' END;
    other   text := CASE scope WHEN 'tenant' THEN 'console_plugin_platform' ELSE 'console_plugin' END;
    owner   text;
    groups  text;
BEGIN
    IF plugin !~ '^[a-z](-?[a-z0-9])*$' OR octet_length(login) > 63 THEN
        RAISE EXCEPTION 'plugin name % must match ^[a-z](-?[a-z0-9])*$ in at most 48 bytes', plugin;
    END IF;
    -- console_plugin_platform is a group, plugin_api_v<n> a schema of the core.
    IF plugin = 'platform' OR plugin ~ '^api-v[0-9]+$' THEN
        RAISE EXCEPTION 'plugin name % is reserved', plugin;
    END IF;
    IF target_group IS NULL THEN
        RAISE EXCEPTION 'scope must be tenant or platform, not %', scope;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = target_group) THEN
        RAISE EXCEPTION 'run ensure-roles.dev.sql first: % is missing', target_group;
    END IF;
    -- A rerun never keeps another grant: the role holds its group only.
    SELECT string_agg(DISTINCT g.rolname, ', ') INTO groups
    FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles r ON r.oid = m.member
    WHERE r.rolname = login AND g.rolname <> target_group;
    IF groups IS NOT NULL THEN
        RAISE EXCEPTION 'role % is already a member of %', login, groups;
    END IF;
    SELECT pg_get_userbyid(nspowner) INTO owner FROM pg_namespace WHERE nspname = target;
    IF owner IS NOT NULL AND owner <> login THEN
        RAISE EXCEPTION 'schema % belongs to %, not %', target, owner, login;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = login) THEN
        EXECUTE format('CREATE ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE', login, login);
    ELSE
        EXECUTE format('ALTER ROLE %I LOGIN PASSWORD %L NOSUPERUSER NOBYPASSRLS NOCREATEDB NOCREATEROLE', login, login);
    END IF;
    EXECUTE format('GRANT %I TO %I', target_group, login);
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), login);
    EXECUTE format('CREATE SCHEMA IF NOT EXISTS %I AUTHORIZATION %I', target, login);
END $$;

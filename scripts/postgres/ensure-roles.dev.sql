-- DEVELOPMENT ONLY. This script sets well-known passwords that are published in
-- this repository, and it resets them on every run. Never run it against a
-- shared or production cluster: create runtime roles there yourself before
-- applying migrations 000004, 000011 and 000037. See docs/operations/deployment.md.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'console_app') THEN
        CREATE ROLE console_app LOGIN PASSWORD 'console_app' NOBYPASSRLS;
    ELSE
        ALTER ROLE console_app LOGIN PASSWORD 'console_app' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'console_provisioner') THEN
        CREATE ROLE console_provisioner LOGIN PASSWORD 'console_provisioner' NOBYPASSRLS;
    ELSE
        ALTER ROLE console_provisioner LOGIN PASSWORD 'console_provisioner' NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'console_webhook') THEN
        CREATE ROLE console_webhook LOGIN PASSWORD 'console_webhook' NOBYPASSRLS;
    ELSE
        ALTER ROLE console_webhook LOGIN PASSWORD 'console_webhook' NOBYPASSRLS;
    END IF;
    -- The plugin groups hold no login and no password: each plugin logs in as
    -- its own role, a member of one of them (ensure-plugin-role.dev.sql).
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'console_plugin') THEN
        CREATE ROLE console_plugin NOLOGIN NOBYPASSRLS;
    ELSE
        ALTER ROLE console_plugin NOLOGIN PASSWORD NULL NOBYPASSRLS;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'console_plugin_platform') THEN
        CREATE ROLE console_plugin_platform NOLOGIN NOBYPASSRLS;
    ELSE
        ALTER ROLE console_plugin_platform NOLOGIN PASSWORD NULL NOBYPASSRLS;
    END IF;
    -- No effect where console is the bootstrap superuser, as in `make dev`: row security
    -- never binds a superuser. postgres-test-restricted runs the real posture.
    ALTER ROLE console NOBYPASSRLS;
END $$;

SELECT format('GRANT CONNECT ON DATABASE %I TO console_app, console_provisioner, console_webhook', current_database()) \gexec
GRANT USAGE ON SCHEMA public TO console_app, console_provisioner, console_webhook;
